package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmacsPackageInstallableAndAutoloads(t *testing.T) {
	emacsBin, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs is not installed")
	}

	home := t.TempDir()
	elpaDir := filepath.Join(home, "elpa")
	decideEl := emacsLisp(t, "decide.el")

	// Step 1: Verify package metadata via package-buffer-info and install via package-install-file.
	installExpr := `(progn
  (require 'package)
  (setq package-user-dir (getenv "TEST_ELPA_DIR"))
  (with-temp-buffer
    (insert-file-contents (getenv "TEST_DECIDE_EL"))
    (let ((desc (package-buffer-info)))
      (unless (eq (package-desc-name desc) 'decide)
        (error "unexpected package name: %S" (package-desc-name desc)))
      (unless (package-desc-version desc)
        (error "missing package version"))
      (let ((url (cdr (assq :url (package-desc-extras desc)))))
        (unless (equal url "https://github.com/chorong-sh/chorong")
          (error "unexpected URL: %S" url)))))
  (package-install-file (getenv "TEST_DECIDE_EL")))`

	cmd := exec.Command(emacsBin, "--batch", "-Q", "--eval", installExpr)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"TEST_ELPA_DIR="+elpaDir,
		"TEST_DECIDE_EL="+decideEl,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("package-install-file failed: %v\n%s", err, out)
	}

	// Step 2: In a fresh Emacs session, package-initialize must expose autoloads
	// for decide-list, decide-compose, and decide-status without eagerly loading decide.
	checkExpr := `(progn
  (require 'package)
  (setq package-user-dir (getenv "TEST_ELPA_DIR"))
  (package-initialize)
  (when (featurep 'decide)
    (error "decide should not be eagerly loaded by package-initialize"))
  (dolist (sym '(decide-list decide-compose decide-status))
    (unless (fboundp sym)
      (error "%s is not fboundp after package-initialize" sym))
    (unless (autoloadp (symbol-function sym))
      (error "%s is not an autoload: %S" sym (symbol-function sym)))
    (unless (commandp sym)
      (error "%s is not interactive" sym)))
  (require 'decide)
  (unless (featurep 'decide)
    (error "decide failed to load")))`

	cmd2 := exec.Command(emacsBin, "--batch", "-Q", "--eval", checkExpr)
	cmd2.Env = append(os.Environ(),
		"HOME="+home,
		"TEST_ELPA_DIR="+elpaDir,
	)
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("autoload verification failed: %v\n%s", err, out)
	}
}

func TestEmacsCommandPrint(t *testing.T) {
	t.Setenv("DECIDE_HUB", "unreachable-hub.invalid")

	want, err := os.ReadFile(emacsLisp(t, "decide.el"))
	if err != nil {
		t.Fatalf("read decide.el: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"emacs"}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("decide emacs = %d, stderr=%q", code, stderr.String())
	}
	if stdout.String() != string(want) {
		t.Fatalf("decide emacs output mismatch (got %d bytes, want %d bytes)", stdout.Len(), len(want))
	}
}

func TestEmacsCommandInstallAndUninstall(t *testing.T) {
	xdgData := filepath.Join(t.TempDir(), "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv("DECIDE_HUB", "unreachable-hub.invalid")

	want, err := os.ReadFile(emacsLisp(t, "decide.el"))
	if err != nil {
		t.Fatalf("read decide.el: %v", err)
	}
	defaultDest := filepath.Join(xdgData, "decide", "emacs", "decide.el")

	// Dry-run install should not write anything.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"emacs", "install", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("install --dry-run = %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "would install") || !strings.Contains(stdout.String(), defaultDest) {
		t.Fatalf("unexpected dry-run output: %q", stdout.String())
	}
	if _, err := os.Stat(defaultDest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s not to exist after --dry-run, err=%v", defaultDest, err)
	}

	// Real install writes decide.el to the default XDG path.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "install"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("install = %d, stderr=%q, stdout=%q", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "installed") || !strings.Contains(stdout.String(), defaultDest) {
		t.Fatalf("unexpected install output: %q", stdout.String())
	}
	got, err := os.ReadFile(defaultDest)
	if err != nil {
		t.Fatalf("read installed decide.el: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("installed decide.el content mismatch")
	}

	// Re-installing over an owned decide.el succeeds without --force.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "install"}, &stdout, &stderr); code != 0 {
		t.Fatalf("re-install = %d, stderr=%q", code, stderr.String())
	}

	// Foreign file is refused without --force, overwritten with --force.
	if err := os.WriteFile(defaultDest, []byte(";; foreign lisp file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "install"}, &stdout, &stderr); code == 0 {
		t.Fatalf("expected install over foreign file to fail, stdout=%q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "--force") {
		t.Fatalf("expected stderr to mention --force, got %q", stderr.String())
	}
	if data, err := os.ReadFile(defaultDest); err != nil || string(data) != ";; foreign lisp file\n" {
		t.Fatalf("foreign file was modified: %q, err=%v", string(data), err)
	}

	// Uninstall also refuses a foreign file.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "uninstall"}, &stdout, &stderr); code == 0 {
		t.Fatalf("expected uninstall of foreign file to fail, stdout=%q", stdout.String())
	}

	// --force overwrites the foreign file.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "install", "--force"}, &stdout, &stderr); code != 0 {
		t.Fatalf("install --force = %d, stderr=%q", code, stderr.String())
	}
	if data, err := os.ReadFile(defaultDest); err != nil || string(data) != string(want) {
		t.Fatalf("expected --force to overwrite with decide.el, err=%v", err)
	}

	// Uninstall --dry-run keeps the file.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "uninstall", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("uninstall --dry-run = %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "would remove") {
		t.Fatalf("unexpected uninstall --dry-run output: %q", stdout.String())
	}
	if _, err := os.Stat(defaultDest); err != nil {
		t.Fatalf("expected %s to remain after --dry-run: %v", defaultDest, err)
	}

	// Real uninstall removes the file.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "uninstall"}, &stdout, &stderr); code != 0 {
		t.Fatalf("uninstall = %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "removed") {
		t.Fatalf("unexpected uninstall output: %q", stdout.String())
	}
	if _, err := os.Stat(defaultDest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s to be removed, err=%v", defaultDest, err)
	}

	// Second uninstall reports not installed and exits 0.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "uninstall"}, &stdout, &stderr); code != 0 {
		t.Fatalf("second uninstall = %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "not installed") {
		t.Fatalf("unexpected second uninstall output: %q", stdout.String())
	}

	// Custom --dir installs there.
	customDir := filepath.Join(t.TempDir(), "my-lisp")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"emacs", "install", "--dir", customDir}, &stdout, &stderr); code != 0 {
		t.Fatalf("install --dir = %d, stderr=%q", code, stderr.String())
	}
	customDest := filepath.Join(customDir, "decide.el")
	if data, err := os.ReadFile(customDest); err != nil || string(data) != string(want) {
		t.Fatalf("custom dir install mismatch: err=%v", err)
	}

	// Usage errors exit 2.
	for _, badArgs := range [][]string{
		{"emacs", "unknown"},
		{"emacs", "install", "extra"},
		{"emacs", "uninstall", "extra"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := run(badArgs, &stdout, &stderr); code != 2 {
			t.Fatalf("run(%v) = %d, want 2 (stderr=%q)", badArgs, code, stderr.String())
		}
	}
}

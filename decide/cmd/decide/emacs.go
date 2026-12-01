package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/chorong-sh/chorong/decide/emacs"
)

const (
	emacsFileName    = "decide.el"
	emacsHeaderGuard = ";;; decide.el --- Decision inbox from the decide CLI"
)

func cmdEmacs(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if _, err := io.WriteString(stdout, emacs.Source); err != nil {
			return fail(stderr, fmt.Errorf("write decide.el: %w", err), 1)
		}
		return 0
	}
	switch args[0] {
	case "install":
		return cmdEmacsInstall(args[1:], stdout, stderr)
	case "uninstall":
		return cmdEmacsUninstall(args[1:], stdout, stderr)
	default:
		return fail(stderr, fmt.Errorf("unknown emacs subcommand %q (expected install or uninstall)", args[0]), 2)
	}
}

func defaultEmacsDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "decide", "emacs"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "decide", "emacs"), nil
}

func resolveEmacsPath(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = defaultEmacsDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(filepath.Clean(dir), emacsFileName), nil
}

func isOwnedEmacsFile(data []byte) bool {
	return strings.HasPrefix(string(data), emacsHeaderGuard)
}

func cmdEmacsInstall(args []string, stdout, stderr io.Writer) int {
	fsFlags := flag.NewFlagSet("emacs install", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	dir := fsFlags.String("dir", "", "target directory (default ${XDG_DATA_HOME:-$HOME/.local/share}/decide/emacs)")
	dryRun := fsFlags.Bool("dry-run", false, "preview changes without writing")
	force := fsFlags.Bool("force", false, "overwrite an existing foreign decide.el")
	if code, stop := stopped(parseFlags(fsFlags, args)); stop {
		return code
	}
	if fsFlags.NArg() != 0 {
		return fail(stderr, errors.New("emacs install does not take positional arguments"), 2)
	}

	dest, err := resolveEmacsPath(*dir)
	if err != nil {
		return fail(stderr, err, 1)
	}
	if existing, err := os.ReadFile(dest); err == nil {
		if !isOwnedEmacsFile(existing) && !*force {
			return fail(stderr, fmt.Errorf("refusing to overwrite foreign file %s without --force", dest), 1)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fail(stderr, fmt.Errorf("read %s: %w", dest, err), 1)
	}

	action := "installed"
	if *dryRun {
		action = "would install"
	} else {
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return fail(stderr, fmt.Errorf("create directory %s: %w", filepath.Dir(dest), err), 1)
		}
		if err := os.WriteFile(dest, []byte(emacs.Source), 0o600); err != nil {
			return fail(stderr, fmt.Errorf("write %s: %w", dest, err), 1)
		}
	}
	if _, err := fmt.Fprintf(stdout, "%s %s\n", action, dest); err != nil {
		return fail(stderr, fmt.Errorf("write output: %w", err), 1)
	}
	return 0
}

func cmdEmacsUninstall(args []string, stdout, stderr io.Writer) int {
	fsFlags := flag.NewFlagSet("emacs uninstall", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	dir := fsFlags.String("dir", "", "target directory (default ${XDG_DATA_HOME:-$HOME/.local/share}/decide/emacs)")
	dryRun := fsFlags.Bool("dry-run", false, "preview changes without deleting")
	if code, stop := stopped(parseFlags(fsFlags, args)); stop {
		return code
	}
	if fsFlags.NArg() != 0 {
		return fail(stderr, errors.New("emacs uninstall does not take positional arguments"), 2)
	}

	dest, err := resolveEmacsPath(*dir)
	if err != nil {
		return fail(stderr, err, 1)
	}
	existing, err := os.ReadFile(dest)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, werr := fmt.Fprintf(stdout, "not installed %s\n", dest); werr != nil {
				return fail(stderr, fmt.Errorf("write output: %w", werr), 1)
			}
			return 0
		}
		return fail(stderr, fmt.Errorf("read %s: %w", dest, err), 1)
	}
	if !isOwnedEmacsFile(existing) {
		return fail(stderr, fmt.Errorf("refusing to remove foreign file %s", dest), 1)
	}

	action := "removed"
	if *dryRun {
		action = "would remove"
	} else {
		if err := os.Remove(dest); err != nil {
			return fail(stderr, fmt.Errorf("remove %s: %w", dest, err), 1)
		}
		_ = os.Remove(filepath.Dir(dest))
	}
	if _, err := fmt.Fprintf(stdout, "%s %s\n", action, dest); err != nil {
		return fail(stderr, fmt.Errorf("write output: %w", err), 1)
	}
	return 0
}

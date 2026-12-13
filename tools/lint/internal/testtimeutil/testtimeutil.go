// Package testtimeutil provides an analysistest wrapper that configures the Go
// toolchain environment for Bazel sandboxes and plain Go runs.
package testtimeutil

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

// RunModuleTests writes files into a temporary Go module directory and runs
// analysistest.Run on patterns.
func RunModuleTests(t *testing.T, a *analysis.Analyzer, files map[string]string, patterns ...string) {
	t.Helper()
	configureGoEnv(t)

	dir := t.TempDir()
	if _, hasMod := files["go.mod"]; !hasMod {
		writeTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/test\n\ngo 1.26.0\n")
	}
	for rel, content := range files {
		writeTestFile(t, filepath.Join(dir, rel), content)
	}
	analysistest.Run(t, dir, a, patterns...)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func configureGoEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOPACKAGESDRIVER", "off")
	if os.Getenv("GOCACHE") == "" {
		t.Setenv("GOCACHE", t.TempDir())
	}
	if os.Getenv("GOPATH") == "" {
		t.Setenv("GOPATH", t.TempDir())
	}
	if rel := os.Getenv("GO_BIN"); rel != "" {
		goBin := resolveRunfile(t, rel)
		goRoot := filepath.Dir(filepath.Dir(goBin))
		t.Setenv("GOROOT", goRoot)
		t.Setenv("PATH", filepath.Dir(goBin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
}

func resolveRunfile(t *testing.T, rel string) string {
	t.Helper()
	if filepath.IsAbs(rel) {
		if _, err := os.Stat(rel); err == nil {
			return rel
		}
	}
	if srcdir, ws := os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"); srcdir != "" && ws != "" {
		cand := filepath.Join(srcdir, ws, rel)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	if _, err := os.Stat(rel); err == nil {
		return rel
	}
	t.Fatalf("GO_BIN=%q not found (TEST_SRCDIR=%q, TEST_WORKSPACE=%q)", rel, os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"))
	return ""
}

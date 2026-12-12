//go:build darwin || linux

package codexrecover

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestSocket(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := privateSocket(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := privateSocket(filepath.Join(dir, "link")); err == nil {
		t.Fatal("accepted a socket symlink")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := privateSocket(path); err == nil {
		t.Fatal("accepted an exposed socket directory")
	}
	if !currentOwner(501, 501) || currentOwner(502, 501) {
		t.Fatal("accepted the wrong socket owner")
	}
}

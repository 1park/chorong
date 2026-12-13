package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/chorong-sh/chorong/pkg/testguard"
)

// Env provides host OS and user environment queries.
type Env interface {
	Getenv(key string) string
	Getuid() int
	GOOS() string
}

// FS abstracts filesystem reads, atomic writes, removals, and stat checks.
type FS interface {
	ReadFile(path string) ([]byte, error)
	WriteFileAtomic(path string, data []byte, perm fs.FileMode) error
	Remove(path string) error
	Stat(path string) (fs.FileInfo, error)
}

// Runner abstracts external command discovery and execution.
type Runner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, name string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// System groups the injectable host boundaries used by backends and Resolve.
// Nil fields default to live host OS implementations.
type System struct {
	Env    Env
	FS     FS
	Runner Runner
}

func resolveSystem(sys *System) System {
	var out System
	if sys != nil {
		out = *sys
	}
	if out.Env == nil {
		out.Env = osEnv{}
	}
	if out.FS == nil {
		out.FS = osFS{}
	}
	if out.Runner == nil {
		out.Runner = osRunner{}
	}
	return out
}

type osEnv struct{}

func (osEnv) Getenv(key string) string { return os.Getenv(key) }
func (osEnv) Getuid() int              { return os.Getuid() }
func (osEnv) GOOS() string             { return runtime.GOOS }

type osFS struct{}

func (osFS) ReadFile(path string) ([]byte, error)  { return os.ReadFile(path) }
func (osFS) Remove(path string) error              { return os.Remove(path) }
func (osFS) Stat(path string) (fs.FileInfo, error) { return os.Stat(path) }
func (osFS) WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	return writeAtomic(path, data, perm)
}

type osRunner struct{}

func (osRunner) LookPath(file string) (string, error) {
	testguard.ForbidInTest("pkg/service live LookPath "+file, "inject a fake service.Runner via service.System")
	return exec.LookPath(file)
}

func (osRunner) Run(ctx context.Context, name string, args []string, stdin []byte) ([]byte, []byte, error) {
	testguard.ForbidInTest("pkg/service live command "+name, "inject a fake service.Runner via service.System")
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func writeAtomic(path string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".chorong-service-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	committed = true
	return nil
}

// writeIfChanged atomically writes data to path only when path does not exist
// or its existing contents differ from data.
func writeIfChanged(fsys FS, path string, data []byte, perm fs.FileMode) (bool, error) {
	existing, err := fsys.ReadFile(path)
	if err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read existing %s: %w", path, err)
	}
	if err := fsys.WriteFileAtomic(path, data, perm); err != nil {
		return false, err
	}
	return true, nil
}

// shellQuote quotes s safely for POSIX /bin/sh.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	plain := true
	for _, r := range s {
		if !isShellPlain(r) {
			plain = false
			break
		}
	}
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isShellPlain(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	default:
		return strings.ContainsRune("_./:@+-", r)
	}
}

func formatCmdError(cmd string, err error, stdout, stderr []byte) error {
	detail := strings.TrimSpace(string(stderr))
	if detail == "" {
		detail = strings.TrimSpace(string(stdout))
	}
	if detail != "" {
		return fmt.Errorf("%s: %w (%s)", cmd, err, detail)
	}
	return fmt.Errorf("%s: %w", cmd, err)
}

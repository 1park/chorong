package service

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"time"
)

type fakeEnv struct {
	goos string
	uid  int
	vars map[string]string
}

func (e *fakeEnv) Getenv(key string) string {
	if e == nil || e.vars == nil {
		return ""
	}
	return e.vars[key]
}

func (e *fakeEnv) Getuid() int {
	if e == nil {
		return 0
	}
	return e.uid
}

func (e *fakeEnv) GOOS() string {
	if e == nil {
		return ""
	}
	return e.goos
}

type fakeFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (fi fakeFileInfo) Name() string       { return fi.name }
func (fi fakeFileInfo) Size() int64        { return fi.size }
func (fi fakeFileInfo) Mode() fs.FileMode  { return fi.mode }
func (fi fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (fi fakeFileInfo) IsDir() bool        { return false }
func (fi fakeFileInfo) Sys() any           { return nil }

type fakeFS struct {
	files     map[string][]byte
	modes     map[string]fs.FileMode
	writes    map[string]int
	writeErr  error
	removeErr error
}

func newFakeFS() *fakeFS {
	return &fakeFS{
		files:  make(map[string][]byte),
		modes:  make(map[string]fs.FileMode),
		writes: make(map[string]int),
	}
}

func (f *fakeFS) ReadFile(path string) ([]byte, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return slices.Clone(data), nil
}

func (f *fakeFS) WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.files[path] = slices.Clone(data)
	f.modes[path] = perm
	f.writes[path]++
	return nil
}

func (f *fakeFS) Remove(path string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	if _, ok := f.files[path]; !ok {
		return fs.ErrNotExist
	}
	delete(f.files, path)
	delete(f.modes, path)
	return nil
}

func (f *fakeFS) Stat(path string) (fs.FileInfo, error) {
	data, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return fakeFileInfo{name: path, size: int64(len(data)), mode: f.modes[path]}, nil
}

type cmdCall struct {
	Name  string
	Args  []string
	Stdin string
}

func (c cmdCall) String() string {
	if len(c.Args) == 0 {
		return c.Name
	}
	return c.Name + " " + strings.Join(c.Args, " ")
}

type fakeRunner struct {
	bins  map[string]string
	calls []cmdCall
	runFn func(ctx context.Context, name string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		bins: make(map[string]string),
	}
}

func (r *fakeRunner) LookPath(file string) (string, error) {
	if p, ok := r.bins[file]; ok {
		return p, nil
	}
	return "", exec.ErrNotFound
}

func (r *fakeRunner) Run(ctx context.Context, name string, args []string, stdin []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, cmdCall{
		Name:  name,
		Args:  slices.Clone(args),
		Stdin: string(stdin),
	})
	if r.runFn != nil {
		return r.runFn(ctx, name, args, stdin)
	}
	return nil, nil, nil
}

var errFakeExit = errors.New("exit status 1")

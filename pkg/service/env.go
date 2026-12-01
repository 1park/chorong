package service

import (
	"path/filepath"
	"strings"
)

var defaultSystemPATHDirs = []string{
	"/usr/local/bin",
	"/usr/bin",
	"/bin",
	"/usr/sbin",
	"/sbin",
}

// BuildPATH returns a deduplicated PATH string combining extraDirs, entries
// from callerPATH, and standard system directories.
func BuildPATH(callerPATH string, extraDirs ...string) string {
	seen := make(map[string]struct{})
	var out []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	for _, dir := range extraDirs {
		add(dir)
	}
	for _, dir := range filepath.SplitList(callerPATH) {
		add(dir)
	}
	for _, dir := range defaultSystemPATHDirs {
		add(dir)
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// CapturePATH extracts PATH from env (a slice of "KEY=VALUE" entries such as
// os.Environ()) and builds a deduplicated PATH with extraDirs prepended.
func CapturePATH(env []string, extraDirs ...string) string {
	return BuildPATH(envSliceGet(env, "PATH"), extraDirs...)
}

// CaptureEnv extracts non-empty values for the named keys from env in order.
func CaptureEnv(env []string, keys ...string) [][2]string {
	var out [][2]string
	for _, key := range keys {
		if val := envSliceGet(env, key); val != "" {
			out = append(out, [2]string{key, val})
		}
	}
	return out
}

// WithPATH returns a copy of vars with PATH set or replaced to path.
// If path is empty, a copy of vars is returned unchanged.
func WithPATH(vars [][2]string, path string) [][2]string {
	out := make([][2]string, len(vars))
	copy(out, vars)
	if path == "" {
		return out
	}
	for i := range out {
		if out[i][0] == "PATH" {
			out[i][1] = path
			return out
		}
	}
	return append(out, [2]string{"PATH", path})
}

func envSliceGet(env []string, key string) string {
	for _, entry := range env {
		k, val, ok := strings.Cut(entry, "=")
		if ok && k == key {
			return val
		}
	}
	return ""
}

package loop

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"

	pkgservice "github.com/chorong-sh/chorong/pkg/service"
)

// ErrAlreadyRunning is returned when another prsync loop instance already
// holds the per-config lock file.
var ErrAlreadyRunning = pkgservice.ErrAlreadyRunning

// Lock holds an exclusive advisory flock on a per-config lock file.
type Lock = pkgservice.InstanceLock

// NormalizedConfigPath returns a canonical path used to scope loop lock and
// heartbeat files per config, or "" for default (configless) runs.
func NormalizedConfigPath(configPath string) string {
	if configPath == "" {
		return ""
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return filepath.Clean(configPath)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func configSuffix(configPath string) string {
	norm := NormalizedConfigPath(configPath)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return "-" + hex.EncodeToString(sum[:6])
}

// LockPath returns the lock file path in stateDir for configPath.
func LockPath(stateDir, configPath string) string {
	return filepath.Join(stateDir, "loop"+configSuffix(configPath)+".lock")
}

// HeartbeatPath returns the heartbeat file path in stateDir for configPath.
func HeartbeatPath(stateDir, configPath string) string {
	return filepath.Join(stateDir, "loop"+configSuffix(configPath)+".heartbeat.json")
}

// AcquireLock takes a non-blocking exclusive flock on path so only one loop
// per config runs at a time.
func AcquireLock(path string) (*Lock, error) {
	return pkgservice.AcquireLock(path) //nolint:wrapcheck // pkg/service error already carries lock path and holder PID
}

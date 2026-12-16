// Package sandbox detects sandboxed agent environments and socket permission
// denials so agentbusd and the CLI never hijack live host sockets from inside
// a sandbox.
package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// EnvVar forces sandbox detection on ("1"/"true") or off ("0"/"false").
const EnvVar = "AGENTBUS_SANDBOX"

// HerdrSocketEnv is where herdr tells its panes the server's socket is.
const HerdrSocketEnv = "HERDR_SOCKET_PATH"

var knownSandboxEnvVars = []string{
	"SANDBOX_RUNTIME",
	"CODEX_SANDBOX",
	"CODEX_SANDBOX_NETWORK_DISABLED",
	"APP_SANDBOX_CONTAINER_ID",
}

// osDetect checks OS-level sandbox confinement. Tests may override it.
var osDetect = detectOS

// dialSocket dials a unix socket with a short timeout. Tests may override it.
var dialSocket = defaultDialSocket

func defaultDialSocket(path string) (net.Conn, error) {
	return net.DialTimeout("unix", path, 200*time.Millisecond)
}

// ExplicitOverride returns (value, true) when AGENTBUS_SANDBOX explicitly
// forces sandbox detection on ("1", "true") or off ("0", "false").
func ExplicitOverride(env []string) (bool, bool) {
	switch strings.TrimSpace(envGet(env, EnvVar)) {
	case "1", "true":
		return true, true
	case "0", "false":
		return false, true
	default:
		return false, false
	}
}

// EnvReason reports whether known sandbox environment markers are set in env
// (respecting AGENTBUS_SANDBOX as an explicit override) along with a human
// readable reason.
func EnvReason(env []string) (bool, string) {
	if val, ok := ExplicitOverride(env); ok {
		if val {
			return true, EnvVar + "=" + strings.TrimSpace(envGet(env, EnvVar))
		}
		return false, ""
	}
	for _, key := range knownSandboxEnvVars {
		if strings.TrimSpace(envGet(env, key)) != "" {
			return true, key + " is set"
		}
	}
	return false, ""
}

// InSandbox reports whether env marks this process as running inside an agent
// sandbox.
func InSandbox(env []string) bool {
	ok, _ := EnvReason(env)
	return ok
}

// Detect reports whether this process is running inside a sandbox based on
// environment markers or OS-level confinement probes, respecting
// AGENTBUS_SANDBOX=0/false as an explicit escape hatch.
func Detect(env []string) (bool, string) {
	if val, ok := ExplicitOverride(env); ok {
		if val {
			return true, EnvVar + "=" + strings.TrimSpace(envGet(env, EnvVar))
		}
		return false, ""
	}
	if ok, reason := EnvReason(env); ok {
		return true, reason
	}
	return osDetect(env)
}

// IsSocketPermissionError reports whether err indicates an OS/sandbox
// permission denial (EPERM or EACCES) when accessing or dialing a socket.
func IsSocketPermissionError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, os.ErrPermission)
}

// DeniedBySandbox reports whether err is a connect the OS refused with
// EPERM/EACCES, as a sandbox does. herdr reports it only as text.
func DeniedBySandbox(err error) bool {
	if err == nil {
		return false
	}
	return IsSocketPermissionError(err) || strings.Contains(strings.ToLower(err.Error()), "operation not permitted")
}

// HerdrSocketCandidates returns the local herdr unix socket path(s) to probe
// for this environment.
func HerdrSocketCandidates(env []string) []string {
	return herdrSocketCandidates(env, runtime.GOOS)
}

func herdrSocketCandidates(env []string, goos string) []string {
	if explicit := strings.TrimSpace(envGet(env, HerdrSocketEnv)); explicit != "" {
		return []string{explicit}
	}
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if cfgHome := strings.TrimSpace(envGet(env, "XDG_CONFIG_HOME")); cfgHome != "" {
		add(filepath.Join(cfgHome, "herdr", "herdr.sock"))
	} else if home := strings.TrimSpace(envGet(env, "HOME")); home != "" {
		add(filepath.Join(home, ".config", "herdr", "herdr.sock"))
	}
	if goos == "linux" {
		if runtimeDir := strings.TrimSpace(envGet(env, "XDG_RUNTIME_DIR")); runtimeDir != "" {
			add(filepath.Join(runtimeDir, "herdr.sock"))
			add(filepath.Join(runtimeDir, "herdr", "herdr.sock"))
		}
	}
	return out
}

// ProbeHerdrSocket probes the local herdr unix socket(s). It returns a non-nil
// error only when dialing is denied with EPERM or EACCES (a kernel/sandbox
// denial). Missing or not-yet-listening sockets (ENOENT / ECONNREFUSED) return
// nil to preserve boot-order resilience.
func ProbeHerdrSocket(env []string) error {
	for _, path := range HerdrSocketCandidates(env) {
		conn, err := dialSocket(path)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if IsSocketPermissionError(err) {
			return fmt.Errorf("connect %s: %w", path, err)
		}
	}
	return nil
}

func envGet(env []string, key string) string {
	val := ""
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			val = v
		}
	}
	return val
}

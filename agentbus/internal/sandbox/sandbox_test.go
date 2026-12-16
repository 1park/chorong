package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestEnvReasonAndInSandbox(t *testing.T) {
	tests := []struct {
		name       string
		env        []string
		want       bool
		wantReason string
	}{
		{
			name: "clean env",
			env:  []string{"HOME=/tmp/home"},
			want: false,
		},
		{
			name:       "AGENTBUS_SANDBOX=1",
			env:        []string{"AGENTBUS_SANDBOX=1"},
			want:       true,
			wantReason: "AGENTBUS_SANDBOX=1",
		},
		{
			name:       "AGENTBUS_SANDBOX=true",
			env:        []string{"AGENTBUS_SANDBOX=true"},
			want:       true,
			wantReason: "AGENTBUS_SANDBOX=true",
		},
		{
			name: "AGENTBUS_SANDBOX=0 overrides markers",
			env:  []string{"SANDBOX_RUNTIME=1", "CODEX_SANDBOX=seatbelt", "AGENTBUS_SANDBOX=0"},
			want: false,
		},
		{
			name: "AGENTBUS_SANDBOX=false overrides markers",
			env:  []string{"APP_SANDBOX_CONTAINER_ID=com.example", "AGENTBUS_SANDBOX=false"},
			want: false,
		},
		{
			name:       "SANDBOX_RUNTIME",
			env:        []string{"SANDBOX_RUNTIME=1"},
			want:       true,
			wantReason: "SANDBOX_RUNTIME is set",
		},
		{
			name:       "CODEX_SANDBOX",
			env:        []string{"CODEX_SANDBOX=seatbelt"},
			want:       true,
			wantReason: "CODEX_SANDBOX is set",
		},
		{
			name:       "CODEX_SANDBOX_NETWORK_DISABLED",
			env:        []string{"CODEX_SANDBOX_NETWORK_DISABLED=1"},
			want:       true,
			wantReason: "CODEX_SANDBOX_NETWORK_DISABLED is set",
		},
		{
			name:       "APP_SANDBOX_CONTAINER_ID",
			env:        []string{"APP_SANDBOX_CONTAINER_ID=com.apple.test"},
			want:       true,
			wantReason: "APP_SANDBOX_CONTAINER_ID is set",
		},
		{
			name: "last AGENTBUS_SANDBOX wins",
			env:  []string{"AGENTBUS_SANDBOX=1", "AGENTBUS_SANDBOX=0"},
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := EnvReason(tc.env)
			if got != tc.want {
				t.Fatalf("EnvReason(%v) = (%v, %q), want %v", tc.env, got, reason, tc.want)
			}
			if tc.wantReason != "" && reason != tc.wantReason {
				t.Errorf("EnvReason(%v) reason = %q, want %q", tc.env, reason, tc.wantReason)
			}
			if InSandbox(tc.env) != tc.want {
				t.Errorf("InSandbox(%v) = %v, want %v", tc.env, InSandbox(tc.env), tc.want)
			}
		})
	}
}

func TestDetectRespectsOSProbeAndEscapeHatch(t *testing.T) {
	orig := osDetect
	t.Cleanup(func() { osDetect = orig })
	osDetect = func([]string) (bool, string) {
		return true, "synthetic os sandbox"
	}

	got, reason := Detect([]string{"HOME=/tmp/home"})
	if !got || reason != "synthetic os sandbox" {
		t.Fatalf("Detect() = (%v, %q), want (true, synthetic os sandbox)", got, reason)
	}

	got, reason = Detect([]string{"HOME=/tmp/home", "AGENTBUS_SANDBOX=0"})
	if got || reason != "" {
		t.Fatalf("Detect(AGENTBUS_SANDBOX=0) = (%v, %q), want (false, empty)", got, reason)
	}
}

func TestIsSocketPermissionErrorAndDeniedBySandbox(t *testing.T) {
	eperm := fmt.Errorf("connect /s: %w", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.EPERM)})
	eacces := fmt.Errorf("connect /s: %w", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.EACCES)})
	econnrefused := fmt.Errorf("connect /s: %w", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.ECONNREFUSED)})
	textErr := errors.New("exit 1: Operation not permitted")

	if !IsSocketPermissionError(eperm) || !DeniedBySandbox(eperm) {
		t.Fatal("EPERM should be detected as socket permission error and sandbox denial")
	}
	if !IsSocketPermissionError(eacces) || !DeniedBySandbox(eacces) {
		t.Fatal("EACCES should be detected as socket permission error and sandbox denial")
	}
	if IsSocketPermissionError(econnrefused) || DeniedBySandbox(econnrefused) {
		t.Fatal("ECONNREFUSED should not be treated as sandbox permission denial")
	}
	if IsSocketPermissionError(textErr) {
		t.Fatal("text-only error should not match IsSocketPermissionError")
	}
	if !DeniedBySandbox(textErr) {
		t.Fatal("text-only 'Operation not permitted' should match DeniedBySandbox")
	}
	if IsSocketPermissionError(nil) || DeniedBySandbox(nil) {
		t.Fatal("nil error should return false")
	}
}

func TestHerdrSocketCandidates(t *testing.T) {
	tests := []struct {
		name string
		goos string
		env  []string
		want []string
	}{
		{
			name: "explicit HERDR_SOCKET_PATH",
			goos: "darwin",
			env:  []string{"HERDR_SOCKET_PATH=/custom/herdr.sock", "HOME=/Users/me"},
			want: []string{"/custom/herdr.sock"},
		},
		{
			name: "darwin default from HOME",
			goos: "darwin",
			env:  []string{"HOME=/Users/me"},
			want: []string{filepath.Join("/Users/me", ".config", "herdr", "herdr.sock")},
		},
		{
			name: "darwin XDG_CONFIG_HOME overrides HOME",
			goos: "darwin",
			env:  []string{"HOME=/Users/me", "XDG_CONFIG_HOME=/cfg"},
			want: []string{filepath.Join("/cfg", "herdr", "herdr.sock")},
		},
		{
			name: "linux checks config and runtime dir",
			goos: "linux",
			env:  []string{"HOME=/home/me", "XDG_RUNTIME_DIR=/run/user/1000"},
			want: []string{
				filepath.Join("/home/me", ".config", "herdr", "herdr.sock"),
				filepath.Join("/run/user/1000", "herdr.sock"),
				filepath.Join("/run/user/1000", "herdr", "herdr.sock"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := herdrSocketCandidates(tc.env, tc.goos)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("herdrSocketCandidates(%v, %q) = %v, want %v", tc.env, tc.goos, got, tc.want)
			}
		})
	}
}

func TestProbeHerdrSocket(t *testing.T) {
	tests := []struct {
		name      string
		dialErr   error
		wantErr   bool
		wantErrno error
	}{
		{
			name:    "ENOENT allowed for boot order",
			dialErr: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.ENOENT)},
			wantErr: false,
		},
		{
			name:    "ECONNREFUSED allowed for boot order",
			dialErr: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.ECONNREFUSED)},
			wantErr: false,
		},
		{
			name:      "EPERM refused",
			dialErr:   &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.EPERM)},
			wantErr:   true,
			wantErrno: unix.EPERM,
		},
		{
			name:      "EACCES refused",
			dialErr:   &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", unix.EACCES)},
			wantErr:   true,
			wantErrno: unix.EACCES,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			orig := dialSocket
			t.Cleanup(func() { dialSocket = orig })
			dialSocket = func(string) (net.Conn, error) {
				return nil, tc.dialErr
			}
			err := ProbeHerdrSocket([]string{"HERDR_SOCKET_PATH=/tmp/herdr.sock"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("ProbeHerdrSocket() err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErrno != nil && !errors.Is(err, tc.wantErrno) {
				t.Errorf("ProbeHerdrSocket() err = %v, want errors.Is(%v)", err, tc.wantErrno)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "/tmp/herdr.sock") {
				t.Errorf("ProbeHerdrSocket() err = %q, want socket path", err.Error())
			}
		})
	}
}

func TestDetectLinuxConfinement(t *testing.T) {
	tests := []struct {
		name       string
		procStatus string
		uidMap     string
		want       bool
		wantKind   string
	}{
		{
			name:       "systemd NoNewPrivileges without seccomp or userns",
			procStatus: "Name:\tagentbusd\nNoNewPrivs:\t1\nSeccomp:\t0\n",
			uidMap:     "         0          0 4294967295\n",
			want:       false,
		},
		{
			name:       "seccomp filter mode",
			procStatus: "Name:\tagentbusd\nNoNewPrivs:\t1\nSeccomp:\t2\n",
			uidMap:     "         0          0 4294967295\n",
			want:       true,
			wantKind:   "Linux seccomp",
		},
		{
			name:       "bubblewrap userns without seccomp",
			procStatus: "Name:\tagentbusd\nNoNewPrivs:\t1\nSeccomp:\t0\n",
			uidMap:     "      1000       1000          1\n",
			want:       true,
			wantKind:   "Linux userns",
		},
		{
			name:       "bubblewrap userns with seccomp",
			procStatus: "Name:\tagentbusd\nNoNewPrivs:\t1\nSeccomp:\t2\n",
			uidMap:     "      1000       1000          1\n",
			want:       true,
			wantKind:   "Linux seccomp+userns",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, kind := detectLinuxConfinement(tc.procStatus, tc.uidMap)
			if got != tc.want || kind != tc.wantKind {
				t.Fatalf("detectLinuxConfinement() = (%v, %q), want (%v, %q)", got, kind, tc.want, tc.wantKind)
			}
		})
	}
}

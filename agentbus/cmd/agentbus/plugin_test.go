package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/pkg/toolcli"
)

func writeCLIPlugin(t *testing.T, selftestJSON, identifyHandle string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.sh")
	script := `#!/bin/sh
req=$(cat)
case "$req" in
  *'"op":"selftest"'*)
    printf '%s\n' '` + selftestJSON + `'
    ;;
  *'"op":"identify"'*)
    case "$req" in
      *'"PASEO_AGENT_ID":"ag-1"'*)
        printf '{"handle":"` + identifyHandle + `"}\n'
        ;;
      *)
        printf '{"handle":""}\n'
        ;;
    esac
    ;;
  *)
    printf '{"error":"unexpected op"}\n'
    exit 1
    ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorPluginTransportWithoutHerdr(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	cfgDir := filepath.Join(xdg, "agentbus")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pluginOK := writeCLIPlugin(t, `{"ok":true,"capabilities":[],"env_prefixes":["PASEO_"]}`, "paseo:local/ag-1")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("disabled_transports = [\"herdr\"]\n\n[transports]\npaseo = [\""+pluginOK+"\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + xdg,
		"XDG_RUNTIME_DIR=" + t.TempDir(),
		"XDG_STATE_HOME=" + t.TempDir(),
		"PATH=" + t.TempDir(),
	}
	const daemonPID = 4242
	fakeDaemonBin := filepath.Join(t.TempDir(), "agentbusd")
	ctx := withCmdHooks(context.Background(), cmdHooks{
		dialDaemon: func(context.Context, string, daemon.Request) (daemon.Response, error) {
			return daemon.Response{}, os.ErrNotExist
		},
		listDoctorProcs: func(context.Context) ([]doctorProc, error) {
			return []doctorProc{{PID: daemonPID, UID: os.Getuid(), Name: fakeDaemonBin}}, nil
		},
		daemonLockHolder: func(string) (int, bool, error) {
			return daemonPID, true, nil
		},
		daemonShow: func(context.Context) (string, error) {
			return "", errors.New("no supervisor")
		},
	})
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"doctor", "--json", "--offline"}, env, strings.NewReader(""), &stdout, &stderr)
	var out toolcli.DoctorOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("doctor json error: %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
	}
	if code == 2 {
		t.Fatalf("doctor failed with code 2 when herdr disabled: %+v", out)
	}
	for _, chk := range out.Checks {
		if chk.Name == "external-commands" && chk.Status != toolcli.StatusOK {
			t.Fatalf("external-commands = %+v, want OK when herdr disabled", chk)
		}
		if chk.Name == "transports" && chk.Status != toolcli.StatusOK {
			t.Fatalf("transports = %+v, want OK when plugin healthy", chk)
		}
		if chk.Name == "install-health" && chk.Status != toolcli.StatusOK {
			t.Fatalf("install-health = %+v, want OK when herdr disabled", chk)
		}
	}

	// Failing plugin reports "<scheme> transport unreachable: <reason>" without mentioning herdr.
	pluginBad := writeCLIPlugin(t, `{"ok":false,"error":"paseo daemon not running"}`, "")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("disabled_transports = [\"herdr\"]\n\n[transports]\npaseo = [\""+pluginBad+"\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	_ = run(ctx, []string{"doctor", "--json", "--offline"}, env, strings.NewReader(""), &stdout, &stderr)
	out = toolcli.DoctorOutput{}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("doctor json error: %v", err)
	}
	var found bool
	for _, chk := range out.Checks {
		if chk.Name == "transports" {
			found = true
			if chk.Status != toolcli.StatusWarn || !strings.Contains(chk.Detail, "paseo transport unreachable: paseo daemon not running") || strings.Contains(chk.Detail, "herdr") {
				t.Fatalf("transports check = %+v", chk)
			}
		}
	}
	if !found {
		t.Fatal("missing transports check")
	}
}

func TestHubModePluginCallerHandle(t *testing.T) {
	t.Parallel()
	pluginBin := writeCLIPlugin(t, `{"ok":true,"capabilities":[],"env_prefixes":["PASEO_"]}`, "paseo:local/ag-1")
	h := startHub(t,
		`hub = "me@hub"`,
		`machine = "mac1"`,
		`disabled_transports = ["herdr"]`,
		`[transports]`,
		`paseo = ["`+pluginBin+`"]`,
	)

	// Inside plugin transport: register sends AGENTBUS_AS_HANDLE=paseo:mac1/ag-1.
	env := append(append([]string{}, h.env...), "PASEO_AGENT_ID=ag-1")
	if code, _, stderr := h.runEnv(t, env, "", "register", "ops/paseo", "--when", "testing"); code != 0 {
		t.Fatalf("register = %d, stderr %q", code, stderr)
	}
	if got := h.ssh.Read("agentbus.handle"); got != "paseo:mac1/ag-1" {
		t.Fatalf("hub caller = %q, want paseo:mac1/ag-1", got)
	}
	if got := h.ssh.Lines("agentbus.args"); !slices.Equal(got, []string{"register", "ops/paseo", "--when", "testing"}) {
		t.Fatalf("hub args = %q", got)
	}

	// Plain shell (outside plugin transport): send runs without failing or setting a plugin handle.
	h2 := startHub(t,
		`hub = "me@hub"`,
		`machine = "mac1"`,
		`disabled_transports = ["herdr"]`,
		`[transports]`,
		`paseo = ["`+pluginBin+`"]`,
	)
	h2.pinClientID("client:01ARZ3NDEKTSV4RRFFQ69G5FAV")
	h2.ssh.Write("agentbus.stdout", "m-1 delivered\n")
	if code, _, stderr := h2.run(t, "", "send", "ops/paseo", "hello"); code != 0 {
		t.Fatalf("plain shell send = %d, stderr %q", code, stderr)
	}
	if got := h2.ssh.Read("agentbus.handle"); got != "" && !strings.HasPrefix(got, "anon:") {
		t.Fatalf("plain shell hub caller = %q, want empty or anon", got)
	}
}

func TestHibernateWithDisabledHerdr(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	cfgDir := filepath.Join(xdg, "agentbus")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("disabled_transports = [\"herdr\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + xdg,
		"XDG_RUNTIME_DIR=" + t.TempDir(),
		"XDG_STATE_HOME=" + t.TempDir(),
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"hibernate", "ops/paseo"}, env, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "not supported") {
		t.Fatalf("hibernate = %d, stderr %q", code, stderr.String())
	}
}

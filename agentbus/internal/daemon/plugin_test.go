package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/plugin"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

func writeShellPlugin(t *testing.T, deliveriesPath string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "paseo-plugin.sh")
	script := `#!/bin/sh
req=$(cat)
case "$req" in
  *'"op":"selftest"'*)
    printf '{"ok":true,"capabilities":[],"env_prefixes":["PASEO_"],"env_vars":[]}\n'
    ;;
  *'"op":"inventory"'*)
    printf '{"agents":[{"handle":"paseo:local/ag-1","pane_id":"ag-1","tab_id":"t-1","tab_label":"paseo","kind":"claude","status":"idle","session_id":"s-1","title":"Paseo 1","state_seq":1}]}\n'
    ;;
  *'"op":"identify"'*)
    case "$req" in
      *'"PASEO_AGENT_ID":"ag-1"'*)
        printf '{"handle":"paseo:local/ag-1"}\n'
        ;;
      *)
        printf '{"handle":""}\n'
        ;;
    esac
    ;;
  *'"op":"state"'*)
    printf '{"state":"idle"}\n'
    ;;
  *'"op":"deliver"'*)
    printf '%s\n' "$req" >> ` + "'" + deliveriesPath + "'" + `
    printf '{"result":"accepted"}\n'
    ;;
  *)
    printf '{"error":"unknown op"}\n'
    exit 1
    ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDaemonHerdrAndPluginConcurrent(t *testing.T) {
	t.Parallel()
	dirs := paths.Dirs{
		SocketPath: filepath.Join(shortDir(t), "daemon.sock"),
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	deliveriesPath := filepath.Join(t.TempDir(), "paseo-deliveries.jsonl")
	pluginBin := writeShellPlugin(t, deliveriesPath)

	herdrAd := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{"herdr:local/s1/w1:p1": adapter.StateIdle},
		Result:      map[string]adapter.Result{"herdr:local/s1/w1:p1": adapter.ResultAccepted},
		PaneHandles: map[string]string{"p1": "herdr:local/s1/w1:p1"},
		InventoryAgents: []adapter.Agent{{
			Handle: "herdr:local/s1/w1:p1", PaneID: "w1:p1", Kind: "claude", Status: "idle", SessionID: "s1",
		}},
	}
	paseoAd := &plugin.Adapter{
		Scheme: "paseo",
		Argv:   []string{pluginBin},
	}

	stop := startWith(t, dirs, Config{
		Adapters:     []adapter.Adapter{herdrAd, paseoAd},
		PollInterval: time.Hour,
	})
	defer stop()

	if resp := call(t, dirs.SocketPath, Request{Op: "register", Name: "ops/herdr", When: "herdr work", Env: []string{"HERDR_PANE_ID=p1"}}); !resp.OK {
		t.Fatalf("register herdr: %+v", resp)
	}
	if resp := call(t, dirs.SocketPath, Request{Op: "register", Name: "ops/paseo", When: "paseo work", Env: []string{"PASEO_AGENT_ID=ag-1"}}); !resp.OK {
		t.Fatalf("register paseo: %+v", resp)
	}

	listed := call(t, dirs.SocketPath, Request{Op: "list", Fresh: true})
	if !listed.OK || len(listed.Rows) != 2 {
		t.Fatalf("list = %+v", listed)
	}
	transports := []string{listed.Rows[0].Transport, listed.Rows[1].Transport}
	if !slices.Equal(transports, []string{"herdr", "paseo"}) {
		t.Fatalf("transports = %v, want [herdr paseo]", transports)
	}

	sendResp := call(t, dirs.SocketPath, Request{
		Op: "send", Name: "ops/paseo", Body: "hello paseo", Wait: true,
		Env: []string{"HERDR_PANE_ID=p1"},
	})
	if !sendResp.OK || sendResp.State != "delivered" {
		t.Fatalf("send herdr->paseo = %+v", sendResp)
	}
	data, err := os.ReadFile(deliveriesPath)
	if err != nil || !strings.Contains(string(data), "hello paseo") {
		t.Fatalf("paseo deliveries = %q, err=%v", string(data), err)
	}

	replyResp := call(t, dirs.SocketPath, Request{
		Op: "reply", Name: sendResp.Name, Body: "reply from paseo",
		Env: []string{"PASEO_AGENT_ID=ag-1"},
	})
	if !replyResp.OK {
		t.Fatalf("reply paseo->herdr = %+v", replyResp)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rep := call(t, dirs.SocketPath, Request{Op: "status-report", IDs: []string{replyResp.Name}})
		if rep.OK && len(rep.Reports) == 1 && rep.Reports[0].State == "delivered" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reply %s did not deliver in time (last=%+v herdrCalls=%d)", replyResp.Name, rep, herdrAd.Calls)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if herdrAd.Calls != 1 {
		t.Fatalf("herdrCalls = %d, want 1", herdrAd.Calls)
	}

	wakeResp := call(t, dirs.SocketPath, Request{Op: "wake", Name: "ops/paseo"})
	if wakeResp.OK || !strings.Contains(wakeResp.Error, "not supported") || !strings.Contains(wakeResp.Error, "paseo") {
		t.Fatalf("wake non-herdr = %+v, want unsupported error", wakeResp)
	}

	restartResp := call(t, dirs.SocketPath, Request{
		Op:      "restart",
		Restart: &RestartArgs{Target: "ops/paseo"},
	})
	if restartResp.OK || !strings.Contains(restartResp.Error, "not supported") || !strings.Contains(restartResp.Error, "paseo") {
		t.Fatalf("restart non-herdr = %+v, want unsupported error", restartResp)
	}
}

func TestDaemonDisabledHerdrPluginOnly(t *testing.T) {
	t.Parallel()
	dirs := paths.Dirs{
		SocketPath: filepath.Join(shortDir(t), "daemon.sock"),
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	deliveriesPath := filepath.Join(t.TempDir(), "paseo-deliveries.jsonl")
	pluginBin := writeShellPlugin(t, deliveriesPath)
	paseoAd := &plugin.Adapter{
		Scheme: "paseo",
		Argv:   []string{pluginBin},
	}

	stop := startWith(t, dirs, Config{
		Adapters:     []adapter.Adapter{paseoAd},
		PollInterval: time.Hour,
	})
	defer stop()

	if resp := call(t, dirs.SocketPath, Request{Op: "transport-status"}); !resp.OK || len(resp.Transport) != 0 {
		t.Fatalf("transport-status = %+v, want OK with no problems", resp)
	}
	if resp := call(t, dirs.SocketPath, Request{Op: "register", Name: "ops/paseo", When: "paseo only", Env: []string{"PASEO_AGENT_ID=ag-1"}}); !resp.OK {
		t.Fatalf("register paseo: %+v", resp)
	}
	if resp := call(t, dirs.SocketPath, Request{Op: "send", Name: "ops/paseo", Body: "solo ping", Wait: true, Env: []string{"PASEO_AGENT_ID=ag-1"}}); !resp.OK || resp.State != "delivered" {
		t.Fatalf("send paseo->paseo = %+v", resp)
	}
	restartResp := call(t, dirs.SocketPath, Request{
		Op:      "restart",
		Restart: &RestartArgs{Target: "ops/paseo"},
	})
	if restartResp.OK || !strings.Contains(restartResp.Error, "not supported") {
		t.Fatalf("restart with herdr disabled = %+v, want unsupported error", restartResp)
	}
	if _, err := hibernate.WakeCommandWithModel(hibernate.Record{Handle: "paseo:local/ag-1"}, ""); err == nil {
		t.Fatal("WakeCommandWithModel accepted empty kind")
	}
}

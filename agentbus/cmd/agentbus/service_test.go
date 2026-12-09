package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
	"github.com/chorong-sh/chorong/pkg/toolcli"
)

func TestServiceCallerChildHelper(t *testing.T) {
	if os.Getenv("AGENTBUS_TEST_SERVICE_CHILD") != "1" {
		return
	}
	var args []string
	if os.Getenv("AGENTBUS_TEST_CMD") == "whoami" {
		args = []string{"whoami"}
	} else {
		target := os.Getenv("AGENTBUS_TEST_TARGET")
		body := os.Getenv("AGENTBUS_TEST_BODY")
		args = []string{"send", target, body}
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, os.Environ(), strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		fmt.Fprintf(os.Stderr, "child %s exited %d: %s", args[0], code, stderr.String())
		os.Exit(code)
	}
	fmt.Fprint(os.Stdout, stdout.String())
	os.Exit(0)
}

func TestCLIServiceCallersEndToEnd(t *testing.T) {
	t.Parallel()
	runtimeDir := shortRuntime(t)
	stateHome := t.TempDir()
	home := t.TempDir()
	base := []string{
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"XDG_STATE_HOME=" + stateHome,
		"HOME=" + home,
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	recipient := "herdr:local/default/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{recipient: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": recipient},
		InventoryAgents: []adapter.Agent{{
			Handle: recipient, PaneID: "p1", SessionID: "default", Status: "idle",
		}},
	}

	uid := os.Getuid()
	var mu sync.Mutex
	curCgroup := fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	setCgroup := func(c string) {
		mu.Lock()
		curCgroup = c
		mu.Unlock()
	}
	getCgroup := func() string {
		mu.Lock()
		defer mu.Unlock()
		return curCgroup
	}

	stop := startDaemon(t, dirs, daemon.Config{
		Adapters: []adapter.Adapter{ad},
		Services: []config.ServiceConfig{
			{Name: "ops/sync", Units: []string{"a.service", "b.service"}, When: "nightly repository sync"},
		},
		ServiceCgroup: func(pid int) (string, error) {
			if pid <= 0 {
				return "", fmt.Errorf("missing pid")
			}
			return getCgroup(), nil
		},
		ServicePeerUID: func(pid int) (int, bool) {
			return uid, pid > 0
		},
		ServiceUnitLiveness: func(_ context.Context, unit string) string {
			if unit == "a.service" {
				return "alive"
			}
			return "gone"
		},
	})
	t.Cleanup(stop)

	paneEnv := append(append([]string{}, base...), "HERDR_PANE_ID=p1")
	mustCmd(t, []string{"register", "ops/inbox", "--when", "handles inbox"}, paneEnv)

	readSendActor := func(msgID string) string {
		t.Helper()
		lines, err := eventlog.Open(dirs.StateDir).Read(eventlog.Filter{Event: eventlog.EventSend, MsgID: msgID})
		if err != nil || len(lines) != 1 {
			t.Fatalf("event log for %s = %q, %v", msgID, lines, err)
		}
		var ev eventlog.Event
		if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
			t.Fatal(err)
		}
		return ev.Actor
	}

	// 1. Process in configured unit's cgroup sends with actor = the name.
	out, _ := mustCmd(t, []string{"send", "ops/inbox", "from unit a"}, base)
	msgA := strings.Fields(out)[0]
	if actor := readSendActor(msgA); actor != "ops/sync" {
		t.Fatalf("unit a actor = %q, want ops/sync", actor)
	}

	// 2. Process in second listed unit sends under the same name.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/b.service\n", uid, uid))
	out, _ = mustCmd(t, []string{"send", "ops/inbox", "from unit b"}, base)
	msgB := strings.Fields(out)[0]
	if actor := readSendActor(msgB); actor != "ops/sync" {
		t.Fatalf("unit b actor = %q, want ops/sync", actor)
	}

	// 3. Child process of a listed unit sends under the name.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service/child\n", uid, uid))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestServiceCallerChildHelper$") //nolint:gosec // G204: re-execs the test binary itself
	cmd.Env = append(append([]string{}, base...),
		"AGENTBUS_TEST_SERVICE_CHILD=1",
		"AGENTBUS_TEST_TARGET=ops/inbox",
		"AGENTBUS_TEST_BODY=from child process",
	)
	childOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child send failed: %v, output %q", err, string(childOut))
	}
	msgChild := strings.Fields(string(childOut))[0]
	if actor := readSendActor(msgChild); actor != "ops/sync" {
		t.Fatalf("child process actor = %q, want ops/sync", actor)
	}

	// 4. Same binary run outside the unit sends as anon.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/session-1.scope\n", uid))
	out, _ = mustCmd(t, []string{"send", "ops/inbox", "outside unit"}, base)
	msgOutside := strings.Fields(out)[0]
	if actor := readSendActor(msgOutside); !strings.HasPrefix(actor, "anon:") {
		t.Fatalf("outside unit actor = %q, want anon:*", actor)
	}

	// 5. Process in another unit's cgroup doesn't match (sends as anon).
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/other.service\n", uid, uid))
	out, _ = mustCmd(t, []string{"send", "ops/inbox", "other unit"}, base)
	msgOther := strings.Fields(out)[0]
	if actor := readSendActor(msgOther); !strings.HasPrefix(actor, "anon:") {
		t.Fatalf("other unit actor = %q, want anon:*", actor)
	}

	// 6. Send, reply, and wake to the service exit 2 with "<name> is a send-only service".
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"send", "ops/sync", "hello"}, paneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "ops/sync is a send-only service") {
		t.Fatalf("send to service: code=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"reply", msgA, "ack"}, paneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "ops/sync is a send-only service") {
		t.Fatalf("reply to service msg: code=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"reply", "ops/sync", "ack"}, paneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "ops/sync is a send-only service") {
		t.Fatalf("reply to service name: code=%d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"wake", "ops/sync"}, paneEnv, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "ops/sync is a send-only service") {
		t.Fatalf("wake service: code=%d stderr=%q", code, stderr.String())
	}

	// 7. list shows the name with its when text and transport service.
	listed, _ := mustCmd(t, []string{"list", "--fresh"}, base)
	rows := parseRows(listed)
	var svcRow map[string]string
	for _, row := range rows {
		if row["name"] == "ops/sync" {
			svcRow = row
			break
		}
	}
	if svcRow == nil {
		t.Fatalf("ops/sync not in list output:\n%s", listed)
	}
	if svcRow["when"] != "nightly repository sync" || svcRow["transport"] != "service" || svcRow["liveness"] != "alive" || svcRow["handle"] != "service:local/a.service" {
		t.Fatalf("service row = %#v", svcRow)
	}

	// list --json also shows it cleanly.
	jsonOut, _ := mustCmd(t, []string{"list", "--json"}, base)
	var entries []listEntry
	if err := json.Unmarshal([]byte(jsonOut), &entries); err != nil {
		t.Fatalf("list --json: %v, out=%q", err, jsonOut)
	}
	var foundJSON bool
	for _, e := range entries {
		if e.Name == "ops/sync" {
			foundJSON = true
			if e.When != "nightly repository sync" || e.Transport != "service" || e.Liveness != "alive" || e.Handle != "service:local/a.service" {
				t.Fatalf("json service entry = %+v", e)
			}
		}
	}
	if !foundJSON {
		t.Fatalf("ops/sync not in list --json: %+v", entries)
	}
}

func TestCLIWhoamiServiceCallers(t *testing.T) {
	t.Parallel()
	runtimeDir := shortRuntime(t)
	stateHome := t.TempDir()
	home := t.TempDir()
	base := []string{
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"XDG_STATE_HOME=" + stateHome,
		"HOME=" + home,
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	pane1 := "herdr:local/default/w1:p1"
	pane2 := "herdr:local/default/w1:p2"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{pane1: adapter.StateIdle, pane2: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": pane1, "p2": pane2},
	}

	uid := os.Getuid()
	var mu sync.Mutex
	curCgroup := fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	setCgroup := func(c string) {
		mu.Lock()
		curCgroup = c
		mu.Unlock()
	}
	getCgroup := func() string {
		mu.Lock()
		defer mu.Unlock()
		return curCgroup
	}

	stop := startDaemon(t, dirs, daemon.Config{
		Adapters: []adapter.Adapter{ad},
		Services: []config.ServiceConfig{
			{Name: "ops/sync", Units: []string{"a.service", "b.service"}, When: "nightly repository sync"},
			{Name: "ops/quiet", Units: []string{"quiet.service"}},
		},
		ServiceCgroup: func(pid int) (string, error) {
			if pid <= 0 {
				return "", fmt.Errorf("missing pid")
			}
			return getCgroup(), nil
		},
		ServicePeerUID: func(pid int) (int, bool) {
			return uid, pid > 0
		},
		ServiceUnitLiveness: func(_ context.Context, _ string) string {
			return "alive"
		},
	})
	t.Cleanup(stop)

	paneEnv1 := append(append([]string{}, base...), "HERDR_PANE_ID=p1")
	paneEnv2 := append(append([]string{}, base...), "HERDR_PANE_ID=p2")
	mustCmd(t, []string{"register", "ops/inbox", "--when", "handles inbox"}, paneEnv1)

	// 1. Process in configured unit's cgroup prints name and service handle, exit 0.
	out, stderr := mustCmd(t, []string{"whoami"}, base)
	if stderr != "" {
		t.Fatalf("whoami(a.service) stderr = %q", stderr)
	}
	wantA := "ops/sync\nwhen: nightly repository sync\nhandle: service:local/a.service\n"
	if out != wantA {
		t.Fatalf("whoami(a.service) = %q, want %q", out, wantA)
	}

	// Second listed unit prints its unit handle.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/b.service\n", uid, uid))
	out, _ = mustCmd(t, []string{"whoami"}, base)
	wantB := "ops/sync\nwhen: nightly repository sync\nhandle: service:local/b.service\n"
	if out != wantB {
		t.Fatalf("whoami(b.service) = %q, want %q", out, wantB)
	}

	// Service without when omits the when line.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/quiet.service\n", uid, uid))
	out, _ = mustCmd(t, []string{"whoami"}, base)
	wantQuiet := "ops/quiet\nhandle: service:local/quiet.service\n"
	if out != wantQuiet {
		t.Fatalf("whoami(quiet.service) = %q, want %q", out, wantQuiet)
	}

	// 2. Child process of configured unit gets the same result.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service/child\n", uid, uid))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestServiceCallerChildHelper$") //nolint:gosec // G204: re-execs the test binary itself
	cmd.Env = append(append([]string{}, base...),
		"AGENTBUS_TEST_SERVICE_CHILD=1",
		"AGENTBUS_TEST_CMD=whoami",
	)
	childOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child whoami failed: %v, output %q", err, string(childOut))
	}
	if string(childOut) != wantA {
		t.Fatalf("child whoami = %q, want %q", string(childOut), wantA)
	}

	// 3. Process in an unconfigured unit exits 1 unchanged.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/other.service\n", uid, uid))
	code, out, stderr := runCmd([]string{"whoami"}, base)
	if code != 1 || out != "" || !strings.Contains(stderr, "outside herdr") {
		t.Fatalf("whoami(other.service) = code %d stdout %q stderr %q", code, out, stderr)
	}

	// 4. Pane callers stay unchanged.
	setCgroup(fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid))
	out, _ = mustCmd(t, []string{"whoami"}, paneEnv1)
	if out != "ops/inbox\nwhen: handles inbox\n" {
		t.Fatalf("whoami(registered pane) = %q", out)
	}
	out, _ = mustCmd(t, []string{"whoami"}, paneEnv2)
	if out != pane2+"\n" {
		t.Fatalf("whoami(unregistered pane) = %q", out)
	}
}

func TestDoctorServiceCallersCheck(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{"HOME=" + home}

	// macOS without services configured: OK, reports "service callers: Linux only".
	res := checkServiceCallersForOS(env, "darwin")
	if res.Status != toolcli.StatusOK || res.Detail != "service callers: Linux only" {
		t.Fatalf("darwin empty = %+v", res)
	}

	// Linux without services configured: OK, none configured.
	res = checkServiceCallersForOS(env, "linux")
	if res.Status != toolcli.StatusOK || res.Detail != "none configured" {
		t.Fatalf("linux empty = %+v", res)
	}

	// Write a config with a service entry.
	cfgDir := filepath.Join(home, ".config", "agentbus")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(`services = { "ops/bot" = { unit = "bot.service", when = "runs bot" } }`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// macOS with services configured: Warn, "service callers: Linux only".
	res = checkServiceCallersForOS(env, "darwin")
	if res.Status != toolcli.StatusWarn || res.Detail != "service callers: Linux only" {
		t.Fatalf("darwin configured = %+v", res)
	}

	// Linux with services configured: OK, "1 configured".
	res = checkServiceCallersForOS(env, "linux")
	if res.Status != toolcli.StatusOK || res.Detail != "1 configured" {
		t.Fatalf("linux configured = %+v", res)
	}
}

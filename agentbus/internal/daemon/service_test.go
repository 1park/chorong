package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

func TestParseCgroupUserUnit(t *testing.T) {
	tests := []struct {
		name     string
		cgroup   string
		uid      int
		wantUnit string
		wantOK   bool
	}{
		{
			name:     "cgroup v2 under app.slice",
			cgroup:   "0::/user.slice/user-1000.slice/user@1000.service/app.slice/my-bot.service\n",
			uid:      1000,
			wantUnit: "my-bot.service",
			wantOK:   true,
		},
		{
			name:     "cgroup v2 direct under user service",
			cgroup:   "0::/user.slice/user-1000.slice/user@1000.service/my-bot.service\n",
			uid:      1000,
			wantUnit: "my-bot.service",
			wantOK:   true,
		},
		{
			name:     "cgroup v2 child process sub-cgroup",
			cgroup:   "0::/user.slice/user-1000.slice/user@1000.service/app.slice/my-bot.service/worker\n",
			uid:      1000,
			wantUnit: "my-bot.service",
			wantOK:   true,
		},
		{
			name:     "cgroup v1 name=systemd",
			cgroup:   "2:memory:/user.slice\n1:name=systemd:/user.slice/user-1000.slice/user@1000.service/bot.service\n",
			uid:      1000,
			wantUnit: "bot.service",
			wantOK:   true,
		},
		{
			name:     "hybrid prefers v2 unified",
			cgroup:   "1:name=systemd:/user.slice/user-1000.slice/user@1000.service/old.service\n0::/user.slice/user-1000.slice/user@1000.service/app.slice/new.service\n",
			uid:      1000,
			wantUnit: "new.service",
			wantOK:   true,
		},
		{
			name:   "wrong uid in cgroup path",
			cgroup: "0::/user.slice/user-2000.slice/user@2000.service/app.slice/my-bot.service\n",
			uid:    1000,
		},
		{
			name:   "system slice service ignored",
			cgroup: "0::/system.slice/my-bot.service\n",
			uid:    1000,
		},
		{
			name:   "login session scope ignored",
			cgroup: "0::/user.slice/user-1000.slice/session-2.scope\n",
			uid:    1000,
		},
		{
			name:   "user init scope ignored",
			cgroup: "0::/user.slice/user-1000.slice/user@1000.service/init.scope\n",
			uid:    1000,
		},
		{
			name:   "terminal scope under user service ignored",
			cgroup: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/vte-spawn-123.scope\n",
			uid:    1000,
		},
		{
			name:   "empty cgroup",
			cgroup: "",
			uid:    1000,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseCgroupUserUnit(tc.cgroup, tc.uid)
			if ok != tc.wantOK || got != tc.wantUnit {
				t.Fatalf("parseCgroupUserUnit(%q, %d) = (%q, %v), want (%q, %v)",
					tc.cgroup, tc.uid, got, ok, tc.wantUnit, tc.wantOK)
			}
		})
	}
}

func TestSystemdActiveStateToLiveness(t *testing.T) {
	cases := map[string]string{
		"active":       "alive",
		"active\n":     "alive",
		"reloading":    "alive",
		"activating":   "alive",
		"inactive":     "gone",
		"deactivating": "gone",
		"failed":       "gone",
		"maintenance":  "gone",
		"":             "unreachable",
		"mystery":      "unreachable",
	}
	for state, want := range cases {
		if got := systemdActiveStateToLiveness(state); got != want {
			t.Errorf("systemdActiveStateToLiveness(%q) = %q, want %q", state, got, want)
		}
	}
}

func callUnix(t *testing.T, sock string, req Request) Response {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestDaemonServiceCallersAndSendOnlyEnforcement(t *testing.T) {
	dirs := paths.Dirs{
		SocketPath: filepath.Join(shortDir(t), "daemon.sock"),
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	recipient := "herdr:local/default/w1:p1"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{recipient: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": recipient},
	}
	uid := os.Getuid()
	curCgroup := fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	curUID := uid

	stop := startWith(t, dirs, Config{
		Adapters:     []adapter.Adapter{ad},
		PollInterval: time.Hour,
		Services: []config.ServiceConfig{
			{Name: "ops/sync", Units: []string{"a.service", "b.service"}, When: "syncs repos"},
		},
		ServiceCgroup: func(pid int) (string, error) {
			if pid <= 0 {
				return "", fmt.Errorf("missing pid")
			}
			return curCgroup, nil
		},
		ServicePeerUID: func(pid int) (int, bool) {
			return curUID, pid > 0
		},
		ServiceUnitLiveness: func(_ context.Context, unit string) string {
			if unit == "a.service" {
				return "alive"
			}
			return "gone"
		},
	})
	defer stop()

	// Register a pane recipient.
	regResp := callUnix(t, dirs.SocketPath, Request{
		Op: "register", Name: "ops/inbox", When: "handles inbox", Env: []string{"HERDR_PANE_ID=p1"},
	})
	if !regResp.OK {
		t.Fatalf("register: %+v", regResp)
	}

	// 1. Send from unit a.service -> stamped as ops/sync.
	sendA := callUnix(t, dirs.SocketPath, Request{Op: "send", Name: "ops/inbox", Body: "hello from a"})
	if !sendA.OK {
		t.Fatalf("sendA: %+v", sendA)
	}
	showA := callUnix(t, dirs.SocketPath, Request{Op: "show", Name: sendA.Name})
	if !showA.OK || !strings.Contains(showA.Text, "from: ops/sync\n") {
		t.Fatalf("showA = %+v", showA)
	}

	// 2. Send from second listed unit b.service -> stamped as ops/sync too.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/b.service\n", uid, uid)
	sendB := callUnix(t, dirs.SocketPath, Request{Op: "send", Name: "ops/inbox", Body: "hello from b"})
	if !sendB.OK {
		t.Fatalf("sendB: %+v", sendB)
	}
	showB := callUnix(t, dirs.SocketPath, Request{Op: "show", Name: sendB.Name})
	if !showB.OK || !strings.Contains(showB.Text, "from: ops/sync\n") {
		t.Fatalf("showB = %+v", showB)
	}

	// 3. Different UID does not match even with matching unit cgroup.
	curUID = uid + 1
	sendWrongUID := callUnix(t, dirs.SocketPath, Request{Op: "send", Name: "ops/inbox", Body: "wrong uid"})
	if !sendWrongUID.OK {
		t.Fatalf("sendWrongUID: %+v", sendWrongUID)
	}
	showWrongUID := callUnix(t, dirs.SocketPath, Request{Op: "show", Name: sendWrongUID.Name})
	if !showWrongUID.OK || !strings.Contains(showWrongUID.Text, "from: anon:") {
		t.Fatalf("showWrongUID = %+v, want anon", showWrongUID)
	}
	curUID = uid

	// 4. Process in another unit's cgroup sends as anon.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/other.service\n", uid, uid)
	sendOther := callUnix(t, dirs.SocketPath, Request{Op: "send", Name: "ops/inbox", Body: "other unit"})
	if !sendOther.OK {
		t.Fatalf("sendOther: %+v", sendOther)
	}
	showOther := callUnix(t, dirs.SocketPath, Request{Op: "show", Name: sendOther.Name})
	if !showOther.OK || !strings.Contains(showOther.Text, "from: anon:") {
		t.Fatalf("showOther = %+v, want anon", showOther)
	}

	// 5. Send, reply, and wake to service return SendOnlyService state and exact error.
	refusedSend := callUnix(t, dirs.SocketPath, Request{Op: "send", Name: "ops/sync", Body: "hi", Env: []string{"HERDR_PANE_ID=p1"}})
	if refusedSend.OK || refusedSend.State != SendOnlyService || refusedSend.Error != "ops/sync is a send-only service" {
		t.Fatalf("refusedSend = %+v", refusedSend)
	}
	refusedReply := callUnix(t, dirs.SocketPath, Request{Op: "reply", Name: sendA.Name, Body: "re", Env: []string{"HERDR_PANE_ID=p1"}})
	if refusedReply.OK || refusedReply.State != SendOnlyService || refusedReply.Error != "ops/sync is a send-only service" {
		t.Fatalf("refusedReply = %+v", refusedReply)
	}
	refusedWake := callUnix(t, dirs.SocketPath, Request{Op: "wake", Name: "ops/sync"})
	if refusedWake.OK || refusedWake.State != SendOnlyService || refusedWake.Error != "ops/sync is a send-only service" {
		t.Fatalf("refusedWake = %+v", refusedWake)
	}

	// 6. List shows ops/sync with transport service, when, and alive liveness.
	listed := callUnix(t, dirs.SocketPath, Request{Op: "list", Fresh: true})
	if !listed.OK || len(listed.Rows) != 2 {
		t.Fatalf("listed = %+v", listed)
	}
	var found bool
	for _, row := range listed.Rows {
		if row.Name == "ops/sync" {
			found = true
			if row.When != "syncs repos" || row.Transport != "service" || row.Liveness != "alive" || row.Handle != "service:local/a.service" {
				t.Fatalf("service row = %+v", row)
			}
		}
	}
	if !found {
		t.Fatalf("ops/sync missing from list: %+v", listed.Rows)
	}

	// Event log records actor = ops/sync for sendA.
	lines, err := eventlog.Open(dirs.StateDir).Read(eventlog.Filter{Event: eventlog.EventSend, MsgID: sendA.Name})
	if err != nil || len(lines) != 1 {
		t.Fatalf("event log = %q, %v", lines, err)
	}
	var ev eventlog.Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Actor != "ops/sync" {
		t.Fatalf("event actor = %q, want ops/sync", ev.Actor)
	}
}

func TestDaemonWhoamiServiceCallers(t *testing.T) {
	dirs := paths.Dirs{
		SocketPath: filepath.Join(shortDir(t), "daemon.sock"),
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	pane1 := "herdr:local/default/w1:p1"
	pane2 := "herdr:local/default/w1:p2"
	ad := &fake.Adapter{
		AdapterName: "herdr",
		Reach:       map[string]adapter.State{pane1: adapter.StateIdle, pane2: adapter.StateIdle},
		PaneHandles: map[string]string{"p1": pane1, "p2": pane2},
	}
	uid := os.Getuid()
	curCgroup := fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	curUID := uid

	stop := startWith(t, dirs, Config{
		Adapters:     []adapter.Adapter{ad},
		PollInterval: time.Hour,
		Machine:      "linux2",
		Services: []config.ServiceConfig{
			{Name: "ops/sync", Units: []string{"a.service", "b.service"}, When: "syncs repos"},
			{Name: "ops/quiet", Units: []string{"quiet.service"}},
		},
		ServiceCgroup: func(pid int) (string, error) {
			if pid <= 0 {
				return "", fmt.Errorf("missing pid")
			}
			return curCgroup, nil
		},
		ServicePeerUID: func(pid int) (int, bool) {
			return curUID, pid > 0
		},
		ServiceUnitLiveness: func(_ context.Context, _ string) string {
			return "alive"
		},
	})
	defer stop()

	regResp := callUnix(t, dirs.SocketPath, Request{
		Op: "register", Name: "ops/inbox", When: "handles inbox", Env: []string{"HERDR_PANE_ID=p1"},
	})
	if !regResp.OK {
		t.Fatalf("register: %+v", regResp)
	}

	// 1. Configured unit a.service resolves to ops/sync and service:linux2/a.service.
	got := callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if !got.OK || got.Handle != "service:linux2/a.service" || len(got.Names) != 1 ||
		got.Names[0].Name != "ops/sync" || got.Names[0].Handle != "service:linux2/a.service" || got.Names[0].When != "syncs repos" {
		t.Fatalf("whoami(a.service) = %+v", got)
	}

	// 2. Second listed unit b.service resolves to ops/sync and service:linux2/b.service.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/b.service\n", uid, uid)
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if !got.OK || got.Handle != "service:linux2/b.service" || len(got.Names) != 1 ||
		got.Names[0].Name != "ops/sync" || got.Names[0].Handle != "service:linux2/b.service" {
		t.Fatalf("whoami(b.service) = %+v", got)
	}

	// 3. Child sub-cgroup under a.service resolves the same way.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service/worker\n", uid, uid)
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if !got.OK || got.Handle != "service:linux2/a.service" || len(got.Names) != 1 || got.Names[0].Name != "ops/sync" {
		t.Fatalf("whoami(a.service/worker) = %+v", got)
	}

	// 4. Service without when text resolves with empty When.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/quiet.service\n", uid, uid)
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if !got.OK || got.Handle != "service:linux2/quiet.service" || len(got.Names) != 1 ||
		got.Names[0].Name != "ops/quiet" || got.Names[0].When != "" {
		t.Fatalf("whoami(quiet.service) = %+v", got)
	}

	// 5. Different UID does not match even with matching cgroup.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	curUID = uid + 1
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if got.OK {
		t.Fatalf("whoami(wrong uid) unexpectedly succeeded: %+v", got)
	}
	curUID = uid

	// 6. Unconfigured unit fails as before.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/other.service\n", uid, uid)
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami"})
	if got.OK {
		t.Fatalf("whoami(other.service) unexpectedly succeeded: %+v", got)
	}

	// 7. Pane callers remain unchanged even when peer cgroup matches a configured service.
	curCgroup = fmt.Sprintf("0::/user.slice/user-%d.slice/user@%d.service/app.slice/a.service\n", uid, uid)
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami", Env: []string{"HERDR_PANE_ID=p1"}})
	if !got.OK || got.Handle != pane1 || len(got.Names) != 1 || got.Names[0].Name != "ops/inbox" {
		t.Fatalf("whoami(registered pane) = %+v", got)
	}
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami", Env: []string{"HERDR_PANE_ID=p2"}})
	if !got.OK || got.Handle != pane2 || len(got.Names) != 0 {
		t.Fatalf("whoami(unregistered pane) = %+v", got)
	}
	got = callUnix(t, dirs.SocketPath, Request{Op: "whoami", Env: []string{"HERDR_PANE_ID=unknown"}})
	if got.OK {
		t.Fatalf("whoami(unknown pane) unexpectedly matched service: %+v", got)
	}
}

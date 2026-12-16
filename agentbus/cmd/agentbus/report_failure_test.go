package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/fake"
	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/lease"
	"github.com/chorong-sh/chorong/agentbus/internal/paths"
)

func reportWorld(t *testing.T, down error, revision string) (func(string) []string, *fake.Adapter, paths.Dirs) {
	t.Helper()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	ad := &fake.Adapter{
		AdapterName: "herdr",
		SelfTestErr: down,
		Reach: map[string]adapter.State{
			heldSender:                  adapter.StateIdle,
			heldReviewer:                adapter.StateIdle,
			"herdr:local/default/w1:p3": adapter.StateIdle,
		},
		Result: map[string]adapter.Result{
			heldSender:                  adapter.ResultAccepted,
			heldReviewer:                adapter.ResultAccepted,
			"herdr:local/default/w1:p3": adapter.ResultAccepted,
		},
		PaneHandles: map[string]string{"p1": heldSender, "p2": heldReviewer},
	}
	notice := time.Hour
	stop := startDaemon(t, dirs, daemon.Config{
		Adapters:        []adapter.Adapter{ad},
		PollInterval:    time.Hour,
		HoldNoticeAfter: &notice,
		Revision:        revision,
	})
	t.Cleanup(stop)
	env := func(pane string) []string {
		out := append([]string{}, base...)
		if pane != "" {
			out = append(out, "HERDR_PANE_ID="+pane)
		}
		return out
	}
	return env, ad, dirs
}

func runWithHooks(ctx context.Context, args, env []string, stdin string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(ctx, args, env, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func quietReportCtx() context.Context {
	return withCmdHooks(context.Background(), cmdHooks{
		listDoctorProcs: func(context.Context) ([]doctorProc, error) { return nil, nil },
		daemonShow:      func(context.Context) (string, error) { return "", errors.New("no supervisor") },
	})
}

func TestReportFailureFailingSendWithKnownMsgID(t *testing.T) {
	t.Parallel()
	downReason := "herdr agent list: no herdr server is running"
	env, _, dirs := reportWorld(t, errors.New(downReason), "deadbeef1234")

	// Transport is down from startup, so send stores a held message and exits 3.
	sendCode, sendOut, _ := runCmd([]string{"send", heldReviewer, "first secret body"}, env("p1"))
	if sendCode != 3 {
		t.Fatalf("setup send = %d, stdout %q", sendCode, sendOut)
	}
	msgID := firstID(t, sendOut)

	// Append an unrelated event and an older event to verify filtering.
	lg := eventlog.Open(dirs.StateDir)
	if err := lg.Append(eventlog.Event{
		Time:   time.Now().Add(-2 * time.Hour),
		Event:  eventlog.EventSend,
		Actor:  "cli",
		Name:   heldReviewer,
		MsgID:  msgID,
		Detail: "too-old-event",
	}); err != nil {
		t.Fatal(err)
	}
	if err := lg.Append(eventlog.Event{
		Event:  eventlog.EventSend,
		Actor:  "cli",
		Name:   "other/agent",
		MsgID:  "m-other",
		Detail: "unrelated-event",
	}); err != nil {
		t.Fatal(err)
	}

	otherHandle := "herdr:local/default/w1:p3"
	code, stdout, stderr := runWithHooks(
		quietReportCtx(),
		[]string{"report-failure", "--msg", msgID, "--since", "30m", "--", "agentbus", "send", otherHandle, "retry secret body"},
		env("p1"),
		"",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"# agentbus failure report",
		"agentbus:",
		"daemon revision: deadbeef1234",
		"mode: local",
		"exit code: 3",
		"agentbus send " + otherHandle + " [redacted]",
		"held: the daemon can't reach herdr",
		"## Health",
		"herdr transport unreachable: " + downReason,
		"## Doctor",
		"## Message `" + msgID + "`",
		"### Status",
		"id: " + msgID,
		"state: held:",
		"### Thread",
		"[redacted]",
		"## Event log",
		"msg=\"" + msgID + "\"",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("report missing %q:\n%s", want, stdout)
		}
	}
	for _, banned := range []string{
		"first secret body",
		"retry secret body",
		"too-old-event",
		"unrelated-event",
	} {
		if strings.Contains(stdout, banned) {
			t.Errorf("report leaked/included %q:\n%s", banned, stdout)
		}
	}
}

func TestReportFailureDaemonStoppedReadsLocalLogAndSaysDaemonUnreachable(t *testing.T) {
	t.Parallel()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dirs, err := paths.FromEnv(base)
	if err != nil {
		t.Fatal(err)
	}
	lg := eventlog.Open(dirs.StateDir)
	if err := lg.Append(eventlog.Event{
		Event:  eventlog.EventSend,
		Actor:  "herdr:local/default/w1:p1",
		Name:   "ops/inbox",
		MsgID:  "m-down1",
		Detail: "stored-before-crash",
	}); err != nil {
		t.Fatal(err)
	}
	if err := lg.Append(eventlog.Event{
		Event:  eventlog.EventBypass,
		Actor:  "sess-1",
		Name:   "ops/inbox",
		MsgID:  "m-down1",
		Detail: "private bypass text",
	}); err != nil {
		t.Fatal(err)
	}

	ctx := withCmdHooks(quietReportCtx(), cmdHooks{
		ensureDaemonUp: func(context.Context, paths.Dirs, []string) error {
			t.Fatal("report-failure tried to start the daemon")
			return errors.New("should not start")
		},
	})
	code, stdout, stderr := runWithHooks(ctx, []string{"report-failure", "--msg", "m-down1", "--since", "30m"}, base, "")
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"daemon revision: daemon unreachable",
		"mode: local",
		"daemon unreachable",
		"stored-before-crash",
		"msg=\"m-down1\"",
		"bypass",
		"detail=\"[redacted]\"",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("report missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "private bypass text") {
		t.Errorf("report leaked bypass body without --bodies:\n%s", stdout)
	}
	// Verify the daemon was never started.
	if _, err := dialDaemon(context.Background(), dirs.SocketPath, daemon.Request{Op: "ping"}); err == nil {
		t.Fatal("report-failure started a daemon")
	}
}

func TestReportFailureBodiesRedactedByDefaultAndIncludedWithFlag(t *testing.T) {
	t.Parallel()
	env, _, dirs := reportWorld(t, nil, "rev-bodies")
	mustCmd(t, []string{"register", "ops/inbox", "--when", "handling mail"}, env("p2"))

	privateMsg1 := "PRIVATE-QUESTION-98765"
	privateMsg2 := "PRIVATE-REPLY-54321"
	privateCmdArg := "PRIVATE-CMD-ARG-11111"
	privateBypass := "PRIVATE-BYPASS-22222"

	out, _ := mustCmd(t, []string{"send", "ops/inbox", privateMsg1}, env("p1"))
	msgID := firstID(t, out)
	mustCmd(t, []string{"reply", msgID, privateMsg2}, env("p2"))

	if err := eventlog.Open(dirs.StateDir).Append(eventlog.Event{
		Event:  eventlog.EventBypass,
		Actor:  "sess-1",
		Name:   "ops/inbox",
		MsgID:  msgID,
		Detail: privateBypass,
	}); err != nil {
		t.Fatal(err)
	}

	// Default: bodies redacted.
	code, redactedOut, stderr := runWithHooks(
		quietReportCtx(),
		[]string{"report-failure", "--msg", msgID, "--", "agentbus", "send", "ops/unknown", privateCmdArg},
		env("p1"),
		"",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure (redacted) = %d, stderr %q", code, stderr)
	}
	for _, body := range []string{privateMsg1, privateMsg2, privateCmdArg, privateBypass} {
		if strings.Contains(redactedOut, body) {
			t.Errorf("default report leaked %q:\n%s", body, redactedOut)
		}
	}
	if !strings.Contains(redactedOut, "[redacted]") {
		t.Errorf("default report missing [redacted] marker:\n%s", redactedOut)
	}

	// With --bodies: bodies present.
	code, fullOut, stderr := runWithHooks(
		quietReportCtx(),
		[]string{"report-failure", "--msg", msgID, "--bodies", "--", "agentbus", "send", "ops/unknown", privateCmdArg},
		env("p1"),
		"",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure (--bodies) = %d, stderr %q", code, stderr)
	}
	for _, body := range []string{privateMsg1, privateMsg2, privateCmdArg, privateBypass} {
		if !strings.Contains(fullOut, body) {
			t.Errorf("--bodies report missing %q:\n%s", body, fullOut)
		}
	}
}

func TestReportFailureOutputFileAndNameFilter(t *testing.T) {
	t.Parallel()
	env, _, dirs := reportWorld(t, nil, "rev-out")
	if err := eventlog.Open(dirs.StateDir).Append(eventlog.Event{
		Event:  eventlog.EventRegister,
		Actor:  "herdr:local/default/w1:p2",
		Name:   "ops/target",
		Detail: "registered target",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eventlog.Open(dirs.StateDir).Append(eventlog.Event{
		Event:  eventlog.EventRegister,
		Actor:  "herdr:local/default/w1:p1",
		Name:   "ops/other",
		Detail: "registered other",
	}); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(t.TempDir(), "captured.txt")
	if err := os.WriteFile(outFile, []byte("agentbus: exit 3\nheld: transport down\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runWithHooks(
		quietReportCtx(),
		[]string{"report-failure", "--name", "ops/target", "--output", outFile},
		env("p1"),
		"",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure --output = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"output file: `" + outFile + "`",
		"held: transport down",
		"registered target",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("report missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "registered other") {
		t.Errorf("report did not filter by --name:\n%s", stdout)
	}
}

func TestReportFailureExternalCommand(t *testing.T) {
	t.Parallel()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	code, stdout, stderr := runWithHooks(
		quietReportCtx(),
		[]string{"report-failure", "--", "/bin/sh", "-c", "printf 'out line\\n'; printf 'err line\\n' >&2; exit 7"},
		base,
		"",
	)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure external cmd = %d, stderr %q", code, stderr)
	}
	for _, want := range []string{
		"exit code: 7",
		"out line",
		"err line",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("report missing %q:\n%s", want, stdout)
		}
	}
}

func TestReportFailureHubModeTunnelAndUnreachable(t *testing.T) {
	t.Parallel()
	// Hub mode with live tunnel.
	s := newTunnelSetup(t)
	s.startHubDaemon(t)
	s.hooks.listDoctorProcs = func(context.Context) ([]doctorProc, error) { return nil, nil }
	s.hooks.daemonShow = func(context.Context) (string, error) { return "", errors.New("no supervisor") }

	code, stdout, stderr := s.run(t, s.env, "", "report-failure")
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure (hub tunnel) = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"mode: hub (me@hub)",
		"## Health",
		"ok",
		"## Doctor",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("hub tunnel report missing %q:\n%s", want, stdout)
		}
	}
	if s.usedSSH() {
		t.Fatal("report-failure used ssh with a live tunnel")
	}

	// Hub mode with hub unreachable.
	s2 := newTunnelSetup(t)
	s2.ssh.Write("down", "")
	s2.ssh.Unreachable()
	s2.hooks.listDoctorProcs = func(context.Context) ([]doctorProc, error) { return nil, nil }
	s2.hooks.daemonShow = func(context.Context) (string, error) { return "", errors.New("no supervisor") }

	code, stdout, stderr = s2.run(t, s2.env, "", "report-failure", "--msg", "m-hubdown")
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure (hub down) = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"mode: hub (me@hub)",
		"daemon revision: daemon unreachable",
		"daemon unreachable",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("hub down report missing %q:\n%s", want, stdout)
		}
	}
}

func TestReportFailureUsageErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"output and command", []string{"report-failure", "--output", "a.txt", "--", "false"}, "not both"},
		{"empty after double dash", []string{"report-failure", "--"}, "command required"},
		{"stray positional", []string{"report-failure", "extra"}, "unexpected arguments"},
		{"bad since", []string{"report-failure", "--since", "bogus"}, "--since"},
		{"unknown flag", []string{"report-failure", "--bogus"}, "report-failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := runWithHooks(quietReportCtx(), tc.args, helpEnv, "")
			if code != 2 || stdout != "" || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "unknown command") {
				t.Fatalf("%v: code=%d stdout=%q stderr=%q, want exit 2 with %q", tc.args, code, stdout, stderr, tc.want)
			}
		})
	}
}

func TestReportFailureOutputStdinAndMissingFile(t *testing.T) {
	t.Parallel()
	base := []string{
		"XDG_RUNTIME_DIR=" + shortRuntime(t),
		"XDG_STATE_HOME=" + t.TempDir(),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"HOME=" + t.TempDir(),
	}
	dump := "id: m-abc\nfrom: a\nto: b\nsent_at: 2026-12-02T00:00:00.000Z\nbody:\nsecret ```fence``` text\n"

	code, stdout, stderr := runWithHooks(quietReportCtx(), []string{"report-failure", "--output", "-"}, base, dump)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure --output - = %d, stderr %q", code, stderr)
	}
	if strings.Contains(stdout, "secret") || !strings.Contains(stdout, "[redacted]") {
		t.Fatalf("redacted stdin output = %s", stdout)
	}

	code, stdout, stderr = runWithHooks(quietReportCtx(), []string{"report-failure", "--output", "-", "--bodies"}, base, dump)
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure --output - --bodies = %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "secret ```fence``` text") || !strings.Contains(stdout, "````text") {
		t.Fatalf("--bodies stdin output = %s", stdout)
	}

	missing := filepath.Join(t.TempDir(), "does-not-exist.txt")
	code, stdout, stderr = runWithHooks(quietReportCtx(), []string{"report-failure", "--output", missing}, base, "")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "read --output") {
		t.Fatalf("missing --output: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestRedactCommandArgs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{
			name: "send with flags and body",
			in:   []string{"agentbus", "send", "--wait", "--ttl", "30m", "ops/inbox", "secret", "words"},
			want: "agentbus send --wait --ttl 30m ops/inbox [redacted]",
		},
		{
			name: "send with double dash",
			in:   []string{"agentbus", "send", "ops/inbox", "--", "--not-a-flag", "secret"},
			want: "agentbus send ops/inbox -- [redacted]",
		},
		{
			name: "send with file flag",
			in:   []string{"agentbus", "send", "ops/inbox", "--file", "/tmp/body.txt"},
			want: "agentbus send ops/inbox --file /tmp/body.txt",
		},
		{
			name: "reply with body",
			in:   []string{"/usr/local/bin/agentbus", "reply", "--client-id=m:1", "m-7f3a", "private reply"},
			want: "/usr/local/bin/agentbus reply --client-id=m:1 m-7f3a [redacted]",
		},
		{
			name: "non-send command unchanged",
			in:   []string{"agentbus", "status", "m-7f3a"},
			want: "agentbus status m-7f3a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := strings.Join(redactCommandArgs(tc.in), " ")
			if got != tc.want {
				t.Errorf("redactCommandArgs(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestReportFailureIncludesBlockedLeaseDiagnostics(t *testing.T) {
	t.Parallel()
	w := newLeaseWorld(t)
	now := w.cfg.Now()
	w.cfg.Now = func() time.Time { return now }
	w.cfg.LeaseTiming.Takeover = lease.TakeoverOn
	stop := startDaemon(t, w.dirs, w.cfg)
	defer stop()

	w.mustLease(t, "p1", "claim", "--for", "40m")
	now = now.Add(2 * time.Hour)
	w.ad.StateErr = map[string]error{leaseAlice: errors.New("herdr timeout")}

	code, stdout, stderr := runWithHooks(quietReportCtx(), []string{"report-failure", "--since", "30m"}, w.as("p1"), "")
	if code != 0 || stderr != "" {
		t.Fatalf("report-failure = %d, stderr %q\nstdout:\n%s", code, stderr, stdout)
	}
	for _, want := range []string{
		"## Leases",
		"local:" + w.repo + ": held",
		"pane unknown (herdr: herdr timeout)",
		"takeover blocked: pane unknown (herdr: herdr timeout)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("report missing %q:\n%s", want, stdout)
		}
	}
}

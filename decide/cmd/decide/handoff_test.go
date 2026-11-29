package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/decide"
)

func TestCLIHandOffReplyDoneRefusedAndReturn(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DECIDE_HUB", "")
	t.Setenv("DECIDE_AS_HANDLE", "")

	type busMsg struct {
		to   string
		note string
	}
	var sent []busMsg
	origBus := agentbusRun
	t.Cleanup(func() { agentbusRun = origBus })
	agentbusRun = func(_ context.Context, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "send" {
			sent = append(sent, busMsg{to: args[1], note: args[2]})
		}
		return []byte("m-1 delivered\n"), nil
	}
	// Also install fake agentbus on PATH because decide.NotifyItemVerbatim / DeliverAnswer use ExecAgentbus.
	busSendLog(t)

	id := askRelay(t, []string{"--notify-pane", "agentbus:ada"}, "Ship the migration?")
	if _, stderr, code := runCLI("handoff", id, "--to", "bea"); code != 0 {
		t.Fatalf("handoff = %d\n%s", code, stderr)
	}

	got := showJSON(t, id)
	if got.Owner != "bea" || got.NotifyPane != "agentbus:bea" || got.Manager != "ada" {
		t.Fatalf("after handoff: owner=%q pane=%q manager=%q", got.Owner, got.NotifyPane, got.Manager)
	}

	// Show and list display "with bea (manager ada)".
	showOut, _, code := runCLI("show", id)
	if code != 0 || !strings.Contains(showOut, "with bea (manager ada)") {
		t.Fatalf("show (%d) missing display:\n%s", code, showOut)
	}
	listOut, _, code := runCLI("list")
	if code != 0 || !strings.Contains(listOut, "with bea (manager ada)") {
		t.Fatalf("list (%d) missing display:\n%s", code, listOut)
	}

	// Working agent got whole thread and manager got one-line note.
	var workerMsg, mgrMsg string
	for _, m := range sent {
		switch m.to {
		case "bea":
			workerMsg = m.note
		case "ada":
			mgrMsg = m.note
		}
	}
	if !strings.Contains(workerMsg, "Ship the migration?") || !strings.Contains(workerMsg, id) {
		t.Fatalf("worker handoff note = %q", workerMsg)
	}
	if mgrMsg == "" || strings.Contains(strings.TrimSpace(mgrMsg), "\n") || !strings.Contains(mgrMsg, "bea") {
		t.Fatalf("manager one-line note = %q", mgrMsg)
	}

	// Working agent cannot close a handed-off thread with decide done.
	_, stderr, code := runCLI("done", id, "all done")
	if code == 0 {
		t.Fatal("decide done on handed-off thread succeeded, want refusal")
	}
	if !strings.Contains(stderr, "decide return") {
		t.Fatalf("done stderr = %q, want hint for decide return", stderr)
	}
}

func TestCLIHumanReplyAfterHandoffGoesToWorkingAgent(t *testing.T) {
	logPath := busSendLog(t)
	origBus := agentbusRun
	t.Cleanup(func() { agentbusRun = origBus })
	agentbusRun = decide.ExecAgentbus

	id := askRelay(t, []string{"--notify-pane", "agentbus:ada"}, "Need DB index?")
	if _, stderr, code := runCLI("handoff", id, "--to", "bea"); code != 0 {
		t.Fatalf("handoff = %d\n%s", code, stderr)
	}

	// Clear bus log before human reply so we see only the reply delivery.
	beforeCount := len(busSends(t, logPath))
	if _, stderr, code := runCLI("send", "--id", id, "Yes, add composite index."); code != 0 {
		t.Fatalf("send --id = %d\n%s", code, stderr)
	}
	after := busSends(t, logPath)[beforeCount:]
	if len(after) != 1 || after[0] != "bea" {
		t.Fatalf("human reply delivered to %v, want [bea]", after)
	}

	// Return hands back to manager ada, posts summary, notifies ada.
	beforeReturn := len(busSends(t, logPath))
	if _, stderr, code := runCLI("return", id, "Added composite index and verified query plan."); code != 0 {
		t.Fatalf("return = %d\n%s", code, stderr)
	}
	returnSends := busSends(t, logPath)[beforeReturn:]
	if len(returnSends) != 1 || returnSends[0] != "ada" {
		t.Fatalf("return delivered to %v, want [ada]", returnSends)
	}

	got := showJSON(t, id)
	if got.Owner != "ada" || got.NotifyPane != "agentbus:ada" || got.Manager != "" {
		t.Fatalf("after return: owner=%q pane=%q manager=%q", got.Owner, got.NotifyPane, got.Manager)
	}
	last := got.Messages[len(got.Messages)-1]
	if !strings.Contains(last.Text, "Added composite index and verified query plan.") {
		t.Fatalf("last message = %q, want summary", last.Text)
	}

	// Event log has both handoff and return.
	logJSON, stderr, code := runCLI("log", "--json")
	if code != 0 {
		t.Fatalf("log --json = %d\n%s", code, stderr)
	}
	var events []decide.Event
	if err := json.Unmarshal([]byte(logJSON), &events); err != nil {
		t.Fatalf("decode log events: %v\n%s", err, logJSON)
	}
	var sawHandoff, sawReturn bool
	for _, ev := range events {
		if ev.ItemID != id {
			continue
		}
		if ev.Kind == decide.EventHandoff {
			sawHandoff = true
		}
		if ev.Kind == decide.EventReturn {
			sawReturn = true
		}
	}
	if !sawHandoff || !sawReturn {
		t.Fatalf("expected both handoff and return events in log, got %+v", events)
	}

	// Text log renders both handoff and return cleanly.
	logText, stderr, code := runCLI("log", "--kind", "handoff")
	if code != 0 || !strings.Contains(logText, "handoff") || !strings.Contains(logText, "bea") {
		t.Fatalf("log --kind handoff (%d) = %q stderr=%q", code, logText, stderr)
	}
	retText, stderr, code := runCLI("log", "--kind", "return")
	if code != 0 || !strings.Contains(retText, "return") || !strings.Contains(retText, "Added composite index") {
		t.Fatalf("log --kind return (%d) = %q stderr=%q", code, retText, stderr)
	}

	// After hand-back, manager can close the thread.
	if _, stderr, code := runCLI("done", id, "reported index change to human"); code != 0 {
		t.Fatalf("done after return = %d\n%s", code, stderr)
	}
}

func TestCLIHandoffAndReturnUsageErrors(t *testing.T) {
	busSendLog(t)
	id := askRelay(t, nil, "q")
	for _, args := range [][]string{
		{"handoff"},
		{"handoff", id},
		{"handoff", id, "--to", ""},
		{"return"},
		{"return", id},
	} {
		if _, _, code := runCLI(args...); code != 2 {
			t.Errorf("%v = exit %d, want 2", args, code)
		}
	}
}

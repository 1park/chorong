package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/decide"
)

func TestVerifyCLIOptionAndFreeTextAnswers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	t.Run("human UI option answer", func(t *testing.T) {
		id := askChoice(t, "Merge the release branch?", "--notify-pane", "pull")
		if _, stderr, code := runCLI("answer", "--via", "ui", id, "a"); code != 0 {
			t.Fatalf("answer code = %d\n%s", code, stderr)
		}
		item := showJSON(t, id)
		wantCite := decide.FormatCite(id, item.AnsweredAt)

		stdout, stderr, code := runCLI("verify", id)
		if code != 0 {
			t.Fatalf("verify code = %d, want 0\nstderr=%s", code, stderr)
		}
		wantLine := wantCite + "\ta: Ship it\n"
		if stdout != wantLine {
			t.Fatalf("verify stdout = %q, want %q", stdout, wantLine)
		}

		stdout, stderr, code = runCLI("verify", "--json", id)
		if code != 0 {
			t.Fatalf("verify --json code = %d, want 0\nstderr=%s", code, stderr)
		}
		var res decide.VerifyResult
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("unmarshal verify json: %v\n%s", err, stdout)
		}
		if !res.Verified || res.Reason != "" || res.Cite != wantCite || res.OptionKey != "a" || res.OptionLabel != "Ship it" || res.Answer != "a: Ship it" {
			t.Fatalf("verify json = %+v", res)
		}
	})

	t.Run("human UI free-text answer", func(t *testing.T) {
		id := askChoice(t, "Which database?", "--free-text", "--notify-pane", "pull")
		if _, stderr, code := runCLI("answer", "--via", "ui", id, "use postgres\nwith WAL"); code != 0 {
			t.Fatalf("answer code = %d\n%s", code, stderr)
		}
		item := showJSON(t, id)
		wantCite := decide.FormatCite(id, item.AnsweredAt)

		stdout, stderr, code := runCLI("verify", id)
		if code != 0 {
			t.Fatalf("verify code = %d, want 0\nstderr=%s", code, stderr)
		}
		wantLine := wantCite + "\tuse postgres with WAL\n"
		if stdout != wantLine {
			t.Fatalf("verify stdout = %q, want %q", stdout, wantLine)
		}
	})
}

func TestVerifyCLIFailures(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	openID := askChoice(t, "Still open?", "--notify-pane", "pull")

	cliID := askChoice(t, "CLI answered?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("answer", cliID, "a"); code != 0 {
		t.Fatalf("answer code = %d\n%s", code, stderr)
	}

	agentID := askChoice(t, "Agent answered?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("answer", "--via", "ui", agentID, "a"); code != 0 {
		t.Fatalf("answer code = %d\n%s", code, stderr)
	}
	// Rewrite answeredBy in ledger.json to simulate an agent answer.
	ledgerPath := filepath.Join(state, "decide", "ledger.json")
	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Next  int           `json:"next"`
		Items []decide.Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	for i := range st.Items {
		if st.Items[i].ID == agentID && st.Items[i].Answer != nil {
			st.Items[i].Answer.AnsweredBy = "agent"
		}
	}
	patched, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ledgerPath, patched, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		id         string
		wantReason string
	}{
		{name: "unanswered", id: openID, wantReason: decide.ReasonNotAnswered},
		{name: "answered by agent", id: agentID, wantReason: decide.ReasonAnsweredByAgent},
		{name: "answered via CLI", id: cliID, wantReason: decide.ReasonAnsweredViaCLI},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runCLI("verify", tc.id)
			if code != 1 {
				t.Fatalf("verify %s code = %d, want 1 (stdout=%q stderr=%q)", tc.id, code, stdout, stderr)
			}
			if stdout != "" {
				t.Fatalf("verify %s stdout = %q, want empty", tc.id, stdout)
			}
			if !strings.Contains(stderr, tc.wantReason) {
				t.Fatalf("verify %s stderr = %q, want %q", tc.id, stderr, tc.wantReason)
			}

			stdout, stderr, code = runCLI("verify", "--json", tc.id)
			if code != 1 {
				t.Fatalf("verify --json %s code = %d, want 1 (stderr=%q)", tc.id, code, stderr)
			}
			var res decide.VerifyResult
			if err := json.Unmarshal([]byte(stdout), &res); err != nil {
				t.Fatalf("unmarshal verify json: %v\n%s", err, stdout)
			}
			if res.Verified || res.Reason != tc.wantReason {
				t.Fatalf("verify --json %s = %+v, want verified=false reason=%q", tc.id, res, tc.wantReason)
			}
		})
	}
}

func TestForwardCLIVerifiesBeforeSending(t *testing.T) {
	writeDecideConfig(t, `{}`)
	calls := scriptedBus(t, nil, "m-42 delivered\n", nil)

	cliID := askChoice(t, "Unverified CLI?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("answer", cliID, "a"); code != 0 {
		t.Fatalf("answer code = %d\n%s", code, stderr)
	}

	stdout, stderr, code := runCLI("forward", cliID, "--to", "ops/worker")
	if code != 1 {
		t.Fatalf("forward unverified code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, decide.ReasonAnsweredViaCLI) {
		t.Fatalf("forward unverified stderr = %q, want %q", stderr, decide.ReasonAnsweredViaCLI)
	}
	if len(*calls) != 0 {
		t.Fatalf("forward unverified invoked bus: %q", *calls)
	}

	uiID := askChoice(t, "Verified UI?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("answer", "--via", "ui", uiID, "a"); code != 0 {
		t.Fatalf("answer ui code = %d\n%s", code, stderr)
	}
	item := showJSON(t, uiID)
	wantCite := decide.FormatCite(uiID, item.AnsweredAt)

	stdout, stderr, code = runCLI("forward", uiID, "--to", "ops/worker")
	if code != 0 {
		t.Fatalf("forward verified code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, wantCite) || !strings.Contains(stdout, "ops/worker") {
		t.Fatalf("forward stdout = %q, want cite %q and recipient", stdout, wantCite)
	}
	if len(*calls) != 1 || (*calls)[0][0] != "send" || (*calls)[0][1] != "ops/worker" {
		t.Fatalf("bus calls = %q", *calls)
	}
	note := (*calls)[0][2]
	if !strings.Contains(note, wantCite) || !strings.Contains(note, "a: Ship it") || !strings.Contains(note, "verified: human/ui") {
		t.Fatalf("forwarded note = %q", note)
	}

	stdout, stderr, code = runCLI("forward", "--json", uiID, "--to", "ops/worker")
	if code != 0 {
		t.Fatalf("forward --json verified code = %d, want 0 (stderr=%q)", code, stderr)
	}
	var out forwardOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("unmarshal forward json: %v\n%s", err, stdout)
	}
	if !out.Verified || out.Cite != wantCite || out.To != "ops/worker" || out.Target != "agentbus:ops/worker" || out.Delivery == nil || out.Delivery.Outcome != decide.OutcomeDelivered {
		t.Fatalf("forward --json = %+v", out)
	}

	if _, stderr, code := runCLI("forward", uiID); code != 2 || !strings.Contains(stderr, "--to") {
		t.Fatalf("forward without --to = (%d, %q), want exit 2", code, stderr)
	}
}

func TestOwnerNotificationCarriesVerifiedMarkOnlyForHumanUI(t *testing.T) {
	t.Run("via ui carries verified mark and cite", func(t *testing.T) {
		dump := setupNotifyDump(t)
		id := askChoice(t, "Ship now?", "--notify-pane", "pane-9")
		if _, stderr, code := runCLI("answer", "--via", "ui", id, "a"); code != 0 {
			t.Fatalf("answer ui code = %d\n%s", code, stderr)
		}
		item := showJSON(t, id)
		wantCite := decide.FormatCite(id, item.AnsweredAt)
		header := readDump(t, dump, "DECIDE_THREAD_HEADER")
		if !strings.Contains(header, "verified: human/ui") || !strings.Contains(header, wantCite) {
			t.Fatalf("DECIDE_THREAD_HEADER = %q, want verified mark and cite %q", header, wantCite)
		}
	})

	t.Run("via cli omits verified mark and cite", func(t *testing.T) {
		dump := setupNotifyDump(t)
		id := askChoice(t, "Ship now?", "--notify-pane", "pane-9")
		if _, stderr, code := runCLI("answer", id, "a"); code != 0 {
			t.Fatalf("answer cli code = %d\n%s", code, stderr)
		}
		header := readDump(t, dump, "DECIDE_THREAD_HEADER")
		if strings.Contains(header, "verified:") || strings.Contains(header, "@") {
			t.Fatalf("DECIDE_THREAD_HEADER = %q, want no verified mark or cite", header)
		}
	})
}

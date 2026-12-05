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

func TestVerifyCLIClosedItem(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	t.Run("human UI answer on closed done item verifies", func(t *testing.T) {
		id := askChoice(t, "Merge release?", "--notify-pane", "pull")
		if _, stderr, code := runCLI("answer", "--via", "ui", id, "a"); code != 0 {
			t.Fatalf("answer code = %d\n%s", code, stderr)
		}
		if _, stderr, code := runCLI("done", id, "merged"); code != 0 {
			t.Fatalf("done code = %d\n%s", code, stderr)
		}
		item := showJSON(t, id)
		if item.State != decide.StateDone {
			t.Fatalf("item.State = %q, want %q", item.State, decide.StateDone)
		}
		wantCite := decide.FormatCite(id, item.AnsweredAt)

		stdout, stderr, code := runCLI("verify", id)
		if code != 0 {
			t.Fatalf("verify closed code = %d, want 0\nstderr=%s", code, stderr)
		}
		wantLine := wantCite + "\ta: Ship it\n"
		if stdout != wantLine {
			t.Fatalf("verify closed stdout = %q, want %q", stdout, wantLine)
		}

		stdout, stderr, code = runCLI("verify", "--json", id)
		if code != 0 {
			t.Fatalf("verify --json closed code = %d, want 0\nstderr=%s", code, stderr)
		}
		var res decide.VerifyResult
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("unmarshal verify json: %v\n%s", err, stdout)
		}
		if !res.Verified || res.State != decide.StateDone || res.Cite != wantCite || res.Answer != "a: Ship it" {
			t.Fatalf("verify --json closed = %+v", res)
		}
	})

	t.Run("closed done item without human answer reports not answered", func(t *testing.T) {
		id := askChoice(t, "Closed unanswered?", "--notify-pane", "pull")
		if _, stderr, code := runCLI("done", "--via", "ui", id, "archived"); code != 0 {
			t.Fatalf("done code = %d\n%s", code, stderr)
		}

		stdout, stderr, code := runCLI("verify", id)
		if code != 1 {
			t.Fatalf("verify closed unanswered code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stderr, decide.ReasonNotAnswered) {
			t.Fatalf("stderr = %q, want %q", stderr, decide.ReasonNotAnswered)
		}

		stdout, stderr, code = runCLI("verify", "--json", id)
		if code != 1 {
			t.Fatalf("verify --json closed unanswered code = %d, want 1 (stderr=%q)", code, stderr)
		}
		var res decide.VerifyResult
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("unmarshal verify json: %v\n%s", err, stdout)
		}
		if res.Verified || res.State != decide.StateDone || res.Reason != decide.ReasonNotAnswered {
			t.Fatalf("verify --json closed unanswered = %+v", res)
		}
	})
}

func TestVerifyCLICiteAndLastHuman(t *testing.T) {
	writeDecideConfig(t, `{"targets":[{"name":"worker","pane":"pull"}]}`)

	stdout, stderr, code := runCLI("send", "--to", "worker", "--via", "ui", "--json", "First UI request")
	if code != 0 {
		t.Fatalf("send --to code = %d\nstderr=%s", code, stderr)
	}
	var created decide.Item
	if err := json.Unmarshal([]byte(stdout), &created); err != nil {
		t.Fatalf("unmarshal created: %v\n%s", err, stdout)
	}
	id := created.ID

	if _, stderr, code := runCLI("reply", id, "Agent working on it"); code != 0 {
		t.Fatalf("reply 1 code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("send", "--id", id, "--via", "ui", "Second UI\ninstruction"); code != 0 {
		t.Fatalf("send ui 2 code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("send", "--id", id, "--via", "cli", "CLI follow-up"); code != 0 {
		t.Fatalf("send cli code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("reply", id, "Agent newer reply"); code != 0 {
		t.Fatalf("reply 2 code = %d\n%s", code, stderr)
	}

	item := showJSON(t, id)
	if len(item.Messages) < 5 {
		t.Fatalf("len(messages) = %d, want >= 5", len(item.Messages))
	}
	uiMsg1 := item.Messages[0]
	agentMsg := item.Messages[1]
	uiMsg2 := item.Messages[2]
	cliMsg := item.Messages[3]

	uiCite1 := decide.FormatCite(id, uiMsg1.Time)
	uiCite2 := decide.FormatCite(id, uiMsg2.Time)
	agentCite := decide.FormatCite(id, agentMsg.Time)
	cliCite := decide.FormatCite(id, cliMsg.Time)
	missingCite := id + "@2020-01-01T00:00:00Z"

	t.Run("cite human UI message passes", func(t *testing.T) {
		stdout, stderr, code := runCLI("verify", uiCite2)
		if code != 0 {
			t.Fatalf("verify cite code = %d, want 0\nstderr=%s", code, stderr)
		}
		wantLine := uiCite2 + "\tSecond UI instruction\n"
		if stdout != wantLine {
			t.Fatalf("verify cite stdout = %q, want %q", stdout, wantLine)
		}

		stdout, stderr, code = runCLI("verify", "--json", uiCite1)
		if code != 0 {
			t.Fatalf("verify --json cite code = %d, want 0\nstderr=%s", code, stderr)
		}
		var res decide.VerifyResult
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("unmarshal verify json: %v\n%s", err, stdout)
		}
		if !res.Verified || res.Cite != uiCite1 || res.Text != "First UI request" || res.State != decide.StateOpen || res.Author != decide.Human || res.Via != decide.ViaUI {
			t.Fatalf("verify --json cite = %+v", res)
		}
	})

	t.Run("cite failures report clear reasons", func(t *testing.T) {
		cases := []struct {
			name       string
			ref        string
			wantReason string
		}{
			{name: "agent message", ref: agentCite, wantReason: decide.ReasonSentByAgent},
			{name: "CLI message", ref: cliCite, wantReason: decide.ReasonSentViaCLI},
			{name: "unknown time", ref: missingCite, wantReason: decide.ReasonMessageNotFound},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				stdout, stderr, code := runCLI("verify", tc.ref)
				if code != 1 {
					t.Fatalf("verify %s code = %d, want 1 (stdout=%q stderr=%q)", tc.ref, code, stdout, stderr)
				}
				if !strings.Contains(stderr, tc.wantReason) {
					t.Fatalf("stderr = %q, want %q", stderr, tc.wantReason)
				}

				stdout, stderr, code = runCLI("verify", "--json", tc.ref)
				if code != 1 {
					t.Fatalf("verify --json %s code = %d, want 1 (stderr=%q)", tc.ref, code, stderr)
				}
				var res decide.VerifyResult
				if err := json.Unmarshal([]byte(stdout), &res); err != nil {
					t.Fatalf("unmarshal json: %v\n%s", err, stdout)
				}
				if res.Verified || res.Reason != tc.wantReason {
					t.Fatalf("res = %+v, want reason %q", res, tc.wantReason)
				}
			})
		}
	})

	t.Run("last-human picks newest human UI message and ignores newer agent and CLI messages", func(t *testing.T) {
		stdout, stderr, code := runCLI("verify", id, "--last-human")
		if code != 0 {
			t.Fatalf("verify --last-human code = %d, want 0\nstderr=%s", code, stderr)
		}
		wantLine := uiCite2 + "\tSecond UI instruction\n"
		if stdout != wantLine {
			t.Fatalf("verify --last-human stdout = %q, want %q", stdout, wantLine)
		}

		stdout, stderr, code = runCLI("verify", "--json", "--last-human", id)
		if code != 0 {
			t.Fatalf("verify --json --last-human code = %d, want 0\nstderr=%s", code, stderr)
		}
		var res decide.VerifyResult
		if err := json.Unmarshal([]byte(stdout), &res); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, stdout)
		}
		if !res.Verified || res.Cite != uiCite2 || res.Text != "Second UI\ninstruction" || res.State != decide.StateOpen {
			t.Fatalf("verify --json --last-human = %+v", res)
		}
	})

	t.Run("last-human fails when item has no human UI message", func(t *testing.T) {
		askID := askChoice(t, "No human msg yet?", "--notify-pane", "pull")
		_, stderr, code := runCLI("verify", askID, "--last-human")
		if code != 1 || !strings.Contains(stderr, decide.ReasonNoHumanMessage) {
			t.Fatalf("verify --last-human = (%d, %q), want exit 1 with %q", code, stderr, decide.ReasonNoHumanMessage)
		}
	})

	t.Run("cannot combine cite and last-human", func(t *testing.T) {
		_, stderr, code := runCLI("verify", uiCite1, "--last-human")
		if code != 2 || !strings.Contains(stderr, "--last-human") {
			t.Fatalf("verify cite --last-human = (%d, %q), want exit 2", code, stderr)
		}
	})
}

func TestForwardCLIAllForms(t *testing.T) {
	writeDecideConfig(t, `{"targets":[{"name":"worker","pane":"pull"}]}`)
	calls := scriptedBus(t, nil, "m-50 delivered\n", nil)

	// 1. Closed (done) item with human UI answer forwards; closed item without answer refuses.
	doneAnsID := askChoice(t, "Ship closed answer?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("answer", "--via", "ui", doneAnsID, "a"); code != 0 {
		t.Fatalf("answer code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("done", doneAnsID, "shipped"); code != 0 {
		t.Fatalf("done code = %d\n%s", code, stderr)
	}
	doneAnsItem := showJSON(t, doneAnsID)
	doneAnsCite := decide.FormatCite(doneAnsID, doneAnsItem.AnsweredAt)

	stdout, stderr, code := runCLI("forward", doneAnsID, "--to", "ops/worker")
	if code != 0 {
		t.Fatalf("forward closed answered code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, doneAnsCite) || len(*calls) != 1 || !strings.Contains((*calls)[0][2], "a: Ship it") {
		t.Fatalf("forward closed answered stdout=%q calls=%q", stdout, *calls)
	}

	closedEmptyID := askChoice(t, "Closed empty?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("done", "--via", "ui", closedEmptyID, "archived"); code != 0 {
		t.Fatalf("done empty code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("forward", closedEmptyID, "--to", "ops/worker"); code != 1 || !strings.Contains(stderr, decide.ReasonNotAnswered) {
		t.Fatalf("forward closed empty = (%d, %q), want exit 1 with %q", code, stderr, decide.ReasonNotAnswered)
	}
	if len(*calls) != 1 {
		t.Fatalf("forward closed empty sent message: %q", *calls)
	}

	// 2. Cite form <item>@<time> and --last-human on a request thread.
	stdout, stderr, code = runCLI("send", "--to", "worker", "--via", "ui", "--json", "Request body")
	if code != 0 {
		t.Fatalf("send --to code = %d\n%s", code, stderr)
	}
	var req decide.Item
	if err := json.Unmarshal([]byte(stdout), &req); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	if _, stderr, code := runCLI("reply", req.ID, "Agent reply"); code != 0 {
		t.Fatalf("reply code = %d\n%s", code, stderr)
	}
	if _, stderr, code := runCLI("send", "--id", req.ID, "--via", "cli", "CLI note"); code != 0 {
		t.Fatalf("send cli code = %d\n%s", code, stderr)
	}
	req = showJSON(t, req.ID)
	humanCite := decide.FormatCite(req.ID, req.Messages[0].Time)
	agentCite := decide.FormatCite(req.ID, req.Messages[1].Time)
	cliCite := decide.FormatCite(req.ID, req.Messages[2].Time)

	// Unverified cites send nothing.
	for _, ref := range []string{agentCite, cliCite, req.ID + "@2020-01-01T00:00:00Z"} {
		if _, _, code := runCLI("forward", ref, "--to", "ops/worker"); code != 1 {
			t.Fatalf("forward %s code = %d, want 1", ref, code)
		}
	}
	if len(*calls) != 1 {
		t.Fatalf("unverified cite forwards sent messages: %q", *calls)
	}

	// Verified cite forwards message text and cite.
	stdout, stderr, code = runCLI("forward", "--json", humanCite, "--to", "ops/worker")
	if code != 0 {
		t.Fatalf("forward cite code = %d, want 0 (stderr=%q)", code, stderr)
	}
	var citeOut forwardOutput
	if err := json.Unmarshal([]byte(stdout), &citeOut); err != nil {
		t.Fatalf("unmarshal forward cite json: %v\n%s", err, stdout)
	}
	if !citeOut.Verified || citeOut.Cite != humanCite || citeOut.Text != "Request body" || citeOut.Delivery == nil {
		t.Fatalf("forward cite json = %+v", citeOut)
	}
	if len(*calls) != 2 || !strings.Contains((*calls)[1][2], humanCite) || !strings.Contains((*calls)[1][2], "Request body") {
		t.Fatalf("calls after cite forward = %q", *calls)
	}

	// Verified --last-human forwards newest human UI message.
	stdout, stderr, code = runCLI("forward", req.ID, "--last-human", "--to", "ops/worker")
	if code != 0 {
		t.Fatalf("forward --last-human code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, humanCite) || len(*calls) != 3 || !strings.Contains((*calls)[2][2], "Request body") {
		t.Fatalf("forward --last-human stdout=%q calls=%q", stdout, *calls)
	}

	// --last-human on item with no human UI message sends nothing.
	noHumanID := askChoice(t, "No human?", "--notify-pane", "pull")
	if _, stderr, code := runCLI("forward", noHumanID, "--last-human", "--to", "ops/worker"); code != 1 || !strings.Contains(stderr, decide.ReasonNoHumanMessage) {
		t.Fatalf("forward --last-human no human = (%d, %q), want exit 1", code, stderr)
	}
	if len(*calls) != 3 {
		t.Fatalf("unverified --last-human sent message: %q", *calls)
	}

	// Combining cite and --last-human exits 2 and sends nothing.
	if _, _, code := runCLI("forward", humanCite, "--last-human", "--to", "ops/worker"); code != 2 {
		t.Fatalf("forward cite --last-human code = %d, want 2", code)
	}
	if len(*calls) != 3 {
		t.Fatalf("invalid forward sent message: %q", *calls)
	}
}

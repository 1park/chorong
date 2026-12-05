package decide

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMessageFromHumanAndHumanUI(t *testing.T) {
	tests := []struct {
		name      string
		m         Message
		fromHuman bool
		humanUI   bool
	}{
		{"inbox pick", Message{Author: "human", Via: ViaUI, OptionKey: "a"}, true, true},
		{"human from the command line", Message{Author: "human", Via: ViaCLI}, true, false},
		{"stored before via", Message{Author: "human"}, true, false},
		{"agent sent as the user", Message{Author: "human", Via: ViaUI, By: "worker"}, false, false},
		{"agent reply", Message{Author: "agentbus", Via: ViaUI}, false, false},
	}
	for _, tt := range tests {
		if got := tt.m.FromHuman(); got != tt.fromHuman {
			t.Errorf("%s: FromHuman = %v, want %v", tt.name, got, tt.fromHuman)
		}
		if got := tt.m.HumanUI(); got != tt.humanUI {
			t.Errorf("%s: HumanUI = %v, want %v", tt.name, got, tt.humanUI)
		}
	}
}

func TestAnswerHumanUI(t *testing.T) {
	var none *Answer
	if none.HumanUI() {
		t.Error("nil answer is HumanUI")
	}
	if !(&Answer{AnsweredBy: "human", Via: ViaUI}).HumanUI() {
		t.Error("inbox answer is not HumanUI")
	}
	if (&Answer{AnsweredBy: "human", Via: ViaCLI}).HumanUI() {
		t.Error("command line answer is HumanUI")
	}
	if (&Answer{AnsweredBy: "agent", Via: ViaUI}).HumanUI() {
		t.Error("agent answer is HumanUI")
	}
}

func TestVerifyAnswer(t *testing.T) {
	ts := time.Date(2026, 11, 15, 5, 11, 55, 511414000, time.UTC)
	wantCite := FormatCite("D-001", ts)

	tests := []struct {
		name         string
		item         *Item
		wantVerified bool
		wantState    string
		wantReason   string
		wantCite     string
		wantAnswer   string
		wantOptKey   string
		wantOptLabel string
	}{
		{
			name: "human UI option answer",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Options:    []Option{{Key: "y", Label: "Yes"}, {Key: "n", Label: "No"}},
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaUI},
				Messages: []Message{
					{Author: "human", Time: ts, Text: "y: Yes", OptionKey: "y", OptionLabel: "Yes", Via: ViaUI},
				},
			},
			wantVerified: true,
			wantState:    StateAnswered,
			wantCite:     wantCite,
			wantAnswer:   "y: Yes",
			wantOptKey:   "y",
			wantOptLabel: "Yes",
		},
		{
			name: "human UI free-text answer",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "use postgres", AnsweredBy: Human, Via: ViaUI},
				Messages: []Message{
					{Author: "human", Time: ts, Text: "use postgres", Via: ViaUI},
				},
			},
			wantVerified: true,
			wantState:    StateAnswered,
			wantCite:     wantCite,
			wantAnswer:   "use postgres",
		},
		{
			name: "closed done item with human UI answer",
			item: &Item{
				ID:         "D-001",
				State:      StateDone,
				AnsweredAt: ts,
				Options:    []Option{{Key: "y", Label: "Yes"}, {Key: "n", Label: "No"}},
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaUI},
				Messages: []Message{
					{Author: "human", Time: ts, Text: "y: Yes", OptionKey: "y", OptionLabel: "Yes", Via: ViaUI},
				},
			},
			wantVerified: true,
			wantState:    StateDone,
			wantCite:     wantCite,
			wantAnswer:   "y: Yes",
			wantOptKey:   "y",
			wantOptLabel: "Yes",
		},
		{
			name: "closed done-unread item with human UI answer",
			item: &Item{
				ID:         "D-001",
				State:      StateDoneUnread,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "use postgres", AnsweredBy: Human, Via: ViaUI},
			},
			wantVerified: true,
			wantState:    StateDoneUnread,
			wantCite:     wantCite,
			wantAnswer:   "use postgres",
		},
		{
			name: "closed done item without answer",
			item: &Item{
				ID:    "D-001",
				State: StateDone,
			},
			wantVerified: false,
			wantState:    StateDone,
			wantReason:   ReasonNotAnswered,
		},
		{
			name: "closed done item answered via CLI",
			item: &Item{
				ID:         "D-001",
				State:      StateDone,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaCLI},
			},
			wantVerified: false,
			wantState:    StateDone,
			wantReason:   ReasonAnsweredViaCLI,
			wantAnswer:   "y: Yes",
			wantOptKey:   "y",
			wantOptLabel: "Yes",
		},
		{
			name: "open unanswered item",
			item: &Item{
				ID:    "D-001",
				State: StateOpen,
			},
			wantVerified: false,
			wantState:    StateOpen,
			wantReason:   ReasonNotAnswered,
		},
		{
			name: "reopened item with old answer",
			item: &Item{
				ID:         "D-001",
				State:      StateOpen,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaUI},
			},
			wantVerified: false,
			wantState:    StateOpen,
			wantReason:   ReasonNotAnswered,
		},
		{
			name: "withdrawn item with old answer",
			item: &Item{
				ID:         "D-001",
				State:      StateWithdrawn,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaUI},
			},
			wantVerified: false,
			wantState:    StateWithdrawn,
			wantReason:   ReasonNotAnswered,
		},
		{
			name: "answered by an agent",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: "agent", Via: ViaUI},
			},
			wantVerified: false,
			wantState:    StateAnswered,
			wantReason:   ReasonAnsweredByAgent,
			wantAnswer:   "y: Yes",
			wantOptKey:   "y",
			wantOptLabel: "Yes",
		},
		{
			name: "agent sent compose with via ui and by set",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "go ahead", AnsweredBy: Human, Via: ViaUI},
				Messages: []Message{
					{Author: Human, Time: ts, Text: "go ahead", Via: ViaUI, By: "worker"},
				},
			},
			wantVerified: false,
			wantState:    StateAnswered,
			wantReason:   ReasonAnsweredByAgent,
			wantAnswer:   "go ahead",
		},
		{
			name: "answered via CLI",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaCLI},
			},
			wantVerified: false,
			wantState:    StateAnswered,
			wantReason:   ReasonAnsweredViaCLI,
			wantAnswer:   "y: Yes",
			wantOptKey:   "y",
			wantOptLabel: "Yes",
		},
		{
			name: "legacy answer with empty via",
			item: &Item{
				ID:         "D-001",
				State:      StateAnswered,
				AnsweredAt: ts,
				Answer:     &Answer{Value: "y", AnsweredBy: Human},
			},
			wantVerified: false,
			wantState:    StateAnswered,
			wantReason:   "answered without ui provenance",
			wantAnswer:   "y",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := VerifyAnswer(tc.item)
			if got.Verified != tc.wantVerified {
				t.Fatalf("Verified = %v, want %v (reason=%q)", got.Verified, tc.wantVerified, got.Reason)
			}
			if got.State != tc.wantState {
				t.Errorf("State = %q, want %q", got.State, tc.wantState)
			}
			if got.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.Cite != tc.wantCite {
				t.Errorf("Cite = %q, want %q", got.Cite, tc.wantCite)
			}
			if got.Answer != tc.wantAnswer {
				t.Errorf("Answer = %q, want %q", got.Answer, tc.wantAnswer)
			}
			if got.OptionKey != tc.wantOptKey || got.OptionLabel != tc.wantOptLabel {
				t.Errorf("Option = (%q, %q), want (%q, %q)", got.OptionKey, got.OptionLabel, tc.wantOptKey, tc.wantOptLabel)
			}
		})
	}
}

func TestVerifyMessage(t *testing.T) {
	t0 := time.Date(2026, 11, 15, 5, 10, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)
	t4 := t0.Add(4 * time.Minute)
	t5 := t0.Add(5 * time.Minute)
	t6 := t0.Add(6 * time.Minute)

	req := &Item{
		ID:    "R-001",
		Class: ClassRequest,
		State: StateOpen,
		Owner: "worker",
		Messages: []Message{
			{Author: Human, Time: t0, Text: "Please check prod logs", Via: ViaUI},
			{Author: "worker", Time: t1, Text: "Checking now"},
			{Author: Human, Time: t2, Text: "CLI follow-up", Via: ViaCLI},
			{Author: Human, Time: t3, Text: "Spoofed as human", Via: ViaUI, By: "worker"},
			{Author: "system", Time: t4, Text: "reassigned"},
			{Author: Human, Time: t5, Text: "Legacy human msg"},
			{Author: Human, Time: t6, Text: "Ship this", Verbatim: "exact payload", Via: ViaUI},
		},
	}

	tests := []struct {
		name         string
		item         *Item
		at           time.Time
		wantVerified bool
		wantReason   string
		wantCite     string
		wantText     string
		wantVerbatim string
		wantState    string
	}{
		{
			name:         "human UI message",
			item:         req,
			at:           t0,
			wantVerified: true,
			wantCite:     FormatCite("R-001", t0),
			wantText:     "Please check prod logs",
			wantState:    StateOpen,
		},
		{
			name:         "human UI message with verbatim",
			item:         req,
			at:           t6,
			wantVerified: true,
			wantCite:     FormatCite("R-001", t6),
			wantText:     "Ship this",
			wantVerbatim: "exact payload",
			wantState:    StateOpen,
		},
		{
			name:         "agent message",
			item:         req,
			at:           t1,
			wantVerified: false,
			wantReason:   ReasonSentByAgent,
			wantText:     "Checking now",
			wantState:    StateOpen,
		},
		{
			name:         "CLI message",
			item:         req,
			at:           t2,
			wantVerified: false,
			wantReason:   ReasonSentViaCLI,
			wantText:     "CLI follow-up",
			wantState:    StateOpen,
		},
		{
			name:         "agent with author human and by set",
			item:         req,
			at:           t3,
			wantVerified: false,
			wantReason:   ReasonSentByAgent,
			wantText:     "Spoofed as human",
			wantState:    StateOpen,
		},
		{
			name:         "system message",
			item:         req,
			at:           t4,
			wantVerified: false,
			wantReason:   ReasonSystemMessage,
			wantText:     "reassigned",
			wantState:    StateOpen,
		},
		{
			name:         "legacy human message without via",
			item:         req,
			at:           t5,
			wantVerified: false,
			wantReason:   "message sent without ui provenance",
			wantText:     "Legacy human msg",
			wantState:    StateOpen,
		},
		{
			name:         "unknown timestamp",
			item:         req,
			at:           t0.Add(99 * time.Hour),
			wantVerified: false,
			wantReason:   ReasonMessageNotFound,
			wantState:    StateOpen,
		},
		{
			name: "decision record",
			item: &Item{
				ID:    "M-001",
				Class: ClassRecord,
				State: StateDone,
				Messages: []Message{
					{Author: "manager", Time: t0, Text: "decided"},
				},
			},
			at:           t0,
			wantVerified: false,
			wantReason:   ReasonDecisionRecord,
			wantState:    StateDone,
		},
		{
			name: "answer fallback when messages empty",
			item: &Item{
				ID:         "D-009",
				State:      StateDone,
				AnsweredAt: t0,
				Answer:     &Answer{Value: "a", Key: "a", Label: "Ship it", AnsweredBy: Human, Via: ViaUI},
			},
			at:           t0,
			wantVerified: true,
			wantCite:     FormatCite("D-009", t0),
			wantText:     "a: Ship it",
			wantState:    StateDone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := VerifyMessage(tc.item, tc.at)
			if got.Verified != tc.wantVerified {
				t.Fatalf("Verified = %v, want %v (reason=%q)", got.Verified, tc.wantVerified, got.Reason)
			}
			if got.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.Cite != tc.wantCite {
				t.Errorf("Cite = %q, want %q", got.Cite, tc.wantCite)
			}
			if got.Text != tc.wantText {
				t.Errorf("Text = %q, want %q", got.Text, tc.wantText)
			}
			if got.Verbatim != tc.wantVerbatim {
				t.Errorf("Verbatim = %q, want %q", got.Verbatim, tc.wantVerbatim)
			}
			if got.State != tc.wantState {
				t.Errorf("State = %q, want %q", got.State, tc.wantState)
			}
		})
	}
}

func TestVerifyLastHuman(t *testing.T) {
	t0 := time.Date(2026, 11, 15, 5, 10, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)
	t4 := t0.Add(4 * time.Minute)
	t5 := t0.Add(5 * time.Minute)

	t.Run("picks newest human UI message and ignores newer agent and CLI messages", func(t *testing.T) {
		item := &Item{
			ID:    "R-002",
			Class: ClassRequest,
			State: StateOpen,
			Owner: "worker",
			Messages: []Message{
				{Author: Human, Time: t0, Text: "first human", Via: ViaUI},
				{Author: "worker", Time: t1, Text: "agent reply 1"},
				{Author: Human, Time: t2, Text: "second human", Via: ViaUI},
				{Author: Human, Time: t3, Text: "cli message", Via: ViaCLI},
				{Author: Human, Time: t4, Text: "spoofed by agent", Via: ViaUI, By: "worker"},
				{Author: "worker", Time: t5, Text: "agent reply 2"},
			},
		}
		got := VerifyLastHuman(item)
		if !got.Verified {
			t.Fatalf("Verified = false (reason=%q), want true", got.Reason)
		}
		if got.Cite != FormatCite("R-002", t2) {
			t.Errorf("Cite = %q, want %q", got.Cite, FormatCite("R-002", t2))
		}
		if got.Text != "second human" {
			t.Errorf("Text = %q, want %q", got.Text, "second human")
		}
		if got.State != StateOpen {
			t.Errorf("State = %q, want %q", got.State, StateOpen)
		}
	})

	t.Run("no human UI message fails", func(t *testing.T) {
		item := &Item{
			ID:    "R-003",
			Class: ClassRequest,
			State: StateOpen,
			Owner: "worker",
			Messages: []Message{
				{Author: "worker", Time: t0, Text: "agent question"},
				{Author: Human, Time: t1, Text: "cli message", Via: ViaCLI},
			},
		}
		got := VerifyLastHuman(item)
		if got.Verified || got.Reason != ReasonNoHumanMessage {
			t.Fatalf("got = %+v, want unverified with reason %q", got, ReasonNoHumanMessage)
		}
	})

	t.Run("decision record fails", func(t *testing.T) {
		item := &Item{
			ID:    "M-002",
			Class: ClassRecord,
			State: StateDone,
			Messages: []Message{
				{Author: "manager", Time: t0, Text: "decided"},
			},
		}
		got := VerifyLastHuman(item)
		if got.Verified || got.Reason != ReasonDecisionRecord {
			t.Fatalf("got = %+v, want unverified with reason %q", got, ReasonDecisionRecord)
		}
	})
}

func TestForwardVerified(t *testing.T) {
	ts := time.Date(2026, 11, 15, 5, 11, 55, 0, time.UTC)

	t.Run("forwards verified human UI message", func(t *testing.T) {
		var busCalls [][]string
		bus := func(_ context.Context, args []string) ([]byte, error) {
			busCalls = append(busCalls, append([]string(nil), args...))
			return []byte("m-10 delivered\n"), nil
		}
		item := &Item{
			ID:    "R-010",
			Class: ClassRequest,
			State: StateOpen,
			Messages: []Message{
				{Author: Human, Time: ts, Text: "deploy to staging", Via: ViaUI},
			},
		}
		res, d, err := ForwardVerified(item, VerifyMessage(item, ts), "ops/worker", Config{}, bus, nil)
		if err != nil {
			t.Fatalf("ForwardVerified error = %v", err)
		}
		if !res.Verified || d.Outcome != OutcomeDelivered {
			t.Fatalf("res=%+v delivery=%+v", res, d)
		}
		if len(busCalls) != 1 || busCalls[0][0] != "send" || busCalls[0][1] != "ops/worker" {
			t.Fatalf("busCalls = %q", busCalls)
		}
		note := busCalls[0][2]
		wantCite := FormatCite("R-010", ts)
		if !strings.Contains(note, wantCite) || !strings.Contains(note, "deploy to staging") || !strings.Contains(note, "verified: human/ui") {
			t.Fatalf("note = %q", note)
		}
	})

	t.Run("refuses unverified message and sends nothing", func(t *testing.T) {
		var busCalls [][]string
		bus := func(_ context.Context, args []string) ([]byte, error) {
			busCalls = append(busCalls, append([]string(nil), args...))
			return []byte("m-11 delivered\n"), nil
		}
		item := &Item{
			ID:    "R-011",
			Class: ClassRequest,
			State: StateOpen,
			Messages: []Message{
				{Author: "worker", Time: ts, Text: "agent msg"},
			},
		}
		res, _, err := ForwardVerified(item, VerifyMessage(item, ts), "ops/worker", Config{}, bus, nil)
		if err == nil {
			t.Fatal("ForwardVerified on agent message succeeded, want error")
		}
		if res.Verified || res.Reason != ReasonSentByAgent {
			t.Fatalf("res = %+v", res)
		}
		if len(busCalls) != 0 {
			t.Fatalf("bus called on unverified message: %q", busCalls)
		}
	})
}

func TestForwardAnswer(t *testing.T) {
	ts := time.Date(2026, 11, 15, 5, 11, 55, 0, time.UTC)

	t.Run("refuses unverified and sends nothing", func(t *testing.T) {
		var busCalls [][]string
		bus := func(_ context.Context, args []string) ([]byte, error) {
			busCalls = append(busCalls, append([]string(nil), args...))
			return []byte("m-1 delivered\n"), nil
		}
		item := &Item{
			ID:         "D-002",
			State:      StateAnswered,
			AnsweredAt: ts,
			Answer:     &Answer{Value: "y", Key: "y", Label: "Yes", AnsweredBy: Human, Via: ViaCLI},
		}
		res, _, err := ForwardAnswer(item, "worker", Config{}, bus, nil)
		if err == nil {
			t.Fatal("ForwardAnswer on CLI answer succeeded, want error")
		}
		if res.Verified || res.Reason != ReasonAnsweredViaCLI {
			t.Fatalf("res = %+v", res)
		}
		if len(busCalls) != 0 {
			t.Fatalf("bus called on unverified answer: %q", busCalls)
		}
	})

	t.Run("sends verified answer with cite key over agentbus", func(t *testing.T) {
		var busCalls [][]string
		bus := func(_ context.Context, args []string) ([]byte, error) {
			busCalls = append(busCalls, append([]string(nil), args...))
			return []byte("m-9 delivered\n"), nil
		}
		item := &Item{
			ID:         "D-003",
			State:      StateAnswered,
			AnsweredAt: ts,
			Options:    []Option{{Key: "a", Label: "Ship it"}},
			Answer:     &Answer{Value: "a", Key: "a", Label: "Ship it", AnsweredBy: Human, Via: ViaUI},
		}
		res, d, err := ForwardAnswer(item, "ops/worker", Config{}, bus, nil)
		if err != nil {
			t.Fatalf("ForwardAnswer error = %v", err)
		}
		if !res.Verified || d.Outcome != OutcomeDelivered {
			t.Fatalf("res=%+v delivery=%+v", res, d)
		}
		if len(busCalls) != 1 || busCalls[0][0] != "send" || busCalls[0][1] != "ops/worker" {
			t.Fatalf("busCalls = %q", busCalls)
		}
		note := busCalls[0][2]
		wantCite := FormatCite("D-003", ts)
		if !strings.Contains(note, wantCite) || !strings.Contains(note, "a: Ship it") || !strings.Contains(note, "verified: human/ui") {
			t.Fatalf("note = %q, want cite %q, answer, and verified mark", note, wantCite)
		}
	})

	t.Run("routes through configured target", func(t *testing.T) {
		var sentArgv []string
		runSendFn := func(argv []string) error {
			sentArgv = append([]string(nil), argv...)
			return nil
		}
		cfg := Config{
			SendTemplate: "my-send {pane}",
			Targets:      []ConfigTarget{{Name: "worker", Pane: "w2:p4"}},
		}
		item := &Item{
			ID:         "D-004",
			State:      StateAnswered,
			AnsweredAt: ts,
			Answer:     &Answer{Value: "use sqlite", AnsweredBy: Human, Via: ViaUI},
		}
		res, d, err := ForwardAnswer(item, "worker", cfg, nil, runSendFn)
		if err != nil {
			t.Fatalf("ForwardAnswer error = %v", err)
		}
		if !res.Verified || d.Target != "w2:p4" || d.Outcome != OutcomeDelivered {
			t.Fatalf("res=%+v delivery=%+v", res, d)
		}
		if len(sentArgv) != 3 || sentArgv[0] != "my-send" || sentArgv[1] != "w2:p4" {
			t.Fatalf("sentArgv = %q", sentArgv)
		}
		if !strings.Contains(sentArgv[2], FormatCite("D-004", ts)) || !strings.Contains(sentArgv[2], "use sqlite") {
			t.Fatalf("note = %q", sentArgv[2])
		}
	})
}

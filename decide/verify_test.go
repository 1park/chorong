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
			wantCite:     wantCite,
			wantAnswer:   "use postgres",
		},
		{
			name: "open unanswered item",
			item: &Item{
				ID:    "D-001",
				State: StateOpen,
			},
			wantVerified: false,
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

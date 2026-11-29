package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/decide"
)

func TestWebDigestLineGoodFlagReopenAndReply(t *testing.T) {
	a := newAPI(t)
	var busCalls [][]string
	a.server.Backend.BusRun = func(_ context.Context, args []string) ([]byte, error) {
		busCalls = append(busCalls, append([]string(nil), args...))
		return []byte("m-1 delivered\n"), nil
	}

	led, err := decide.Open(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	led.SetClock(func() time.Time { day1 = day1.Add(time.Minute); return day1 })
	base, err := led.Create(&decide.Item{
		Class:    decide.ClassDecision,
		Kind:     decide.KindRelay,
		Owner:    "worker-a",
		Question: "Use JSON or YAML?",
		Options: []decide.Option{
			{Key: "json", Label: "JSON", Recommended: true},
			{Key: "yaml", Label: "YAML"},
		},
		FreeText: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ans, err := led.Answer(base.ID, "json", decide.ViaUI)
	if err != nil {
		t.Fatal(err)
	}
	cite := decide.FormatCite(ans.ID, ans.AnsweredAt)

	rec1, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w1",
		Manager:  "mgr-a",
		Question: "Config format for tool A?",
		Decision: "Use JSON",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := led.CreateRecord(decide.RecordInput{
		Asker:    "w2",
		Manager:  "mgr-b",
		Question: "Config format for tool B?",
		Decision: "Use JSON too",
		Cites:    []string{cite},
	})
	if err != nil {
		t.Fatal(err)
	}

	day2 := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	digest, created, err := led.EnsureDailyDigest(day2)
	if err != nil || !created {
		t.Fatalf("EnsureDailyDigest: created=%v err=%v", created, err)
	}

	// Thumbs-up line 0 via Web API.
	a.wantOK(a.post("/api/v1/items/"+digest.ID+"/good", `{"messageIndex":0,"note":"accurate"}`), 200)

	// Flag line 1 with wrong-call via Web API -> reopens rec2 and notifies mgr-b.
	flagRes := a.wantOK(a.post("/api/v1/items/"+digest.ID+"/flag", `{"messageIndex":1,"reasons":["wrong-call"],"note":"tool B needs YAML"}`), 200)
	evMap, _ := flagRes["event"].(map[string]any)
	if evMap["recordId"] != rec2.ID || evMap["reopenedItemId"] != rec2.ID {
		t.Fatalf("flag event = %v", evMap)
	}
	reopened, err := led.Get(rec2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.State != decide.StateOpen || len(reopened.Options) == 0 || !reopened.Options[0].Recommended {
		t.Fatalf("reopened = %+v", reopened)
	}
	if len(busCalls) != 1 || busCalls[0][1] != "mgr-b" {
		t.Fatalf("busCalls after wrong-call = %+v, want notify to mgr-b", busCalls)
	}

	// Reply on digest thread via Web API -> reaches both mgr-a and mgr-b.
	busCalls = nil
	a.wantOK(a.post("/api/v1/items/"+digest.ID+"/reply", `{"text":"Overruling tool B to YAML"}`), 200)
	var notified []string
	for _, call := range busCalls {
		if len(call) >= 2 && call[0] == "send" {
			notified = append(notified, call[1])
		}
	}
	if !slices.Contains(notified, "mgr-a") || !slices.Contains(notified, "mgr-b") {
		t.Fatalf("digest reply notified %v, want mgr-a and mgr-b", notified)
	}

	// Log search via Web API finds records.
	searchW := do(a.h, req{method: "GET", path: "/api/v1/search?mode=log&q=tool"})
	if searchW.Code != 200 {
		t.Fatalf("GET search = %d: %s", searchW.Code, searchW.Body.String())
	}
	if !strings.Contains(searchW.Body.String(), rec1.ID) || !strings.Contains(searchW.Body.String(), rec2.ID) {
		t.Fatalf("web log search missing records:\n%s", searchW.Body.String())
	}
}

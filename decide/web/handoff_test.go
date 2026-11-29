package web

import (
	"context"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/decide"
)

func TestWebHandoffAndReturnEndpoints(t *testing.T) {
	a := newAPI(t)
	type busCall struct {
		to   string
		note string
	}
	var calls []busCall
	a.server.Backend.BusRun = func(_ context.Context, args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "list" {
			return []byte(`[{"name":"ada","liveness":"live"},{"name":"bea","liveness":"live","when":"backend worker"}]`), nil
		}
		if len(args) >= 3 && args[0] == "send" {
			calls = append(calls, busCall{to: args[1], note: args[2]})
		}
		return []byte("m-1 delivered\n"), nil
	}

	it := a.create(&decide.Item{
		Owner:      "ada",
		Question:   "Review schema migration?",
		NotifyPane: "agentbus:ada",
		FreeText:   true,
	})

	// Validation errors.
	a.wantErr(a.post("/api/v1/items/"+it.ID+"/handoff", `{}`), 400)
	a.wantErr(a.post("/api/v1/items/D-999/handoff", `{"to":"bea"}`), 404)
	a.wantErr(a.post("/api/v1/items/"+it.ID+"/return", `{"summary":"not handed off"}`), 400)

	// Hand off to bea.
	hRes := a.wantOK(a.post("/api/v1/items/"+it.ID+"/handoff", `{"to":"bea"}`), 200)
	hItem, _ := hRes["item"].(map[string]any)
	if hItem["owner"] != "bea" || hItem["manager"] != "ada" || hItem["notifyPane"] != "agentbus:bea" {
		t.Fatalf("handoff item = %v", hItem)
	}
	var sawBea, sawAda bool
	for _, c := range calls {
		if c.to == "bea" && strings.Contains(c.note, "Review schema migration?") {
			sawBea = true
		}
		if c.to == "ada" && !strings.Contains(strings.TrimSpace(c.note), "\n") {
			sawAda = true
		}
	}
	if !sawBea || !sawAda {
		t.Fatalf("handoff deliveries: sawBea=%v sawAda=%v calls=%+v", sawBea, sawAda, calls)
	}

	// Human reply after handoff goes to bea.
	calls = nil
	a.wantOK(a.post("/api/v1/items/"+it.ID+"/reply", `{"text":"Looks good, ship it."}`), 200)
	if len(calls) != 1 || calls[0].to != "bea" {
		t.Fatalf("reply after handoff calls = %+v, want [bea]", calls)
	}

	// Return to manager ada.
	calls = nil
	a.wantErr(a.post("/api/v1/items/"+it.ID+"/return", `{"summary":"  "}`), 400)
	rRes := a.wantOK(a.post("/api/v1/items/"+it.ID+"/return", `{"summary":"Migration applied cleanly."}`), 200)
	rItem, _ := rRes["item"].(map[string]any)
	if rItem["owner"] != "ada" || rItem["notifyPane"] != "agentbus:ada" || rItem["manager"] != nil {
		t.Fatalf("return item = %v", rItem)
	}
	if len(calls) != 1 || calls[0].to != "ada" || !strings.Contains(calls[0].note, "Migration applied cleanly.") {
		t.Fatalf("return calls = %+v, want notification to ada", calls)
	}

	// Event log has both handoff and return events.
	events, err := a.open().ListRawEvents()
	if err != nil || len(events) != 2 || events[0].Kind != decide.EventHandoff || events[1].Kind != decide.EventReturn {
		t.Fatalf("events = %+v, err=%v", events, err)
	}
}

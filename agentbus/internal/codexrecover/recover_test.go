package codexrecover

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRecoveryRequiresExactNaturalReset(t *testing.T) {
	reset := time.Unix(100000, 0)
	blocked := func() limits {
		return limits{AccountID: "account", Allowed: new(false), Buckets: map[string]bucket{
			"codex": {
				ID: "codex", Primary: &window{new(int64(100)), 300, reset.Unix()},
				Secondary: &window{new(int64(20)), 10080, reset.Add(7 * 24 * time.Hour).Unix()}, Reached: "rate_limit_reached", SpendBlocked: new(false),
			},
		}}
	}
	fence, err := capture(blocked(), "account", "codex", reset.Add(-time.Minute))
	if err != nil || !fence.reset.Equal(reset) {
		t.Fatalf("capture = %v, %v", fence, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*limits)
	}{
		{"same generation", func(l *limits) { l.Buckets["codex"].Primary.Reset = reset.Unix() }},
		{"different account", func(l *limits) { l.AccountID = "other" }},
		{"unknown permission", func(l *limits) { l.Allowed = nil }},
		{"weekly exhausted", func(l *limits) { l.Buckets["codex"].Secondary.Used = new(int64(100)) }},
		{"weekly missing", func(l *limits) {
			b := l.Buckets["codex"]
			b.Secondary = nil
			l.Buckets["codex"] = b
		}},
		{"missing usedPercent", func(l *limits) { l.Buckets["codex"].Primary.Used = nil }},
		{"null spend control", func(l *limits) {
			b := l.Buckets["codex"]
			b.SpendBlocked = nil
			l.Buckets["codex"] = b
		}},
		{"different bucket", func(l *limits) { delete(l.Buckets, "codex") }},
		{"unchanged exhausted", func(l *limits) { l.Buckets["codex"].Primary.Used = new(int64(100)) }},
		{"spend control", func(l *limits) {
			b := l.Buckets["codex"]
			b.SpendBlocked = new(true)
			l.Buckets["codex"] = b
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := blocked()
			b := snapshot.Buckets["codex"]
			b.Primary = &window{new(int64(2)), 300, reset.Add(5 * time.Hour).Unix()}
			b.Reached = ""
			snapshot.Buckets["codex"] = b
			snapshot.Allowed = new(true)
			if err := fence.ready(snapshot, reset.Add(time.Second)); err != nil {
				t.Fatalf("healthy snapshot: %v", err)
			}
			if err := fence.ready(snapshot, reset.Add(-time.Second)); err == nil {
				t.Fatal("allowed a pre-reset snapshot")
			}
			tc.edit(&snapshot)
			if err := fence.ready(snapshot, reset.Add(time.Second)); err == nil {
				t.Fatal("accepted an unsafe snapshot")
			}
		})
	}
}

func TestRecoveryClaimSurvivesConcurrentAttempts(t *testing.T) {
	root := t.TempDir()
	var wins atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := claim(root, "stable-id")
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, errClaimed) {
				t.Errorf("claim: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || !errors.Is(claim(root, "stable-id"), errClaimed) {
		t.Fatalf("won %d claims", wins.Load())
	}
}

const mixedHistory = `{
  "id":"thread","status":{"type":"idle"},"turns":[
    {"id":"old","status":"completed","items":[
      {"type":"userMessage","content":[{"type":"text","text":"old","text_elements":[]}]},
      {"type":"reasoning","content":["reasoning body"],"summary":["summary"]},
      {"type":"agentMessage","text":"Earlier output"}
    ]},
    {"id":"target","status":"failed","error":{"codexErrorInfo":"usageLimitExceeded"},"items":[
      {"type":"userMessage","content":[{"type":"text","text":"exact input","text_elements":[]}]}
    ]}
  ]
}`

func TestRecoveryReadsMixedHistory(t *testing.T) {
	var history thread
	if err := json.Unmarshal([]byte(mixedHistory), &history); err != nil {
		t.Fatal(err)
	}
	if err := history.matchTerminalFailure("target"); err != nil {
		t.Fatal(err)
	}
	if err := checkUserInput(history.Turns[1].Items[0]); err != nil {
		t.Fatal(err)
	}
	if err := history.matchTerminalFailure("old"); err == nil {
		t.Fatal("non-latest turn was treated as recoverable")
	}
	target := &history.Turns[1]
	for _, bad := range []string{
		`[{"type":"text","text":"exact input","text_elements":[{"byteRange":{"start":0,"end":5}}]}]`,
		`[{"type":"text","text":"exact input","text_elements":{"unexpected":"object"}}]`,
	} {
		target.Items[0].Content = json.RawMessage(bad)
		if err := checkUserInput(target.Items[0]); err == nil {
			t.Fatalf("accepted unsafe input %s", bad)
		}
	}
	history.Status.Type = "active"
	history.Status.Flags = []string{"waitingOnApproval"}
	if err := history.matchTerminalFailure("target"); err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatalf("approval hold = %v", err)
	}
}

func TestWatch(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("local Unix socket ownership verification requires Darwin or Linux")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var reads, checks atomic.Int64
	var reset atomic.Int64
	var queueBusy, draft atomic.Bool
	upgrader := websocket.Upgrader{}
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Errorf("upgrade: %v", err)
				return
			}
			defer conn.Close() //nolint:errcheck // socket closes at fixture shutdown
			serveFixture(t, conn, &reads, &reset, &queueBusy)
		}),
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var reports []string
	req := Request{
		Socket: path, Account: "account", Bucket: "codex", Thread: "thread",
		StateDir: filepath.Join(dir, "state"), Watch: true,
		Check: func(_ context.Context, readiness bool) error {
			if readiness {
				checks.Add(1)
				if draft.Load() {
					return errors.New("draft or focus hold")
				}
			}
			return nil
		},
		Report: func(report string) {
			reports = append(reports, report)
			if strings.Contains(report, "ready for manual resume") {
				cancel()
			}
		},
	}
	if err := Run(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("watch returned %v, status %v", err, reports)
	}
	if len(reports) != 2 || !strings.Contains(reports[0], "target held until") ||
		!strings.Contains(reports[1], "target ready for manual resume") || checks.Load() != 1 {
		t.Fatalf("reports=%v checks=%d", reports, checks.Load())
	}
	hold := fence{
		account: "account", bucket: "codex", reset: time.Unix(reset.Load(), 0),
		windows: map[windowKey]bool{{"codex", 300}: true, {"codex", 10080}: true},
	}
	if _, err := req.checkReady(context.Background(), hold, "target"); !errors.Is(err, errClaimed) {
		t.Fatalf("restarted watcher readiness = %v", err)
	}
	req.StateDir = filepath.Join(dir, "held")
	queueBusy.Store(true)
	if retry, err := req.checkReady(context.Background(), hold, "target"); !retry || err == nil {
		t.Fatalf("temporarily busy queue = %v, %v", retry, err)
	}
	queueBusy.Store(false)
	draft.Store(true)
	if retry, err := req.checkReady(context.Background(), hold, "target"); !retry || err == nil {
		t.Fatalf("temporarily drafted/focused TUI = %v, %v", retry, err)
	}
	draft.Store(false)
	if retry, err := req.checkReady(context.Background(), hold, "target"); retry || err != nil {
		t.Fatalf("cleared temporary holds = %v, %v", retry, err)
	}
}

func serveFixture(t *testing.T, conn *websocket.Conn, reads, reset *atomic.Int64, queueBusy *atomic.Bool) {
	t.Helper()
	for {
		var request struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if conn.ReadJSON(&request) != nil {
			return
		}
		var result any
		switch request.Method {
		case "initialized":
			continue
		case "initialize":
			result = map[string]string{"userAgent": "fixture"}
		case "account/read":
			result = map[string]any{"account": map[string]string{"type": "chatgpt"}}
		case "thread/read":
			if request.Params["includeTurns"] != false {
				t.Error("unbounded history read")
				return
			}
			status := "idle"
			if reads.Load() == 1 {
				// This metadata read happens before the subsequent page
				// discloses the newly failed turn.
				status = "active"
			}
			result = map[string]any{"thread": map[string]any{
				"id": "thread", "status": map[string]string{"type": status},
			}}
		case "thread/turns/list", "thread/items/list":
			var history thread
			if err := json.Unmarshal([]byte(mixedHistory), &history); err != nil {
				t.Error(err)
				return
			}
			switch request.Method {
			case "thread/turns/list":
				if request.Params["limit"] != float64(1) || request.Params["itemsView"] != "notLoaded" ||
					request.Params["sortDirection"] != "desc" {
					t.Error("unbounded or incorrectly ordered turn read")
					return
				}
				latest := history.Turns[1]
				if reads.Add(1) == 1 {
					latest = history.Turns[0]
				}
				latest.CompletedAt = time.Now().Unix()
				latest.Items = nil
				result = map[string][]turn{"data": {latest}}
			case "thread/items/list":
				if request.Params["limit"] != float64(2) || request.Params["turnId"] != "target" {
					t.Error("unbounded or wrong turn item read")
					return
				}
				result = map[string]any{"data": []map[string]any{
					{"turnId": "target", "item": history.Turns[1].Items[0]},
				}}
			}
		case "account/rateLimits/read":
			now := time.Now().Unix()
			reset.CompareAndSwap(0, now+2)
			b := bucket{
				ID: "codex", Primary: &window{new(int64(100)), 300, reset.Load()},
				Secondary: &window{new(int64(20)), 10080, now + 604800},
				Reached:   "rate_limit_reached", SpendBlocked: new(false),
			}
			ready := now >= reset.Load()
			if ready {
				b.Primary = &window{new(int64(0)), 300, reset.Load() + 18000}
				b.Reached = ""
			}
			result = limits{AccountID: "account", Allowed: &ready, Buckets: map[string]bucket{"codex": b}}
		case "thread/queue/list":
			data := []string{}
			if queueBusy.Load() {
				data = []string{"user queue entry"}
			}
			result = map[string]any{"data": data}
		default:
			t.Errorf("unexpected or mutating RPC %q", request.Method)
			return
		}
		if conn.WriteJSON(map[string]any{"id": request.ID, "result": result}) != nil {
			return
		}
	}
}

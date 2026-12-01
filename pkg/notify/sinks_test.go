package notify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/pkg/notify"
)

type runnerCall struct {
	argv  []string
	stdin []byte
}

type fakeRunner struct {
	mu      sync.Mutex
	missing map[string]error
	lookups []string
	calls   []runnerCall
	runFn   func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error)
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, file)
	if err, ok := f.missing[file]; ok {
		return "", err
	}
	return "/fake/bin/" + filepath.Base(file), nil
}

func (f *fakeRunner) Run(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, runnerCall{
		argv:  slices.Clone(argv),
		stdin: slices.Clone(stdin),
	})
	fn := f.runFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, argv, stdin)
	}
	return nil, nil, nil
}

func fixedNow() time.Time {
	return time.Date(2026, 11, 30, 15, 4, 5, 0, time.UTC)
}

func TestAgentbusSink(t *testing.T) {
	runner := &fakeRunner{}
	n, err := notify.Build([]notify.SinkConfig{{
		Kind:    notify.KindAgentbus,
		To:      "ops/inbox",
		Timeout: notify.Duration(2 * time.Second),
	}}, notify.BuildOptions{Runner: runner})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	ev := notify.Event{
		Source:   "factory",
		Kind:     "stuck",
		Severity: notify.SeverityWarn,
		Subject:  "chorong-sh/chorong#18",
		Title:    "worker idle for 30m",
		Body:     "pane w1:p2 stopped reporting",
	}
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("got %d calls, want 1", len(runner.calls))
	}
	argv := runner.calls[0].argv
	if len(argv) != 4 || argv[0] != "agentbus" || argv[1] != "send" || argv[2] != "ops/inbox" {
		t.Fatalf("argv = %q, want [agentbus send ops/inbox <msg>]", argv)
	}
	for _, want := range []string{"factory", "warn", "stuck", "chorong-sh/chorong#18", "worker idle for 30m", "pane w1:p2 stopped reporting"} {
		if !strings.Contains(argv[3], want) {
			t.Errorf("message %q missing %q", argv[3], want)
		}
	}
}

func TestAgentbusSinkCustomBinFailureAndMissing(t *testing.T) {
	t.Run("failure reports stderr", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, _ []string, _ []byte) ([]byte, []byte, error) {
				return nil, []byte("  unknown recipient ops/missing\n"), errors.New("exit status 2")
			},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindAgentbus,
			To:   "ops/missing",
			Bin:  "/custom/agentbus",
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Source: "prsync", Kind: "error", Title: "fail"})
		if err == nil || !strings.Contains(err.Error(), "unknown recipient ops/missing") {
			t.Fatalf("err = %v, want trimmed stderr", err)
		}
		if runner.calls[0].argv[0] != "/custom/agentbus" {
			t.Errorf("argv[0] = %q, want /custom/agentbus", runner.calls[0].argv[0])
		}
	})

	t.Run("missing binary returns actionable error", func(t *testing.T) {
		runner := &fakeRunner{
			missing: map[string]error{"agentbus": exec.ErrNotFound},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindAgentbus,
			To:   "ops/inbox",
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "hi"})
		if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "agentbus") {
			t.Fatalf("err = %v, want ErrNotFound mentioning agentbus", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("Run called %d times on missing binary, want 0", len(runner.calls))
		}
	})
}

func TestDecideSink(t *testing.T) {
	t.Run("defaults class note and owner from ev.Source", func(t *testing.T) {
		runner := &fakeRunner{}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindDecide,
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{
			Source:   "factory",
			Kind:     "stuck",
			Severity: notify.SeverityWarn,
			Subject:  "chorong-sh/chorong#18",
			Title:    "gate failed",
			Body:     "lease held by another worker",
		})
		if err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
		argv := runner.calls[0].argv
		wantPrefix := []string{"decide", "ask", "--class", "note", "--owner", "factory"}
		if len(argv) != len(wantPrefix)+1 || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("argv = %q, want prefix %q + question", argv, wantPrefix)
		}
		q := argv[len(argv)-1]
		if !strings.Contains(q, "factory/stuck [warn]: gate failed") {
			t.Errorf("question = %q", q)
		}
		if !strings.Contains(q, "\n\n- subject: chorong-sh/chorong#18\n- lease held by another worker") {
			t.Errorf("question details = %q", q)
		}
	})

	t.Run("explicit class, owner, decide_kind, bin", func(t *testing.T) {
		runner := &fakeRunner{}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:       notify.KindDecide,
			Class:      "fact",
			DecideKind: "relay",
			Owner:      "ops",
			Bin:        "/usr/local/bin/decide",
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if err := n.Notify(context.Background(), notify.Event{Title: "hello"}); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
		argv := runner.calls[0].argv
		wantPrefix := []string{"/usr/local/bin/decide", "ask", "--class", "fact", "--owner", "ops", "--kind", "relay"}
		if len(argv) != len(wantPrefix)+1 || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("argv = %q, want prefix %q + question", argv, wantPrefix)
		}
	})

	t.Run("falls back gracefully for older decide without --class or --kind", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
				if slices.Contains(argv, "--class") {
					return nil, []byte("flag provided but not defined: -class"), errors.New("exit status 2")
				}
				if slices.Contains(argv, "--kind") {
					return nil, []byte("flag provided but not defined: -kind"), errors.New("exit status 2")
				}
				return nil, nil, nil
			},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:       notify.KindDecide,
			Class:      "note",
			DecideKind: "relay",
			Owner:      "agentbus",
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if err := n.Notify(context.Background(), notify.Event{Title: "lease paused"}); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("got %d attempts, want 3 (full -> drop class -> drop kind)", len(runner.calls))
		}
		last := runner.calls[2].argv
		if slices.Contains(last, "--class") || slices.Contains(last, "--kind") {
			t.Fatalf("final retry still contained removed flags: %q", last)
		}
		if !slices.Equal(last[:4], []string{"decide", "ask", "--owner", "agentbus"}) {
			t.Fatalf("final argv = %q", last)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		runner := &fakeRunner{
			missing: map[string]error{"decide": exec.ErrNotFound},
		}
		n, err := notify.Build([]notify.SinkConfig{{Kind: notify.KindDecide}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "hi"})
		if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "decide") {
			t.Fatalf("err = %v, want ErrNotFound mentioning decide", err)
		}
	})
}

func TestCommandSink(t *testing.T) {
	t.Run("writes v1 JSON event to stdin and runs argv directly", func(t *testing.T) {
		runner := &fakeRunner{}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindCommand,
			Argv: []string{"my-webhook", "--url", "https://example.test/hook"},
		}}, notify.BuildOptions{Runner: runner, Now: fixedNow})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}

		ev := notify.Event{
			Source:   "prsync",
			Kind:     "settled",
			Severity: notify.SeverityInfo,
			Title:    "PR #42 merged",
			Body:     "all checks green",
			Subject:  "chorong-sh/chorong#42",
			Metadata: map[string]any{"pr": float64(42)},
		}
		if err := n.Notify(context.Background(), ev); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}

		if len(runner.calls) != 1 {
			t.Fatalf("got %d calls, want 1", len(runner.calls))
		}
		call := runner.calls[0]
		if !slices.Equal(call.argv, []string{"my-webhook", "--url", "https://example.test/hook"}) {
			t.Fatalf("argv = %q", call.argv)
		}
		var decoded notify.Event
		if err := json.Unmarshal(call.stdin, &decoded); err != nil {
			t.Fatalf("invalid stdin JSON %q: %v", call.stdin, err)
		}
		if decoded.Version != 1 || decoded.Source != "prsync" || decoded.Kind != "settled" ||
			decoded.Severity != notify.SeverityInfo || decoded.Title != "PR #42 merged" ||
			decoded.Subject != "chorong-sh/chorong#42" || !decoded.Timestamp.Equal(fixedNow()) {
			t.Errorf("decoded event = %+v", decoded)
		}
		if decoded.Metadata["pr"] != float64(42) {
			t.Errorf("decoded metadata = %+v", decoded.Metadata)
		}
	})

	t.Run("enforces per-sink timeout", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(ctx context.Context, _ []string, _ []byte) ([]byte, []byte, error) {
				<-ctx.Done()
				return nil, []byte("still flushing"), ctx.Err()
			},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:    notify.KindCommand,
			Argv:    []string{"slow-plugin"},
			Timeout: notify.Duration(20 * time.Millisecond),
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "timeout test"})
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "still flushing") {
			t.Fatalf("err = %v, want timeout error with stderr", err)
		}
	})

	t.Run("captures stderr on non-zero exit", func(t *testing.T) {
		runner := &fakeRunner{
			runFn: func(_ context.Context, _ []string, _ []byte) ([]byte, []byte, error) {
				return nil, []byte("HTTP 502 bad gateway\n"), errors.New("exit status 1")
			},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindCommand,
			Argv: []string{"slack-bridge"},
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "alert"})
		if err == nil || !strings.Contains(err.Error(), "HTTP 502 bad gateway") {
			t.Fatalf("err = %v, want stderr content", err)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		runner := &fakeRunner{
			missing: map[string]error{"no-such-plugin": exec.ErrNotFound},
		}
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindCommand,
			Argv: []string{"no-such-plugin"},
		}}, notify.BuildOptions{Runner: runner})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "alert"})
		if !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})
}

func TestStderrAndFileSinks(t *testing.T) {
	ev := notify.Event{
		Source:   "factory",
		Kind:     "error",
		Severity: notify.SeverityError,
		Title:    "sync\nfailed",
		Body:     "rate\nlimit",
		Subject:  "chorong-sh/chorong#18",
	}

	t.Run("stderr text", func(t *testing.T) {
		var buf bytes.Buffer
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:   notify.KindStderr,
			Format: notify.FormatText,
		}}, notify.BuildOptions{Stderr: &buf, Now: fixedNow})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if err := n.Notify(context.Background(), ev); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
		got := buf.String()
		if strings.Count(got, "\n") != 1 {
			t.Fatalf("expected single-line output, got %q", got)
		}
		want := "2026-11-30T15:04:05Z [error] factory/error (chorong-sh/chorong#18): sync failed - rate limit\n"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("stderr jsonl", func(t *testing.T) {
		var buf bytes.Buffer
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:   notify.KindStderr,
			Format: notify.FormatJSONL,
		}}, notify.BuildOptions{Stderr: &buf, Now: fixedNow})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if err := n.Notify(context.Background(), ev); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
		var decoded notify.Event
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid jsonl %q: %v", buf.String(), err)
		}
		if decoded.Version != 1 || decoded.Source != "factory" || !decoded.Timestamp.Equal(fixedNow()) {
			t.Fatalf("decoded = %+v", decoded)
		}
	})

	t.Run("file text and jsonl append and concurrent safety", func(t *testing.T) {
		textPath := filepath.Join(t.TempDir(), "nested", "notify.log")
		jsonlPath := filepath.Join(t.TempDir(), "nested", "notify.jsonl")

		n, err := notify.Build([]notify.SinkConfig{
			{Kind: notify.KindFile, Path: textPath},
			{Kind: notify.KindFile, Path: jsonlPath, Format: notify.FormatJSONL},
		}, notify.BuildOptions{Now: fixedNow})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}

		var wg sync.WaitGroup
		for i := range 5 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if err := n.Notify(context.Background(), notify.Event{
					Source: "agentbus",
					Kind:   "started",
					Title:  fmt.Sprintf("item-%d", idx),
				}); err != nil {
					t.Errorf("Notify(%d) error = %v", idx, err)
				}
			}(i)
		}
		wg.Wait()

		textData, err := os.ReadFile(textPath)
		if err != nil {
			t.Fatalf("ReadFile(%s) error = %v", textPath, err)
		}
		if lines := strings.Split(strings.TrimSpace(string(textData)), "\n"); len(lines) != 5 {
			t.Fatalf("text log has %d lines, want 5:\n%s", len(lines), textData)
		}

		jsonlData, err := os.ReadFile(jsonlPath)
		if err != nil {
			t.Fatalf("ReadFile(%s) error = %v", jsonlPath, err)
		}
		lines := strings.Split(strings.TrimSpace(string(jsonlData)), "\n")
		if len(lines) != 5 {
			t.Fatalf("jsonl log has %d lines, want 5", len(lines))
		}
		for _, line := range lines {
			var decoded notify.Event
			if err := json.Unmarshal([]byte(line), &decoded); err != nil {
				t.Errorf("invalid jsonl line %q: %v", line, err)
			}
			if decoded.Version != 1 || decoded.Severity != notify.SeverityInfo {
				t.Errorf("unexpected decoded defaults: %+v", decoded)
			}
		}
	})
}

func TestOSRunnerSubprocessAndTimeout(t *testing.T) {
	if os.Getenv("GO_WANT_NOTIFY_HELPER") == "1" {
		mode := os.Getenv("NOTIFY_HELPER_MODE")
		switch mode {
		case "echo-json":
			var ev notify.Event
			if err := json.NewDecoder(os.Stdin).Decode(&ev); err != nil {
				fmt.Fprintf(os.Stderr, "decode error: %v", err)
				os.Exit(2)
			}
			if ev.Version != 1 || ev.Title != "real-subproc" {
				fmt.Fprintf(os.Stderr, "unexpected event: %+v", ev)
				os.Exit(3)
			}
			os.Exit(0)
		case "fail":
			fmt.Fprintln(os.Stderr, "plugin boom")
			os.Exit(4)
		case "sleep":
			fmt.Fprintln(os.Stderr, "waiting")
			time.Sleep(5 * time.Second)
			os.Exit(0)
		}
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() error = %v", err)
	}

	t.Run("real stdin delivery", func(t *testing.T) {
		t.Setenv("GO_WANT_NOTIFY_HELPER", "1")
		t.Setenv("NOTIFY_HELPER_MODE", "echo-json")
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindCommand,
			Argv: []string{exe, "-test.run=^TestOSRunnerSubprocessAndTimeout$"},
		}}, notify.BuildOptions{})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if err := n.Notify(context.Background(), notify.Event{
			Source: "test",
			Kind:   "ok",
			Title:  "real-subproc",
		}); err != nil {
			t.Fatalf("Notify() error = %v", err)
		}
	})

	t.Run("real non-zero stderr", func(t *testing.T) {
		t.Setenv("GO_WANT_NOTIFY_HELPER", "1")
		t.Setenv("NOTIFY_HELPER_MODE", "fail")
		n, err := notify.Build([]notify.SinkConfig{{
			Kind: notify.KindCommand,
			Argv: []string{exe, "-test.run=^TestOSRunnerSubprocessAndTimeout$"},
		}}, notify.BuildOptions{})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "fail"})
		if err == nil || !strings.Contains(err.Error(), "plugin boom") {
			t.Fatalf("err = %v, want plugin boom", err)
		}
	})

	t.Run("real timeout", func(t *testing.T) {
		t.Setenv("GO_WANT_NOTIFY_HELPER", "1")
		t.Setenv("NOTIFY_HELPER_MODE", "sleep")
		n, err := notify.Build([]notify.SinkConfig{{
			Kind:    notify.KindCommand,
			Argv:    []string{exe, "-test.run=^TestOSRunnerSubprocessAndTimeout$"},
			Timeout: notify.Duration(50 * time.Millisecond),
		}}, notify.BuildOptions{})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		err = n.Notify(context.Background(), notify.Event{Title: "sleep"})
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want timed out", err)
		}
	})
}

package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/plugin"
	"github.com/chorong-sh/chorong/agentbus/internal/eventlog"
	"github.com/chorong-sh/chorong/agentbus/internal/mailbox"
	"github.com/chorong-sh/chorong/agentbus/internal/registry"
	"github.com/chorong-sh/chorong/pkg/remotecall"
)

// TestMain lets the test binary act as a fake executable transport plugin
// when invoked with AGENTBUS_TEST_PLUGIN_MODE=1.
func TestMain(m *testing.M) {
	if os.Getenv("AGENTBUS_TEST_PLUGIN_MODE") == "1" {
		os.Exit(runFakePlugin())
	}
	os.Exit(m.Run())
}

type pluginSpec struct {
	SelfTest      map[string]any              `json:"selftest"`
	Inventory     map[string]any              `json:"inventory"`
	Identify      map[string]any              `json:"identify"`
	State         map[string]any              `json:"state"`
	ComposerEmpty map[string]any              `json:"composer_empty"`
	Deliver       map[string]any              `json:"deliver"`
	Probe         map[string]any              `json:"probe"`
	Submit        map[string]any              `json:"submit"`
	ReadScreen    map[string]any              `json:"read_screen"`
	RawByOp       map[string]string           `json:"raw_by_op"`
	ExitCodeByOp  map[string]int              `json:"exit_code_by_op"`
	StderrByOp    map[string]string           `json:"stderr_by_op"`
	SleepByOp     map[string]string           `json:"sleep_by_op"`
	OverflowOp    string                      `json:"overflow_op"`
	Sequence      map[string][]map[string]any `json:"sequence"`
}

func runFakePlugin() int {
	specPath := os.Getenv("AGENTBUS_TEST_PLUGIN_SPEC")
	logPath := os.Getenv("AGENTBUS_TEST_PLUGIN_LOG")
	stateDir := os.Getenv("AGENTBUS_TEST_PLUGIN_STATE")
	rawReq, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 2
	}
	var req map[string]any
	if err := json.Unmarshal(rawReq, &req); err != nil {
		return 2
	}
	op, _ := req["op"].(string)
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.Write(append(bytesTrimSpace(rawReq), '\n'))
			_ = f.Close()
		}
	}
	specData, err := os.ReadFile(specPath)
	if err != nil {
		return 2
	}
	var spec pluginSpec
	if err := json.Unmarshal(specData, &spec); err != nil {
		return 2
	}
	if dStr, ok := spec.SleepByOp[op]; ok {
		if d, err := time.ParseDuration(dStr); err == nil {
			time.Sleep(d)
		}
	}
	if msg, ok := spec.StderrByOp[op]; ok {
		_, _ = os.Stderr.WriteString(msg)
	}
	if code, ok := spec.ExitCodeByOp[op]; ok && code != 0 {
		return code
	}
	if spec.OverflowOp == op {
		_, _ = os.Stdout.Write(make([]byte, 5<<20))
		return 0
	}
	if raw, ok := spec.RawByOp[op]; ok {
		_, _ = os.Stdout.WriteString(raw)
		return 0
	}
	if seq := spec.Sequence[op]; len(seq) > 0 && stateDir != "" {
		idxFile := filepath.Join(stateDir, op+".idx")
		b, _ := os.ReadFile(idxFile)
		idx := len(b)
		_ = os.WriteFile(idxFile, append(b, 'x'), 0o600)
		if idx >= len(seq) {
			idx = len(seq) - 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(seq[idx])
		return 0
	}
	var resp any
	switch op {
	case "selftest":
		resp = spec.SelfTest
	case "inventory":
		resp = spec.Inventory
	case "identify":
		resp = spec.Identify
	case "state":
		resp = spec.State
	case "composer_empty":
		resp = spec.ComposerEmpty
	case "deliver":
		resp = spec.Deliver
	case "probe":
		resp = spec.Probe
	case "submit":
		resp = spec.Submit
	case "read_screen":
		resp = spec.ReadScreen
	default:
		return 3
	}
	if resp == nil {
		resp = map[string]any{}
	}
	_ = json.NewEncoder(os.Stdout).Encode(resp)
	return 0
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func newFakePluginAdapter(t *testing.T, scheme string, spec pluginSpec) (*plugin.Adapter, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.json")
	logPath := filepath.Join(dir, "requests.jsonl")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ad := &plugin.Adapter{
		Scheme:  scheme,
		Argv:    []string{exe},
		Timeout: 2 * time.Second,
		Env: []string{
			"AGENTBUS_TEST_PLUGIN_MODE=1",
			"AGENTBUS_TEST_PLUGIN_SPEC=" + specPath,
			"AGENTBUS_TEST_PLUGIN_LOG=" + logPath,
			"AGENTBUS_TEST_PLUGIN_STATE=" + stateDir,
		},
	}
	return ad, logPath
}

func readLoggedOps(t *testing.T, logPath string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func TestPluginSelfTestInventoryIdentifyStateDeliver(t *testing.T) {
	ad, logPath := newFakePluginAdapter(t, "paseo", pluginSpec{
		SelfTest: map[string]any{
			"ok":           true,
			"capabilities": []string{"composer_empty", "probe", "submit", "read_screen"},
			"env_prefixes": []string{"PASEO_"},
			"env_vars":     []string{"MY_AGENT_TOKEN"},
		},
		Inventory: map[string]any{
			"agents": []map[string]any{{
				"handle":     "paseo:local/ag-1",
				"pane_id":    "ag-1",
				"tab_id":     "tab-1",
				"tab_label":  "worker",
				"kind":       "claude",
				"status":     "idle",
				"session_id": "sess-1",
				"title":      "Paseo Agent",
				"state_seq":  7,
			}},
			"warnings": []string{"remote paseo host slow"},
		},
		Identify: map[string]any{
			"handle": "paseo:local/ag-1",
		},
		State: map[string]any{
			"state": "working",
		},
		ComposerEmpty: map[string]any{
			"empty":  false,
			"reason": adapter.HoldDraft,
		},
		Deliver: map[string]any{
			"result": "accepted",
		},
		ReadScreen: map[string]any{
			"screen": "Allow tool? [y/N]",
		},
	})

	ctx := context.Background()
	if err := ad.SelfTest(ctx); err != nil {
		t.Fatalf("SelfTest: %v", err)
	}
	if _, ok := adapter.AsPasteConfirmer(ad); !ok {
		t.Fatal("AsPasteConfirmer = false when probe capability advertised")
	}
	if sr, ok := adapter.AsScreenReader(ad); !ok {
		t.Fatal("AsScreenReader = false when read_screen capability advertised")
	} else if screen, err := sr.ReadScreen(ctx, "paseo:local/ag-1"); err != nil || screen != "Allow tool? [y/N]" {
		t.Fatalf("ReadScreen = %q, %v", screen, err)
	}

	agents, err := ad.Inventory(ctx)
	var warn *adapter.InventoryWarning
	if !errors.As(err, &warn) || !slices.Equal(warn.Lines, []string{"remote paseo host slow"}) {
		t.Fatalf("Inventory err = %v, want InventoryWarning", err)
	}
	if len(agents) != 1 || agents[0].Handle != "paseo:local/ag-1" || agents[0].StateSeq != 7 || agents[0].TabLabel != "worker" {
		t.Fatalf("Inventory agents = %+v", agents)
	}

	// Identify filters env by env_prefixes and env_vars and excludes secrets / SSH_CONNECTION.
	callerEnv := []string{
		"PASEO_AGENT_ID=ag-1",
		"PASEO_SESSION=s1",
		"MY_AGENT_TOKEN=tok-1",
		"GITHUB_SECRET=do-not-leak",
		"SSH_CONNECTION=1.2.3.4 22 5.6.7.8 22",
	}
	handle, err := ad.Identify(ctx, callerEnv)
	if err != nil || handle != "paseo:local/ag-1" {
		t.Fatalf("Identify = %q, %v", handle, err)
	}

	// Identify honors ForwardedCaller and TrustedCaller without calling the plugin.
	fwdCtx := adapter.WithForwardedCaller(ctx, "paseo:m2/ag-9")
	if got, err := ad.Identify(fwdCtx, callerEnv); err != nil || got != "paseo:m2/ag-9" {
		t.Fatalf("ForwardedCaller Identify = %q, %v", got, err)
	}
	if got, err := ad.Identify(ctx, []string{"SSH_CONNECTION=x", "AGENTBUS_AS_HANDLE=paseo:m2/ag-2"}); err != nil || got != "paseo:m2/ag-2" {
		t.Fatalf("TrustedCaller Identify = %q, %v", got, err)
	}
	if _, err := ad.Identify(ctx, []string{"AGENTBUS_AS_HANDLE=paseo:m2/ag-2"}); err == nil || !strings.Contains(err.Error(), "only trusted over ssh") {
		t.Fatalf("untrusted AGENTBUS_AS_HANDLE err = %v", err)
	}

	st, err := ad.State(ctx, "paseo:local/ag-1")
	if err != nil || st != adapter.StateWorking {
		t.Fatalf("State = %q, %v", st, err)
	}
	empty, reason, err := ad.ComposerEmpty(ctx, "paseo:local/ag-1")
	if err != nil || empty || reason != adapter.HoldDraft {
		t.Fatalf("ComposerEmpty = (%v, %q, %v)", empty, reason, err)
	}

	deliverCtx := adapter.WithMessageID(ctx, "m-42ab")
	res, err := ad.Deliver(deliverCtx, "paseo:local/ag-1", "[agentbus m-42ab from ops/a → ops/b]\nhi")
	if err != nil || res != adapter.ResultAccepted {
		t.Fatalf("Deliver = %q, %v", res, err)
	}

	logs := readLoggedOps(t, logPath)
	var identifyReq, deliverReq map[string]any
	for _, entry := range logs {
		if entry["op"] == "identify" {
			identifyReq = entry
		}
		if entry["op"] == "deliver" {
			deliverReq = entry
		}
	}
	if identifyReq == nil {
		t.Fatal("missing identify request log")
	}
	envMap, _ := identifyReq["env"].(map[string]any)
	if envMap["PASEO_AGENT_ID"] != "ag-1" || envMap["MY_AGENT_TOKEN"] != "tok-1" {
		t.Fatalf("filtered env = %#v", envMap)
	}
	if _, leaked := envMap["GITHUB_SECRET"]; leaked {
		t.Fatalf("leaked GITHUB_SECRET in %#v", envMap)
	}
	if _, leaked := envMap["SSH_CONNECTION"]; leaked {
		t.Fatalf("leaked SSH_CONNECTION in %#v", envMap)
	}
	if deliverReq == nil || deliverReq["msg_id"] != "m-42ab" {
		t.Fatalf("deliverReq = %#v, want msg_id m-42ab", deliverReq)
	}
}

func TestPluginCapabilityGatingWhenOmitted(t *testing.T) {
	ad, logPath := newFakePluginAdapter(t, "paseo", pluginSpec{
		SelfTest: map[string]any{
			"ok":           true,
			"capabilities": []string{},
		},
	})
	ctx := context.Background()
	if err := ad.SelfTest(ctx); err != nil {
		t.Fatalf("SelfTest: %v", err)
	}
	if _, ok := adapter.AsPasteConfirmer(ad); ok {
		t.Fatal("AsPasteConfirmer = true when probe capability omitted")
	}
	if _, ok := adapter.AsScreenReader(ad); ok {
		t.Fatal("AsScreenReader = true when read_screen capability omitted")
	}
	empty, reason, err := ad.ComposerEmpty(ctx, "paseo:local/ag-1")
	if err != nil || !empty || reason != "" {
		t.Fatalf("ComposerEmpty = (%v, %q, %v), want (true, \"\", nil)", empty, reason, err)
	}
	if _, _, _, err := ad.Probe(ctx, "paseo:local/ag-1", "[agentbus m-1"); err == nil {
		t.Fatal("Probe succeeded when probe capability omitted")
	}
	if err := ad.Submit(ctx, "paseo:local/ag-1"); err == nil {
		t.Fatal("Submit succeeded when submit capability omitted")
	}
	if _, err := ad.ReadScreen(ctx, "paseo:local/ag-1"); err == nil {
		t.Fatal("ReadScreen succeeded when read_screen capability omitted")
	}
	logs := readLoggedOps(t, logPath)
	if len(logs) != 1 || logs[0]["op"] != "selftest" {
		t.Fatalf("unexpected plugin invocations: %#v, want only selftest", logs)
	}
}

func TestPluginDeliverResultsAndUnreachable(t *testing.T) {
	for _, tc := range []struct {
		name        string
		resp        map[string]any
		wantResult  adapter.Result
		wantErr     bool
		wantUnreach bool
	}{
		{
			name:       "accepted",
			resp:       map[string]any{"result": "accepted"},
			wantResult: adapter.ResultAccepted,
		},
		{
			name:       "refused-retryable",
			resp:       map[string]any{"result": "refused-retryable", "error": "busy"},
			wantResult: adapter.ResultRefusedRetryable,
		},
		{
			name:       "failed",
			resp:       map[string]any{"result": "failed", "error": "boom"},
			wantResult: adapter.ResultFailed,
			wantErr:    true,
		},
		{
			name:        "unreachable",
			resp:        map[string]any{"result": "failed", "unreachable": true, "error": "paseo daemon down"},
			wantResult:  adapter.ResultFailed,
			wantErr:     true,
			wantUnreach: true,
		},
		{
			name:       "unrecognized result",
			resp:       map[string]any{"result": "wat"},
			wantResult: adapter.ResultFailed,
			wantErr:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{Deliver: tc.resp})
			got, err := ad.Deliver(context.Background(), "paseo:local/ag-1", "hi")
			if (err != nil) != tc.wantErr {
				t.Fatalf("Deliver err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.wantResult {
				t.Fatalf("Deliver result = %q, want %q", got, tc.wantResult)
			}
			if tc.wantUnreach && remotecall.AsUnreachable(err) == nil {
				t.Fatalf("Deliver err = %v, want *remotecall.UnreachableError", err)
			}
		})
	}
}

func TestPluginProbeConfirmsAmbiguousDeliveryInMailbox(t *testing.T) {
	ad, logPath := newFakePluginAdapter(t, "paseo", pluginSpec{
		SelfTest: map[string]any{
			"ok":           true,
			"capabilities": []string{"probe"},
			"env_prefixes": []string{"PASEO_"},
		},
		Inventory: map[string]any{
			"agents": []map[string]any{
				{"handle": "paseo:local/sender", "kind": "claude", "status": "idle"},
				{"handle": "paseo:local/target", "kind": "claude", "status": "idle"},
			},
		},
		Identify: map[string]any{"handle": "paseo:local/sender"},
		State:    map[string]any{"state": "idle"},
		Sequence: map[string][]map[string]any{
			"deliver": {
				{"result": "failed", "error": "timeout after paste"},
			},
			"probe": {
				{"seen": true, "recent": "", "composer": "", "unreadable": false},
			},
		},
	})

	dir := t.TempDir()
	lg := eventlog.Open(dir)
	ads := []adapter.Adapter{ad}
	reg, err := registry.Open(dir, ads, lg)
	if err != nil {
		t.Fatal(err)
	}
	box, err := mailbox.Open(dir, reg, ads, lg, 0)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	res, err := box.Send(ctx, []string{"PASEO_AGENT_ID=sender"}, 0, "paseo:local/target", "hello", mailbox.Options{})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if res.State != "held: ambiguous" {
		t.Fatalf("initial Send state = %q, want held: ambiguous", res.State)
	}

	// Second flush runs Probe, sees seen:true, and confirms delivery without a duplicate Deliver call.
	if err := box.FlushHandle(ctx, "paseo:local/target"); err != nil {
		t.Fatalf("FlushHandle: %v", err)
	}
	rep := box.Report(ctx, res.ID)
	if rep.State != "delivered" {
		t.Fatalf("Report state after probe = %q, want delivered", rep.State)
	}
	var deliverCalls, probeCalls int
	for _, entry := range readLoggedOps(t, logPath) {
		if entry["op"] == "deliver" {
			deliverCalls++
		}
		if entry["op"] == "probe" {
			probeCalls++
		}
	}
	if deliverCalls != 1 || probeCalls != 1 {
		t.Fatalf("deliverCalls=%d probeCalls=%d, want 1 and 1", deliverCalls, probeCalls)
	}
}

func TestPluginFailureModes(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			SleepByOp: map[string]string{"selftest": "2s"},
		})
		ad.Timeout = 100 * time.Millisecond
		err := ad.SelfTest(context.Background())
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("SelfTest timeout err = %v", err)
		}
	})

	t.Run("non-zero exit", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			ExitCodeByOp: map[string]int{"selftest": 2},
			StderrByOp:   map[string]string{"selftest": "paseo socket missing"},
		})
		err := ad.SelfTest(context.Background())
		if err == nil || !strings.Contains(err.Error(), "exited 2") || !strings.Contains(err.Error(), "paseo socket missing") {
			t.Fatalf("SelfTest exit err = %v", err)
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			RawByOp: map[string]string{"selftest": "{not-json"},
		})
		err := ad.SelfTest(context.Background())
		if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
			t.Fatalf("SelfTest invalid JSON err = %v", err)
		}
	})

	t.Run("unrecognized state", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			State: map[string]any{"state": "sleeping"},
		})
		if _, err := ad.State(context.Background(), "paseo:local/ag-1"); err == nil || !strings.Contains(err.Error(), "unrecognized state") {
			t.Fatalf("State unrecognized err = %v", err)
		}
	})

	t.Run("unreachable state", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			State: map[string]any{"unreachable": true, "error": "paseo offline"},
		})
		_, err := ad.State(context.Background(), "paseo:local/ag-1")
		if ue := remotecall.AsUnreachable(err); ue == nil || !strings.Contains(ue.Error(), "paseo offline") {
			t.Fatalf("State unreachable err = %v", err)
		}
	})

	t.Run("stdout overflow", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{
			OverflowOp: "inventory",
		})
		if _, err := ad.Inventory(context.Background()); err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("Inventory overflow err = %v", err)
		}
	})

	t.Run("wrong handle scheme", func(t *testing.T) {
		ad, _ := newFakePluginAdapter(t, "paseo", pluginSpec{})
		if _, err := ad.State(context.Background(), "herdr:local/s/p"); err == nil {
			t.Fatal("State accepted wrong scheme")
		}
		if _, err := ad.Deliver(context.Background(), "herdr:local/s/p", "hi"); err == nil {
			t.Fatal("Deliver accepted wrong scheme")
		}
	})
}

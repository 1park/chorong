package main

import (
	"context"
	"os"
	"os/exec"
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
)

func compiledPluginBinary(t *testing.T) string {
	t.Helper()
	if rel := os.Getenv("AGENTBUS_PASEO_PLUGIN_BIN"); rel != "" {
		if filepath.IsAbs(rel) {
			if _, err := os.Stat(rel); err == nil {
				return rel
			}
		}
		if srcdir, ws := os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"); srcdir != "" && ws != "" {
			cand := filepath.Join(srcdir, ws, rel)
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
		if _, err := os.Stat(rel); err == nil {
			return rel
		}
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("AGENTBUS_PASEO_PLUGIN_BIN=%q not found under TEST_SRCDIR=%q", rel, os.Getenv("TEST_SRCDIR"))
		}
	}
	bin := filepath.Join(t.TempDir(), "agentbus-paseo-plugin")
	cmd := exec.Command("go", "build", "-o", bin, ".") //nolint:gosec // G204: fixed build of current package for e2e test
	cmd.Env = append(os.Environ(), "GOPACKAGESDRIVER=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build agentbus-paseo-plugin: %v\n%s", err, out)
	}
	return bin
}

func writeStubPaseoScript(t *testing.T, dir string) (scriptPath, sentDir, failSendFlag string) {
	t.Helper()
	scriptPath = filepath.Join(dir, "paseo")
	sentDir = filepath.Join(dir, "sent")
	failSendFlag = filepath.Join(dir, "fail-send")
	if err := os.MkdirAll(sentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
set -eu
cmd="${1:-}"
shift || true

is_remote=0
for arg in "$@"; do
  if [ "$arg" = "--host" ]; then
    is_remote=1
  fi
done

case "$cmd" in
  ls)
    if [ "$is_remote" -eq 1 ]; then
      printf '%s\n' '[{"id":"rem-1","shortId":"rem1","name":"Remote Agent","provider":"codex/gpt-5","status":"running","cwd":"/srv","archivedAt":null,"waitingOn":0,"workspaceId":"wks_rem"}]'
    else
      printf '%s\n' '[{"id":"ag-local-1","shortId":"ag1","name":"Local Sender","provider":"claude/sonnet","status":"idle","cwd":"/work","archivedAt":null,"waitingOn":0,"workspaceId":"wks_1"},{"id":"ag-local-2","shortId":"ag2","name":"Local Target","provider":"antigravity/gemini-4","status":"idle","cwd":"/work","archivedAt":null,"waitingOn":0,"workspaceId":"wks_1"}]'
    fi
    ;;
  workspace)
    sub="${1:-}"
    if [ "$sub" = "ls" ]; then
      if [ "$is_remote" -eq 1 ]; then
        printf '%s\n' '[]'
      else
        printf '%s\n' '[{"workspaceId":"wks_1","project":"chorong","name":"main","isolation":"local","status":"done","cwd":"/work","background":false}]'
      fi
      exit 0
    fi
    exit 1
    ;;
  inspect)
    id="${1:-}"
    case "$id" in
      ag-local-1|ag-local-2)
        printf '{"Id":"%s","Name":"Agent","Provider":"claude","Model":"sonnet","Status":"idle","Archived":false,"ArchivedAt":null,"Cwd":"/work","PendingPermissions":[]}\n' "$id"
        ;;
      rem-1)
        printf '{"Id":"rem-1","Name":"Remote","Provider":"codex","Model":"gpt-5","Status":"running","Archived":false,"ArchivedAt":null,"Cwd":"/srv","PendingPermissions":[]}\n'
        ;;
      blocked-1)
        printf '{"Id":"blocked-1","Name":"Blocked","Provider":"claude","Model":"sonnet","Status":"running","Archived":false,"ArchivedAt":null,"Cwd":"/work","PendingPermissions":[{"requestId":"p1"}]}\n'
        ;;
      *)
        printf '{"error":{"code":"AGENT_NOT_FOUND","message":"Agent not found: %s"}}\n' "$id"
        exit 1
        ;;
    esac
    ;;
  send)
    id=""
    prompt_file=""
    skip_next=0
    prev=""
    for arg in "$@"; do
      if [ "$skip_next" -eq 1 ]; then
        if [ "$prev" = "--prompt-file" ]; then
          prompt_file="$arg"
        fi
        skip_next=0
        prev=""
        continue
      fi
      case "$arg" in
        --behavior|--prompt-file|--host|--home|--prompt)
          skip_next=1
          prev="$arg"
          ;;
        -*)
          ;;
        *)
          if [ -z "$id" ]; then
            id="$arg"
          fi
          ;;
      esac
    done
    if [ -z "$id" ] || [ -z "$prompt_file" ] || [ ! -f "$prompt_file" ]; then
      printf '{"error":{"code":"MISSING_PROMPT","message":"missing id or --prompt-file"}}\n'
      exit 1
    fi
    n=$(ls -1 "` + sentDir + `" | wc -l | tr -d ' ')
    cp "$prompt_file" "` + sentDir + `/${id}.${n}.txt"
    if [ -f "` + failSendFlag + `" ]; then
      printf '{"error":{"code":"TEMP_TIMEOUT","message":"timeout after enqueue"}}\n'
      exit 1
    fi
    printf '{"ok":true}\n'
    ;;
  logs)
    id="${1:-}"
    printf '{"agentId":"%s","items":[' "$id"
    first=1
    for f in "` + sentDir + `/${id}."*.txt; do
      [ -f "$f" ] || continue
      if [ "$first" -eq 0 ]; then
        printf ','
      fi
      first=0
      # JSON-escape using awk for portability.
      escaped=$(awk 'BEGIN{ORS=""} {gsub(/\\/,"\\\\"); gsub(/"/,"\\\""); if(NR>1) printf "\\n"; printf "%s", $0}' "$f")
      printf '{"type":"user_message","text":"%s"}' "$escaped"
    done
    printf ']}\n'
    ;;
  *)
    printf '{"error":{"code":"UNKNOWN_CMD","message":"unknown command %s"}}\n' "$cmd"
    exit 1
    ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return scriptPath, sentDir, failSendFlag
}

func TestE2EPluginBinaryWithAdapterAndMailbox(t *testing.T) {
	pluginBin := compiledPluginBinary(t)
	stubDir := t.TempDir()
	stubPaseo, sentDir, failSendFlag := writeStubPaseoScript(t, stubDir)

	ad := &plugin.Adapter{
		Scheme:  "paseo",
		Argv:    []string{pluginBin, "--paseo", stubPaseo, "--host", "linux=linux2:7777"},
		Timeout: 5 * time.Second,
	}

	ctx := context.Background()
	if err := ad.SelfTest(ctx); err != nil {
		t.Fatalf("SelfTest: %v", err)
	}
	if !ad.SupportsCapability("probe") {
		t.Fatal("expected probe capability")
	}

	agents, err := ad.Inventory(ctx)
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	if len(agents) != 3 {
		t.Fatalf("len(agents) = %d, want 3: %+v", len(agents), agents)
	}
	var gotHandles []string
	for _, a := range agents {
		gotHandles = append(gotHandles, a.Handle)
	}
	wantHandles := []string{"paseo:local/ag-local-1", "paseo:local/ag-local-2", "paseo:linux/rem-1"}
	if !slices.Equal(gotHandles, wantHandles) {
		t.Fatalf("handles = %v, want %v", gotHandles, wantHandles)
	}
	if agents[0].TabLabel != "chorong/main" {
		t.Fatalf("agents[0].TabLabel = %q, want chorong/main", agents[0].TabLabel)
	}
	if agents[2].TabLabel != "wks_rem" || agents[2].Status != "working" {
		t.Fatalf("remote agent = %+v", agents[2])
	}

	if h, err := ad.Identify(ctx, []string{"PASEO_AGENT_ID=ag-local-1"}); err != nil || h != "paseo:local/ag-local-1" {
		t.Fatalf("Identify present = (%q, %v)", h, err)
	}
	if h, err := ad.Identify(ctx, []string{"OTHER=1"}); err != nil || h != "" {
		t.Fatalf("Identify absent = (%q, %v)", h, err)
	}

	if st, err := ad.State(ctx, "paseo:local/blocked-1"); err != nil || st != adapter.StateBlocked {
		t.Fatalf("State blocked = (%q, %v)", st, err)
	}
	if res, err := ad.Deliver(ctx, "paseo:local/blocked-1", "hi"); err != nil || res != adapter.ResultRefusedRetryable {
		t.Fatalf("Deliver blocked = (%q, %v), want refused-retryable", res, err)
	}
	if st, err := ad.State(ctx, "paseo:local/missing"); err != nil || st != adapter.StateGone {
		t.Fatalf("State missing = (%q, %v)", st, err)
	}

	// Full mailbox + registry round-trip, including --flag-like multiline text and probe recovery.
	busDir := t.TempDir()
	lg := eventlog.Open(busDir)
	ads := []adapter.Adapter{ad}
	reg, err := registry.Open(busDir, ads, lg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-local-1"}, "ops/sender", "sending"); err != nil {
		t.Fatalf("register sender: %v", err)
	}
	if _, err := reg.Register(ctx, []string{"PASEO_AGENT_ID=ag-local-2"}, "ops/target", "receiving"); err != nil {
		t.Fatalf("register target: %v", err)
	}
	box, err := mailbox.Open(busDir, reg, ads, lg, 0)
	if err != nil {
		t.Fatal(err)
	}

	res, err := box.Send(ctx, []string{"PASEO_AGENT_ID=ag-local-1"}, 0, "ops/target", "--dash-body\n\"line 2\"", mailbox.Options{})
	if err != nil || res.State != "delivered" {
		t.Fatalf("Send normal = (%+v, %v)", res, err)
	}
	entries, err := os.ReadDir(sentDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("sentDir entries = %v, err=%v", entries, err)
	}
	sentBody, err := os.ReadFile(filepath.Join(sentDir, entries[0].Name()))
	if err != nil || !strings.Contains(string(sentBody), "--dash-body\n\"line 2\"") {
		t.Fatalf("sentBody = %q, err=%v", string(sentBody), err)
	}

	// Simulate ambiguous send failure that actually wrote to logs, then confirm via Probe on FlushHandle.
	if err := os.WriteFile(failSendFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err := box.Send(ctx, []string{"PASEO_AGENT_ID=ag-local-1"}, 0, "ops/target", "ambiguous-ping", mailbox.Options{})
	if err != nil || res2.State != "held: ambiguous" {
		t.Fatalf("Send ambiguous = (%+v, %v), want held: ambiguous", res2, err)
	}
	if err := box.FlushHandle(ctx, "paseo:local/ag-local-2"); err != nil {
		t.Fatalf("FlushHandle: %v", err)
	}
	rep := box.Report(ctx, res2.ID)
	if rep.State != "delivered" {
		t.Fatalf("Report after probe = %+v, want delivered", rep)
	}
}

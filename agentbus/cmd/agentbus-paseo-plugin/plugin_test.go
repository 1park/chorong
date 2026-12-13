package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/pkg/remotecall"
)

// Recorded paseo 0.21.1 JSON fixtures.
const (
	fixtureLSLocal = `[
  {
    "id": "42254599-e449-4f50-b79d-2ed56249e3ee",
    "shortId": "4225459",
    "name": "chorong worker",
    "provider": "antigravity/gemini-4-neon",
    "thinking": "high",
    "status": "idle",
    "cwd": "~/go/src/github.com/chorong-sh/chorong",
    "created": "1 days ago",
    "createdAt": "2026-12-12T03:40:43.688Z",
    "updatedAt": "2026-12-12T07:02:26.154Z",
    "lastUserMessageAt": "2026-12-12T05:58:41.270Z",
    "archivedAt": null,
    "waitingOn": 0,
    "background": false,
    "labels": {},
    "workspaceId": "wks_3baa796d3111240c"
  },
  {
    "id": "3449b768-1bb8-407b-9388-b8976793a7d3",
    "shortId": "3449b76",
    "name": "tactics brainstorm",
    "provider": "claude/sonnet",
    "thinking": "high",
    "status": "running",
    "cwd": "~/go/src/github.com/jaeyeom/tactics",
    "created": "20 hours ago",
    "createdAt": "2026-12-12T07:52:19.215Z",
    "updatedAt": "2026-12-12T21:30:46.817Z",
    "lastUserMessageAt": "2026-12-12T21:30:13.632Z",
    "archivedAt": null,
    "waitingOn": 1,
    "background": false,
    "labels": {},
    "workspaceId": "wks_8c61802ac218dee2"
  },
  {
    "id": "99999999-aaaa-4bbb-8ccc-111111111111",
    "shortId": "9999999",
    "name": "archived agent",
    "provider": "codex/gpt-5",
    "status": "idle",
    "cwd": "~/tmp",
    "updatedAt": "2026-12-11T00:00:00.000Z",
    "archivedAt": "2026-12-11T01:00:00.000Z",
    "waitingOn": 0,
    "workspaceId": "wks_missing"
  }
]`

	fixtureLSRemote = `[
  {
    "id": "aaaa1111-2222-3333-4444-555566667777",
    "shortId": "aaaa111",
    "name": "linux worker",
    "provider": "codex/gpt-5",
    "status": "running",
    "cwd": "/srv/work",
    "updatedAt": "2026-12-12T09:00:00.000Z",
    "archivedAt": null,
    "waitingOn": 0,
    "workspaceId": "wks_unlisted"
  }
]`

	fixtureWorkspacesLocal = `[
  {
    "workspaceId": "wks_3baa796d3111240c",
    "project": "chorong",
    "name": "main",
    "isolation": "local",
    "status": "done",
    "cwd": "/Users/jaeyeom/go/src/github.com/chorong-sh/chorong",
    "background": false
  },
  {
    "workspaceId": "wks_8c61802ac218dee2",
    "project": "tactics",
    "name": "brainstorm",
    "isolation": "local",
    "status": "done",
    "cwd": "/Users/jaeyeom/go/src/github.com/jaeyeom/tactics",
    "background": false
  }
]`

	fixtureInspectIdle = `{
  "Id": "42254599-e449-4f50-b79d-2ed56249e3ee",
  "Name": "chorong worker",
  "Provider": "antigravity",
  "Model": "gemini-4-neon",
  "Thinking": "high",
  "Status": "idle",
  "Archived": false,
  "ArchivedAt": null,
  "Cwd": "/Users/jaeyeom/go/src/github.com/chorong-sh/chorong",
  "UpdatedAt": "2026-12-12T07:02:26.154Z",
  "PendingPermissions": []
}`

	fixtureInspectRunning = `{
  "Id": "42254599-e449-4f50-b79d-2ed56249e3ee",
  "Name": "chorong worker",
  "Provider": "claude",
  "Model": "sonnet",
  "Status": "running",
  "Archived": false,
  "ArchivedAt": null,
  "Cwd": "/Users/jaeyeom/go/src/github.com/chorong-sh/chorong",
  "UpdatedAt": "2026-12-12T07:02:26.154Z",
  "PendingPermissions": []
}`

	fixtureInspectBlocked = `{
  "Id": "42254599-e449-4f50-b79d-2ed56249e3ee",
  "Name": "chorong worker",
  "Provider": "claude",
  "Model": "sonnet",
  "Status": "running",
  "Archived": false,
  "ArchivedAt": null,
  "Cwd": "/Users/jaeyeom/go/src/github.com/chorong-sh/chorong",
  "UpdatedAt": "2026-12-12T07:02:26.154Z",
  "PendingPermissions": [{"requestId": "perm-1", "tool": "run_command"}]
}`

	fixtureInspectArchived = `{
  "Id": "99999999-aaaa-4bbb-8ccc-111111111111",
  "Name": "archived agent",
  "Provider": "codex",
  "Model": "gpt-5",
  "Status": "idle",
  "Archived": true,
  "ArchivedAt": "2026-12-11T01:00:00.000Z",
  "Cwd": "/tmp",
  "UpdatedAt": "2026-12-11T01:00:00.000Z",
  "PendingPermissions": []
}`

	fixtureAgentNotFound = `{
  "error": {
    "code": "AGENT_NOT_FOUND",
    "message": "Agent not found: missing-id",
    "details": "Use \"paseo ls\" to list available agents"
  }
}`

	fixtureDaemonNotRunning = `{
  "error": {
    "code": "DAEMON_NOT_RUNNING",
    "message": "Cannot connect to daemon at home /Users/me/.paseo: Daemon is not running",
    "details": "Start with: paseo daemon start"
  }
}`

	fixtureHostUnreachable = `{
  "error": {
    "code": "DAEMON_UNREACHABLE",
    "message": "Cannot connect to daemon at 127.0.0.1:1: connect ECONNREFUSED 127.0.0.1:1",
    "details": "Check the selected endpoint and credentials."
  }
}`

	fixtureLogs = `{
  "agentId": "42254599-e449-4f50-b79d-2ed56249e3ee",
  "items": [
    {
      "type": "tool_call",
      "callId": "call_1",
      "name": "run_command",
      "status": "completed"
    },
    {
      "type": "user_message",
      "text": "[agentbus m-10 from ops/a -> ops/b]\nhello ten"
    },
    {
      "type": "user_message",
      "text": "[agentbus m-42ab from ops/a -> ops/b]\nhello world"
    }
  ]
}`
)

type recordedCall struct {
	bin        string
	args       []string
	promptBody string
}

func runJSON(t *testing.T, args, env []string, req any, d deps) (int, map[string]any, string) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, env, bytes.NewReader(raw), &stdout, &stderr, d)
	var resp map[string]any
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
			t.Fatalf("invalid stdout JSON %q: %v (stderr=%q)", stdout.String(), err, stderr.String())
		}
	}
	return code, resp, stderr.String()
}

func TestHelpAndVersion(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{arg}, nil, strings.NewReader(""), &stdout, &stderr, defaultDeps())
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("%s: code=%d stderr=%q", arg, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "agentbus-paseo-plugin") || !strings.Contains(stdout.String(), "--host") {
			t.Fatalf("%s: unexpected help %q", arg, stdout.String())
		}
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--version"}, nil, strings.NewReader(""), &stdout, &stderr, defaultDeps())
	if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "agentbus-paseo-plugin ") {
		t.Fatalf("--version: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestFlagValidation(t *testing.T) {
	for _, args := range [][]string{
		{"--host", "bad"},
		{"--host", "local=tcp://x"},
		{"--host", "=tcp://x"},
		{"--host", "m1="},
		{"--host", "m1=a", "--host", "m1=b"},
		{"--timeout", "0s"},
		{"--timeout", "-1s"},
		{"extra-arg"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, nil, strings.NewReader(`{"version":1,"op":"selftest"}`), &stdout, &stderr, defaultDeps())
		if code != 2 {
			t.Errorf("args %v: code=%d, want 2 (stderr=%q)", args, code, stderr.String())
		}
	}
}

func TestSelftest(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		var calls []recordedCall
		d := deps{
			lookPath: func(file string) (string, error) {
				if file != "paseo" {
					t.Fatalf("lookPath = %q, want paseo", file)
				}
				return "/usr/local/bin/paseo", nil
			},
			run: func(_ context.Context, bin string, args ...string) (remotecall.Result, error) {
				calls = append(calls, recordedCall{bin: bin, args: args})
				return remotecall.Result{Stdout: fixtureLSLocal, Stderr: "[1212/204419.890710:ERROR:electron/shell/common/mac/codesign_util.cc:149] noise\n"}, nil
			},
		}
		code, resp, _ := runJSON(t, []string{"--home", "/tmp/paseo-home"}, nil, map[string]any{"version": 1, "op": "selftest"}, d)
		if code != 0 {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if ok, _ := resp["ok"].(bool); !ok {
			t.Fatalf("ok=%v resp=%v", ok, resp)
		}
		if len(calls) != 1 || calls[0].bin != "/usr/local/bin/paseo" || !slices.Equal(calls[0].args, []string{"ls", "--json", "--home", "/tmp/paseo-home"}) {
			t.Fatalf("calls = %+v", calls)
		}
		caps, _ := resp["capabilities"].([]any)
		prefixes, _ := resp["env_prefixes"].([]any)
		if len(caps) != 1 || caps[0] != "probe" || len(prefixes) != 1 || prefixes[0] != "PASEO_" {
			t.Fatalf("resp = %#v", resp)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) {
				return "", exec.ErrNotFound
			},
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				t.Fatal("run should not be called when binary missing")
				return remotecall.Result{}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{"version": 1, "op": "selftest"}, d)
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("ok=true, want false: %v", resp)
		}
		if msg, _ := resp["error"].(string); !strings.Contains(msg, "not found") {
			t.Fatalf("error = %q, want not found", msg)
		}
	})

	t.Run("daemon down", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/usr/local/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Code: 1, Stdout: fixtureDaemonNotRunning}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{"version": 1, "op": "selftest"}, d)
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if ok, _ := resp["ok"].(bool); ok {
			t.Fatalf("ok=true, want false: %v", resp)
		}
		if msg, _ := resp["error"].(string); !strings.Contains(msg, "Daemon is not running") {
			t.Fatalf("error = %q", msg)
		}
	})

	t.Run("PASEO_CLI override and flag override", func(t *testing.T) {
		var gotBin string
		d := deps{
			lookPath: func(file string) (string, error) { return file, nil },
			run: func(_ context.Context, bin string, _ ...string) (remotecall.Result, error) {
				gotBin = bin
				return remotecall.Result{Stdout: "[]"}, nil
			},
		}
		runJSON(t, nil, []string{"PASEO_CLI=/opt/paseo/bin/paseo"}, map[string]any{"version": 1, "op": "selftest"}, d)
		if gotBin != "/opt/paseo/bin/paseo" {
			t.Fatalf("PASEO_CLI bin = %q", gotBin)
		}
		runJSON(t, []string{"--paseo", "/custom/paseo"}, []string{"PASEO_CLI=/opt/paseo/bin/paseo"}, map[string]any{"version": 1, "op": "selftest"}, d)
		if gotBin != "/custom/paseo" {
			t.Fatalf("--paseo flag bin = %q", gotBin)
		}
	})
}

func TestIdentify(t *testing.T) {
	baseDeps := func(res remotecall.Result, err error) deps {
		return deps{
			lookPath: func(file string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
				if len(args) < 2 || args[0] != "inspect" {
					t.Fatalf("unexpected args %v", args)
				}
				return res, err
			},
		}
	}

	t.Run("absent PASEO_AGENT_ID", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				t.Fatal("paseo should not be invoked when PASEO_AGENT_ID is absent")
				return remotecall.Result{}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "identify",
			"env":     map[string]string{},
		}, d)
		if code != 0 || resp["handle"] != "" || resp["error"] != nil {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})

	t.Run("present PASEO_AGENT_ID", func(t *testing.T) {
		d := baseDeps(remotecall.Result{Stdout: fixtureInspectIdle}, nil)
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "identify",
			"env":     map[string]string{"PASEO_AGENT_ID": "42254599-e449-4f50-b79d-2ed56249e3ee"},
		}, d)
		if code != 0 || resp["handle"] != "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})

	t.Run("unknown agent", func(t *testing.T) {
		d := baseDeps(remotecall.Result{Code: 1, Stdout: fixtureAgentNotFound}, nil)
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "identify",
			"env":     map[string]string{"PASEO_AGENT_ID": "missing-id"},
		}, d)
		if code != 0 || resp["handle"] != "" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if msg, _ := resp["error"].(string); !strings.Contains(msg, "not found") {
			t.Fatalf("error = %q, want not found", msg)
		}
	})

	t.Run("archived agent", func(t *testing.T) {
		d := baseDeps(remotecall.Result{Stdout: fixtureInspectArchived}, nil)
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "identify",
			"env":     map[string]string{"PASEO_AGENT_ID": "99999999-aaaa-4bbb-8ccc-111111111111"},
		}, d)
		if code != 0 || resp["handle"] != "" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if msg, _ := resp["error"].(string); !strings.Contains(msg, "archived") {
			t.Fatalf("error = %q, want archived", msg)
		}
	})
}

func TestInventory(t *testing.T) {
	t.Run("local and remote with partial host failure", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
				joined := strings.Join(args, " ")
				switch {
				case strings.Contains(joined, "--host bad.example:9000"):
					return remotecall.Result{Code: 1, Stdout: fixtureHostUnreachable}, nil
				case strings.Contains(joined, "--host linux2:7777") && strings.HasPrefix(joined, "ls "):
					return remotecall.Result{Stdout: fixtureLSRemote}, nil
				case strings.Contains(joined, "--host linux2:7777") && strings.HasPrefix(joined, "workspace ls "):
					return remotecall.Result{Stdout: "[]"}, nil
				case strings.HasPrefix(joined, "ls "):
					return remotecall.Result{Stdout: fixtureLSLocal}, nil
				case strings.HasPrefix(joined, "workspace ls "):
					return remotecall.Result{Stdout: fixtureWorkspacesLocal}, nil
				default:
					t.Fatalf("unexpected paseo args %v", args)
					return remotecall.Result{}, nil
				}
			},
		}

		code, resp, _ := runJSON(t, []string{
			"--host", "linux=linux2:7777",
			"--host", "dead=bad.example:9000",
		}, nil, map[string]any{"version": 1, "op": "inventory"}, d)
		if code != 0 {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if resp["error"] != nil {
			t.Fatalf("unexpected error %v", resp["error"])
		}
		warnings, _ := resp["warnings"].([]any)
		if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "dead") {
			t.Fatalf("warnings = %v, want 1 warning naming dead", warnings)
		}
		rawAgents, _ := resp["agents"].([]any)
		if len(rawAgents) != 3 {
			t.Fatalf("len(agents) = %d, want 3 (archived filtered out): %v", len(rawAgents), rawAgents)
		}

		a0 := rawAgents[0].(map[string]any)
		if a0["handle"] != "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee" ||
			a0["pane_id"] != "42254599-e449-4f50-b79d-2ed56249e3ee" ||
			a0["session_id"] != "42254599-e449-4f50-b79d-2ed56249e3ee" ||
			a0["tab_id"] != "wks_3baa796d3111240c" ||
			a0["tab_label"] != "chorong/main" ||
			a0["kind"] != "antigravity" ||
			a0["title"] != "chorong worker" ||
			a0["status"] != "idle" {
			t.Fatalf("agent 0 = %#v", a0)
		}

		a1 := rawAgents[1].(map[string]any)
		if a1["kind"] != "claude" || a1["status"] != "blocked" || a1["tab_label"] != "tactics/brainstorm" {
			t.Fatalf("agent 1 = %#v", a1)
		}

		a2 := rawAgents[2].(map[string]any)
		if a2["handle"] != "paseo:linux/aaaa1111-2222-3333-4444-555566667777" ||
			a2["tab_label"] != "wks_unlisted" ||
			a2["kind"] != "codex" ||
			a2["status"] != "working" {
			t.Fatalf("agent 2 = %#v", a2)
		}
	})

	t.Run("local daemon unreachable", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Code: 1, Stdout: fixtureDaemonNotRunning}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{"version": 1, "op": "inventory"}, d)
		if code != 0 || resp["unreachable"] != true {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})
}

func TestState(t *testing.T) {
	for _, tc := range []struct {
		name        string
		handle      string
		res         remotecall.Result
		wantState   string
		wantUnreach bool
	}{
		{
			name:      "idle",
			handle:    "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			res:       remotecall.Result{Stdout: fixtureInspectIdle},
			wantState: "idle",
		},
		{
			name:      "working",
			handle:    "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			res:       remotecall.Result{Stdout: fixtureInspectRunning},
			wantState: "working",
		},
		{
			name:      "blocked via PendingPermissions",
			handle:    "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			res:       remotecall.Result{Stdout: fixtureInspectBlocked},
			wantState: "blocked",
		},
		{
			name:      "gone via archived",
			handle:    "paseo:local/99999999-aaaa-4bbb-8ccc-111111111111",
			res:       remotecall.Result{Stdout: fixtureInspectArchived},
			wantState: "gone",
		},
		{
			name:      "gone via not found",
			handle:    "paseo:local/missing-id",
			res:       remotecall.Result{Code: 1, Stdout: fixtureAgentNotFound},
			wantState: "gone",
		},
		{
			name:        "unreachable",
			handle:      "paseo:linux/aaaa1111",
			res:         remotecall.Result{Code: 1, Stdout: fixtureHostUnreachable},
			wantUnreach: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			d := deps{
				lookPath: func(string) (string, error) { return "/bin/paseo", nil },
				run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
					gotArgs = args
					return tc.res, nil
				},
			}
			code, resp, _ := runJSON(t, []string{"--host", "linux=linux2:7777"}, nil, map[string]any{
				"version": 1,
				"op":      "state",
				"handle":  tc.handle,
			}, d)
			if code != 0 {
				t.Fatalf("code=%d resp=%v", code, resp)
			}
			if tc.wantUnreach {
				if resp["unreachable"] != true {
					t.Fatalf("unreachable=%v resp=%v", resp["unreachable"], resp)
				}
				if !slices.Contains(gotArgs, "--host") || !slices.Contains(gotArgs, "linux2:7777") {
					t.Fatalf("expected --host linux2:7777 in args %v", gotArgs)
				}
				return
			}
			if resp["state"] != tc.wantState {
				t.Fatalf("state=%v, want %q (resp=%v)", resp["state"], tc.wantState, resp)
			}
		})
	}
}

func TestDeliver(t *testing.T) {
	t.Run("accepted with dash prefix and newlines quotes", func(t *testing.T) {
		msg := "--flag-like line 1\n\"quoted\" 'single'\nend"
		var calls []recordedCall
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, bin string, args ...string) (remotecall.Result, error) {
				c := recordedCall{bin: bin, args: args}
				if len(args) > 0 && args[0] == "inspect" {
					calls = append(calls, c)
					return remotecall.Result{Stdout: fixtureInspectIdle}, nil
				}
				if len(args) > 0 && args[0] == "send" {
					for i := range len(args) - 1 {
						if args[i] == "--prompt-file" {
							b, err := os.ReadFile(args[i+1])
							if err != nil {
								t.Fatalf("read prompt-file %s: %v", args[i+1], err)
							}
							c.promptBody = string(b)
						}
					}
					calls = append(calls, c)
					return remotecall.Result{Stdout: `{"ok":true}`}, nil
				}
				t.Fatalf("unexpected args %v", args)
				return remotecall.Result{}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "deliver",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"text":    msg,
			"msg_id":  "m-1",
		}, d)
		if code != 0 || resp["result"] != "accepted" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if len(calls) != 2 {
			t.Fatalf("len(calls) = %d, want 2: %+v", len(calls), calls)
		}
		sendCall := calls[1]
		if !slices.Contains(sendCall.args, "--behavior") || !slices.Contains(sendCall.args, "queue") || !slices.Contains(sendCall.args, "--no-wait") {
			t.Fatalf("send args = %v", sendCall.args)
		}
		if sendCall.promptBody != msg {
			t.Fatalf("promptBody = %q, want %q", sendCall.promptBody, msg)
		}
		// Ensure prompt temp file was cleaned up.
		for i := range len(sendCall.args) - 1 {
			if sendCall.args[i] == "--prompt-file" {
				if _, err := os.Stat(sendCall.args[i+1]); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("temp prompt file %s not removed: err=%v", sendCall.args[i+1], err)
				}
			}
		}
	})

	t.Run("refused-retryable when blocked", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
				if args[0] == "send" {
					t.Fatal("send should not run when PendingPermissions non-empty")
				}
				return remotecall.Result{Stdout: fixtureInspectBlocked}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "deliver",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"text":    "hi",
			"msg_id":  "m-1",
		}, d)
		if code != 0 || resp["result"] != "refused-retryable" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})

	t.Run("unreachable during send", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
				if args[0] == "inspect" {
					return remotecall.Result{Stdout: fixtureInspectIdle}, nil
				}
				return remotecall.Result{Code: 1, Stdout: fixtureDaemonNotRunning}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "deliver",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"text":    "hi",
			"msg_id":  "m-1",
		}, d)
		if code != 0 || resp["result"] != "failed" || resp["unreachable"] != true {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})
}

func TestProbe(t *testing.T) {
	t.Run("hit", func(t *testing.T) {
		var gotArgs []string
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, args ...string) (remotecall.Result, error) {
				gotArgs = args
				return remotecall.Result{Stdout: fixtureLogs}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "probe",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"needle":  "[agentbus m-42ab",
		}, d)
		if code != 0 || resp["seen"] != true || resp["unreadable"] != false {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
		if !slices.Equal(gotArgs, []string{"logs", "42254599-e449-4f50-b79d-2ed56249e3ee", "--tail", "30", "--json"}) {
			t.Fatalf("args = %v", gotArgs)
		}
	})

	t.Run("miss", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Stdout: fixtureLogs}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "probe",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"needle":  "[agentbus m-9999",
		}, d)
		if code != 0 || resp["seen"] != false || resp["unreadable"] != false {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})

	t.Run("non-prefix match m-1 vs m-10", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Stdout: fixtureLogs}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "probe",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"needle":  "[agentbus m-1",
		}, d)
		if code != 0 || resp["seen"] != false || resp["unreadable"] != false {
			t.Fatalf("m-1 matched m-10! code=%d resp=%v", code, resp)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Code: 1, Stdout: fixtureDaemonNotRunning}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "probe",
			"handle":  "paseo:local/42254599-e449-4f50-b79d-2ed56249e3ee",
			"needle":  "[agentbus m-42ab",
		}, d)
		if code != 0 || resp["seen"] != false || resp["unreachable"] != true || resp["unreadable"] != true {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})

	t.Run("error", func(t *testing.T) {
		d := deps{
			lookPath: func(string) (string, error) { return "/bin/paseo", nil },
			run: func(_ context.Context, _ string, _ ...string) (remotecall.Result, error) {
				return remotecall.Result{Code: 1, Stdout: fixtureAgentNotFound}, nil
			},
		}
		code, resp, _ := runJSON(t, nil, nil, map[string]any{
			"version": 1,
			"op":      "probe",
			"handle":  "paseo:local/missing-id",
			"needle":  "[agentbus m-42ab",
		}, d)
		if code != 0 || resp["seen"] != false || resp["unreadable"] != true || resp["error"] == "" {
			t.Fatalf("code=%d resp=%v", code, resp)
		}
	})
}

func TestTimeoutApplied(t *testing.T) {
	var hasDeadline bool
	var gotDuration time.Duration
	d := deps{
		lookPath: func(string) (string, error) { return "/bin/paseo", nil },
		run: func(ctx context.Context, _ string, _ ...string) (remotecall.Result, error) {
			var dl time.Time
			dl, hasDeadline = ctx.Deadline()
			if hasDeadline {
				gotDuration = time.Until(dl)
			}
			return remotecall.Result{Stdout: "[]"}, nil
		},
	}
	code, _, _ := runJSON(t, []string{"--timeout", "2s"}, nil, map[string]any{"version": 1, "op": "selftest"}, d)
	if code != 0 || !hasDeadline || gotDuration <= 0 || gotDuration > 2*time.Second+50*time.Millisecond {
		t.Fatalf("code=%d hasDeadline=%v gotDuration=%v", code, hasDeadline, gotDuration)
	}
}

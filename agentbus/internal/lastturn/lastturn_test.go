package lastturn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
)

func TestClaudeIsTheTranscriptModTime(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "-src-repo", "sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 11, 6, 0, 0, 0, time.UTC)
	if err := os.Chtimes(transcript, at, at); err != nil {
		t.Fatal(err)
	}
	last := Claude(dir)
	claude := adapter.Agent{Handle: "herdr:local/sess-1/w1:p1", Kind: "claude", SessionID: "sess-1"}
	if got, ok := last(claude); !ok || !got.Equal(at) {
		t.Fatalf("Claude(claude) = %s, %v; want %s", got, ok, at)
	}
	for name, a := range map[string]adapter.Agent{
		"another kind":                {Handle: claude.Handle, Kind: "codex", SessionID: "sess-1"},
		"another machine":             {Handle: "herdr:mac/sess-1/w1:p1", Kind: "claude", SessionID: "sess-1"},
		"no transcript":               {Handle: "herdr:local/sess-2/w1:p1", Kind: "claude", SessionID: "sess-2"},
		"no session":                  {Handle: "herdr:local//w1:p1", Kind: "claude"},
		"a session that is a pattern": {Handle: claude.Handle, Kind: "claude", SessionID: "*"},
		"a session that is a path":    {Handle: claude.Handle, Kind: "claude", SessionID: "../-src-repo/sess-1"},
	} {
		if got, ok := last(a); ok {
			t.Errorf("%s: Claude = %s, want none", name, got)
		}
	}
}

func TestClaudeProjectsDir(t *testing.T) {
	for _, tt := range []struct {
		env  []string
		want string
	}{
		{[]string{"HOME=/home/me"}, "/home/me/.claude/projects"},
		{[]string{"HOME=/home/me", "CLAUDE_CONFIG_DIR=/cfg"}, "/cfg/projects"},
		{nil, ""},
	} {
		if got := ClaudeProjectsDir(tt.env); got != tt.want {
			t.Errorf("ClaudeProjectsDir(%v) = %q, want %q", tt.env, got, tt.want)
		}
	}
}

func TestClaudeWithoutADirKnowsNothing(t *testing.T) {
	if _, ok := Claude("")(adapter.Agent{Handle: "herdr:local/s/w1:p1", Kind: "claude", SessionID: "s"}); ok {
		t.Fatal("Claude(\"\") found a transcript")
	}
}

func TestClaudeTranscriptReadsUserAndAssistantTurns(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "-src-repo", "sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","message":{"role":"user","content":"[agentbus m-1 from a -> b · 10:00]\nhello"}}
{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Login expired · Please run /login"}]}}
{"type":"assistant","model":"<synthetic>","message":{"role":"assistant","content":[{"type":"text","text":"Invalid API key"}]}}
{"type":"assistant","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"All set"}]}}
{"type":"system","message":{"role":"system","content":"ignored"}}
`
	if err := os.WriteFile(transcript, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := ClaudeTranscript(dir)
	turns, ok := reader(adapter.Agent{Handle: "herdr:local/sess-1/w1:p1", Kind: "claude", SessionID: "sess-1"})
	if !ok || len(turns) != 4 {
		t.Fatalf("ClaudeTranscript = %+v, %v", turns, ok)
	}
	if turns[0].Role != "user" ||
		turns[1].Role != "assistant" || turns[1].Text != "Login expired · Please run /login" || !turns[1].IsAPIErrorMessage || turns[1].Model != "<synthetic>" ||
		turns[1].Source != transcript || turns[1].Line != 2 ||
		turns[2].Role != "assistant" || turns[2].Text != "Invalid API key" || turns[2].IsAPIErrorMessage || turns[2].Model != "<synthetic>" ||
		turns[2].Source != transcript || turns[2].Line != 3 ||
		turns[3].Role != "assistant" || turns[3].Text != "All set" || turns[3].IsAPIErrorMessage || turns[3].Model != "claude-sonnet-4-6" ||
		turns[3].Source != transcript || turns[3].Line != 4 {
		t.Fatalf("unexpected turns: %+v", turns)
	}
	if _, ok := reader(adapter.Agent{Handle: "herdr:local/sess-1/w1:p1", Kind: "codex", SessionID: "sess-1"}); ok {
		t.Fatal("codex should not have a transcript")
	}
}

func writeAgyTranscript(t *testing.T, brainDir, sessionID, body string) string {
	t.Helper()
	path := filepath.Join(brainDir, sessionID, ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgyBrainDir(t *testing.T) {
	for _, tt := range []struct {
		env  []string
		want string
	}{
		{[]string{"HOME=/home/me"}, "/home/me/.gemini/antigravity-cli/brain"},
		{[]string{"HOME=/home/me", "AGY_BRAIN_DIR=/custom/brain"}, "/custom/brain"},
		{[]string{"AGY_BRAIN_DIR=/custom/brain"}, "/custom/brain"},
		{nil, ""},
	} {
		if got := AgyBrainDir(tt.env); got != tt.want {
			t.Errorf("AgyBrainDir(%v) = %q, want %q", tt.env, got, tt.want)
		}
	}
}

func TestAgyIsTheTranscriptModTime(t *testing.T) {
	dir := t.TempDir()
	transcript := writeAgyTranscript(t, dir, "sess-1", "{}\n")
	at := time.Date(2026, 12, 3, 0, 44, 14, 0, time.UTC)
	if err := os.Chtimes(transcript, at, at); err != nil {
		t.Fatal(err)
	}
	last := Agy(dir)
	agy := adapter.Agent{Handle: "herdr:local/sess-1/w1:p1", Kind: "agy", SessionID: "sess-1"}
	if got, ok := last(agy); !ok || !got.Equal(at) {
		t.Fatalf("Agy(agy) = %s, %v; want %s", got, ok, at)
	}
	for name, a := range map[string]adapter.Agent{
		"claude kind":                 {Handle: agy.Handle, Kind: "claude", SessionID: "sess-1"},
		"codex kind":                  {Handle: agy.Handle, Kind: "codex", SessionID: "sess-1"},
		"another machine":             {Handle: "herdr:mac/sess-1/w1:p1", Kind: "agy", SessionID: "sess-1"},
		"no transcript":               {Handle: "herdr:local/sess-2/w1:p1", Kind: "agy", SessionID: "sess-2"},
		"no session":                  {Handle: "herdr:local//w1:p1", Kind: "agy"},
		"a session that is a pattern": {Handle: agy.Handle, Kind: "agy", SessionID: "*"},
		"a session that is a path":    {Handle: agy.Handle, Kind: "agy", SessionID: "../sess-1"},
	} {
		if got, ok := last(a); ok {
			t.Errorf("%s: Agy = %s, want none", name, got)
		}
	}
	if _, ok := Agy("")(agy); ok {
		t.Fatal("Agy(\"\") found a transcript")
	}
}

func TestAgyTranscriptAndReadAgyTurns(t *testing.T) {
	dir := t.TempDir()
	largeText := strings.Repeat("x", 100*1024)
	body := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\n[agentbus m-1 from ops/a -> ops/b · 10:00]\nhello\n</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-hydrogen-high","thinking":"checking","tool_calls":[{"name":"read_file","args":{"Path":"/tmp/x"}},{"name":"run_command","args":{}}]}
{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"file contents"}
{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"notice"}
{"step_index":4,"source":"SYSTEM","type":"EPHEMERAL_MESSAGE","status":"DONE","content":"ephemeral"}
{"step_index":5,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE"}
{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"CANCELED","model":"gemini-4-hydrogen-high","content":"aborted"}
{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-hydrogen-high","thinking":"empty only"}
not-valid-json
{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-hydrogen-high","content":"` + largeText + `"}
{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","model":"gemini-4-hydrogen-high","error":"API Error: 500 Internal Server Error"}
{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","content":"fallback planner error"}
{"step_index":11,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","error":"Login expired · Please run /login"}
{"step_index":12,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","content":"Not logged in"}
`
	transcript := writeAgyTranscript(t, dir, "sess-agy-1", body)
	reader := AgyTranscript(dir)
	turns, ok := reader(adapter.Agent{Handle: "herdr:local/sess-agy-1/w1:p1", Kind: "agy", SessionID: "sess-agy-1"})
	if !ok || len(turns) != 7 {
		t.Fatalf("AgyTranscript = %d turns, ok=%v: %+v", len(turns), ok, turns)
	}
	if turns[0].Role != "user" || !strings.Contains(turns[0].Text, "[agentbus m-1") || turns[0].Source != transcript || turns[0].Line != 1 {
		t.Fatalf("turn[0] = %+v", turns[0])
	}
	if turns[1].Role != "assistant" || turns[1].IsAPIErrorMessage || turns[1].Model != "gemini-4-hydrogen-high" ||
		!strings.Contains(turns[1].Text, "read_file") || !strings.Contains(turns[1].Text, "run_command") || turns[1].Line != 2 {
		t.Fatalf("turn[1] (tool_calls) = %+v", turns[1])
	}
	if turns[2].Role != "assistant" || turns[2].IsAPIErrorMessage || turns[2].Model != "gemini-4-hydrogen-high" ||
		turns[2].Text != largeText || turns[2].Line != 10 {
		t.Fatalf("turn[2] (large content) len=%d, line=%d, model=%q, err=%v", len(turns[2].Text), turns[2].Line, turns[2].Model, turns[2].IsAPIErrorMessage)
	}
	if turns[3].Role != "assistant" || !turns[3].IsAPIErrorMessage || turns[3].Model != "gemini-4-hydrogen-high" ||
		turns[3].Text != "API Error: 500 Internal Server Error" || turns[3].Line != 11 {
		t.Fatalf("turn[3] (planner error) = %+v", turns[3])
	}
	if turns[4].Role != "assistant" || !turns[4].IsAPIErrorMessage ||
		turns[4].Text != "fallback planner error" || turns[4].Line != 12 {
		t.Fatalf("turn[4] (planner error fallback) = %+v", turns[4])
	}
	if turns[5].Role != "assistant" || !turns[5].IsAPIErrorMessage ||
		turns[5].Text != "Login expired · Please run /login" || turns[5].Line != 13 {
		t.Fatalf("turn[5] (ERROR_MESSAGE) = %+v", turns[5])
	}
	if turns[6].Role != "assistant" || !turns[6].IsAPIErrorMessage ||
		turns[6].Text != "Not logged in" || turns[6].Line != 14 {
		t.Fatalf("turn[6] (ERROR_MESSAGE fallback) = %+v", turns[6])
	}

	if _, err := ReadAgyTurns(filepath.Join(dir, "missing.jsonl")); err == nil {
		t.Fatal("ReadAgyTurns on missing file succeeded")
	}
	for name, a := range map[string]adapter.Agent{
		"claude kind":     {Handle: "herdr:local/sess-agy-1/w1:p1", Kind: "claude", SessionID: "sess-agy-1"},
		"codex kind":      {Handle: "herdr:local/sess-agy-1/w1:p1", Kind: "codex", SessionID: "sess-agy-1"},
		"remote handle":   {Handle: "herdr:mac/sess-agy-1/w1:p1", Kind: "agy", SessionID: "sess-agy-1"},
		"missing file":    {Handle: "herdr:local/missing/w1:p1", Kind: "agy", SessionID: "missing"},
		"invalid session": {Handle: "herdr:local/x/w1:p1", Kind: "agy", SessionID: "../sess-agy-1"},
	} {
		if _, ok := reader(a); ok {
			t.Errorf("%s: expected ok=false", name)
		}
	}
}

func TestForEnvAndTranscriptForEnvDispatch(t *testing.T) {
	home := t.TempDir()
	claudeFile := filepath.Join(home, ".claude", "projects", "-src-repo", "c-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(claudeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	claudeBody := `{"type":"user","message":{"role":"user","content":"claude hi"}}
{"type":"assistant","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"claude ok"}]}}
`
	if err := os.WriteFile(claudeFile, []byte(claudeBody), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(claudeFile, claudeAt, claudeAt); err != nil {
		t.Fatal(err)
	}

	agyDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	agyFile := writeAgyTranscript(t, agyDir, "a-1", `{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","content":"agy hi"}
{"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","model":"gemini-4-hydrogen-high","content":"agy ok"}
`)
	agyAt := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	if err := os.Chtimes(agyFile, agyAt, agyAt); err != nil {
		t.Fatal(err)
	}

	env := []string{"HOME=" + home}
	last := ForEnv(env)
	transcript := TranscriptForEnv(env)

	claudeAgent := adapter.Agent{Handle: "herdr:local/c-1/w1:p1", Kind: "claude", SessionID: "c-1"}
	agyAgent := adapter.Agent{Handle: "herdr:local/a-1/w1:p2", Kind: "agy", SessionID: "a-1"}
	codexAgent := adapter.Agent{Handle: "herdr:local/x-1/w1:p3", Kind: "codex", SessionID: "x-1"}

	if got, ok := last(claudeAgent); !ok || !got.Equal(claudeAt) {
		t.Fatalf("ForEnv(claude) = %s, %v; want %s", got, ok, claudeAt)
	}
	if got, ok := last(agyAgent); !ok || !got.Equal(agyAt) {
		t.Fatalf("ForEnv(agy) = %s, %v; want %s", got, ok, agyAt)
	}
	if _, ok := last(codexAgent); ok {
		t.Fatal("ForEnv(codex) = true, want false")
	}

	cTurns, ok := transcript(claudeAgent)
	if !ok || len(cTurns) != 2 || cTurns[1].Text != "claude ok" {
		t.Fatalf("TranscriptForEnv(claude) = %+v, %v", cTurns, ok)
	}
	aTurns, ok := transcript(agyAgent)
	if !ok || len(aTurns) != 2 || aTurns[1].Text != "agy ok" {
		t.Fatalf("TranscriptForEnv(agy) = %+v, %v", aTurns, ok)
	}
	if _, ok := transcript(codexAgent); ok {
		t.Fatal("TranscriptForEnv(codex) = true, want false")
	}
}

func TestCodexRolloutScopesFinalOutputToCompletedTurn(t *testing.T) {
	const id = "01900000-1111-7aaa-8bbb-000000000001"
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "12", "12")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "rollout-2026-12-12T01-02-03-"+id+".jsonl")
	data := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"/work","source":"cli"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"[agentbus m-aaa from tester]\nhello"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"working"}]}}
{"type":"turn_context","payload":{"turn_id":"t1","cwd":"/work"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","completed_at":1765500001}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"different question"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"second reply"}]}}
`
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ag := adapter.Agent{Kind: "codex", SessionID: id, Handle: "herdr:local/" + id + "/w1:p1"}
	write(data)
	read := CodexForEnv([]string{"CODEX_HOME=" + home})
	state, ok := read(ag)
	if !ok || state.Cwd != "/work" || state.TurnID != "t2" || state.Ready {
		t.Fatalf("in-progress state = %+v, %v", state, ok)
	}
	if len(state.Turns) != 2 || state.Turns[0].TurnID != "t1" || state.Turns[1].TurnID != "t2" {
		t.Fatalf("in-progress transcript = %+v", state.Turns)
	}
	write(data + `{"type":"turn_context","payload":{"turn_id":"t2","cwd":"/work"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t2","completed_at":1765500002}}
`)
	state, ok = read(ag)
	if !ok || !state.Ready || len(state.Turns) != 3 || state.Turns[2].Text != "second reply" || state.Turns[2].TurnID != "t2" {
		t.Fatalf("completed state = %+v, %v", state, ok)
	}
	wrong := ag
	wrong.Handle = "herdr:local/01900000-1111-7aaa-8bbb-000000000002/w1:p1"
	if _, ok := read(wrong); ok {
		t.Fatal("accepted a registry session that differs from the pane handle")
	}
	write(data + `{"type":"event_msg","payload":`)
	if _, ok := read(ag); ok {
		t.Fatal("accepted incomplete transcript")
	}
}

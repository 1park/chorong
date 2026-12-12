// Package lastturn reads when an agent last took a turn, for the agent
// kinds that record it. The idle tracker uses it to bound the idle time
// of an agent it has not seen change state. Every read is read-only,
// and a source that cannot be read reports nothing.
package lastturn

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/pkg/hubcall"
)

// sessionID is a session id safe to put in a file pattern.
var sessionID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ClaudeProjectsDir is where Claude Code keeps its session transcripts:
// $CLAUDE_CONFIG_DIR/projects, else ~/.claude/projects. It is "" when
// neither is set in env.
func ClaudeProjectsDir(env []string) string {
	if dir := getenv(env, "CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "projects")
	}
	if home := getenv(env, "HOME"); home != "" {
		return filepath.Join(home, ".claude", "projects")
	}
	return ""
}

// AgyBrainDir is where Antigravity CLI keeps its session brain directories:
// $AGY_BRAIN_DIR, else ~/.gemini/antigravity-cli/brain. It is "" when
// neither is set in env.
func AgyBrainDir(env []string) string {
	if dir := getenv(env, "AGY_BRAIN_DIR"); dir != "" {
		return dir
	}
	if home := getenv(env, "HOME"); home != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	return ""
}

func getenv(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func isLocalSession(a adapter.Agent, kind string) bool {
	if a.Kind != kind || !sessionID.MatchString(a.SessionID) {
		return false
	}
	machine, _, _, err := hubcall.ParseHandle(a.Handle)
	return err == nil && machine == hubcall.LocalMachine
}

// ForEnv returns a LastTurnFunc for all supported local agent kinds
// using transcript directories resolved from env.
func ForEnv(env []string) func(adapter.Agent) (time.Time, bool) {
	claude := Claude(ClaudeProjectsDir(env))
	agy := Agy(AgyBrainDir(env))
	codex := CodexForEnv(env)
	return func(a adapter.Agent) (time.Time, bool) {
		switch a.Kind {
		case "claude":
			return claude(a)
		case "agy":
			return agy(a)
		case "codex":
			state, ok := codex(a)
			return state.At, ok && !state.At.IsZero()
		default:
			return time.Time{}, false
		}
	}
}

// TranscriptForEnv returns a transcript reader for all supported local
// agent kinds using transcript directories resolved from env.
func TranscriptForEnv(env []string) func(adapter.Agent) ([]Turn, bool) {
	claude := ClaudeTranscript(ClaudeProjectsDir(env))
	agy := AgyTranscript(AgyBrainDir(env))
	codex := CodexForEnv(env)
	return func(a adapter.Agent) ([]Turn, bool) {
		switch a.Kind {
		case "claude":
			return claude(a)
		case "agy":
			return agy(a)
		case "codex":
			state, ok := codex(a)
			return state.Turns, ok
		default:
			return nil, false
		}
	}
}

// Claude is the last turn of a Claude Code agent on this machine: the
// modification time of its session transcript,
// <projectsDir>/<encoded cwd>/<session>.jsonl. Any project directory
// matches, since session ids are unique.
func Claude(projectsDir string) func(adapter.Agent) (time.Time, bool) {
	return func(a adapter.Agent) (time.Time, bool) {
		if projectsDir == "" || !isLocalSession(a, "claude") {
			return time.Time{}, false
		}
		matches, err := filepath.Glob(filepath.Join(projectsDir, "*", a.SessionID+".jsonl"))
		if err != nil {
			return time.Time{}, false
		}
		var last time.Time
		for _, path := range matches {
			if info, err := os.Stat(path); err == nil && info.ModTime().After(last) {
				last = info.ModTime()
			}
		}
		return last, !last.IsZero()
	}
}

// Agy is the last turn of an Antigravity CLI agent on this machine: the
// modification time of its session transcript,
// <brainDir>/<session>/.system_generated/logs/transcript.jsonl.
func Agy(brainDir string) func(adapter.Agent) (time.Time, bool) {
	return func(a adapter.Agent) (time.Time, bool) {
		path, ok := agyTranscriptPath(brainDir, a)
		if !ok {
			return time.Time{}, false
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return time.Time{}, false
		}
		return info.ModTime(), !info.ModTime().IsZero()
	}
}

func agyTranscriptPath(brainDir string, a adapter.Agent) (string, bool) {
	if brainDir == "" || !isLocalSession(a, "agy") {
		return "", false
	}
	return filepath.Join(brainDir, a.SessionID, ".system_generated", "logs", "transcript.jsonl"), true
}

// Turn is one user or assistant message in an agent transcript.
type Turn struct {
	TurnID            string
	Role              string
	Text              string
	IsAPIErrorMessage bool
	Model             string
	Source            string
	Line              int
}

// ClaudeTranscript reads the turns of a Claude Code agent on this machine
// from its session transcript JSONL. ok is false when the agent kind has
// no readable transcript or no transcript file is found.
func ClaudeTranscript(projectsDir string) func(adapter.Agent) ([]Turn, bool) {
	return func(a adapter.Agent) ([]Turn, bool) {
		if projectsDir == "" || !isLocalSession(a, "claude") {
			return nil, false
		}
		matches, err := filepath.Glob(filepath.Join(projectsDir, "*", a.SessionID+".jsonl"))
		if err != nil || len(matches) == 0 {
			return nil, false
		}
		var bestPath string
		var bestTime time.Time
		for _, path := range matches {
			if info, err := os.Stat(path); err == nil && (bestPath == "" || info.ModTime().After(bestTime)) {
				bestPath = path
				bestTime = info.ModTime()
			}
		}
		if bestPath == "" {
			return nil, false
		}
		turns, err := ReadClaudeTurns(bestPath)
		if err != nil {
			return nil, false
		}
		return turns, true
	}
}

// AgyTranscript reads the turns of an Antigravity CLI agent on this machine
// from its session transcript JSONL. ok is false when the agent kind has
// no readable transcript or no transcript file is found.
func AgyTranscript(brainDir string) func(adapter.Agent) ([]Turn, bool) {
	return func(a adapter.Agent) ([]Turn, bool) {
		path, ok := agyTranscriptPath(brainDir, a)
		if !ok {
			return nil, false
		}
		turns, err := ReadAgyTurns(path)
		if err != nil {
			return nil, false
		}
		return turns, true
	}
}

type claudeRecord struct {
	Type              string `json:"type"`
	IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
	Model             string `json:"model"`
	Message           struct {
		Role              string          `json:"role"`
		IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
		Model             string          `json:"model"`
		Content           json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ReadClaudeTurns parses user and assistant turns from a Claude Code JSONL
// transcript file, read-only. Malformed lines are skipped.
func ReadClaudeTurns(path string) ([]Turn, error) {
	return scanJSONL(path, parseClaudeTurn)
}

func parseClaudeTurn(line, path string, lineNum int) (Turn, bool) {
	var rec claudeRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return Turn{}, false
	}
	role := rec.Message.Role
	if role == "" {
		role = rec.Type
	}
	if role != "user" && role != "assistant" {
		return Turn{}, false
	}
	text := extractClaudeContent(rec.Message.Content)
	if text == "" {
		return Turn{}, false
	}
	model := rec.Message.Model
	if model == "" {
		model = rec.Model
	}
	return Turn{
		Role:              role,
		Text:              text,
		IsAPIErrorMessage: rec.IsAPIErrorMessage || rec.Message.IsAPIErrorMessage,
		Model:             model,
		Source:            path,
		Line:              lineNum,
	}, true
}

type agyRecord struct {
	Type      string        `json:"type"`
	Source    string        `json:"source"`
	Status    string        `json:"status"`
	Model     string        `json:"model"`
	Content   string        `json:"content"`
	Error     string        `json:"error"`
	ToolCalls []agyToolCall `json:"tool_calls"`
}

type agyToolCall struct {
	Name string `json:"name"`
}

// ReadAgyTurns parses user and assistant turns from an Antigravity CLI JSONL
// transcript file, read-only. Malformed lines and non-turn steps are skipped.
func ReadAgyTurns(path string) ([]Turn, error) {
	return scanJSONL(path, parseAgyTurn)
}

func parseAgyTurn(line, path string, lineNum int) (Turn, bool) {
	var rec agyRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return Turn{}, false
	}
	if rec.Status == "CANCELED" {
		return Turn{}, false
	}
	switch rec.Type {
	case "USER_INPUT":
		if rec.Content == "" {
			return Turn{}, false
		}
		return Turn{
			Role:   "user",
			Text:   rec.Content,
			Source: path,
			Line:   lineNum,
		}, true
	case "PLANNER_RESPONSE":
		if rec.Status == "ERROR" {
			return agyErrorTurn(rec, path, lineNum)
		}
		text := rec.Content
		if text == "" {
			text = formatAgyToolCalls(rec.ToolCalls)
		}
		if text == "" {
			return Turn{}, false
		}
		return Turn{
			Role:   "assistant",
			Text:   text,
			Model:  rec.Model,
			Source: path,
			Line:   lineNum,
		}, true
	case "ERROR_MESSAGE":
		return agyErrorTurn(rec, path, lineNum)
	default:
		return Turn{}, false
	}
}

func agyErrorTurn(rec agyRecord, path string, lineNum int) (Turn, bool) {
	text := firstNonEmpty(rec.Error, rec.Content)
	if text == "" {
		return Turn{}, false
	}
	return Turn{
		Role:              "assistant",
		Text:              text,
		IsAPIErrorMessage: true,
		Model:             rec.Model,
		Source:            path,
		Line:              lineNum,
	}, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func formatAgyToolCalls(calls []agyToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	var names []string
	for _, c := range calls {
		if c.Name != "" {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return "[tool_calls]"
	}
	return "[tool_calls: " + strings.Join(names, ", ") + "]"
}

func scanJSONL(path string, parse func(line, path string, lineNum int) (Turn, bool)) ([]Turn, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	defer f.Close()
	var turns []Turn
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if turn, ok := parse(line, path, lineNum); ok {
			turns = append(turns, turn)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan transcript: %w", err)
	}
	return turns, nil
}

func extractClaudeContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []claudeContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

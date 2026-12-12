package lastturn

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/pkg/hubcall"
)

var codexUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// CodexSessionID reports whether id is an exact Codex session UUID.
func CodexSessionID(id string) bool { return codexUUID.MatchString(id) }

// CodexState describes a local rollout and the last observed turn boundary.
type CodexState struct {
	Home     string
	Cwd      string
	TurnID   string
	At       time.Time
	LocalCLI bool
	Ready    bool
	Turns    []Turn
}

// CodexForEnv reads the uniquely identified local CLI rollout. Archived
// sessions, other machines, and partial or ambiguous rollouts are ignored.
func CodexForEnv(env []string) func(adapter.Agent) (CodexState, bool) {
	home := getenv(env, "CODEX_HOME")
	if home == "" {
		if userHome := getenv(env, "HOME"); userHome != "" {
			home = filepath.Join(userHome, ".codex")
		}
	}
	return func(a adapter.Agent) (CodexState, bool) {
		if !filepath.IsAbs(home) || !isLocalSession(a, "codex") || !CodexSessionID(a.SessionID) {
			return CodexState{}, false
		}
		_, session, _, err := hubcall.ParseHandle(a.Handle)
		if err != nil || session != a.SessionID {
			return CodexState{}, false
		}
		matches, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+a.SessionID+".jsonl"))
		if err != nil || len(matches) != 1 {
			return CodexState{}, false
		}
		state, ok := readCodexRollout(matches[0], a.SessionID)
		state.Home = home
		return state, ok
	}
}

type codexRolloutLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		ID      string          `json:"id"`
		Type    string          `json:"type"`
		Cwd     string          `json:"cwd"`
		Source  json.RawMessage `json:"source"`
		TurnID  string          `json:"turn_id"`
		Role    string          `json:"role"`
		Phase   string          `json:"phase"`
		Status  string          `json:"status"`
		Content json.RawMessage `json:"content"`
	} `json:"payload"`
}

func readCodexRollout(path, id string) (CodexState, bool) {
	f, err := os.Open(path)
	if err != nil {
		return CodexState{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var state CodexState
	var reply Turn
	var open bool
	line := 0
	for sc.Scan() {
		line++
		var row codexRolloutLine
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return CodexState{}, false
		}
		p := row.Payload
		switch {
		case line == 1:
			if row.Type != "session_meta" || p.ID != id || !filepath.IsAbs(p.Cwd) {
				return CodexState{}, false
			}
			state.Cwd = p.Cwd
			state.LocalCLI = string(p.Source) == `"cli"`
		case row.Type == "turn_context" && open && p.TurnID == state.TurnID:
			if !filepath.IsAbs(p.Cwd) {
				return CodexState{}, false
			}
			state.Cwd = p.Cwd
		case row.Type == "event_msg":
			switch p.Type {
			case "task_started":
				state.TurnID, state.At, state.Ready = p.TurnID, row.Timestamp, false
				open = p.TurnID != ""
				reply = Turn{}
			case "task_complete", "turn_aborted":
				if !open || p.TurnID != state.TurnID {
					state.Ready = false
					continue
				}
				open = false
				state.At = row.Timestamp
				state.Ready = p.Type == "task_complete"
				if state.Ready && reply.Text != "" {
					state.Turns = append(state.Turns, reply)
				} else if !state.Ready {
					state.Turns = append(state.Turns, Turn{Role: "terminal", TurnID: state.TurnID, Source: path, Line: line})
				}
			}
		case row.Type == "response_item" && p.Type == "message":
			turn := Turn{Role: p.Role, TurnID: state.TurnID, Source: path, Line: line}
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if len(p.Content) != 0 && json.Unmarshal(p.Content, &parts) != nil {
				return CodexState{}, false
			}
			var text []string
			for _, c := range parts {
				if (p.Role == "user" && c.Type == "input_text") || (p.Role == "assistant" && c.Type == "output_text") {
					text = append(text, c.Text)
				}
			}
			turn.Text = strings.Join(text, "\n")
			switch {
			case p.Role == "user" && !open:
				state.Ready = false
			case p.Role == "user":
				state.Turns = append(state.Turns, turn)
			case open && p.Role == "assistant" && p.Phase == "final_answer" && (p.Status == "" || p.Status == "completed"):
				reply = turn
			}
		}
	}
	if sc.Err() != nil || line == 0 {
		return CodexState{}, false
	}
	return state, true
}

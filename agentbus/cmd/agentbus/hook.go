package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/daemon"
)

// hookTimeout bounds a bypass record. A down bus returns before this on a refused connect.
var hookTimeout = time.Second //nolint:pkgvar // tests assign it

// cmdHook records one Claude Code SendMessage or Antigravity send_message
// call and always exits 0. It never prints a decision, so the tool call
// proceeds. For Claude Code, when the bus maps the target to a bus name,
// stdout carries a hint for the agent. For Antigravity, stdout emits {}.
// Otherwise, and on any daemon error, stdout stays empty (or {} for agy).
func cmdHook(ctx context.Context, args, env []string, stdin io.Reader, stdout, _ io.Writer) int {
	if len(args) != 0 {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0
	}
	h, ok := parseHook(raw)
	if !ok {
		return 0
	}
	if h.agy && !isSendMessageTool(h.toolName) {
		writeAgyEmpty(stdout)
		return 0
	}
	callCtx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	resp, err := dialBus(callCtx, env, daemon.Request{
		Op:      "bypass",
		Name:    h.target,
		Body:    h.body,
		Session: h.session,
	})
	if h.agy {
		writeAgyEmpty(stdout)
		return 0
	}
	if err != nil || !resp.OK || resp.Name == "" {
		return 0
	}
	if out, err := json.Marshal(busHint(resp.Name)); err == nil {
		fmt.Fprintf(stdout, "%s\n", out)
	}
	return 0
}

// busHint is PreToolUse output with additionalContext and no
// permissionDecision, so Claude Code shows the hint and runs the call.
func busHint(name string) map[string]any {
	return map[string]any{
		"hookSpecificOutput": map[string]string{
			"hookEventName":     "PreToolUse",
			"additionalContext": fmt.Sprintf("This recipient is %s on agentbus. Next time use: agentbus send %s \"...\"", name, name),
		},
	}
}

type parsedHook struct {
	agy      bool
	toolName string
	session  string
	target   string
	body     string
}

func isSendMessageTool(name string) bool {
	return name == "send_message" || name == "SendMessage"
}

// parseHook reads the Claude Code or Antigravity hook stdin.
func parseHook(raw []byte) (parsedHook, bool) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return parsedHook{}, false
	}
	if isAgyHookDoc(doc) {
		session, _ := doc["conversationId"].(string)
		toolCall, _ := doc["toolCall"].(map[string]any)
		toolName, _ := toolCall["name"].(string)
		args, _ := toolCall["args"].(map[string]any)
		return parsedHook{
			agy:      true,
			toolName: toolName,
			session:  session,
			target:   firstString(args, "Recipient", "recipient", "to", "target"),
			body:     firstString(args, "Message", "message", "content", "text", "body"),
		}, true
	}
	session, _ := doc["session_id"].(string)
	toolName, _ := doc["tool_name"].(string)
	tool, _ := doc["tool_input"].(map[string]any)
	return parsedHook{
		toolName: toolName,
		session:  session,
		target:   firstString(tool, "to", "recipient", "target"),
		body:     firstString(tool, "message", "content", "text", "body"),
	}, true
}

func firstString(fields map[string]any, keys ...string) string {
	if fields == nil {
		return ""
	}
	for _, key := range keys {
		text, _ := fields[key].(string)
		if strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

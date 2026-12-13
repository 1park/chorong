package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/chorong-sh/chorong/pkg/remotecall"
)

const (
	protocolVersion = 1
	defaultTimeout  = 5 * time.Second
	defaultTail     = 30
	schemeName      = "paseo"
	localMachine    = "local"
)

type (
	runnerFunc   func(ctx context.Context, bin string, args ...string) (remotecall.Result, error)
	lookPathFunc func(file string) (string, error)
)

type deps struct {
	run      runnerFunc
	lookPath lookPathFunc
}

func defaultDeps() deps {
	return deps{
		run:      remotecall.Run,
		lookPath: exec.LookPath,
	}
}

func (d deps) withDefaults() deps {
	if d.run == nil {
		d.run = remotecall.Run
	}
	if d.lookPath == nil {
		d.lookPath = exec.LookPath
	}
	return d
}

type request struct {
	Version int               `json:"version"`
	Op      string            `json:"op"`
	Env     map[string]string `json:"env,omitempty"`
	Handle  string            `json:"handle,omitempty"`
	Text    string            `json:"text,omitempty"`
	MsgID   string            `json:"msg_id,omitempty"` //nolint:tagliatelle // v1 plugin protocol wire format
	Needle  string            `json:"needle,omitempty"`
}

type selftestResponse struct {
	OK           bool     `json:"ok"`
	Error        string   `json:"error,omitempty"`
	Unreachable  bool     `json:"unreachable,omitempty"`
	Capabilities []string `json:"capabilities"`
	EnvPrefixes  []string `json:"env_prefixes"` //nolint:tagliatelle // v1 plugin protocol wire format
	EnvVars      []string `json:"env_vars"`     //nolint:tagliatelle // v1 plugin protocol wire format
}

type inventoryAgent struct {
	Handle    string `json:"handle"`
	PaneID    string `json:"pane_id"`   //nolint:tagliatelle // v1 plugin protocol wire format
	TabID     string `json:"tab_id"`    //nolint:tagliatelle // v1 plugin protocol wire format
	TabLabel  string `json:"tab_label"` //nolint:tagliatelle // v1 plugin protocol wire format
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	SessionID string `json:"session_id"` //nolint:tagliatelle // v1 plugin protocol wire format
	Title     string `json:"title"`
	StateSeq  int64  `json:"state_seq"` //nolint:tagliatelle // v1 plugin protocol wire format
}

type inventoryResponse struct {
	Agents      []inventoryAgent `json:"agents"`
	Warnings    []string         `json:"warnings,omitempty"`
	Unreachable bool             `json:"unreachable,omitempty"`
	Error       string           `json:"error,omitempty"`
}

type identifyResponse struct {
	Handle      string `json:"handle"`
	Unreachable bool   `json:"unreachable,omitempty"`
	Error       string `json:"error,omitempty"`
}

type stateResponse struct {
	State       string `json:"state,omitempty"`
	Unreachable bool   `json:"unreachable,omitempty"`
	Error       string `json:"error,omitempty"`
}

type deliverResponse struct {
	Result      string `json:"result"`
	Unreachable bool   `json:"unreachable,omitempty"`
	Error       string `json:"error,omitempty"`
}

type probeResponse struct {
	Seen        bool   `json:"seen"`
	Recent      string `json:"recent"`
	Composer    string `json:"composer"`
	Unreadable  bool   `json:"unreadable"`
	Unreachable bool   `json:"unreachable,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Paseo 0.21.1 JSON shapes.
type paseoListAgent struct {
	ID          string  `json:"id"`
	ShortID     string  `json:"shortId"`
	Name        string  `json:"name"`
	Provider    string  `json:"provider"`
	Status      string  `json:"status"`
	Cwd         string  `json:"cwd"`
	UpdatedAt   string  `json:"updatedAt"`
	ArchivedAt  *string `json:"archivedAt"`
	WaitingOn   int     `json:"waitingOn"`
	WorkspaceID string  `json:"workspaceId"`
	Background  bool    `json:"background"`
}

type paseoWorkspace struct {
	WorkspaceID string `json:"workspaceId"`
	Project     string `json:"project"`
	Name        string `json:"name"`
	Isolation   string `json:"isolation"`
	Status      string `json:"status"`
	Cwd         string `json:"cwd"`
	Background  bool   `json:"background"`
}

type paseoInspect struct {
	ID                 string            `json:"Id"`
	Name               string            `json:"Name"`
	Provider           string            `json:"Provider"`
	Model              string            `json:"Model"`
	Status             string            `json:"Status"`
	Archived           bool              `json:"Archived"`
	ArchivedAt         *string           `json:"ArchivedAt"`
	Cwd                string            `json:"Cwd"`
	UpdatedAt          string            `json:"UpdatedAt"`
	PendingPermissions []json.RawMessage `json:"PendingPermissions"`
}

type paseoLogs struct {
	AgentID string `json:"agentId"`
	Items   []any  `json:"items"`
}

type paseoErrorEnvelope struct {
	Error *paseoErrorBody `json:"error"`
}

type paseoErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details string `json:"details"`
}

type paseoFailure struct {
	msg         string
	unreachable bool
	notFound    bool
}

type handler struct {
	paseoCandidate string
	home           string
	hostOrder      []string
	hosts          map[string]string
	timeout        time.Duration
	deps           deps
}

func (h *handler) handle(ctx context.Context, req request) (any, error) {
	switch req.Op {
	case "selftest":
		return h.selftest(ctx), nil
	case "identify":
		return h.identify(ctx, req), nil
	case "inventory":
		return h.inventory(ctx), nil
	case "state":
		return h.state(ctx, req), nil
	case "deliver":
		return h.deliver(ctx, req), nil
	case "probe":
		return h.probe(ctx, req), nil
	default:
		return nil, fmt.Errorf("unsupported op %q", req.Op)
	}
}

func (h *handler) resolveBinary() (string, error) {
	bin, err := h.deps.lookPath(h.paseoCandidate)
	if err != nil {
		return "", fmt.Errorf("paseo binary %q not found: %w", h.paseoCandidate, err)
	}
	return bin, nil
}

func (h *handler) targetArgs(machine string) ([]string, error) {
	if machine == localMachine {
		if h.home != "" {
			return []string{"--home", h.home}, nil
		}
		return nil, nil
	}
	endpoint, ok := h.hosts[machine]
	if !ok {
		return nil, fmt.Errorf("unknown paseo host %q", machine)
	}
	return []string{"--host", endpoint}, nil
}

func (h *handler) runPaseo(ctx context.Context, bin string, args ...string) (string, *paseoFailure) {
	callCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	res, err := h.deps.run(callCtx, bin, args...)
	if err != nil {
		return "", &paseoFailure{msg: err.Error()}
	}
	if res.TimedOut || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return "", &paseoFailure{
			msg:         fmt.Sprintf("paseo timed out after %s", h.timeout),
			unreachable: true,
		}
	}
	if ctx.Err() != nil {
		return "", &paseoFailure{msg: ctx.Err().Error()}
	}

	if failure := parsePaseoError(res); failure != nil {
		return "", failure
	}
	if res.Code != 0 {
		msg := firstNonEmpty(cleanStderr(res.Stderr), strings.TrimSpace(res.Stdout), fmt.Sprintf("paseo exited %d", res.Code))
		return "", &paseoFailure{
			msg:         msg,
			unreachable: isUnreachableMessage(msg),
			notFound:    isNotFoundMessage(msg),
		}
	}
	return res.Stdout, nil
}

func parsePaseoError(res remotecall.Result) *paseoFailure {
	for _, raw := range []string{res.Stdout, res.Stderr} {
		trimmed := strings.TrimSpace(raw)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var env paseoErrorEnvelope
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil || env.Error == nil {
			continue
		}
		code := strings.TrimSpace(env.Error.Code)
		msg := firstNonEmpty(env.Error.Message, code, "paseo command failed")
		if code == "" && env.Error.Message == "" {
			continue
		}
		notFound := code == "AGENT_NOT_FOUND" || isNotFoundMessage(msg)
		unreachable := !notFound && (isUnreachableCode(code) || isUnreachableMessage(msg))
		return &paseoFailure{
			msg:         msg,
			unreachable: unreachable,
			notFound:    notFound,
		}
	}
	return nil
}

func isUnreachableCode(code string) bool {
	switch code {
	case "DAEMON_NOT_RUNNING",
		"DAEMON_UNREACHABLE",
		"DAEMON_STATE_READ_FAILED",
		"CONNECTION_FAILED",
		"CONNECT_FAILED",
		"HOST_UNREACHABLE",
		"SSH_FAILED",
		"ECONNREFUSED",
		"ETIMEDOUT",
		"EHOSTUNREACH",
		"ENETUNREACH":
		return true
	default:
		return false
	}
}

func isUnreachableMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, pat := range []string{
		"cannot connect to daemon",
		"daemon is not running",
		"econnrefused",
		"ehostunreach",
		"enetunreach",
		"etimedout",
		"connection refused",
		"connection reset",
		"connection closed",
		"could not resolve hostname",
		"host unreachable",
		"timed out",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func isNotFoundMessage(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "agent not found")
}

func cleanStderr(s string) string {
	var kept []string
	for line := range strings.SplitSeq(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, ":ERROR:electron/") {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, "\n")
}

func (h *handler) selftest(ctx context.Context) selftestResponse {
	resp := selftestResponse{
		Capabilities: []string{"probe"},
		EnvPrefixes:  []string{"PASEO_"},
		EnvVars:      []string{},
	}
	bin, err := h.resolveBinary()
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	tArgs, err := h.targetArgs(localMachine)
	if err != nil {
		resp.Error = err.Error()
		return resp
	}
	args := append([]string{"ls", "--json"}, tArgs...)
	out, failure := h.runPaseo(ctx, bin, args...)
	if failure != nil {
		resp.Error = failure.msg
		return resp
	}
	var agents []paseoListAgent
	if err := json.Unmarshal([]byte(out), &agents); err != nil {
		resp.Error = fmt.Sprintf("parse paseo ls output: %v", err)
		return resp
	}
	resp.OK = true
	return resp
}

func (h *handler) identify(ctx context.Context, req request) identifyResponse {
	id := strings.TrimSpace(req.Env["PASEO_AGENT_ID"])
	if id == "" {
		return identifyResponse{Handle: ""}
	}
	bin, err := h.resolveBinary()
	if err != nil {
		return identifyResponse{Error: err.Error()}
	}
	inspected, failure := h.inspectAgent(ctx, bin, localMachine, id)
	if failure != nil {
		if failure.unreachable {
			return identifyResponse{Unreachable: true, Error: failure.msg}
		}
		return identifyResponse{Error: failure.msg}
	}
	if inspected.Archived || (inspected.ArchivedAt != nil && strings.TrimSpace(*inspected.ArchivedAt) != "") {
		return identifyResponse{Error: fmt.Sprintf("paseo agent %s is archived", id)}
	}
	resolvedID := firstNonEmpty(inspected.ID, id)
	return identifyResponse{Handle: formatHandle(localMachine, resolvedID)}
}

func (h *handler) inventory(ctx context.Context) inventoryResponse {
	bin, err := h.resolveBinary()
	if err != nil {
		return inventoryResponse{Error: err.Error()}
	}

	localAgents, localWarnings, failure := h.inventoryMachine(ctx, bin, localMachine)
	if failure != nil {
		if failure.unreachable {
			return inventoryResponse{Unreachable: true, Error: failure.msg}
		}
		return inventoryResponse{Error: failure.msg}
	}

	allAgents := make([]inventoryAgent, 0, len(localAgents))
	allAgents = append(allAgents, localAgents...)
	warnings := append([]string(nil), localWarnings...)

	for _, machine := range h.hostOrder {
		agents, mWarnings, mFailure := h.inventoryMachine(ctx, bin, machine)
		if mFailure != nil {
			if mFailure.unreachable {
				warnings = append(warnings, fmt.Sprintf("machine %s unreachable: %s", machine, mFailure.msg))
			} else {
				warnings = append(warnings, fmt.Sprintf("machine %s: %s", machine, mFailure.msg))
			}
			continue
		}
		allAgents = append(allAgents, agents...)
		warnings = append(warnings, mWarnings...)
	}

	return inventoryResponse{
		Agents:   allAgents,
		Warnings: warnings,
	}
}

func (h *handler) inventoryMachine(ctx context.Context, bin, machine string) ([]inventoryAgent, []string, *paseoFailure) {
	tArgs, err := h.targetArgs(machine)
	if err != nil {
		return nil, nil, &paseoFailure{msg: err.Error()}
	}
	lsArgs := append([]string{"ls", "--json"}, tArgs...)
	lsOut, failure := h.runPaseo(ctx, bin, lsArgs...)
	if failure != nil {
		return nil, nil, failure
	}
	var rawAgents []paseoListAgent
	if err := json.Unmarshal([]byte(lsOut), &rawAgents); err != nil {
		return nil, nil, &paseoFailure{msg: fmt.Sprintf("parse paseo ls output: %v", err)}
	}

	wksLabels := map[string]string{}
	var warnings []string
	wksArgs := append([]string{"workspace", "ls", "--json"}, tArgs...)
	if wksOut, wksFailure := h.runPaseo(ctx, bin, wksArgs...); wksFailure == nil {
		var workspaces []paseoWorkspace
		if err := json.Unmarshal([]byte(wksOut), &workspaces); err == nil {
			for _, w := range workspaces {
				wksLabels[w.WorkspaceID] = formatWorkspaceLabel(w)
			}
		} else {
			warnings = append(warnings, fmt.Sprintf("machine %s workspace ls parse failed: %v", machine, err))
		}
	} else {
		warnings = append(warnings, fmt.Sprintf("machine %s workspace ls: %s", machine, wksFailure.msg))
	}

	out := make([]inventoryAgent, 0, len(rawAgents))
	for _, a := range rawAgents {
		if a.ArchivedAt != nil && strings.TrimSpace(*a.ArchivedAt) != "" {
			continue
		}
		if a.ID == "" {
			continue
		}
		tabLabel := wksLabels[a.WorkspaceID]
		if tabLabel == "" {
			tabLabel = a.WorkspaceID
		}
		kind, _, _ := strings.Cut(a.Provider, "/")
		out = append(out, inventoryAgent{
			Handle:    formatHandle(machine, a.ID),
			PaneID:    a.ID,
			TabID:     a.WorkspaceID,
			TabLabel:  tabLabel,
			Kind:      kind,
			Status:    mapListStatus(a.Status, a.WaitingOn),
			SessionID: a.ID,
			Title:     a.Name,
		})
	}
	return out, warnings, nil
}

func formatWorkspaceLabel(w paseoWorkspace) string {
	project := strings.TrimSpace(w.Project)
	name := strings.TrimSpace(w.Name)
	switch {
	case project != "" && name != "":
		return project + "/" + name
	case name != "":
		return name
	case project != "":
		return project
	default:
		return w.WorkspaceID
	}
}

func mapListStatus(status string, waitingOn int) string {
	if waitingOn > 0 {
		return "blocked"
	}
	switch status {
	case "running":
		return "working"
	case "idle":
		return "idle"
	default:
		return "unknown"
	}
}

func (h *handler) state(ctx context.Context, req request) stateResponse {
	machine, id, err := parseHandle(req.Handle)
	if err != nil {
		return stateResponse{Error: err.Error()}
	}
	bin, err := h.resolveBinary()
	if err != nil {
		return stateResponse{Error: err.Error()}
	}
	inspected, failure := h.inspectAgent(ctx, bin, machine, id)
	if failure != nil {
		if failure.notFound {
			return stateResponse{State: "gone"}
		}
		if failure.unreachable {
			return stateResponse{Unreachable: true, Error: failure.msg}
		}
		return stateResponse{Error: failure.msg}
	}
	if inspected.Archived || (inspected.ArchivedAt != nil && strings.TrimSpace(*inspected.ArchivedAt) != "") {
		return stateResponse{State: "gone"}
	}
	if len(inspected.PendingPermissions) > 0 {
		return stateResponse{State: "blocked"}
	}
	switch inspected.Status {
	case "running":
		return stateResponse{State: "working"}
	case "idle":
		return stateResponse{State: "idle"}
	default:
		return stateResponse{State: "unknown"}
	}
}

func (h *handler) deliver(ctx context.Context, req request) deliverResponse {
	machine, id, err := parseHandle(req.Handle)
	if err != nil {
		return deliverResponse{Result: "failed", Error: err.Error()}
	}
	bin, err := h.resolveBinary()
	if err != nil {
		return deliverResponse{Result: "failed", Error: err.Error()}
	}

	inspected, failure := h.inspectAgent(ctx, bin, machine, id)
	if failure != nil {
		if failure.unreachable {
			return deliverResponse{Result: "failed", Unreachable: true, Error: failure.msg}
		}
		return deliverResponse{Result: "failed", Error: failure.msg}
	}
	if inspected.Archived || (inspected.ArchivedAt != nil && strings.TrimSpace(*inspected.ArchivedAt) != "") {
		return deliverResponse{Result: "failed", Error: fmt.Sprintf("paseo agent %s is archived", id)}
	}
	if len(inspected.PendingPermissions) > 0 {
		return deliverResponse{Result: "refused-retryable", Error: "paseo agent has pending permissions"}
	}

	tArgs, err := h.targetArgs(machine)
	if err != nil {
		return deliverResponse{Result: "failed", Error: err.Error()}
	}

	tmpFile, err := os.CreateTemp("", "agentbus-paseo-prompt-*.txt")
	if err != nil {
		return deliverResponse{Result: "failed", Error: fmt.Sprintf("create prompt file: %v", err)}
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmpFile.WriteString(req.Text); err != nil {
		_ = tmpFile.Close()
		return deliverResponse{Result: "failed", Error: fmt.Sprintf("write prompt file: %v", err)}
	}
	if err := tmpFile.Close(); err != nil {
		return deliverResponse{Result: "failed", Error: fmt.Sprintf("close prompt file: %v", err)}
	}

	args := []string{"send", "--behavior", "queue", "--no-wait", "--json", id, "--prompt-file", tmpPath}
	args = append(args, tArgs...)
	if _, sendFailure := h.runPaseo(ctx, bin, args...); sendFailure != nil {
		if sendFailure.unreachable {
			return deliverResponse{Result: "failed", Unreachable: true, Error: sendFailure.msg}
		}
		return deliverResponse{Result: "failed", Error: sendFailure.msg}
	}
	return deliverResponse{Result: "accepted"}
}

func (h *handler) probe(ctx context.Context, req request) probeResponse {
	machine, id, err := parseHandle(req.Handle)
	if err != nil {
		return probeResponse{Unreadable: true, Error: err.Error()}
	}
	bin, err := h.resolveBinary()
	if err != nil {
		return probeResponse{Unreadable: true, Error: err.Error()}
	}
	tArgs, err := h.targetArgs(machine)
	if err != nil {
		return probeResponse{Unreadable: true, Error: err.Error()}
	}

	args := []string{"logs", id, "--tail", strconv.Itoa(defaultTail), "--json"}
	args = append(args, tArgs...)
	out, failure := h.runPaseo(ctx, bin, args...)
	if failure != nil {
		if failure.unreachable {
			return probeResponse{Unreadable: true, Unreachable: true, Error: failure.msg}
		}
		return probeResponse{Unreadable: true, Error: failure.msg}
	}

	var parsed paseoLogs
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		return probeResponse{Unreadable: true, Error: fmt.Sprintf("parse paseo logs output: %v", err)}
	}
	if match, ok := findNeedleInItems(parsed.Items, req.Needle); ok {
		return probeResponse{
			Seen:       true,
			Recent:     match,
			Composer:   "",
			Unreadable: false,
		}
	}
	return probeResponse{
		Seen:       false,
		Recent:     "",
		Composer:   "",
		Unreadable: false,
	}
}

func (h *handler) inspectAgent(ctx context.Context, bin, machine, id string) (paseoInspect, *paseoFailure) {
	tArgs, err := h.targetArgs(machine)
	if err != nil {
		return paseoInspect{}, &paseoFailure{msg: err.Error()}
	}
	args := []string{"inspect", id, "--json"}
	args = append(args, tArgs...)
	out, failure := h.runPaseo(ctx, bin, args...)
	if failure != nil {
		return paseoInspect{}, failure
	}
	var inspected paseoInspect
	if err := json.Unmarshal([]byte(out), &inspected); err != nil {
		return paseoInspect{}, &paseoFailure{msg: fmt.Sprintf("parse paseo inspect output: %v", err)}
	}
	return inspected, nil
}

func parseHandle(handle string) (machine, id string, err error) {
	scheme, rest, ok := strings.Cut(handle, ":")
	if !ok || scheme != schemeName || rest == "" {
		return "", "", fmt.Errorf("invalid paseo handle %q", handle)
	}
	machine, id, ok = strings.Cut(rest, "/")
	if !ok || machine == "" || id == "" || strings.Contains(id, "/") {
		return "", "", fmt.Errorf("invalid paseo handle %q: expected paseo:<machine>/<id>", handle)
	}
	return machine, id, nil
}

func formatHandle(machine, id string) string {
	return schemeName + ":" + machine + "/" + id
}

func findNeedleInItems(items []any, needle string) (string, bool) {
	if needle == "" {
		return "", false
	}
	for _, item := range items {
		if match, ok := findNeedleInValue(item, needle); ok {
			return match, true
		}
	}
	return "", false
}

func findNeedleInValue(v any, needle string) (string, bool) {
	switch x := v.(type) {
	case string:
		if hasNeedle(x, needle) {
			return x, true
		}
	case []any:
		for _, elem := range x {
			if match, ok := findNeedleInValue(elem, needle); ok {
				return match, true
			}
		}
	case map[string]any:
		for _, val := range x {
			if match, ok := findNeedleInValue(val, needle); ok {
				return match, true
			}
		}
	}
	return "", false
}

// hasNeedle checks whether text contains needle, enforcing envelope boundary
// rules for "[agentbus <id>" prefixes so "[agentbus m-1" does not match
// "[agentbus m-10".
func hasNeedle(text, needle string) bool {
	if needle == "" || text == "" {
		return false
	}
	enforceBoundary := strings.HasPrefix(needle, "[agentbus ") &&
		!strings.HasSuffix(needle, " ") &&
		!strings.HasSuffix(needle, "]")
	rest := text
	for {
		i := strings.Index(rest, needle)
		if i < 0 {
			return false
		}
		if !enforceBoundary {
			return true
		}
		after := i + len(needle)
		if after >= len(rest) {
			return true
		}
		switch rest[after] {
		case ' ', ']', '\n', '\r':
			return true
		}
		rest = rest[after:]
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

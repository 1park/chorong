// Package plugin implements the agentbus v1 executable JSON-over-stdio
// transport plugin adapter.
package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/pkg/hubcall"
	"github.com/chorong-sh/chorong/pkg/remotecall"
)

const (
	// ProtocolVersion is the JSON-over-stdio transport plugin protocol version.
	ProtocolVersion = 1

	// DefaultTimeout bounds each transport plugin invocation when Timeout is zero.
	DefaultTimeout = 10 * time.Second

	asHandleEnv    = "AGENTBUS_AS_HANDLE"
	maxStdoutBytes = 4 << 20
	maxStderrBytes = 64 << 10
)

// Adapter talks to an executable transport plugin over JSON-on-stdin/stdout.
// Each operation spawns Argv[0] with Argv[1:] directly (never via a shell),
// writes one JSON object to stdin, closes stdin, and reads one JSON object from
// stdout within Timeout.
type Adapter struct {
	Scheme  string
	Argv    []string
	Timeout time.Duration
	Env     []string

	mu          sync.Mutex
	tested      bool
	caps        map[string]bool
	envPrefixes []string
	envVars     []string
}

// Name returns the configured transport scheme name.
func (a *Adapter) Name() string {
	return a.Scheme
}

// SupportsCapability reports whether cap was advertised by the latest SelfTest.
func (a *Adapter) SupportsCapability(cap string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.caps[cap]
}

type selftestRequest struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
}

type selftestResponse struct {
	OK           bool     `json:"ok"`
	Error        string   `json:"error"`
	Unreachable  bool     `json:"unreachable"`
	Capabilities []string `json:"capabilities"`
	EnvPrefixes  []string `json:"env_prefixes"` //nolint:tagliatelle // v1 plugin protocol wire format
	EnvVars      []string `json:"env_vars"`     //nolint:tagliatelle // v1 plugin protocol wire format
}

// SelfTest invokes op="selftest" and records advertised capabilities and env
// filters.
func (a *Adapter) SelfTest(ctx context.Context) error {
	var resp selftestResponse
	if err := a.call(ctx, selftestRequest{Version: ProtocolVersion, Op: "selftest"}, &resp); err != nil {
		return err
	}
	if resp.Unreachable {
		return &remotecall.UnreachableError{
			Machine: hubcall.LocalMachine,
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if !resp.OK {
		return errors.New(firstNonEmpty(resp.Error, "plugin self-test failed"))
	}
	caps := make(map[string]bool, len(resp.Capabilities))
	for _, c := range resp.Capabilities {
		if c != "" {
			caps[c] = true
		}
	}
	a.mu.Lock()
	a.tested = true
	a.caps = caps
	a.envPrefixes = slices.Clone(resp.EnvPrefixes)
	a.envVars = slices.Clone(resp.EnvVars)
	a.mu.Unlock()
	return nil
}

func (a *Adapter) ensureSelfTest(ctx context.Context) error {
	a.mu.Lock()
	tested := a.tested
	a.mu.Unlock()
	if tested {
		return nil
	}
	return a.SelfTest(ctx)
}

type inventoryRequest struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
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
	Warnings    []string         `json:"warnings"`
	Unreachable bool             `json:"unreachable"`
	Error       string           `json:"error"`
}

// Inventory invokes op="inventory" and returns discovered agents and any
// partial InventoryWarning lines.
func (a *Adapter) Inventory(ctx context.Context) ([]adapter.Agent, error) {
	var resp inventoryResponse
	if err := a.call(ctx, inventoryRequest{Version: ProtocolVersion, Op: "inventory"}, &resp); err != nil {
		return nil, err
	}
	if resp.Unreachable {
		return nil, &remotecall.UnreachableError{
			Machine: hubcall.LocalMachine,
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return nil, errors.New(strings.TrimSpace(resp.Error))
	}
	out := make([]adapter.Agent, 0, len(resp.Agents))
	for _, item := range resp.Agents {
		out = append(out, adapter.Agent{
			Handle:    item.Handle,
			PaneID:    item.PaneID,
			TabID:     item.TabID,
			TabLabel:  item.TabLabel,
			Kind:      item.Kind,
			Status:    item.Status,
			SessionID: item.SessionID,
			Title:     item.Title,
			StateSeq:  item.StateSeq,
		})
	}
	if len(resp.Warnings) > 0 {
		return out, &adapter.InventoryWarning{Lines: resp.Warnings}
	}
	return out, nil
}

type identifyRequest struct {
	Version int               `json:"version"`
	Op      string            `json:"op"`
	Env     map[string]string `json:"env"`
}

type identifyResponse struct {
	Handle      string `json:"handle"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// Identify resolves the caller's handle. Forwarded hub callers and SSH-trusted
// AGENTBUS_AS_HANDLE callers are validated in Go before invoking the plugin;
// local callers pass only env variables matching selftest's env_prefixes and
// env_vars.
func (a *Adapter) Identify(ctx context.Context, env []string) (string, error) {
	if caller, ok := adapter.ForwardedCaller(ctx); ok {
		return caller, nil
	}
	if raw := envValue(env, asHandleEnv); raw != "" {
		return hubcall.TrustedCaller(env, asHandleEnv) //nolint:wrapcheck // the shared trust rule names the variable
	}
	if err := a.ensureSelfTest(ctx); err != nil {
		return "", err
	}
	a.mu.Lock()
	prefixes := slices.Clone(a.envPrefixes)
	vars := slices.Clone(a.envVars)
	a.mu.Unlock()

	filtered := filterCallerEnv(env, prefixes, vars)
	var resp identifyResponse
	if err := a.call(ctx, identifyRequest{Version: ProtocolVersion, Op: "identify", Env: filtered}, &resp); err != nil {
		return "", err
	}
	if resp.Unreachable {
		return "", &remotecall.UnreachableError{
			Machine: hubcall.LocalMachine,
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return "", errors.New(strings.TrimSpace(resp.Error))
	}
	if resp.Handle == "" {
		return "", nil
	}
	scheme, ok := adapter.Scheme(resp.Handle)
	if !ok || scheme != a.Scheme {
		return "", fmt.Errorf("plugin %s identify: invalid handle %q for scheme %s", a.Scheme, resp.Handle, a.Scheme)
	}
	return resp.Handle, nil
}

func filterCallerEnv(env, prefixes, vars []string) map[string]string {
	out := map[string]string{}
	for _, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		if key == asHandleEnv || key == "SSH_CONNECTION" {
			continue
		}
		if slices.Contains(vars, key) || hasAnyPrefix(key, prefixes) {
			out[key] = val
		}
	}
	return out
}

func hasAnyPrefix(key string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

type handleRequest struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
	Handle  string `json:"handle"`
}

type stateResponse struct {
	State       string `json:"state"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// State queries the normalized state of handle.
func (a *Adapter) State(ctx context.Context, handle string) (adapter.State, error) {
	if err := a.checkHandle(handle); err != nil {
		return adapter.StateUnknown, err
	}
	var resp stateResponse
	if err := a.call(ctx, handleRequest{Version: ProtocolVersion, Op: "state", Handle: handle}, &resp); err != nil {
		return adapter.StateUnknown, err
	}
	if resp.Unreachable {
		return adapter.StateUnknown, &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return adapter.StateUnknown, errors.New(strings.TrimSpace(resp.Error))
	}
	switch adapter.State(resp.State) {
	case adapter.StateIdle, adapter.StateWorking, adapter.StateBlocked,
		adapter.StateDone, adapter.StateNoAgent, adapter.StateUnknown, adapter.StateGone:
		return adapter.State(resp.State), nil
	default:
		return adapter.StateUnknown, fmt.Errorf("plugin %s: unrecognized state %q", a.Scheme, resp.State)
	}
}

type composerEmptyResponse struct {
	Empty       bool   `json:"empty"`
	Reason      string `json:"reason"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// ComposerEmpty checks whether handle's input box is empty when the plugin
// advertises "composer_empty"; otherwise it returns (true, "", nil) without
// invoking the plugin.
func (a *Adapter) ComposerEmpty(ctx context.Context, handle string) (bool, string, error) {
	if err := a.checkHandle(handle); err != nil {
		return false, adapter.HoldDraftUnknown, err
	}
	if err := a.ensureSelfTest(ctx); err != nil {
		return false, adapter.HoldDraftUnknown, err
	}
	if !a.SupportsCapability("composer_empty") {
		return true, "", nil
	}
	var resp composerEmptyResponse
	if err := a.call(ctx, handleRequest{Version: ProtocolVersion, Op: "composer_empty", Handle: handle}, &resp); err != nil {
		return false, adapter.HoldDraftUnknown, err
	}
	if resp.Unreachable {
		return false, "", &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return false, adapter.HoldDraftUnknown, errors.New(strings.TrimSpace(resp.Error))
	}
	return resp.Empty, resp.Reason, nil
}

type deliverRequest struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
	Handle  string `json:"handle"`
	Text    string `json:"text"`
	MsgID   string `json:"msg_id"` //nolint:tagliatelle // v1 plugin protocol wire format
}

type deliverResponse struct {
	Result      string `json:"result"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// Deliver sends text to handle via op="deliver".
func (a *Adapter) Deliver(ctx context.Context, handle, text string) (adapter.Result, error) {
	if err := a.checkHandle(handle); err != nil {
		return adapter.ResultFailed, err
	}
	msgID := adapter.MessageID(ctx)
	if msgID == "" {
		msgID = parseEnvelopeMsgID(text)
	}
	var resp deliverResponse
	req := deliverRequest{
		Version: ProtocolVersion,
		Op:      "deliver",
		Handle:  handle,
		Text:    text,
		MsgID:   msgID,
	}
	if err := a.call(ctx, req, &resp); err != nil {
		return adapter.ResultFailed, err
	}
	if resp.Unreachable {
		return adapter.ResultFailed, &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	switch adapter.Result(resp.Result) {
	case adapter.ResultAccepted:
		return adapter.ResultAccepted, nil
	case adapter.ResultRefusedRetryable:
		return adapter.ResultRefusedRetryable, nil
	case adapter.ResultFailed:
		return adapter.ResultFailed, fmt.Errorf("plugin %s deliver: %s", a.Scheme, firstNonEmpty(resp.Error, "delivery failed"))
	default:
		return adapter.ResultFailed, fmt.Errorf("plugin %s: unrecognized deliver result %q", a.Scheme, resp.Result)
	}
}

type probeRequest struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
	Handle  string `json:"handle"`
	Needle  string `json:"needle"`
}

type probeResponse struct {
	Seen        bool   `json:"seen"`
	Recent      string `json:"recent"`
	Composer    string `json:"composer"`
	Unreadable  bool   `json:"unreadable"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// Probe implements adapter.PasteConfirmer when the plugin advertises "probe".
func (a *Adapter) Probe(ctx context.Context, handle, needle string) (recent, composer string, unreadable bool, err error) {
	if err := a.checkHandle(handle); err != nil {
		return "", "", true, err
	}
	if err := a.ensureSelfTest(ctx); err != nil {
		return "", "", true, err
	}
	if !a.SupportsCapability("probe") {
		return "", "", true, fmt.Errorf("plugin %s: capability %q not advertised", a.Scheme, "probe")
	}
	var resp probeResponse
	req := probeRequest{
		Version: ProtocolVersion,
		Op:      "probe",
		Handle:  handle,
		Needle:  needle,
	}
	if err := a.call(ctx, req, &resp); err != nil {
		return "", "", true, err
	}
	if resp.Unreachable {
		return "", "", true, &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return "", "", true, errors.New(strings.TrimSpace(resp.Error))
	}
	recent = resp.Recent
	if resp.Seen && needle != "" && !strings.Contains(recent, needle) {
		if recent == "" {
			recent = needle
		} else {
			recent += "\n" + needle
		}
	}
	return recent, resp.Composer, resp.Unreadable, nil
}

type submitResponse struct {
	OK          bool   `json:"ok"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// Submit implements adapter.PasteConfirmer when the plugin advertises "submit".
func (a *Adapter) Submit(ctx context.Context, handle string) error {
	if err := a.checkHandle(handle); err != nil {
		return err
	}
	if err := a.ensureSelfTest(ctx); err != nil {
		return err
	}
	if !a.SupportsCapability("submit") {
		return fmt.Errorf("plugin %s: capability %q not advertised", a.Scheme, "submit")
	}
	var resp submitResponse
	if err := a.call(ctx, handleRequest{Version: ProtocolVersion, Op: "submit", Handle: handle}, &resp); err != nil {
		return err
	}
	if resp.Unreachable {
		return &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if !resp.OK {
		return fmt.Errorf("plugin %s submit: %s", a.Scheme, firstNonEmpty(resp.Error, "submit failed"))
	}
	return nil
}

type readScreenResponse struct {
	Screen      string `json:"screen"`
	Unreachable bool   `json:"unreachable"`
	Error       string `json:"error"`
}

// ReadScreen implements adapter.ScreenReader when the plugin advertises
// "read_screen".
func (a *Adapter) ReadScreen(ctx context.Context, handle string) (string, error) {
	if err := a.checkHandle(handle); err != nil {
		return "", err
	}
	if err := a.ensureSelfTest(ctx); err != nil {
		return "", err
	}
	if !a.SupportsCapability("read_screen") {
		return "", fmt.Errorf("plugin %s: capability %q not advertised", a.Scheme, "read_screen")
	}
	var resp readScreenResponse
	if err := a.call(ctx, handleRequest{Version: ProtocolVersion, Op: "read_screen", Handle: handle}, &resp); err != nil {
		return "", err
	}
	if resp.Unreachable {
		return "", &remotecall.UnreachableError{
			Machine: handleMachine(handle),
			Cause:   firstNonEmpty(resp.Error, "transport unreachable"),
		}
	}
	if strings.TrimSpace(resp.Error) != "" {
		return "", errors.New(strings.TrimSpace(resp.Error))
	}
	return resp.Screen, nil
}

func (a *Adapter) checkHandle(handle string) error {
	scheme, ok := adapter.Scheme(handle)
	if !ok || scheme != a.Scheme {
		return fmt.Errorf("handle %q is not a %s handle", handle, a.Scheme)
	}
	return nil
}

func (a *Adapter) timeout() time.Duration {
	if a.Timeout > 0 {
		return a.Timeout
	}
	return DefaultTimeout
}

func (a *Adapter) call(ctx context.Context, req, resp any) error {
	if len(a.Argv) == 0 || strings.TrimSpace(a.Argv[0]) == "" {
		return fmt.Errorf("plugin %s: command argv is empty", a.Scheme)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var stdinBuf bytes.Buffer
	enc := json.NewEncoder(&stdinBuf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return fmt.Errorf("plugin %s encode request: %w", a.Scheme, err)
	}
	timeout := a.timeout()
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout := &limitedBuffer{limit: maxStdoutBytes}
	stderr := &limitedBuffer{limit: maxStderrBytes}
	res, err := remotecall.RunIOEnv(callCtx, a.Env, &stdinBuf, stdout, stderr, a.Argv[0], a.Argv[1:]...)
	if err != nil {
		return fmt.Errorf("plugin %s: %w", a.Scheme, err)
	}
	if res.TimedOut || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("plugin %s timed out after %s%s", a.Scheme, timeout, stderrSuffix(stderr.String()))
	}
	if ctx.Err() != nil {
		return fmt.Errorf("plugin %s: %w", a.Scheme, ctx.Err())
	}
	if res.Code != 0 {
		return fmt.Errorf("plugin %s exited %d%s", a.Scheme, res.Code, stderrSuffix(firstNonEmpty(stderr.String(), stdout.String())))
	}
	if stdout.overflow {
		return fmt.Errorf("plugin %s stdout exceeded %d bytes", a.Scheme, maxStdoutBytes)
	}
	if err := json.Unmarshal(stdout.Bytes(), resp); err != nil {
		return fmt.Errorf("plugin %s invalid JSON: %w", a.Scheme, err)
	}
	return nil
}

type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if remain > 0 {
		n := min(len(p), remain)
		_, _ = b.buf.Write(p[:n])
	}
	if len(p) > remain {
		b.overflow = true
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *limitedBuffer) String() string {
	s := b.buf.String()
	if b.overflow {
		return s + " (truncated)"
	}
	return s
}

func stderrSuffix(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return ": " + s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func handleMachine(handle string) string {
	_, rest, ok := strings.Cut(handle, ":")
	if !ok {
		return hubcall.LocalMachine
	}
	machine, _, _ := strings.Cut(rest, "/")
	if machine == "" {
		return hubcall.LocalMachine
	}
	return machine
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}
	return ""
}

func parseEnvelopeMsgID(text string) string {
	const prefix = "[agentbus "
	if !strings.HasPrefix(text, prefix) {
		return ""
	}
	rest := text[len(prefix):]
	end := strings.IndexAny(rest, " ]\r\n")
	if end <= 0 {
		return ""
	}
	return rest[:end]
}

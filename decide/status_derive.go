package decide

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/renameio/v2"
)

// BusAgent is one agent entry reported by an agent-messaging backend.
type BusAgent struct {
	Name        string
	Description string
	Liveness    string
	Handle      string
	LastSeen    time.Time
}

// BusRecipientsFromAgents converts BusAgent entries into BusRecipient values
// for NameResolver.
func BusRecipientsFromAgents(agents []BusAgent) []BusRecipient {
	out := make([]BusRecipient, 0, len(agents))
	for _, a := range agents {
		if name := strings.TrimSpace(a.Name); name != "" {
			out = append(out, BusRecipient{Name: name, Handle: strings.TrimSpace(a.Handle)})
		}
	}
	return out
}

type agentbusListEntry struct {
	Name        string `json:"name"`
	When        string `json:"when"`
	Liveness    string `json:"liveness"`
	LivenessAge *int64 `json:"liveness_age"` //nolint:tagliatelle // stable agentbus list --json field name
	Handle      string `json:"handle"`
}

// ListBusAgents queries `agentbus list --json` via run and maps each entry to
// a backend-agnostic BusAgent using now to convert liveness_age into LastSeen.
func ListBusAgents(ctx context.Context, run AgentbusRunner, now time.Time) ([]BusAgent, error) {
	if run == nil {
		run = ExecAgentbus
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now()
	}
	out, err := run(ctx, []string{"list", "--json"})
	if err != nil {
		return nil, fmt.Errorf("agentbus list: %w", err)
	}
	var raw []agentbusListEntry
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decode agentbus list: %w", err)
	}
	agents := make([]BusAgent, 0, len(raw))
	for _, entry := range raw {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		var seen time.Time
		if entry.LivenessAge != nil {
			age := max(*entry.LivenessAge, int64(0))
			seen = now.UTC().Add(-time.Duration(age) * time.Second)
		}
		agents = append(agents, BusAgent{
			Name:        name,
			Description: strings.TrimSpace(entry.When),
			Liveness:    strings.TrimSpace(entry.Liveness),
			Handle:      strings.TrimSpace(entry.Handle),
			LastSeen:    seen,
		})
	}
	return agents, nil
}

// DeriveAgentOptions configures DeriveAgentStatus.
type DeriveAgentOptions struct {
	// Bus holds agents reported by the messaging backend. Empty or nil means
	// no messaging backend data is available; state comes from stored rows only.
	Bus []BusAgent
	// FilterAgent, when non-empty, restricts the output to that agent name.
	FilterAgent string
	// Resolver maps ledger owner names and filter names to canonical agent names.
	Resolver *NameResolver
	// Now is the reference time for blocker and next-step ages. Zero means time.Now.
	Now time.Time
}

// DeriveAgentStatus derives per-agent status rows from the messaging backend
// (when provided), stored `decide status set` rows, and open ledger items.
//
// Each row carries:
//   - State, Text ("doing"), and UpdatedAt (last-seen time) from the messaging
//     backend when present, falling back to stored rows when not on the bus or
//     when no messaging backend is configured.
//   - OpenCount: number of open or answered-not-done items for the agent.
//   - Blocker: oldest item in StateOpen waiting on the human, with its age.
//   - Next: newest item in StateAnswered (answered but not done).
func DeriveAgentStatus(stored []AgentStatus, items []Item, opts DeriveAgentOptions) []AgentStatus {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	byName := make(map[string]*AgentStatus, len(stored)+len(opts.Bus))
	for _, row := range stored {
		name := strings.TrimSpace(row.Name)
		if name == "" {
			continue
		}
		cp := AgentStatus{
			Name:      name,
			State:     row.State,
			Text:      row.Text,
			UpdatedAt: row.UpdatedAt,
			Source:    SourceStored,
		}
		byName[name] = &cp
	}
	for _, b := range opts.Bus {
		name := strings.TrimSpace(b.Name)
		if name == "" {
			continue
		}
		state := b.Liveness
		if state == "" {
			state = "unknown"
		}
		row := &AgentStatus{
			Name:      name,
			State:     state,
			Text:      b.Description,
			UpdatedAt: b.LastSeen,
			Source:    SourceBus,
		}
		if prev, ok := byName[name]; ok {
			if row.Text == "" {
				row.Text = prev.Text
			}
			if row.UpdatedAt.IsZero() {
				row.UpdatedAt = prev.UpdatedAt
			}
		}
		byName[name] = row
	}

	type itemAcc struct {
		count   int
		blocker *Item
		next    *Item
		nextAt  time.Time
	}
	accByAgent := make(map[string]*itemAcc, len(byName))
	for i := range items {
		it := &items[i]
		if it.State != StateOpen && it.State != StateAnswered {
			continue
		}
		owner := strings.TrimSpace(it.Owner)
		if opts.Resolver != nil {
			owner = opts.Resolver.Resolve(owner, it)
		}
		if owner == "" {
			continue
		}
		if _, ok := byName[owner]; !ok {
			continue
		}
		acc := accByAgent[owner]
		if acc == nil {
			acc = &itemAcc{}
			accByAgent[owner] = acc
		}
		acc.count++
		switch it.State {
		case StateOpen:
			if acc.blocker == nil || isOlderOpen(it, acc.blocker) {
				acc.blocker = it
			}
		case StateAnswered:
			at := derivedAnsweredAt(it)
			if acc.next == nil || isNewerAnswered(it, at, acc.next, acc.nextAt) {
				acc.next = it
				acc.nextAt = at
			}
		}
	}

	filter := strings.TrimSpace(opts.FilterAgent)
	resolvedFilter := filter
	if filter != "" && opts.Resolver != nil {
		resolvedFilter = opts.Resolver.Resolve(filter, nil)
	}

	out := make([]AgentStatus, 0, len(byName))
	for name, row := range byName {
		if filter != "" && name != filter && name != resolvedFilter {
			continue
		}
		if acc := accByAgent[name]; acc != nil {
			row.OpenCount = acc.count
			if acc.blocker != nil {
				at := acc.blocker.CreatedAt.UTC()
				row.Blocker = &DerivedItem{
					ID:       acc.blocker.ID,
					Question: firstLineText(acc.blocker.Question),
					At:       at,
					Age:      FormatStatusAge(now.Sub(at)),
				}
			}
			if acc.next != nil {
				at := acc.nextAt.UTC()
				row.Next = &DerivedItem{
					ID:       acc.next.ID,
					Question: firstLineText(acc.next.Question),
					At:       at,
					Age:      FormatStatusAge(now.Sub(at)),
				}
			}
		}
		out = append(out, *row)
	}
	sortAgents(out)
	return out
}

func isOlderOpen(a, b *Item) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

func derivedAnsweredAt(it *Item) time.Time {
	if !it.AnsweredAt.IsZero() {
		return it.AnsweredAt
	}
	if last := it.LastMessageAt(); !last.IsZero() {
		return last
	}
	return it.CreatedAt
}

func isNewerAnswered(a *Item, aAt time.Time, b *Item, bAt time.Time) bool {
	if !aAt.Equal(bAt) {
		return aAt.After(bAt)
	}
	return a.ID > b.ID
}

func firstLineText(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

// DerivedStatusFilename maps an agent name to a safe flat Markdown filename
// under a target directory (e.g. "coord/primary" -> "coord--primary.md").
func DerivedStatusFilename(agent string) (string, error) {
	name := strings.TrimSpace(agent)
	if name == "" {
		return "", fmt.Errorf("agent name is empty")
	}
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("agent name %q contains NUL byte", agent)
	}
	clean := strings.ReplaceAll(name, "/", "--")
	clean = strings.ReplaceAll(clean, "\\", "--")
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("agent name %q produces unsafe filename %q", agent, clean)
	}
	return clean + ".md", nil
}

// FormatDerivedStatusMarkdown formats one derived AgentStatus row as a
// Markdown status document suitable for replacing hand-written status files.
func FormatDerivedStatusMarkdown(row AgentStatus, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", row.Name)
	writeStatusField(&b, "State", row.State)
	writeStatusField(&b, "Doing", row.Text)
	seen := ""
	if !row.UpdatedAt.IsZero() {
		seen = fmt.Sprintf("%s (%s)", row.UpdatedAt.UTC().Format(time.RFC3339), FormatStatusAge(now.Sub(row.UpdatedAt)))
	}
	writeStatusField(&b, "Last seen", seen)
	writeStatusField(&b, "Open items", fmt.Sprintf("%d", row.OpenCount))
	writeStatusField(&b, "Blocker", FormatDerivedItem(row.Blocker, true))
	writeStatusField(&b, "Next", FormatDerivedItem(row.Next, false))
	return b.String()
}

func writeStatusField(b *strings.Builder, label, value string) {
	if value == "" {
		fmt.Fprintf(b, "- **%s:**\n", label)
		return
	}
	fmt.Fprintf(b, "- **%s:** %s\n", label, value)
}

// WriteDerivedStatusFiles writes one Markdown file per row into dir atomically
// via temp-file-and-rename in dir, returning the written file paths.
func WriteDerivedStatusFiles(dir string, rows []AgentStatus, now time.Time) ([]string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("write directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create status directory: %w", err)
	}
	cleanDir := filepath.Clean(dir)
	seen := make(map[string]string, len(rows))
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		file, err := DerivedStatusFilename(row.Name)
		if err != nil {
			return nil, fmt.Errorf("derive status file for %q: %w", row.Name, err)
		}
		if prev, dup := seen[file]; dup {
			return nil, fmt.Errorf("derive status filename collision: %q and %q both map to %s", prev, row.Name, file)
		}
		seen[file] = row.Name
		target := filepath.Join(cleanDir, file)
		if filepath.Dir(target) != cleanDir {
			return nil, fmt.Errorf("derive status path %q escapes directory %q", target, cleanDir)
		}
		content := []byte(FormatDerivedStatusMarkdown(row, now))
		if err := renameio.WriteFile(target, content, 0o600, renameio.WithTempDir(cleanDir)); err != nil {
			return nil, fmt.Errorf("write status file %s: %w", target, err)
		}
		paths = append(paths, target)
	}
	return paths, nil
}

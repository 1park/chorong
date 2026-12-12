package hibernate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/chorong-sh/chorong/agentbus/internal/adapter"
	"github.com/chorong-sh/chorong/agentbus/internal/adapter/herdr"
	"github.com/chorong-sh/chorong/agentbus/internal/dialog"
	"github.com/chorong-sh/chorong/agentbus/internal/lastturn"
	"github.com/chorong-sh/chorong/pkg/hubcall"
)

// CodexStopFence binds a preflight to one process and completed local turn.
type CodexStopFence struct {
	agent adapter.Agent
	proc  herdr.ForegroundProcess
	rules []dialog.Rule
	// Turn is the recorded turn that must remain current through wake.
	Turn     string
	Settings string
}

type codexComposerReader interface {
	ComposerEmpty(ctx context.Context, handle string) (bool, string, error)
}

func codexStopFence(ctx context.Context, panes RestartPanes, a adapter.Agent, proc herdr.ForegroundProcess, rules []dialog.Rule) (CodexStopFence, error) {
	machine, session, _, err := hubcall.ParseHandle(a.Handle)
	if err != nil || machine != hubcall.LocalMachine || session != a.SessionID ||
		!lastturn.CodexSessionID(session) || !resting(a.Status) || a.StateSeq <= 0 {
		return CodexStopFence{}, errors.New("cannot prove that the same local Codex session is idle")
	}
	resume, err := standaloneCodexResume(proc.Argv, session, "")
	if err != nil {
		return CodexStopFence{}, err
	}
	reader, live := panes.(adapter.LiveScreenReader)
	composer, canRead := panes.(codexComposerReader)
	if !live || !canRead {
		return CodexStopFence{}, errors.New("cannot verify the live Codex viewport and composer")
	}
	screen, err := reader.ReadLiveScreen(ctx, a.Handle)
	if err != nil {
		return CodexStopFence{}, fmt.Errorf("read the live Codex viewport: %w", err)
	}
	if menu, ok := dialog.ParseCodexPrompt(screen); ok {
		return CodexStopFence{}, fmt.Errorf("pending dialog: %s", menu.Rule)
	}
	if match, ok := dialog.Detect(a.Kind, screen, rules); ok {
		return CodexStopFence{}, fmt.Errorf("pending dialog: %s", match.Rule)
	}
	if text, ok := dialog.CodexComposerDraftText(screen); !ok || text != "" {
		return CodexStopFence{}, errors.New("cannot stop Codex with unsent input, a modal, or an unreadable layout")
	}
	state, ok := lastturn.CodexForEnv(os.Environ())(a)
	if !ok || !state.LocalCLI || !state.Ready || state.TurnID == "" || filepath.Clean(state.Cwd) != filepath.Clean(proc.Cwd) {
		return CodexStopFence{}, errors.New("cannot verify a completed local Codex turn in the recorded cwd")
	}
	stamp, err := codexSettingsStamp(state.Home, proc.Cwd, resume)
	if err != nil {
		return CodexStopFence{}, err
	}
	info, err := panes.PaneProcessInfo(ctx, a.Handle)
	if err != nil {
		return CodexStopFence{}, fmt.Errorf("verify the Codex foreground process: %w", err)
	}
	current, found := agentProcess(info)
	if !found || info.AtShell() || current.PID != proc.PID || current.Cwd != proc.Cwd || !slices.Equal(current.Argv, proc.Argv) {
		return CodexStopFence{}, errors.New("the Codex foreground process changed")
	}
	if empty, reason, err := composer.ComposerEmpty(ctx, a.Handle); err != nil {
		return CodexStopFence{}, fmt.Errorf("check the Codex composer: %w", err)
	} else if !empty {
		return CodexStopFence{}, fmt.Errorf("cannot stop with an unsafe Codex composer: %s", reason)
	}
	fresh, listed, err := panes.PaneAgent(ctx, a.Handle)
	if err != nil {
		return CodexStopFence{}, fmt.Errorf("verify the Codex session: %w", err)
	}
	if !listed || fresh.Handle != a.Handle || fresh.Kind != a.Kind || fresh.SessionID != a.SessionID ||
		fresh.StateSeq != a.StateSeq || fresh.Status != a.Status {
		return CodexStopFence{}, errors.New("the Codex session or turn changed while checking the pane")
	}
	return CodexStopFence{agent: a, proc: proc, rules: rules, Turn: state.TurnID, Settings: stamp}, nil
}

func checkCodexResumeRecord(rec Record) error {
	resume, err := standaloneCodexResume(rec.Argv, rec.Session, "")
	if err != nil {
		return err
	}
	machine, session, _, err := hubcall.ParseHandle(rec.Handle)
	if err != nil || machine != hubcall.LocalMachine || session != rec.Session || rec.CodexTurn == "" || rec.CodexSettings == "" {
		return errors.New("cannot wake Codex without a verified local hibernation record")
	}
	state, ok := lastturn.CodexForEnv(os.Environ())(adapter.Agent{Handle: rec.Handle, Kind: rec.Kind, SessionID: rec.Session})
	if !ok || !state.LocalCLI || !state.Ready || state.TurnID != rec.CodexTurn || filepath.Clean(state.Cwd) != filepath.Clean(rec.Cwd) {
		return errors.New("the recorded Codex session, cwd, or completed turn could not be verified")
	}
	stamp, err := codexSettingsStamp(state.Home, rec.Cwd, resume)
	if err != nil {
		return err
	}
	if stamp != rec.CodexSettings {
		return errors.New("the Codex configuration files changed since hibernation")
	}
	return nil
}

// codexSettingsStamp records the launch settings and visible config files
// without putting any configuration contents into the hibernation record.
func codexSettingsStamp(home, cwd string, resume []string) (string, error) {
	files := []string{filepath.Join(home, "config.toml")}
	for dir := filepath.Clean(cwd); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		files = append(files, filepath.Join(dir, ".codex", "config.toml"))
	}
	for i := 2; i < len(resume)-1; i++ {
		name, value, equal := strings.Cut(resume[i], "=")
		switch name {
		case "-p", "--profile", "-C", "--cd":
			if !equal {
				i++
				value = resume[i]
			}
			if name == "-C" || name == "--cd" {
				if filepath.Clean(value) != filepath.Clean(cwd) {
					return "", errors.New("the Codex directory flag does not match the recorded working directory")
				}
			} else {
				if !filepath.IsLocal(value) || value != filepath.Base(value) {
					return "", errors.New("cannot verify the Codex profile name")
				}
				files = append(files, filepath.Join(home, value+".config.toml"))
			}
		case "-c", "--config", "-s", "--sandbox", "-a", "--ask-for-approval",
			"-m", "--model", "--enable", "--disable", "--add-dir", "--local-provider":
			if !equal {
				i++
			}
		}
	}
	h := sha256.New()
	for _, name := range files {
		content, err := os.ReadFile(name) //nolint:gosec // paths are Codex config locations, never sent to the caller
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("verify Codex configuration: %w", err)
		}
		fmt.Fprintf(h, "%q:%t:%x\n", name, err == nil, sha256.Sum256(content)) //nolint:errcheck // hash writes cannot fail
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

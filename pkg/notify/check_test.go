package notify_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chorong-sh/chorong/pkg/notify"
)

func TestCheckPreflight(t *testing.T) {
	tmpDir := t.TempDir()
	regularParent := filepath.Join(tmpDir, "not-a-dir")
	if err := os.WriteFile(regularParent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		missing: map[string]error{
			"missing-cmd": exec.ErrNotFound,
			"decide":      exec.ErrNotFound,
		},
	}

	cfgs := []notify.SinkConfig{
		{Kind: notify.KindNone},
		{Kind: notify.KindAgentbus, To: "ops/inbox"},
		{Kind: notify.KindDecide},
		{Kind: notify.KindCommand, Argv: []string{"my-hook"}},
		{Kind: notify.KindCommand, Argv: []string{"missing-cmd"}},
		{Kind: notify.KindStderr},
		{Kind: notify.KindFile, Path: filepath.Join(tmpDir, "notify.log")},
		{Kind: notify.KindFile, Path: tmpDir},
		{Kind: notify.KindFile, Path: filepath.Join(regularParent, "notify.log")},
		{Kind: "bogus"},
	}

	results := notify.Check(context.Background(), cfgs, notify.BuildOptions{Runner: runner})
	if len(results) != len(cfgs) {
		t.Fatalf("got %d results, want %d", len(results), len(cfgs))
	}

	wantStatuses := []notify.CheckStatus{
		notify.CheckOK,   // none
		notify.CheckOK,   // agentbus
		notify.CheckFail, // decide missing
		notify.CheckOK,   // command my-hook
		notify.CheckFail, // command missing-cmd
		notify.CheckOK,   // stderr
		notify.CheckOK,   // file valid
		notify.CheckFail, // file is dir
		notify.CheckFail, // file parent not dir
		notify.CheckFail, // bogus kind
	}
	for i, want := range wantStatuses {
		if results[i].Status != want {
			t.Errorf("results[%d] (%s) status = %s, want %s (detail: %s)", i, results[i].Kind, results[i].Status, want, results[i].Detail)
		}
		if results[i].Index != i {
			t.Errorf("results[%d].Index = %d", i, results[i].Index)
		}
	}

	err := notify.CheckError(results)
	if err == nil {
		t.Fatal("CheckError() = nil, want joined errors")
	}
	for _, substr := range []string{"sink[2] (decide)", "sink[4] (command)", "sink[7] (file)", "sink[8] (file)", "sink[9] (bogus)"} {
		if !strings.Contains(err.Error(), substr) {
			t.Errorf("CheckError() missing %q:\n%s", substr, err)
		}
	}

	single := cfgs[1].Check(context.Background(), notify.BuildOptions{Runner: runner})
	if single.Status != notify.CheckOK {
		t.Errorf("single Check() = %+v, want ok", single)
	}
	if err := notify.CheckError([]notify.CheckResult{single}); err != nil {
		t.Errorf("CheckError(ok) = %v, want nil", err)
	}
}

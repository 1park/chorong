package herdr

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestManagedCodexBindingAndDraftGuard(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, session, screen string
		focused, ready, ok              bool
	}{
		{name: "enrolled observer", endpoint: "unix:///private/c.sock", session: "thread", focused: true, ok: true},
		{name: "wrong server", endpoint: "unix:///private/other.sock", session: "thread"},
		{name: "new session", endpoint: "unix:///private/c.sock", session: "new-thread"},
		{name: "ready", endpoint: "unix:///private/c.sock", session: "thread", screen: codexEmptyScreen, ready: true, ok: true},
		{name: "draft", endpoint: "unix:///private/c.sock", session: "thread", screen: codexMultilineScreen, ready: true},
		{name: "focused", endpoint: "unix:///private/c.sock", session: "thread", screen: codexEmptyScreen, ready: true, focused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ad := &Adapter{Run: func(_ context.Context, args []string) (string, string, int, error) {
				switch strings.Join(args, " ") {
				case "agent list":
					return fmt.Sprintf(`{"result":{"agents":[{"pane_id":"w2:p3","agent":"codex","agent_status":"idle","focused":%t,"agent_session":{"value":%q}}]}}`, tc.focused, tc.session), "", 0, nil
				case "pane process-info --pane w2:p3":
					return fmt.Sprintf(`{"result":{"process_info":{"foreground_processes":[{"pid":123,"argv":["/opt/bin/codex","resume","--remote",%q,"thread"]}]}}}`, tc.endpoint), "", 0, nil
				case "pane get w2:p3":
					return paneGet(0, false, false)
				case "agent read w2:p3 --source visible --format ansi":
					return tc.screen, "", 0, nil
				default:
					t.Fatalf("unexpected or mutating Herdr command %q", args)
					return "", "", 1, nil
				}
			}}
			err := ad.CheckManagedCodex(t.Context(), "herdr:local/thread/w2:p3", "thread", "/private/c.sock", tc.ready)
			if (err == nil) != tc.ok {
				t.Fatalf("CheckManagedCodex = %v, want ready=%t", err, tc.ok)
			}
		})
	}
}

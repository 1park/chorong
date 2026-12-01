package gate_test

import (
	"context"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/factory/internal/agentbus"
	"github.com/chorong-sh/chorong/factory/internal/config"
	"github.com/chorong-sh/chorong/factory/internal/gate"
	"github.com/chorong-sh/chorong/factory/internal/herdr"
)

func TestCheckTracksCheckoutStateAndWorkingAgent(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	defaults := config.Defaults{MaxInFlight: 3, MinStartInterval: 10 * time.Minute}

	t.Run("dirty checkout without working agent", func(t *testing.T) {
		res := gate.Check(context.Background(), gate.Inputs{
			GitStatus: func(context.Context, string) (string, error) {
				return " M dirty.go\n", nil
			},
			Now: now,
		}, "/repo", defaults)
		if res.OK || res.HasWorkingAgent || len(res.CheckoutReasons) != 1 {
			t.Fatalf("res = %+v, want !OK, !HasWorkingAgent, 1 CheckoutReason", res)
		}
	})

	t.Run("dirty checkout with working agent", func(t *testing.T) {
		res := gate.Check(context.Background(), gate.Inputs{
			Tabs: []herdr.Tab{{
				ID: "w1:t1", WorkspaceID: "w1", Label: "PRJ-1",
				AgentStatus: herdr.AgentStatusWorking, PaneCount: 1,
			}},
			Panes: []herdr.Pane{{
				ID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1",
				AgentStatus: herdr.AgentStatusWorking, Cwd: "/repo",
			}},
			GitStatus: func(context.Context, string) (string, error) {
				return " M dirty.go\n", nil
			},
			Now: now,
		}, "/repo", defaults)
		if res.OK || !res.HasWorkingAgent || len(res.CheckoutReasons) != 1 {
			t.Fatalf("res = %+v, want !OK, HasWorkingAgent, 1 CheckoutReason", res)
		}
	})

	t.Run("paused lease is checkout stuck without holder", func(t *testing.T) {
		res := gate.Check(context.Background(), gate.Inputs{
			GitStatus: func(context.Context, string) (string, error) { return "", nil },
			LeaseGate: config.LeaseGateAuto,
			Lease: func(context.Context, string) (agentbus.Reading, error) {
				return agentbus.Reading{
					Guarded: true,
					Status:  agentbus.Status{State: agentbus.StatePaused},
				}, nil
			},
			Now: now,
		}, "/repo", defaults)
		if res.OK || res.HasWorkingAgent || len(res.CheckoutReasons) != 1 {
			t.Fatalf("res = %+v, want !OK, !HasWorkingAgent, 1 CheckoutReason", res)
		}
	})

	t.Run("lane tracks checkout state and working agent", func(t *testing.T) {
		res := gate.CheckLane(context.Background(), gate.Inputs{
			GitStatus: func(context.Context, string) (string, error) {
				return "?? untracked.txt\n", nil
			},
			Now: now,
		}, gate.Lane{Name: "local", Checkout: "/repo", MaxWorkers: 1})
		if res.OK || res.HasWorkingAgent || len(res.CheckoutReasons) != 1 {
			t.Fatalf("lane res = %+v, want !OK, !HasWorkingAgent, 1 CheckoutReason", res)
		}
	})
}

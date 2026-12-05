package daemonrun

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/chorong-sh/chorong/agentbus/internal/config"
	"github.com/chorong-sh/chorong/agentbus/internal/hibernate"
)

func TestLeaseTimingTakeoverMode(t *testing.T) {
	for _, tt := range []struct {
		text, want, warn string
	}{
		{"", "log", ""},
		{"lease_takeover = \"log\"\n", "log", ""},
		{"lease_takeover = \"on\"\n", "on", ""},
		{"lease_takeover = \"maybe\"\n", "log", `agentbusd: config: lease_takeover = "maybe" is not "log" or "on"; using "log"`},
	} {
		cfg, err := config.Parse(tt.text)
		if err != nil {
			t.Fatalf("Parse(%q) = %v; the daemon must still start", tt.text, err)
		}
		var stderr bytes.Buffer
		tm := leaseTiming("agentbusd", cfg, &stderr)
		if string(tm.Takeover) != tt.want {
			t.Errorf("%q: takeover = %q, want %q", tt.text, tm.Takeover, tt.want)
		}
		if !strings.Contains(stderr.String(), "agentbusd: lease_takeover="+tt.want+"\n") {
			t.Errorf("%q: stderr = %q, want the effective mode", tt.text, stderr.String())
		}
		if tt.warn != "" && !strings.Contains(stderr.String(), tt.warn) {
			t.Errorf("%q: stderr = %q, want warning %q", tt.text, stderr.String(), tt.warn)
		}
		if tt.warn == "" && strings.Contains(stderr.String(), "config:") {
			t.Errorf("%q: unexpected warning in %q", tt.text, stderr.String())
		}
	}
}

func TestHibernatePolicyIsOffByDefault(t *testing.T) {
	var stderr bytes.Buffer
	if hibernatePolicy("agentbusd", config.Config{}, &stderr) != nil {
		t.Fatal("no hibernate_policy key made a policy")
	}
	if !strings.Contains(stderr.String(), "agentbusd: hibernate_policy=off\n") {
		t.Fatalf("stderr = %q, want the effective mode", stderr.String())
	}
}

func TestHibernatePolicyFromConfig(t *testing.T) {
	cfg, err := config.Parse(`hibernate_policy = "dry-run"
hibernate_below = "1GiB"
hibernate_target = "2GiB"
hibernate_exempt = ["ops/*"]
`)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	build := hibernatePolicy("agentbusd", cfg, &stderr)
	if build == nil {
		t.Fatal("dry-run made no policy")
	}
	if !strings.Contains(stderr.String(), "agentbusd: hibernate_policy=dry-run below=1.0 GiB target=2.0 GiB min_idle=30m0s interval=1m0s\n") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	pol := build(nil)
	if pol.Mode != hibernate.PolicyDryRun || pol.Below != 1<<30 || pol.Target != 2<<30 || pol.MinIdle != 30*time.Minute || pol.Memory == nil {
		t.Fatalf("policy = %+v", pol)
	}
	h, ok := pol.Hibernator.(*hibernate.Hibernator)
	if !ok || h.Machine != "" || len(h.Exempt) != 1 || h.Exempt[0] != "ops/*" || h.Procs == nil || h.Panes == nil {
		t.Fatalf("hibernator = %+v, want the local one with hibernate_exempt", pol.Hibernator)
	}
}

package hubcall

import (
	"strings"
	"testing"
)

func TestTrustedCallerOnlyOverSSHAndOnlyRemote(t *testing.T) {
	const key = "TOOL_AS_HANDLE"
	for _, valid := range []string{
		"herdr:m2/s/p3",
		"paseo:m2/ag-1",
		"my-tool2:m2/ns/ag-1",
		"anon:host-42",
	} {
		got, err := TrustedCaller([]string{"SSH_CONNECTION=10.0.0.2 5000 10.0.0.1 22", key + "=" + valid}, key)
		if err != nil || got != valid {
			t.Fatalf("TrustedCaller(%q) = %q, %v", valid, got, err)
		}
	}
	if got, err := TrustedCaller([]string{"SSH_CONNECTION=x"}, key); err != nil || got != "" {
		t.Fatalf("TrustedCaller without a handle = %q, %v", got, err)
	}
	for _, tt := range []struct {
		env  []string
		want string
	}{
		{[]string{key + "=herdr:m2/s/p3"}, key + " is only trusted over ssh"},
		{[]string{"SSH_CONNECTION=x", key + "=herdr:local/s/p3"}, "must name a remote machine"},
		{[]string{"SSH_CONNECTION=x", key + "=paseo:local/ag-1"}, "must name a remote machine"},
		{[]string{"SSH_CONNECTION=x", key + "=herdr:m2/s"}, "missing a session or pane"},
		{[]string{"SSH_CONNECTION=x", key + "=fake:x"}, "missing a machine"},
		{[]string{"SSH_CONNECTION=x", key + "=Bad:m2/x"}, "invalid scheme"},
	} {
		if _, err := TrustedCaller(tt.env, key); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("TrustedCaller(%q) = %v, want %q", tt.env, err, tt.want)
		}
	}
}

func TestRemoteCaller(t *testing.T) {
	for _, valid := range []string{
		"herdr:m2/s/p3",
		"paseo:m2/ag-1",
		"paseo:m2/nested/ag-1",
		"a1-b:remote-1/target",
	} {
		got, err := RemoteCaller(valid)
		if err != nil || got != valid {
			t.Errorf("RemoteCaller(%q) = %q, %v", valid, got, err)
		}
	}
	for raw, want := range map[string]string{
		"herdr:local/s/p3": "must name a remote machine",
		"paseo:local/ag-1": "must name a remote machine",
		"herdr:m2/s":       "missing a session or pane",
		"herdr:m2//p3":     "missing a session or pane",
		"paseo:m2/":        "missing a target",
		"paseo:/ag-1":      "missing a machine",
		"paseo:m2":         "missing a machine",
		"Bad:m2/ag-1":      "invalid scheme",
		"-bad:m2/ag-1":     "invalid scheme",
		":m2/ag-1":         "invalid scheme",
		"no-colon":         "invalid scheme",
		"paseo_2:m2/ag-1":  "invalid scheme",
	} {
		if _, err := RemoteCaller(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RemoteCaller(%q) = %v, want %q", raw, err, want)
		}
	}
}

func TestParseHandle(t *testing.T) {
	machine, session, pane, err := ParseHandle("herdr:m2/s/w1:p3")
	if err != nil || machine != "m2" || session != "s" || pane != "w1:p3" {
		t.Fatalf("ParseHandle = %q %q %q, %v", machine, session, pane, err)
	}
	for raw, want := range map[string]string{
		"fake:x":       "not a herdr handle",
		"herdr:/s/p":   "missing a machine",
		"herdr:m2/s":   "missing a session or pane",
		"herdr:m2//p3": "missing a session or pane",
	} {
		if _, _, _, err := ParseHandle(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseHandle(%q) = %v, want %q", raw, err, want)
		}
	}
}

func TestOnMachine(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		machine string
		want    string
	}{
		{"herdr:local/s/p3", "m2", "herdr:m2/s/p3"},
		{"paseo:local/ag-1", "m2", "paseo:m2/ag-1"},
		{"my-tool:local/a/b", "m2", "my-tool:m2/a/b"},
	} {
		got, err := OnMachine(tc.raw, tc.machine)
		if err != nil || got != tc.want {
			t.Fatalf("OnMachine(%q, %q) = %q, %v; want %q", tc.raw, tc.machine, got, err, tc.want)
		}
	}
	for _, invalid := range []string{
		"herdr:m3/s/p3",
		"paseo:m3/ag-1",
		"herdr:local/s",
		"paseo:local/",
		"Bad:local/ag-1",
	} {
		if _, err := OnMachine(invalid, "m2"); err == nil {
			t.Errorf("OnMachine(%q, m2) succeeded, want error", invalid)
		}
	}
}

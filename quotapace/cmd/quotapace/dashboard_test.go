package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

func hasBraille(s string) bool {
	for _, r := range s {
		if r >= 0x2800 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func TestDashboardColorModesAndNoColor(t *testing.T) {
	h := newHarness(t)
	h.must(0, "", "record", "--profile", "work", "--window", "7d", "--percent", "40", "--resets-in", "4d")
	h.must(0, "", "plan", "start", "--profile", "work", "--window", "7d", "--target", "95")

	tests := []struct {
		name      string
		tty       bool
		noColor   string
		args      []string
		wantColor bool
	}{
		{name: "auto on tty", tty: true, args: []string{"dashboard"}, wantColor: true},
		{name: "auto on tty with NO_COLOR", tty: true, noColor: "1", args: []string{"dashboard"}, wantColor: false},
		{name: "auto when piped", tty: false, args: []string{"dashboard"}, wantColor: false},
		{name: "always when piped", tty: false, noColor: "1", args: []string{"dashboard", "--color", "always"}, wantColor: true},
		{name: "never on tty", tty: true, args: []string{"dashboard", "--color", "never"}, wantColor: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, env{
				getenv: func(k string) string {
					switch k {
					case "XDG_DATA_HOME":
						return h.data
					case "NO_COLOR":
						return tc.noColor
					default:
						return ""
					}
				},
				stdin:  strings.NewReader(""),
				stdout: &stdout,
				stderr: &stderr,
				now:    func() time.Time { return h.now },
				isTTY:  func(io.Writer) bool { return tc.tty },
			})
			if code != 0 {
				t.Fatalf("%v: exit %d, stderr=%s", tc.args, code, stderr.String())
			}
			out := stdout.String()
			if !hasBraille(out) {
				t.Errorf("%v: expected Braille runes in output:\n%s", tc.args, out)
			}
			if got := strings.Contains(out, "\x1b["); got != tc.wantColor {
				t.Errorf("%v: color escapes = %v, want %v:\n%s", tc.args, got, tc.wantColor, out)
			}
		})
	}
}

func TestDashboardASCIIFlag(t *testing.T) {
	h := newHarness(t)
	h.must(0, "", "record", "--profile", "work", "--window", "7d", "--percent", "40", "--resets-in", "4d")
	h.must(0, "", "plan", "start", "--profile", "work", "--window", "7d", "--target", "95")

	out := h.must(0, "", "dashboard", "--ascii")
	if hasBraille(out) {
		t.Fatalf("--ascii output unexpectedly contains Braille runes:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("--ascii piped output unexpectedly contains ANSI escapes:\n%s", out)
	}
	for _, want := range []string{"Legend: * sample  . plan  : projection", "*", ".", ":"} {
		if !strings.Contains(out, want) {
			t.Errorf("--ascii output lacks %q:\n%s", want, out)
		}
	}
}

func TestDashboardInvalidColorFlagExits64(t *testing.T) {
	h := newHarness(t)
	if code := h.run("", "dashboard", "--color", "sometimes"); code != exitUsage {
		t.Fatalf("--color sometimes: exit %d, want %d; stderr=%s", code, exitUsage, h.stderr.String())
	}
}

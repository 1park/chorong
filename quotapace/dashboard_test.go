package quotapace

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func hasBrailleRune(s string) bool {
	for _, r := range s {
		if r >= 0x2800 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func chartRowByLabel(t *testing.T, out, label string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, label) {
			return strings.TrimPrefix(line, label)
		}
	}
	t.Fatalf("chart row %q not found in:\n%s", label, out)
	return ""
}

func TestDashboardEmptyStoreHint(t *testing.T) {
	s := newStore(t)
	now := at(72)
	snap, err := s.Status(nil, now, StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	out := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	for _, want := range []string{"record", "plan start"} {
		if !strings.Contains(out, want) {
			t.Errorf("empty dashboard lacks %q:\n%s", want, out)
		}
	}
}

func TestDashboardProfilesWindowsAndProjections(t *testing.T) {
	s := newStore(t)
	record(t, s, reading("work", 24, 15), false)
	record(t, s, reading("work", 72, 40), false)
	if _, err := s.StartPlan("work", StartOptions{Window: "7d", Target: 95}, at(24)); err != nil {
		t.Fatal(err)
	}
	// Recurring schedule on a second profile ("home").
	if _, err := s.SetSchedule("home", Schedule{
		Window: "7d",
		Rate:   0.5,
		Offset: 10,
	}, at(24)); err != nil {
		t.Fatal(err)
	}
	record(t, s, reading("home", 72, 45), false)

	now := at(72).Add(30 * time.Minute)
	snap, err := s.Status([]string{"home", "work"}, now, StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	out := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	if !hasBrailleRune(out) {
		t.Fatalf("default dashboard did not render Braille runes:\n%s", out)
	}
	for _, want := range []string{
		"home  7d",
		"work  7d",
		"Legend: ⠒⠒ sample  ⠂⠂ plan  ⠒ projection",
		"projected",
		"target 95%",
		"Reset: in 3d23h",
		"Freshness: 30m ago",
		"gap ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dashboard lacks %q:\n%s", want, out)
		}
	}
}

func TestDashboardStaleProfileMarkedStale(t *testing.T) {
	s := newStore(t)
	record(t, s, reading("work", 72, 40), false)
	if _, err := s.StartPlan("work", StartOptions{Window: "7d"}, at(72)); err != nil {
		t.Fatal(err)
	}
	now := at(80) // 8h after last reading, > 6h stale threshold
	snap, err := s.Status([]string{"work"}, now, StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	out := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	if !strings.Contains(out, "stale") || !strings.Contains(out, "8h ago") {
		t.Fatalf("stale dashboard missing stale marker or age:\n%s", out)
	}
}

func TestDashboardNoPlanRendersWithoutProjection(t *testing.T) {
	s := newStore(t)
	record(t, s, Reading{
		At:       at(70),
		Profile:  "solo",
		Window:   "5h",
		Percent:  12,
		ResetsAt: at(73),
		Source:   "claude-usage",
	}, false)
	now := at(71)
	snap, err := s.Status([]string{"solo"}, now, StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	out := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	if !hasBrailleRune(out) {
		t.Fatalf("no-plan dashboard lacks Braille runes:\n%s", out)
	}
	for _, want := range []string{"solo  5h", "no plan", "12%", "Reset: in 2h", "Freshness: 1h ago", "Legend: ⠒⠒ sample"} {
		if !strings.Contains(out, want) {
			t.Errorf("no-plan dashboard lacks %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"projection", "projected", "overlap"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("no-plan dashboard unexpectedly contains %q:\n%s", unwanted, out)
		}
	}
}

func TestDashboardBrailleSubPixelVerticalPrecision(t *testing.T) {
	// 2% and 7% both round to ASCII row 0, but map to distinct Braille sub-rows
	// within cell row 0 (y=1 -> dy=2 -> ⠄ vs y=3 -> dy=0 -> ⠁).
	renderAt := func(pct float64) string {
		s := newStore(t)
		record(t, s, Reading{
			At:       at(0),
			Profile:  "p",
			Window:   "7d",
			Percent:  pct,
			ResetsAt: at(168),
		}, false)
		snap, err := s.Status([]string{"p"}, at(1), StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	}

	rowLow := chartRowByLabel(t, renderAt(2), "    0% | ")
	rowHigh := chartRowByLabel(t, renderAt(7), "    0% | ")
	if rowLow == "" || rowHigh == "" {
		t.Fatalf("expected non-empty 0%% rows, got %q and %q", rowLow, rowHigh)
	}
	rLow := []rune(rowLow)[0]
	rHigh := []rune(rowHigh)[0]
	if rLow != '⠄' {
		t.Errorf("2%% at t=0 rendered %q (U+%04X), want '⠄' (U+2804)", rLow, rLow)
	}
	if rHigh != '⠁' {
		t.Errorf("7%% at t=0 rendered %q (U+%04X), want '⠁' (U+2801)", rHigh, rHigh)
	}
}

func TestDashboardBrailleSubPixelHorizontalPrecision(t *testing.T) {
	// Two readings in cell column 0: x=0 (left dot ⡀) vs x=1 (right dot ⢀).
	span := 168 * time.Hour
	renderAt := func(offset time.Duration) string {
		s := newStore(t)
		record(t, s, Reading{
			At:       at(0).Add(offset),
			Profile:  "p",
			Window:   "7d",
			Percent:  0,
			ResetsAt: at(168),
		}, false)
		snap, err := s.Status([]string{"p"}, at(2), StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	}

	left := []rune(chartRowByLabel(t, renderAt(0), "    0% | "))[0]
	right := []rune(chartRowByLabel(t, renderAt(span/95), "    0% | "))[0]
	if left != '⡀' {
		t.Errorf("x=0, y=0 rendered %q (U+%04X), want '⡀' (U+2840)", left, left)
	}
	if right != '⢀' {
		t.Errorf("x=1, y=0 rendered %q (U+%04X), want '⢀' (U+2880)", right, right)
	}
}

func TestDashboardBrailleBitORAndOverlapColor(t *testing.T) {
	// Plan runs linearly 0% at t=0 to 95% at t=168h.
	// At cell (r=0, c=0):
	//   - Plan sets x=0, y=0 (bit 0x40, bottom-left).
	//   - Sample at t=span/95 (x=1), pct=7% (y=3, bit 0x08, top-right).
	// Combined cell (0,0) must bit-OR both dots (0x40|0x08 = 0x48 -> '⡈')
	// and receive the overlap ANSI color when Color is enabled.
	// A second sample at t=84h (50% of window), pct=80% gives a pure sample trace
	// far above the plan line, and projection extends to t=168h above the plan.
	s := newStore(t)
	span := 168 * time.Hour
	record(t, s, Reading{
		At:       at(0).Add(span / 95),
		Profile:  "work",
		Window:   "7d",
		Percent:  7,
		ResetsAt: at(168),
	}, false)
	record(t, s, Reading{
		At:       at(84),
		Profile:  "work",
		Window:   "7d",
		Percent:  80,
		ResetsAt: at(168),
	}, false)
	if _, err := s.StartPlan("work", StartOptions{Window: "7d", Target: 95}, at(84)); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Status([]string{"work"}, at(84).Add(10*time.Minute), StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	plain := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour})
	if strings.Contains(plain, "\x1b[") {
		t.Fatalf("plain dashboard unexpectedly contains ANSI escapes:\n%s", plain)
	}
	plainRow0 := chartRowByLabel(t, plain, "    0% | ")
	gotCell0 := []rune(plainRow0)[0]
	const wantCombined = rune(0x2800 | 0x40 | 0x08) // '⡈'
	if gotCell0 != wantCombined {
		t.Errorf("shared cell (0,0) = %q (U+%04X), want %q (U+%04X)\n%s", gotCell0, gotCell0, wantCombined, wantCombined, plain)
	}

	colored := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour, Color: true})
	// Every distinct series + overlap ANSI color must appear in the colored output.
	for _, tc := range []struct {
		name string
		code string
	}{
		{"sample", "\x1b[36m"},
		{"plan", "\x1b[32m"},
		{"projection", "\x1b[33m"},
		{"overlap", "\x1b[35m"},
	} {
		if !strings.Contains(colored, tc.code) {
			t.Errorf("colored dashboard missing %s color %q:\n%s", tc.name, tc.code, colored)
		}
	}
	// Cell (0,0) must be painted with overlap color around the bit-ORed rune.
	coloredRow0 := chartRowByLabel(t, colored, "    0% | ")
	if !strings.HasPrefix(coloredRow0, "\x1b[35m"+string(wantCombined)) {
		t.Errorf("colored row 0 = %q, want prefix %q", coloredRow0, "\x1b[35m"+string(wantCombined))
	}
	// Legend must advertise overlap when Color is true.
	if !strings.Contains(colored, "\x1b[35m⠶\x1b[0m overlap") {
		t.Errorf("colored legend missing overlap indicator:\n%s", colored)
	}
	// Stripping ANSI escapes from chart rows matches plain chart rows verbatim.
	for _, label := range []string{"  100% | ", "   80% | ", "   60% | ", "   40% | ", "   20% | ", "    0% | "} {
		gotPlain := ansiEscapeRe.ReplaceAllString(chartRowByLabel(t, colored, label), "")
		wantPlain := chartRowByLabel(t, plain, label)
		if gotPlain != wantPlain {
			t.Errorf("row %q after stripping ANSI = %q, want %q", label, gotPlain, wantPlain)
		}
	}
}

func TestDashboardASCIIFallback(t *testing.T) {
	s := newStore(t)
	record(t, s, reading("work", 24, 15), false)
	record(t, s, reading("work", 72, 40), false)
	if _, err := s.StartPlan("work", StartOptions{Window: "7d", Target: 95}, at(24)); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Status([]string{"work"}, at(72).Add(30*time.Minute), StatusOptions{Recent: 6 * time.Hour, Stale: 6 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	out := snap.Dashboard(DashboardOptions{Stale: 6 * time.Hour, ASCII: true})
	if hasBrailleRune(out) {
		t.Fatalf("ASCII dashboard unexpectedly contains Braille runes:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain ASCII dashboard unexpectedly contains ANSI escapes:\n%s", out)
	}
	for _, want := range []string{
		"Legend: * sample  . plan  : projection",
		"*",
		".",
		":",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ASCII dashboard lacks %q:\n%s", want, out)
		}
	}
}

package quotapace

import (
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	dashboardChartRows = 11
	dashboardChartCols = 48
	brailleCellWidth   = 2
	brailleCellHeight  = 4
	dashboardDotCols   = dashboardChartCols * brailleCellWidth
	dashboardDotRows   = dashboardChartRows * brailleCellHeight
	brailleBase        = 0x2800

	// ANSI foreground color codes from a dark/light-terminal-safe palette
	// aligned with factory/internal/stats/chart.
	ansiSample     = "36" // cyan
	ansiPlan       = "32" // green
	ansiProjection = "33" // yellow
	ansiOverlap    = "35" // magenta
)

// brailleDotBits maps (dy, dx) within a 2x4 cell (dy=0 top, dy=3 bottom)
// to the corresponding Unicode Braille dot bit.
var brailleDotBits = [brailleCellHeight][brailleCellWidth]uint8{
	{0x01, 0x08},
	{0x02, 0x10},
	{0x04, 0x20},
	{0x40, 0x80},
}

// DashboardOptions configures how Snapshot.Dashboard formats the dashboard.
type DashboardOptions struct {
	Stale   time.Duration
	Profile string
	Color   bool
	ASCII   bool
}

// Dashboard renders a plain-text per-profile, per-window dashboard of quota
// usage, plan projections, reset countdowns, and reading freshness.
func (s Snapshot) Dashboard(o DashboardOptions) string {
	if len(s.Windows()) == 0 {
		return emptyDashboardHint(o.Profile)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "quotapace dashboard (%s)\n", s.Now.UTC().Format("2006-01-02 15:04 UTC"))
	for _, ps := range s.Profiles {
		for _, ws := range ps.Windows {
			b.WriteByte('\n')
			writeDashboardWindow(&b, ps, ws, s.Now, o)
		}
	}
	return b.String()
}

func emptyDashboardHint(profile string) string {
	p := profile
	if p == "" {
		p = "work"
	}
	var b strings.Builder
	if profile != "" {
		fmt.Fprintf(&b, "No quota data for profile %q.\n\n", profile)
	} else {
		b.WriteString("No quota data yet.\n\n")
	}
	b.WriteString("Record a reading and start a pacing plan:\n")
	fmt.Fprintf(&b, "  quotapace record --profile %s --window 7d --percent 25 --resets-in 5d\n", p)
	fmt.Fprintf(&b, "  quotapace plan start --profile %s --window 7d\n", p)
	return b.String()
}

func writeDashboardWindow(b *strings.Builder, ps ProfileStatus, ws WindowStatus, now time.Time, o DashboardOptions) {
	hasPlan := ws.Plan != nil && !ws.Plan.Implicit
	isStale, age := readingStaleness(ws.Latest, now, o.Stale)
	fmt.Fprintf(b, "%s  %s  [%s]\n", ps.Profile, ws.Window, dashboardBadge(ws, hasPlan, isStale))

	chartStart, chartEnd, loc := dashboardBounds(ws)
	if chartEnd.After(chartStart) {
		writeDashboardChart(b, ps.Offset, ws, hasPlan, chartStart, chartEnd, now, loc, o)
	}
	writeDashboardLegend(b, hasPlan, o)
	writeDashboardPlanLine(b, ps.Offset, ws, hasPlan, isStale)
	writeDashboardResetLine(b, chartEnd, now, loc)
	writeDashboardFreshnessLine(b, ws.Latest, isStale, age, o.Stale)
}

func writeDashboardLegend(b *strings.Builder, hasPlan bool, o DashboardOptions) {
	if o.ASCII {
		if hasPlan {
			fmt.Fprintf(b, "  Legend: %s sample  %s plan  %s projection\n",
				paintANSI(o.Color, ansiSample, "*"),
				paintANSI(o.Color, ansiPlan, "."),
				paintANSI(o.Color, ansiProjection, ":"))
			return
		}
		fmt.Fprintf(b, "  Legend: %s sample\n", paintANSI(o.Color, ansiSample, "*"))
		return
	}
	if !hasPlan {
		fmt.Fprintf(b, "  Legend: %s sample\n", paintANSI(o.Color, ansiSample, "⠒⠒"))
		return
	}
	fmt.Fprintf(b, "  Legend: %s sample  %s plan  %s projection",
		paintANSI(o.Color, ansiSample, "⠒⠒"),
		paintANSI(o.Color, ansiPlan, "⠂⠂"),
		paintANSI(o.Color, ansiProjection, "⠒"))
	if o.Color {
		fmt.Fprintf(b, "  %s overlap", paintANSI(true, ansiOverlap, "⠶"))
	}
	b.WriteByte('\n')
}

func paintANSI(color bool, code, text string) string {
	if !color || code == "" || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func readingStaleness(latest *Latest, now time.Time, stale time.Duration) (bool, time.Duration) {
	if latest == nil {
		return true, 0
	}
	age := now.Sub(latest.At)
	return stale > 0 && age > stale, age
}

func dashboardBadge(ws WindowStatus, hasPlan, isStale bool) string {
	if !hasPlan {
		switch {
		case ws.Latest == nil:
			return "no plan, missing"
		case isStale:
			return "no plan, stale"
		default:
			return "no plan"
		}
	}
	if isStale && ws.Latest != nil {
		return ws.State + ", stale"
	}
	return ws.State
}

func dashboardBounds(ws WindowStatus) (start, end time.Time, loc *time.Location) {
	loc = time.UTC
	if ws.Plan != nil {
		if l, err := ws.plan.Location(); err == nil && l != nil {
			loc = l
		}
		return ws.Plan.BaselineAt, ws.Plan.ResetsAt, loc
	}
	if ws.Latest != nil {
		if length, err := WindowLength(ws.Window); err == nil {
			return ws.Latest.ResetsAt.Add(-length), ws.Latest.ResetsAt, loc
		}
		return ws.Latest.At, ws.Latest.ResetsAt, loc
	}
	return time.Time{}, time.Time{}, loc
}

type chartGrid [dashboardChartRows][dashboardChartCols]byte

type brailleLayer uint8

const (
	layerSample brailleLayer = 1 << iota
	layerPlan
	layerProjection
)

type brailleCell struct {
	dots   uint8
	layers brailleLayer
}

type brailleGrid [dashboardChartRows][dashboardChartCols]brailleCell

func (g *brailleGrid) set(x, y int, layer brailleLayer) {
	if x < 0 || x >= dashboardDotCols || y < 0 || y >= dashboardDotRows {
		return
	}
	r := y / brailleCellHeight
	c := x / brailleCellWidth
	dy := (brailleCellHeight - 1) - (y % brailleCellHeight)
	dx := x % brailleCellWidth
	g[r][c].dots |= brailleDotBits[dy][dx]
	g[r][c].layers |= layer
}

func (g *brailleGrid) drawLine(x0, y0, x1, y1 int, layer brailleLayer) {
	dx := x1 - x0
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y0
	if dy < 0 {
		dy = -dy
	}
	dy = -dy
	sx := -1
	if x0 < x1 {
		sx = 1
	}
	sy := -1
	if y0 < y1 {
		sy = 1
	}
	err := dx + dy
	for {
		g.set(x0, y0, layer)
		if x0 == x1 && y0 == y1 {
			return
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

func layerColor(layers brailleLayer) string {
	if layers&(layers-1) != 0 {
		return ansiOverlap
	}
	switch layers {
	case layerSample:
		return ansiSample
	case layerPlan:
		return ansiPlan
	case layerProjection:
		return ansiProjection
	default:
		return ""
	}
}

func writeDashboardChart(b *strings.Builder, offset float64, ws WindowStatus, hasPlan bool, start, end, now time.Time, loc *time.Location, o DashboardOptions) {
	span := end.Sub(start)
	if o.ASCII {
		grid := newChartGrid()
		if hasPlan {
			plotPlanLine(&grid, ws, start, span)
			plotProjectionLine(&grid, ws, start, end, span)
		}
		plotSamples(&grid, offset, ws, start, span)
		renderChartRows(b, &grid, o.Color)
	} else {
		var grid brailleGrid
		if hasPlan {
			plotBraillePlanLine(&grid, ws, start, span)
			plotBrailleProjectionLine(&grid, ws, start, end, span)
		}
		plotBrailleSamples(&grid, offset, ws, start, span)
		renderBrailleChartRows(b, &grid, o.Color)
	}
	renderChartAxis(b, start, end, now, span, loc)
}

func plotBraillePlanLine(grid *brailleGrid, ws WindowStatus, start time.Time, span time.Duration) {
	// Dotted reference line: one dot per cell on the left sub-column.
	for x := 0; x < dashboardDotCols; x += 2 {
		t := dotColTime(start, span, x)
		grid.set(x, pctDotY(ws.plan.OnTrack(t)), layerPlan)
	}
}

func plotBrailleProjectionLine(grid *brailleGrid, ws WindowStatus, start, end time.Time, span time.Duration) {
	if ws.Projection == nil || !end.After(ws.Projection.At) {
		return
	}
	projSpan := end.Sub(ws.Projection.At)
	// Dashed projection line: 2 sub-pixels on, 2 sub-pixels off.
	firstX := -1
	var prevX, prevY int
	hasPrev := false
	for x := range dashboardDotCols {
		t := dotColTime(start, span, x)
		if t.Before(ws.Projection.At) || t.After(end) {
			continue
		}
		if firstX < 0 {
			firstX = x
		}
		if (x-firstX)%4 >= 2 {
			hasPrev = false
			continue
		}
		frac := float64(t.Sub(ws.Projection.At)) / float64(projSpan)
		pct := ws.Projection.Percent + (ws.Projection.Projected-ws.Projection.Percent)*frac
		y := pctDotY(pct)
		if hasPrev {
			grid.drawLine(prevX, prevY, x, y, layerProjection)
		} else {
			grid.set(x, y, layerProjection)
		}
		prevX, prevY, hasPrev = x, y, true
	}
}

type dotPoint struct {
	x, y int
}

func plotBrailleSamples(grid *brailleGrid, offset float64, ws WindowStatus, start time.Time, span time.Duration) {
	var pts []dotPoint
	var lastAt time.Time
	var lastPct float64
	hasLast := false
	for _, r := range ws.History.Readings {
		if x, ok := timeDotX(r.At, start, span); ok {
			pct := r.Percent + offset
			pts = append(pts, dotPoint{x: x, y: pctDotY(pct)})
			lastAt, lastPct, hasLast = r.At, pct, true
		}
	}
	if ws.Latest != nil {
		pct := ws.Latest.Percent + offset
		if !hasLast || !ws.Latest.At.Equal(lastAt) || pct != lastPct {
			if x, ok := timeDotX(ws.Latest.At, start, span); ok {
				pts = append(pts, dotPoint{x: x, y: pctDotY(pct)})
			}
		}
	}
	if len(pts) == 0 {
		return
	}
	if len(pts) == 1 {
		grid.set(pts[0].x, pts[0].y, layerSample)
		return
	}
	for i := 1; i < len(pts); i++ {
		grid.drawLine(pts[i-1].x, pts[i-1].y, pts[i].x, pts[i].y, layerSample)
	}
}

func renderBrailleChartRows(b *strings.Builder, grid *brailleGrid, color bool) {
	for r := dashboardChartRows - 1; r >= 0; r-- {
		writeYAxisLabel(b, r)
		last := -1
		for c := dashboardChartCols - 1; c >= 0; c-- {
			if grid[r][c].dots != 0 {
				last = c
				break
			}
		}
		active := ""
		for c := 0; c <= last; c++ {
			cell := grid[r][c]
			if cell.dots == 0 {
				if active != "" {
					b.WriteString("\x1b[0m")
					active = ""
				}
				b.WriteByte(' ')
				continue
			}
			want := ""
			if color {
				want = layerColor(cell.layers)
			}
			if want != active {
				if active != "" {
					b.WriteString("\x1b[0m")
				}
				if want != "" {
					b.WriteString("\x1b[")
					b.WriteString(want)
					b.WriteByte('m')
				}
				active = want
			}
			b.WriteRune(brailleBase + rune(cell.dots))
		}
		if active != "" {
			b.WriteString("\x1b[0m")
		}
		b.WriteByte('\n')
	}
}

func writeYAxisLabel(b *strings.Builder, r int) {
	if r%2 == 0 {
		fmt.Fprintf(b, "  %3d%% | ", r*10)
	} else {
		b.WriteString("       | ")
	}
}

func newChartGrid() chartGrid {
	var grid chartGrid
	for r := range grid {
		for c := range grid[r] {
			grid[r][c] = ' '
		}
	}
	return grid
}

func plotPlanLine(grid *chartGrid, ws WindowStatus, start time.Time, span time.Duration) {
	for c := range dashboardChartCols {
		t := colTime(start, span, c)
		grid[pctRow(ws.plan.OnTrack(t))][c] = '.'
	}
}

func plotProjectionLine(grid *chartGrid, ws WindowStatus, start, end time.Time, span time.Duration) {
	if ws.Projection == nil || !end.After(ws.Projection.At) {
		return
	}
	projSpan := end.Sub(ws.Projection.At)
	for c := range dashboardChartCols {
		t := colTime(start, span, c)
		if t.Before(ws.Projection.At) || t.After(end) {
			continue
		}
		frac := float64(t.Sub(ws.Projection.At)) / float64(projSpan)
		y := ws.Projection.Percent + (ws.Projection.Projected-ws.Projection.Percent)*frac
		grid[pctRow(y)][c] = ':'
	}
}

func plotSamples(grid *chartGrid, offset float64, ws WindowStatus, start time.Time, span time.Duration) {
	for _, r := range ws.History.Readings {
		if c, ok := timeCol(r.At, start, span); ok {
			grid[pctRow(r.Percent+offset)][c] = '*'
		}
	}
	if ws.Latest != nil {
		if c, ok := timeCol(ws.Latest.At, start, span); ok {
			grid[pctRow(ws.Latest.Percent+offset)][c] = '*'
		}
	}
}

func asciiCharColor(ch byte) string {
	switch ch {
	case '*':
		return ansiSample
	case '.':
		return ansiPlan
	case ':':
		return ansiProjection
	default:
		return ""
	}
}

func renderChartRows(b *strings.Builder, grid *chartGrid, color bool) {
	for r := dashboardChartRows - 1; r >= 0; r-- {
		writeYAxisLabel(b, r)
		line := strings.TrimRight(string(grid[r][:]), " ")
		if !color {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		active := ""
		for i := range len(line) {
			ch := line[i]
			want := asciiCharColor(ch)
			if want != active {
				if active != "" {
					b.WriteString("\x1b[0m")
				}
				if want != "" {
					b.WriteString("\x1b[")
					b.WriteString(want)
					b.WriteByte('m')
				}
				active = want
			}
			b.WriteByte(ch)
		}
		if active != "" {
			b.WriteString("\x1b[0m")
		}
		b.WriteByte('\n')
	}
}

func renderChartAxis(b *strings.Builder, start, end, now time.Time, span time.Duration, loc *time.Location) {
	axis := make([]byte, dashboardChartCols)
	for i := range axis {
		axis[i] = '-'
	}
	axis[0] = '+'
	axis[dashboardChartCols-1] = '+'
	nowCol, hasNow := timeCol(now, start, span)
	if hasNow && nowCol > 0 && nowCol < dashboardChartCols-1 {
		axis[nowCol] = '+'
	}
	b.WriteString("         ")
	b.Write(axis)
	b.WriteByte('\n')

	writeChartLabels(b, start, end, loc, nowCol, hasNow)
}

func writeChartLabels(b *strings.Builder, start, end time.Time, loc *time.Location, nowCol int, hasNow bool) {
	startLabel := start.In(loc).Format("Jan 02 15:04")
	endLabel := end.In(loc).Format("Jan 02 15:04")
	buf := make([]byte, dashboardChartCols)
	for i := range buf {
		buf[i] = ' '
	}
	copy(buf, startLabel)
	endPos := dashboardChartCols - len(endLabel)
	if endPos > len(startLabel) {
		copy(buf[endPos:], endLabel)
	}
	if hasNow {
		nowPos := nowCol - 1
		if nowPos > len(startLabel)+1 && nowPos+3 < endPos-1 {
			copy(buf[nowPos:], "now")
		}
	}
	b.WriteString("         ")
	b.WriteString(strings.TrimRight(string(buf), " "))
	b.WriteByte('\n')
}

func colTime(start time.Time, span time.Duration, col int) time.Time {
	return start.Add(time.Duration(float64(span) * float64(col) / float64(dashboardChartCols-1)))
}

func dotColTime(start time.Time, span time.Duration, x int) time.Time {
	return start.Add(time.Duration(float64(span) * float64(x) / float64(dashboardDotCols-1)))
}

func timeCol(t, start time.Time, span time.Duration) (int, bool) {
	end := start.Add(span)
	if span <= 0 || t.Before(start) || t.After(end) {
		return 0, false
	}
	col := int(math.Round(float64(t.Sub(start)) / float64(span) * float64(dashboardChartCols-1)))
	return max(0, min(dashboardChartCols-1, col)), true
}

func timeDotX(t, start time.Time, span time.Duration) (int, bool) {
	end := start.Add(span)
	if span <= 0 || t.Before(start) || t.After(end) {
		return 0, false
	}
	x := int(math.Round(float64(t.Sub(start)) / float64(span) * float64(dashboardDotCols-1)))
	return max(0, min(dashboardDotCols-1, x)), true
}

func pctRow(pct float64) int {
	clamped := max(0, min(Limit, pct))
	return int(math.Round(clamped / Limit * float64(dashboardChartRows-1)))
}

func pctDotY(pct float64) int {
	clamped := max(0, min(Limit, pct))
	return int(math.Round(clamped / Limit * float64(dashboardDotRows-1)))
}

func writeDashboardPlanLine(b *strings.Builder, offset float64, ws WindowStatus, hasPlan, isStale bool) {
	if !hasPlan {
		if ws.Latest != nil {
			fmt.Fprintf(b, "  Plan: none (current %.0f%%)\n", ws.Latest.Percent+offset)
			return
		}
		b.WriteString("  Plan: none (no reading)\n")
		return
	}
	if ws.Projection == nil {
		fmt.Fprintf(b, "  Plan: no reading vs %.0f%% on-track | %s | target %.0f%%\n",
			ws.Plan.OnTrack, ws.State, ws.Plan.Target)
		return
	}
	gap := ws.Plan.OnTrack - ws.Projection.Percent
	state := ws.State
	if isStale {
		state = "stale"
	}
	fmt.Fprintf(b, "  Plan: %.0f%% vs %.0f%% on-track (gap %+.1f pts) %s | target %.0f%%, projected %.0f%%\n",
		ws.Projection.Percent, ws.Plan.OnTrack, gap, state, ws.Plan.Target, ws.Projection.Projected)
}

func writeDashboardResetLine(b *strings.Builder, resetsAt, now time.Time, loc *time.Location) {
	if resetsAt.IsZero() {
		b.WriteString("  Reset: unknown\n")
		return
	}
	stamp := resetsAt.In(loc).Format("2006-01-02 15:04 MST")
	if resetsAt.After(now) {
		fmt.Fprintf(b, "  Reset: in %s (%s)\n", formatSpan(resetsAt.Sub(now)), stamp)
		return
	}
	fmt.Fprintf(b, "  Reset: passed %s ago (%s)\n", formatSpan(now.Sub(resetsAt)), stamp)
}

func writeDashboardFreshnessLine(b *strings.Builder, latest *Latest, isStale bool, age, stale time.Duration) {
	if latest == nil {
		b.WriteString("  Freshness: no reading (stale)\n")
		return
	}
	src := ""
	if latest.Source != "" {
		src = " (" + latest.Source + ")"
	}
	if isStale {
		fmt.Fprintf(b, "  Freshness: %s ago (stale, > %s)%s\n", formatSpan(age), formatSpan(stale), src)
		return
	}
	fmt.Fprintf(b, "  Freshness: %s ago%s\n", formatSpan(age), src)
}

func formatSpan(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= 24*time.Hour {
		days := int(d / (24 * time.Hour))
		remHours := int((d % (24 * time.Hour)) / time.Hour)
		if remHours == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd%dh", days, remHours)
	}
	if d >= time.Hour {
		h := int(d / time.Hour)
		m := int((d % time.Hour) / time.Minute)
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

package service

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxLaunchdCalendarEntries = 1024

type cronFieldSpec struct {
	name  string
	min   int
	max   int
	names map[string]int
	wrap7 bool // true for day-of-week where 7 == 0 (Sunday)
}

var (
	cronMinuteSpec = cronFieldSpec{name: "minute", min: 0, max: 59}
	cronHourSpec   = cronFieldSpec{name: "hour", min: 0, max: 23}
	cronDOMSpec    = cronFieldSpec{name: "day-of-month", min: 1, max: 31}
	cronMonthSpec  = cronFieldSpec{
		name: "month",
		min:  1,
		max:  12,
		names: map[string]int{
			"jan": 1, "feb": 2, "mar": 3, "apr": 4,
			"may": 5, "jun": 6, "jul": 7, "aug": 8,
			"sep": 9, "oct": 10, "nov": 11, "dec": 12,
		},
	}
	cronDOWSpec = cronFieldSpec{
		name:  "day-of-week",
		min:   0,
		max:   7,
		wrap7: true,
		names: map[string]int{
			"sun": 0, "mon": 1, "tue": 2, "wed": 3,
			"thu": 4, "fri": 5, "sat": 6,
		},
	}
)

var systemdWeekdays = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

type cronField struct {
	wildcard bool
	values   []int
	raw      string
}

type cronExpr struct {
	minute cronField
	hour   cronField
	dom    cronField
	month  cronField
	dow    cronField
}

// parseCronExpr validates and parses a standard 5-field cron expression:
// minute hour day-of-month month day-of-week.
func parseCronExpr(expr string) (cronExpr, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return cronExpr{}, fmt.Errorf("expected 5 fields (min hour dom month dow), got %d", len(fields))
	}
	minute, err := parseCronField(fields[0], cronMinuteSpec)
	if err != nil {
		return cronExpr{}, err
	}
	hour, err := parseCronField(fields[1], cronHourSpec)
	if err != nil {
		return cronExpr{}, err
	}
	dom, err := parseCronField(fields[2], cronDOMSpec)
	if err != nil {
		return cronExpr{}, err
	}
	month, err := parseCronField(fields[3], cronMonthSpec)
	if err != nil {
		return cronExpr{}, err
	}
	dow, err := parseCronField(fields[4], cronDOWSpec)
	if err != nil {
		return cronExpr{}, err
	}
	return cronExpr{
		minute: minute,
		hour:   hour,
		dom:    dom,
		month:  month,
		dow:    dow,
	}, nil
}

func parseCronField(raw string, spec cronFieldSpec) (cronField, error) {
	if raw == "" {
		return cronField{}, fmt.Errorf("empty %s field", spec.name)
	}
	if raw == "*" {
		return cronField{wildcard: true, raw: "*"}, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[int]struct{})
	for _, part := range parts {
		if part == "" {
			return cronField{}, fmt.Errorf("invalid %s field %q: empty list item", spec.name, raw)
		}
		vals, err := parseCronItem(part, spec)
		if err != nil {
			return cronField{}, err
		}
		for _, v := range vals {
			if spec.wrap7 && v == 7 {
				v = 0
			}
			seen[v] = struct{}{}
		}
	}
	values := make([]int, 0, len(seen))
	for v := range seen {
		values = append(values, v)
	}
	slices.Sort(values)
	return cronField{values: values, raw: raw}, nil
}

func parseCronItem(item string, spec cronFieldSpec) ([]int, error) {
	rangePart, stepPart, hasStep := strings.Cut(item, "/")
	if hasStep && strings.Contains(stepPart, "/") {
		return nil, fmt.Errorf("invalid %s item %q: multiple steps", spec.name, item)
	}
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepPart)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid %s step %q: must be a positive integer", spec.name, stepPart)
		}
		step = n
	}

	var start, end int
	switch {
	case rangePart == "*":
		start = spec.min
		end = spec.max
		if spec.wrap7 {
			// For dow, * means 0..6 (avoid duplicating Sunday 0 and 7).
			end = 6
		}
	case strings.Contains(rangePart, "-"):
		loStr, hiStr, ok := strings.Cut(rangePart, "-")
		if !ok || strings.Contains(hiStr, "-") {
			return nil, fmt.Errorf("invalid %s range %q", spec.name, rangePart)
		}
		lo, err := parseCronAtom(loStr, spec)
		if err != nil {
			return nil, err
		}
		hi, err := parseCronAtom(hiStr, spec)
		if err != nil {
			return nil, err
		}
		if lo > hi {
			return nil, fmt.Errorf("invalid %s range %q: start %d > end %d", spec.name, rangePart, lo, hi)
		}
		start, end = lo, hi
	default:
		val, err := parseCronAtom(rangePart, spec)
		if err != nil {
			return nil, err
		}
		start = val
		if hasStep {
			end = spec.max
			if spec.wrap7 {
				end = 6
			}
		} else {
			end = val
		}
	}

	var vals []int
	for v := start; v <= end; v += step {
		vals = append(vals, v)
	}
	return vals, nil
}

func parseCronAtom(s string, spec cronFieldSpec) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("invalid %s value %q", spec.name, s)
	}
	if spec.names != nil {
		if v, ok := spec.names[strings.ToLower(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid %s value %q", spec.name, s)
	}
	if v < spec.min || v > spec.max {
		return 0, fmt.Errorf("%s value %d out of range [%d, %d]", spec.name, v, spec.min, spec.max)
	}
	return v, nil
}

// normalized returns the canonical 5-field cron string with single spaces.
func (c cronExpr) normalized() string {
	return strings.Join([]string{c.minute.raw, c.hour.raw, c.dom.raw, c.month.raw, c.dow.raw}, " ")
}

// systemdOnCalendar converts the 5-field cron expression into one or two
// systemd OnCalendar expressions. When both dom and dow are restricted, two
// expressions are emitted to match Vixie cron union (OR) semantics.
func (c cronExpr) systemdOnCalendar() []string {
	month := formatSystemdField(c.month, 2)
	dom := formatSystemdField(c.dom, 2)
	hour := formatSystemdField(c.hour, 2)
	minute := formatSystemdField(c.minute, 2)
	dow := formatSystemdDOW(c.dow)

	if !c.dom.wildcard && !c.dow.wildcard {
		return []string{
			fmt.Sprintf("*-%s-%s %s:%s:00", month, dom, hour, minute),
			fmt.Sprintf("%s *-%s-* %s:%s:00", dow, month, hour, minute),
		}
	}
	cal := fmt.Sprintf("*-%s-%s %s:%s:00", month, dom, hour, minute)
	if !c.dow.wildcard {
		cal = dow + " " + cal
	}
	return []string{cal}
}

func formatSystemdField(f cronField, width int) string {
	if f.wildcard {
		return "*"
	}
	// Preserve simple "*/step" forms cleanly using systemd's "min/step" syntax
	// when possible; otherwise emit compact ranges/lists from expanded values.
	return formatIntRuns(f.values, width)
}

func formatIntRuns(vals []int, width int) string {
	if len(vals) == 0 {
		return "*"
	}
	fmtVal := func(v int) string {
		if width == 2 {
			return fmt.Sprintf("%02d", v)
		}
		return strconv.Itoa(v)
	}
	var parts []string
	i := 0
	for i < len(vals) {
		j := i
		for j+1 < len(vals) && vals[j+1] == vals[j]+1 {
			j++
		}
		if j-i >= 2 {
			parts = append(parts, fmtVal(vals[i])+".."+fmtVal(vals[j]))
		} else {
			for k := i; k <= j; k++ {
				parts = append(parts, fmtVal(vals[k]))
			}
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

func formatSystemdDOW(f cronField) string {
	if f.wildcard || len(f.values) == 0 {
		return ""
	}
	var parts []string
	i := 0
	for i < len(f.values) {
		j := i
		for j+1 < len(f.values) && f.values[j+1] == f.values[j]+1 {
			j++
		}
		if j-i >= 2 {
			parts = append(parts, systemdWeekdays[f.values[i]]+".."+systemdWeekdays[f.values[j]])
		} else {
			for k := i; k <= j; k++ {
				parts = append(parts, systemdWeekdays[f.values[k]])
			}
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// calendarInterval mirrors launchd's StartCalendarInterval dictionary keys.
type calendarInterval struct {
	Month   *int
	Day     *int
	Weekday *int
	Hour    *int
	Minute  *int
}

func (c cronExpr) launchdCalendarIntervals() ([]calendarInterval, error) {
	if !c.dom.wildcard && !c.dow.wildcard {
		// Vixie cron OR semantics when both dom and dow are restricted.
		byDOM, err := expandCalendar(c.month, c.dom, cronField{wildcard: true}, c.hour, c.minute)
		if err != nil {
			return nil, err
		}
		byDOW, err := expandCalendar(c.month, cronField{wildcard: true}, c.dow, c.hour, c.minute)
		if err != nil {
			return nil, err
		}
		if len(byDOM)+len(byDOW) > maxLaunchdCalendarEntries {
			return nil, fmt.Errorf("cron expression expands to %d launchd calendar entries (max %d)", len(byDOM)+len(byDOW), maxLaunchdCalendarEntries)
		}
		return append(byDOM, byDOW...), nil
	}
	return expandCalendar(c.month, c.dom, c.dow, c.hour, c.minute)
}

func expandCalendar(month, dom, dow, hour, minute cronField) ([]calendarInterval, error) {
	months := fieldOptions(month)
	days := fieldOptions(dom)
	weekdays := fieldOptions(dow)
	hours := fieldOptions(hour)
	minutes := fieldOptions(minute)

	total := len(months) * len(days) * len(weekdays) * len(hours) * len(minutes)
	if total > maxLaunchdCalendarEntries {
		return nil, fmt.Errorf("cron expression expands to %d launchd calendar entries (max %d)", total, maxLaunchdCalendarEntries)
	}

	out := make([]calendarInterval, 0, total)
	for _, mo := range months {
		for _, d := range days {
			for _, wd := range weekdays {
				for _, h := range hours {
					for _, mi := range minutes {
						out = append(out, calendarInterval{
							Month:   mo,
							Day:     d,
							Weekday: wd,
							Hour:    h,
							Minute:  mi,
						})
					}
				}
			}
		}
	}
	return out, nil
}

func fieldOptions(f cronField) []*int {
	if f.wildcard {
		return []*int{nil}
	}
	opts := make([]*int, len(f.values))
	for i, v := range f.values {
		val := v
		opts[i] = &val
	}
	return opts
}

// intervalToCron converts a whole-minute Schedule Interval into a 5-field cron expression.
func intervalToCron(d time.Duration) (string, error) {
	if d < time.Minute {
		return "", fmt.Errorf("cron requires interval >= 1m, got %s", d)
	}
	if d%time.Minute != 0 {
		return "", fmt.Errorf("cron requires a whole-minute interval, got %s (use Cron for custom schedules)", d)
	}
	mins := int(d / time.Minute)
	switch {
	case mins == 1:
		return "* * * * *", nil
	case mins < 60:
		return fmt.Sprintf("*/%d * * * *", mins), nil
	case mins == 60:
		return "0 * * * *", nil
	case mins%60 == 0 && mins/60 < 24:
		return fmt.Sprintf("0 */%d * * *", mins/60), nil
	case mins == 24*60:
		return "0 0 * * *", nil
	case mins%(24*60) == 0 && mins/(24*60) <= 31:
		return fmt.Sprintf("0 0 */%d * *", mins/(24*60)), nil
	default:
		return "", fmt.Errorf("interval %s cannot be expressed cleanly as a 5-field cron schedule; specify Cron explicitly", d)
	}
}

package gh

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	executor "github.com/jaeyeom/go-cmdexec"
)

var (
	rateLimitResetEpochRE    = regexp.MustCompile(`(?im)\bx-ratelimit-reset\s*[:=]\s*(\d+)\b`)
	rateLimitResetRFC3339RE  = regexp.MustCompile(`(?i)\b(?:reset_at|resets?\s+at)\s*[:=]?\s*(\d{4}-\d{2}-\d{2}T[0-9:.]+(?:Z|[+-]\d{2}:\d{2}))`)
	throttleCooldownRemainRE = regexp.MustCompile(`(?i)cooldown active\s*\(\s*([0-9a-zA-Z.]+)\s+remaining`)
)

// RateLimitResetFromError extracts a GitHub rate-limit reset timestamp from
// err (and any wrapped ProcError stderr/stdout) when present.
func RateLimitResetFromError(err error, now time.Time) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	var b strings.Builder
	b.WriteString(err.Error())
	var procErr *ProcError
	if errors.As(err, &procErr) && procErr != nil {
		if procErr.Stderr != "" {
			b.WriteByte('\n')
			b.WriteString(procErr.Stderr)
		}
		if procErr.Stdout != "" {
			b.WriteByte('\n')
			b.WriteString(procErr.Stdout)
		}
	}
	return ParseRateLimitReset(b.String(), now)
}

// ParseRateLimitReset extracts a rate-limit reset time from gh or wrapper
// output. It recognizes X-RateLimit-Reset epoch headers, RFC3339 reset_at /
// "resets at" timestamps, Retry-After headers (seconds or HTTP-date), and
// gh-throttle cooldown remaining durations.
func ParseRateLimitReset(text string, now time.Time) (time.Time, bool) {
	if strings.TrimSpace(text) == "" {
		return time.Time{}, false
	}
	now = now.UTC()
	if m := rateLimitResetEpochRE.FindStringSubmatch(text); m != nil {
		if epoch, err := strconv.ParseInt(m[1], 10, 64); err == nil && epoch > 0 {
			return time.Unix(epoch, 0).UTC(), true
		}
	}
	if m := rateLimitResetRFC3339RE.FindStringSubmatch(text); m != nil {
		if ts, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
			return ts.UTC(), true
		}
	}
	if v, ok := parseRetryAfterKey(text, "retry-after"); ok {
		return retryAfterResetTime(v, now), true
	}
	if v, ok := parseRetryAfterKey(text, "retry after"); ok {
		return retryAfterResetTime(v, now), true
	}
	if m := throttleCooldownRemainRE.FindStringSubmatch(text); m != nil {
		if d, err := time.ParseDuration(m[1]); err == nil && d >= 0 {
			return now.Add(d).UTC(), true
		}
	}
	return time.Time{}, false
}

func retryAfterResetTime(v retryAfterValue, now time.Time) time.Time {
	if v.isDate {
		return v.when.UTC()
	}
	return now.Add(v.delay).UTC()
}

// RateLimitReset queries `gh api rate_limit` once (without retrying) and
// returns the latest reset timestamp among exhausted resources (remaining == 0).
// If `gh api rate_limit` fails with a rate-limit cooldown message carrying a
// reset or remaining duration, that timestamp is returned instead.
func (c *Client) RateLimitReset(ctx context.Context) (time.Time, bool) {
	if c == nil || c.exec == nil || ctx.Err() != nil {
		return time.Time{}, false
	}
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	result, err := c.exec.Execute(ctx, executor.ToolConfig{
		Command: c.bin,
		Args:    []string{"api", "rate_limit"},
		Timeout: defaultCallTimeout,
	})
	if err != nil || result == nil {
		return time.Time{}, false
	}
	if result.ExitCode != 0 {
		return ParseRateLimitReset(result.Stderr+"\n"+result.Output, nowFn())
	}
	var payload struct {
		Resources map[string]struct {
			Remaining int   `json:"remaining"`
			Reset     int64 `json:"reset"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(result.Output), &payload); err != nil {
		return time.Time{}, false
	}
	var maxReset int64
	for _, res := range payload.Resources {
		if res.Remaining == 0 && res.Reset > maxReset {
			maxReset = res.Reset
		}
	}
	if maxReset <= 0 {
		return time.Time{}, false
	}
	return time.Unix(maxReset, 0).UTC(), true
}

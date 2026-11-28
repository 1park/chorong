package gh

import (
	"context"
	"fmt"
	"testing"
	"time"

	executor "github.com/jaeyeom/go-cmdexec"
)

func TestParseRateLimitReset(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	epoch := now.Add(25 * time.Minute).Unix()

	tests := []struct {
		name   string
		text   string
		wantOK bool
		want   time.Time
	}{
		{
			name:   "x-ratelimit-reset header",
			text:   fmt.Sprintf("HTTP 403 API rate limit exceeded\nX-RateLimit-Reset: %d\n", epoch),
			wantOK: true,
			want:   time.Unix(epoch, 0).UTC(),
		},
		{
			name:   "retry-after seconds",
			text:   "HTTP 403 secondary rate limit\nRetry-After: 180\n",
			wantOK: true,
			want:   now.Add(3 * time.Minute),
		},
		{
			name:   "retry-after http date",
			text:   "HTTP 429 Too Many Requests\nRetry-After: Sat, 28 Nov 2026 12:15:00 GMT\n",
			wantOK: true,
			want:   time.Date(2026, 11, 28, 12, 15, 0, 0, time.UTC),
		},
		{
			name:   "rfc3339 resets at",
			text:   "API rate limit exceeded; resets at 2026-11-28T12:40:00Z",
			wantOK: true,
			want:   time.Date(2026, 11, 28, 12, 40, 0, 0, time.UTC),
		},
		{
			name:   "gh-throttle cooldown remaining",
			text:   "gh-throttle: rate limit cooldown active (7m30s remaining; not an auth failure) [GH_THROTTLE_RATE_LIMITED]\n",
			wantOK: true,
			want:   now.Add(7*time.Minute + 30*time.Second),
		},
		{
			name:   "unknown reset time",
			text:   "API rate limit already exceeded for user ID 12345",
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ParseRateLimitReset(tc.text, now)
			if ok != tc.wantOK {
				t.Fatalf("ParseRateLimitReset(%q) ok = %v, want %v (got %v)", tc.text, ok, tc.wantOK, got)
			}
			if tc.wantOK && !got.Equal(tc.want) {
				t.Fatalf("ParseRateLimitReset(%q) = %s, want %s", tc.text, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
		})
	}
}

func TestRateLimitResetFromError(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(18 * time.Minute)
	procErr := &ProcError{
		ExitCode: 1,
		Stderr:   fmt.Sprintf("gh: HTTP 403 API rate limit exceeded\nX-RateLimit-Reset: %d\n", resetAt.Unix()),
	}
	wrapped := fmt.Errorf("scan: %w: %w", ErrRateLimited, procErr)
	got, ok := RateLimitResetFromError(wrapped, now)
	if !ok || !got.Equal(resetAt) {
		t.Fatalf("RateLimitResetFromError = %v, %v; want %v, true", got, ok, resetAt)
	}
	if !IsRateLimited(&ProcError{ExitCode: 1, Stderr: "HTTP 429"}) {
		t.Fatal("IsRateLimited(HTTP 429) = false, want true")
	}
}

func TestClientRateLimitReset(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	coreReset := now.Add(15 * time.Minute).Unix()
	graphqlReset := now.Add(22 * time.Minute).Unix()

	t.Run("picks latest reset among exhausted resources", func(t *testing.T) {
		t.Parallel()
		fx := &stubExec{
			fn: func(cfg executor.ToolConfig) (*executor.ExecutionResult, error) {
				return &executor.ExecutionResult{
					ExitCode: 0,
					Output: fmt.Sprintf(`{"resources":{"core":{"remaining":0,"reset":%d},"graphql":{"remaining":0,"reset":%d},"search":{"remaining":30,"reset":%d}}}`,
						coreReset, graphqlReset, now.Add(time.Hour).Unix()),
				}, nil
			},
		}
		client := NewClient(fx, "gh")
		client.now = func() time.Time { return now }
		got, ok := client.RateLimitReset(context.Background())
		if !ok || !got.Equal(time.Unix(graphqlReset, 0).UTC()) {
			t.Fatalf("RateLimitReset = %v, %v; want %v, true", got, ok, time.Unix(graphqlReset, 0).UTC())
		}
	})

	t.Run("parses gh-throttle cooldown on non-zero exit", func(t *testing.T) {
		t.Parallel()
		fx := &stubExec{
			fn: func(cfg executor.ToolConfig) (*executor.ExecutionResult, error) {
				return &executor.ExecutionResult{
					ExitCode: 75,
					Stderr:   "gh-throttle: rate limit cooldown active (9m remaining; not an auth failure) [GH_THROTTLE_RATE_LIMITED]\n",
				}, nil
			},
		}
		client := NewClient(fx, "gh")
		client.now = func() time.Time { return now }
		got, ok := client.RateLimitReset(context.Background())
		if !ok || !got.Equal(now.Add(9*time.Minute)) {
			t.Fatalf("RateLimitReset = %v, %v; want %v, true", got, ok, now.Add(9*time.Minute))
		}
	})

	t.Run("unknown when no exhausted resource", func(t *testing.T) {
		t.Parallel()
		fx := &stubExec{
			fn: func(cfg executor.ToolConfig) (*executor.ExecutionResult, error) {
				return &executor.ExecutionResult{
					ExitCode: 0,
					Output:   `{"resources":{"core":{"remaining":4999,"reset":1795700000}}}`,
				}, nil
			},
		}
		client := NewClient(fx, "gh")
		client.now = func() time.Time { return now }
		if got, ok := client.RateLimitReset(context.Background()); ok {
			t.Fatalf("RateLimitReset = %v, true; want false", got)
		}
	})
}

type stubExec struct {
	fn func(executor.ToolConfig) (*executor.ExecutionResult, error)
}

func (s *stubExec) Execute(_ context.Context, cfg executor.ToolConfig) (*executor.ExecutionResult, error) {
	return s.fn(cfg)
}

func (*stubExec) IsAvailable(_ string) bool { return true }

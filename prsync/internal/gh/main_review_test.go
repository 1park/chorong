package gh

import (
	"context"
	"errors"
	"testing"
	"time"

	executor "github.com/jaeyeom/go-cmdexec"
)

func TestMainReviewTimeline(t *testing.T) {
	t.Parallel()

	t.Run("decodes reviews and comments with author types and URLs", func(t *testing.T) {
		t.Parallel()
		raw := `{
			"data":{"repository":{"pullRequest":{
				"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
					{"id":"PRR_1","author":{"__typename":"User","login":"alice"},"state":"COMMENTED","body":"Please refactor X","url":"https://github.com/acme/widgets/pull/42#pullrequestreview-1","submittedAt":"2026-06-01T10:00:00Z"},
					{"id":"PRR_2","author":{"__typename":"Bot","login":"coderabbitai"},"state":"COMMENTED","body":"Bot summary","url":"https://github.com/acme/widgets/pull/42#pullrequestreview-2","submittedAt":"2026-06-01T10:05:00Z"},
					{"id":"PRR_3","author":null,"state":"APPROVED","body":"","url":"https://github.com/acme/widgets/pull/42#pullrequestreview-3","submittedAt":null}
				]},
				"comments":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
					{"id":"IC_1","author":{"__typename":"User","login":"bob"},"body":"Top-level feedback","url":"https://github.com/acme/widgets/pull/42#issuecomment-1","createdAt":"2026-06-01T11:00:00Z"}
				]}
			}}}
		}`
		mock := newGHMock()
		mock.ExpectCustom(func(_ context.Context, cfg executor.ToolConfig) bool {
			return cfg.Command == testGHBin && isGraphQL(cfg.Args) && !hasCursor(cfg.Args)
		}).WillSucceed(raw, 0).Once().Build()

		got, err := NewClient(mock, testGHBin).MainReviewTimeline(context.Background(), "acme", "widgets", 42)
		if err != nil {
			t.Fatalf("MainReviewTimeline() error = %v", err)
		}
		if len(got.Reviews) != 3 {
			t.Fatalf("len(Reviews) = %d, want 3", len(got.Reviews))
		}
		r0 := got.Reviews[0]
		if r0.ID != "PRR_1" || r0.Author != "alice" || r0.AuthorType != "User" || r0.State != "COMMENTED" || r0.Body != "Please refactor X" ||
			r0.URL != "https://github.com/acme/widgets/pull/42#pullrequestreview-1" ||
			!r0.SubmittedAt.Equal(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)) {
			t.Fatalf("Reviews[0] = %+v", r0)
		}
		if got.Reviews[1].AuthorType != "Bot" || got.Reviews[1].Author != "coderabbitai" {
			t.Fatalf("Reviews[1] = %+v", got.Reviews[1])
		}
		if got.Reviews[2].Author != "" || !got.Reviews[2].SubmittedAt.IsZero() {
			t.Fatalf("Reviews[2] = %+v", got.Reviews[2])
		}
		if len(got.Comments) != 1 {
			t.Fatalf("len(Comments) = %d, want 1", len(got.Comments))
		}
		c0 := got.Comments[0]
		if c0.ID != "IC_1" || c0.Author != "bob" || c0.AuthorType != "User" || c0.Body != "Top-level feedback" ||
			c0.URL != "https://github.com/acme/widgets/pull/42#issuecomment-1" ||
			!c0.CreatedAt.Equal(time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)) {
			t.Fatalf("Comments[0] = %+v", c0)
		}
		if err := mock.AssertExpectationsMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("paginates reviews and comments", func(t *testing.T) {
		t.Parallel()
		initial := `{
			"data":{"repository":{"pullRequest":{
				"reviews":{"pageInfo":{"hasNextPage":true,"endCursor":"REV1"},"nodes":[
					{"id":"PRR_1","author":{"__typename":"User","login":"alice"},"state":"COMMENTED","body":"page 1","url":"https://github.com/acme/widgets/pull/42#pullrequestreview-1","submittedAt":"2026-06-01T08:00:00Z"}
				]},
				"comments":{"pageInfo":{"hasNextPage":true,"endCursor":"COM1"},"nodes":[
					{"id":"IC_1","author":{"__typename":"User","login":"bob"},"body":"comment 1","url":"https://github.com/acme/widgets/pull/42#issuecomment-1","createdAt":"2026-06-01T09:00:00Z"}
				]}
			}}}
		}`
		revPage2 := `{"data":{"repository":{"pullRequest":{"reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
			{"id":"PRR_2","author":{"__typename":"User","login":"alice"},"state":"APPROVED","body":"","url":"https://github.com/acme/widgets/pull/42#pullrequestreview-2","submittedAt":"2026-06-01T10:00:00Z"}
		]}}}}}`
		comPage2 := `{"data":{"repository":{"pullRequest":{"comments":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
			{"id":"IC_2","author":{"__typename":"User","login":"author"},"body":"done","url":"https://github.com/acme/widgets/pull/42#issuecomment-2","createdAt":"2026-06-01T11:00:00Z"}
		]}}}}}`

		mock := newGHMock()
		mock.ExpectCustom(func(_ context.Context, cfg executor.ToolConfig) bool {
			return cfg.Command == testGHBin && isGraphQL(cfg.Args) && !hasCursor(cfg.Args)
		}).WillSucceed(initial, 0).Once().Build()
		mock.ExpectCustom(func(_ context.Context, cfg executor.ToolConfig) bool {
			return cfg.Command == testGHBin && isGraphQL(cfg.Args) && hasCursorValue(cfg.Args, "REV1")
		}).WillSucceed(revPage2, 0).Once().Build()
		mock.ExpectCustom(func(_ context.Context, cfg executor.ToolConfig) bool {
			return cfg.Command == testGHBin && isGraphQL(cfg.Args) && hasCursorValue(cfg.Args, "COM1")
		}).WillSucceed(comPage2, 0).Once().Build()

		got, err := NewClient(mock, testGHBin).MainReviewTimeline(context.Background(), "acme", "widgets", 42)
		if err != nil {
			t.Fatalf("MainReviewTimeline() error = %v", err)
		}
		if len(got.Reviews) != 2 || got.Reviews[1].ID != "PRR_2" || got.Reviews[1].State != "APPROVED" {
			t.Fatalf("Reviews = %+v", got.Reviews)
		}
		if len(got.Comments) != 2 || got.Comments[1].ID != "IC_2" || got.Comments[1].Body != "done" {
			t.Fatalf("Comments = %+v", got.Comments)
		}
		if err := mock.AssertExpectationsMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("missing PR returns ErrNotFound", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		mock.ExpectCustom(func(_ context.Context, cfg executor.ToolConfig) bool {
			return cfg.Command == testGHBin && isGraphQL(cfg.Args)
		}).WillSucceed(`{"data":{"repository":{"pullRequest":null}}}`, 0).Once().Build()

		_, err := NewClient(mock, testGHBin).MainReviewTimeline(context.Background(), "acme", "widgets", 99)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})
}

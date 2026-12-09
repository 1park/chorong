package gh

import (
	"context"
	"errors"
	"testing"
)

func TestDefaultBranch(t *testing.T) {
	t.Parallel()

	t.Run("returns default branch name", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		mock.ExpectCommandWithArgs(testGHBin,
			"api", "graphql",
			"-f", "query="+defaultBranchQuery,
			"-F", "owner=acme",
			"-F", "repo=widgets",
		).WillSucceed(`{"data":{"repository":{"defaultBranchRef":{"name":"trunk"}}}}`, 0).Build()

		got, err := NewClient(mock, testGHBin).DefaultBranch(context.Background(), "acme/widgets")
		if err != nil {
			t.Fatalf("DefaultBranch() error = %v", err)
		}
		if got != "trunk" {
			t.Fatalf("DefaultBranch() = %q, want %q", got, "trunk")
		}
	})

	t.Run("empty repository returns empty string without error", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		mock.ExpectCommandWithArgs(testGHBin,
			"api", "graphql",
			"-f", "query="+defaultBranchQuery,
			"-F", "owner=acme",
			"-F", "repo=empty",
		).WillSucceed(`{"data":{"repository":{"defaultBranchRef":null}}}`, 0).Build()

		got, err := NewClient(mock, testGHBin).DefaultBranch(context.Background(), "acme/empty")
		if err != nil {
			t.Fatalf("DefaultBranch() error = %v", err)
		}
		if got != "" {
			t.Fatalf("DefaultBranch() = %q, want empty", got)
		}
	})

	t.Run("null repository returns ErrInaccessible", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		mock.ExpectCommandWithArgs(testGHBin,
			"api", "graphql",
			"-f", "query="+defaultBranchQuery,
			"-F", "owner=acme",
			"-F", "repo=missing",
		).WillSucceed(`{"data":{"repository":null}}`, 0).Build()

		_, err := NewClient(mock, testGHBin).DefaultBranch(context.Background(), "acme/missing")
		if !errors.Is(err, ErrInaccessible) {
			t.Fatalf("DefaultBranch() error = %v, want ErrInaccessible", err)
		}
	})

	t.Run("graphql error returns error", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		mock.ExpectCommandWithArgs(testGHBin,
			"api", "graphql",
			"-f", "query="+defaultBranchQuery,
			"-F", "owner=acme",
			"-F", "repo=widgets",
		).WillSucceed(`{"errors":[{"message":"forbidden"}]}`, 0).Build()

		_, err := NewClient(mock, testGHBin).DefaultBranch(context.Background(), "acme/widgets")
		if err == nil {
			t.Fatal("DefaultBranch() error = nil, want error")
		}
	})

	t.Run("invalid repo returns error without calling gh", func(t *testing.T) {
		t.Parallel()
		mock := newGHMock()
		_, err := NewClient(mock, testGHBin).DefaultBranch(context.Background(), "not-a-repo")
		if err == nil {
			t.Fatal("DefaultBranch() error = nil, want invalid repo error")
		}
	})
}

package gh

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const defaultBranchQuery = `query($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){defaultBranchRef{name}}}`

// DefaultBranch returns the repository's default branch name via GraphQL
// repository.defaultBranchRef.name. An empty repository (no default branch
// ref) returns an empty string with a nil error.
func (c *Client) DefaultBranch(ctx context.Context, repo string) (string, error) {
	owner, name, err := splitOwnerRepo(repo)
	if err != nil {
		return "", err
	}
	args := []string{
		"api", "graphql",
		"-f", "query=" + defaultBranchQuery,
		"-F", "owner=" + owner,
		"-F", "repo=" + name,
	}
	result, err := c.executeChecked(ctx, defaultCallTimeout, validJSONOutput, args...)
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", graphqlExecError(result)
	}
	return decodeDefaultBranch(result.Output)
}

func decodeDefaultBranch(raw string) (string, error) {
	const prefix = "decode default branch"
	data, err := decodeGraphQLData(raw, prefix)
	if err != nil {
		return "", err
	}
	var payload struct {
		Repository *struct {
			DefaultBranchRef *struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", fmt.Errorf("%s: %w", prefix, err)
	}
	if payload.Repository == nil {
		return "", fmt.Errorf("%w: repository not found", ErrInaccessible)
	}
	if payload.Repository.DefaultBranchRef == nil {
		return "", nil
	}
	return strings.TrimSpace(payload.Repository.DefaultBranchRef.Name), nil
}

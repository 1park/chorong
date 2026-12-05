package gh

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

const (
	mainReviewQuery = `query($owner:String!,$repo:String!,$num:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$num){` +
		`reviews(first:100){pageInfo{hasNextPage endCursor}nodes{id author{__typename login} state body url submittedAt}}` +
		`comments(first:100){pageInfo{hasNextPage endCursor}nodes{id author{__typename login} body url createdAt}}` +
		`}}}`

	mainReviewReviewsPageQuery  = `query($owner:String!,$repo:String!,$num:Int!,$cursor:String!){repository(owner:$owner,name:$repo){pullRequest(number:$num){reviews(first:100,after:$cursor){pageInfo{hasNextPage endCursor}nodes{id author{__typename login} state body url submittedAt}}}}}`
	mainReviewCommentsPageQuery = `query($owner:String!,$repo:String!,$num:Int!,$cursor:String!){repository(owner:$owner,name:$repo){pullRequest(number:$num){comments(first:100,after:$cursor){pageInfo{hasNextPage endCursor}nodes{id author{__typename login} body url createdAt}}}}}`
)

// MainReviewTimeline loads all PR-level reviews and top-level conversation
// comments for a pull request, paginating both connections up to
// maxReviewThreadPages.
func (c *Client) MainReviewTimeline(ctx context.Context, owner, repo string, number int) (MainReviewTimeline, error) {
	result, err := c.requireJSON(ctx, defaultCallTimeout,
		"api", "graphql",
		"-f", "query="+mainReviewQuery,
		"-F", "owner="+owner,
		"-F", "repo="+repo,
		"-F", "num="+strconv.Itoa(number),
	)
	if err != nil {
		return MainReviewTimeline{}, err
	}
	pr, err := decodeMainReviewPR(result.Output, owner, repo, number)
	if err != nil {
		return MainReviewTimeline{}, err
	}
	out := MainReviewTimeline{
		Reviews:  toPRReviews(pr.Reviews.Nodes),
		Comments: toPRComments(pr.Comments.Nodes),
	}
	if err := c.paginateMainReviewReviews(ctx, owner, repo, number, pr.Reviews.PageInfo, &out.Reviews); err != nil {
		return MainReviewTimeline{}, err
	}
	if err := c.paginateMainReviewComments(ctx, owner, repo, number, pr.Comments.PageInfo, &out.Comments); err != nil {
		return MainReviewTimeline{}, err
	}
	return out, nil
}

func (c *Client) paginateMainReviewReviews(ctx context.Context, owner, repo string, number int, info gqlPageInfo, dst *[]PRReview) error {
	for page := 1; info.HasNextPage; page++ {
		if page >= maxReviewThreadPages {
			return fmt.Errorf("main-review reviews page cap exceeded for %s/%s#%d", owner, repo, number)
		}
		pr, err := c.mainReviewPage(ctx, mainReviewReviewsPageQuery, owner, repo, number, info.EndCursor)
		if err != nil {
			return err
		}
		*dst = append(*dst, toPRReviews(pr.Reviews.Nodes)...)
		info = pr.Reviews.PageInfo
	}
	return nil
}

func (c *Client) paginateMainReviewComments(ctx context.Context, owner, repo string, number int, info gqlPageInfo, dst *[]PRComment) error {
	for page := 1; info.HasNextPage; page++ {
		if page >= maxReviewThreadPages {
			return fmt.Errorf("main-review comments page cap exceeded for %s/%s#%d", owner, repo, number)
		}
		pr, err := c.mainReviewPage(ctx, mainReviewCommentsPageQuery, owner, repo, number, info.EndCursor)
		if err != nil {
			return err
		}
		*dst = append(*dst, toPRComments(pr.Comments.Nodes)...)
		info = pr.Comments.PageInfo
	}
	return nil
}

func (c *Client) mainReviewPage(ctx context.Context, query, owner, repo string, number int, cursor string) (*gqlMainReviewPR, error) {
	result, err := c.requireJSON(ctx, defaultCallTimeout,
		"api", "graphql",
		"-f", "query="+query,
		"-F", "owner="+owner,
		"-F", "repo="+repo,
		"-F", "num="+strconv.Itoa(number),
		"-F", "cursor="+cursor,
	)
	if err != nil {
		return nil, err
	}
	return decodeMainReviewPR(result.Output, owner, repo, number)
}

func decodeMainReviewPR(raw, owner, repo string, number int) (*gqlMainReviewPR, error) {
	data, err := decodeGraphQLData(raw, "main-review timeline")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Repository *struct {
			PullRequest *gqlMainReviewPR `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode main-review timeline: %w", err)
	}
	if payload.Repository == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrInaccessible, owner, repo)
	}
	if payload.Repository.PullRequest == nil {
		return nil, fmt.Errorf("%w: %s/%s#%d", ErrNotFound, owner, repo, number)
	}
	return payload.Repository.PullRequest, nil
}

func toPRReviews(nodes []gqlMainReviewNode) []PRReview {
	out := make([]PRReview, 0, len(nodes))
	for _, n := range nodes {
		var author, authorType string
		if n.Author != nil {
			author = n.Author.Login
			authorType = n.Author.Type
		}
		var submitted time.Time
		if n.SubmittedAt != nil {
			submitted = *n.SubmittedAt
		}
		out = append(out, PRReview{
			ID:          n.ID,
			Author:      author,
			AuthorType:  authorType,
			State:       n.State,
			Body:        n.Body,
			URL:         n.URL,
			SubmittedAt: submitted,
		})
	}
	return out
}

func toPRComments(nodes []gqlMainReviewCommentNode) []PRComment {
	out := make([]PRComment, 0, len(nodes))
	for _, n := range nodes {
		var author, authorType string
		if n.Author != nil {
			author = n.Author.Login
			authorType = n.Author.Type
		}
		out = append(out, PRComment{
			ID:         n.ID,
			Author:     author,
			AuthorType: authorType,
			Body:       n.Body,
			URL:        n.URL,
			CreatedAt:  n.CreatedAt,
		})
	}
	return out
}

type gqlMainReviewPR struct {
	Reviews struct {
		PageInfo gqlPageInfo         `json:"pageInfo"`
		Nodes    []gqlMainReviewNode `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		PageInfo gqlPageInfo                `json:"pageInfo"`
		Nodes    []gqlMainReviewCommentNode `json:"nodes"`
	} `json:"comments"`
}

type gqlMainReviewActor struct {
	Type  string `json:"__typename"` //nolint:tagliatelle // GraphQL actor discriminator
	Login string `json:"login"`
}

type gqlMainReviewNode struct {
	ID          string              `json:"id"`
	Author      *gqlMainReviewActor `json:"author"`
	State       string              `json:"state"`
	Body        string              `json:"body"`
	URL         string              `json:"url"`
	SubmittedAt *time.Time          `json:"submittedAt"`
}

type gqlMainReviewCommentNode struct {
	ID        string              `json:"id"`
	Author    *gqlMainReviewActor `json:"author"`
	Body      string              `json:"body"`
	URL       string              `json:"url"`
	CreatedAt time.Time           `json:"createdAt"`
}

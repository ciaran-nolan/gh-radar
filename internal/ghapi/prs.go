package ghapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/ciaran-nolan/gh-radar/internal/state"
)

// Copilot's code-review bot, by GraphQL node ID. Stable across the login
// spellings GitHub uses on different API surfaces.
const copilotReviewerNodeID = "BOT_kgDOCnlnWA"

// prsPerPage caps PRs per query. GitHub scores a query's rate-limit cost on
// the requested page size times the nested first: values, so this sits well
// below the GraphQL max of 100 to keep each refresh cheap; FetchOpenPRs
// paginates, so busy repos still aren't truncated.
const prsPerPage = 25

// GitHub reports this cost for openPRsQuery, including short pages. Keep the
// estimate in sync with the nested connection sizes below.
const prPageCost = 26

// Nested connections aren't paginated (that would need a follow-up query per
// PR), so they take a fixed page size. Requested reviewers are few — the two
// bots plus the odd human — so 10 is ample and keeps the query's GraphQL
// rate-limit cost down; review threads take 100 to count unresolved accurately.
var openPRsQuery = fmt.Sprintf(`
query($owner: String!, $name: String!, $cursor: String) {
  rateLimit { limit remaining resetAt cost }
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: %d, after: $cursor, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        id
        number
        title
        url
        isDraft
        headRefOid
        commits(last: 1) {
          nodes {
            commit {
              committedDate
              status { contexts { context state } }
            }
          }
        }
        reviewRequests(first: 10) {
          nodes {
            requestedReviewer {
              __typename
              ... on Bot { login }
              ... on User { login }
            }
          }
        }
        reviews(last: 30) {
          nodes {
            author { login }
            state
            submittedAt
            comments { totalCount }
          }
        }
        reviewThreads(first: 100) {
          nodes {
            isResolved
            comments(first: 1) {
              nodes {
                author { login }
                createdAt
              }
            }
          }
        }
      }
    }
  }
}`, prsPerPage)

type prNode struct {
	ID         string `json:"id"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	IsDraft    bool   `json:"isDraft"`
	HeadRefOid string `json:"headRefOid"`
	Commits    struct {
		Nodes []struct {
			Commit struct {
				CommittedDate time.Time `json:"committedDate"`
				Status        *struct {
					Contexts []struct {
						Context string `json:"context"`
						State   string `json:"state"`
					} `json:"contexts"`
				} `json:"status"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *struct {
				TypeName string `json:"__typename"`
				Login    string `json:"login"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	Reviews struct {
		Nodes []struct {
			Author *struct {
				Login string `json:"login"`
			} `json:"author"`
			State       string    `json:"state"`
			SubmittedAt time.Time `json:"submittedAt"`
			Comments    struct {
				TotalCount int `json:"totalCount"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviews"`
	ReviewThreads struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
			Comments   struct {
				Nodes []struct {
					Author *struct {
						Login string `json:"login"`
					} `json:"author"`
					CreatedAt time.Time `json:"createdAt"`
				} `json:"nodes"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
}

type prQueryResponse struct {
	RateLimit struct {
		Limit     int       `json:"limit"`
		Remaining int       `json:"remaining"`
		ResetAt   time.Time `json:"resetAt"`
		Cost      int       `json:"cost"`
	} `json:"rateLimit"`
	Repository struct {
		PullRequests struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []prNode `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

// EstimateRefresh counts open PRs with a cheap query so even the first board
// refresh can be budgeted before fetching review details.
func (c *Client) EstimateRefresh(ctx context.Context, repos []string) (state.RateLimit, int, error) {
	var fields strings.Builder
	var declarations []string
	variables := make(map[string]any, 2*len(repos))
	var aliases []string
	for i, repo := range repos {
		owner, name, err := splitRepo(repo)
		if err != nil {
			continue // FetchOpenPRs reports the invalid entry with the repo name.
		}
		ownerVar, nameVar := fmt.Sprintf("owner%d", i), fmt.Sprintf("name%d", i)
		alias := fmt.Sprintf("repo%d", i)
		aliases = append(aliases, alias)
		variables[ownerVar], variables[nameVar] = owner, name
		declarations = append(declarations, "$"+ownerVar+":String!", "$"+nameVar+":String!")
		fmt.Fprintf(&fields, " %s: repository(owner:$%s,name:$%s) { pullRequests(states:OPEN) { totalCount } }", alias, ownerVar, nameVar)
	}
	query := "query"
	if len(declarations) > 0 {
		query += "(" + strings.Join(declarations, ",") + ")"
	}
	query += " { rateLimit { limit remaining resetAt }" + fields.String() + " }"
	var data map[string]json.RawMessage
	if err := c.gql.DoWithContext(ctx, query, variables, &data); err != nil {
		// A deleted or inaccessible repo must not block other repos. GraphQL
		// still returns their counts and the rate limit in a partial response.
		var gqlErr *api.GraphQLError
		if !errors.As(err, &gqlErr) || len(data["rateLimit"]) == 0 {
			return state.RateLimit{}, 0, err
		}
		for _, item := range gqlErr.Errors {
			if item.Type != "NOT_FOUND" && item.Type != "FORBIDDEN" {
				return state.RateLimit{}, 0, err
			}
		}
	}
	var limit state.RateLimit
	if err := json.Unmarshal(data["rateLimit"], &limit); err != nil {
		return limit, 0, fmt.Errorf("decoding GraphQL budget: %w", err)
	}
	if !limit.Known() {
		return limit, 0, errors.New("GitHub did not report a GraphQL budget")
	}
	pages := 0
	for _, alias := range aliases {
		var repo struct{ PullRequests struct{ TotalCount int } }
		if err := json.Unmarshal(data[alias], &repo); err != nil {
			return limit, 0, fmt.Errorf("decoding open PR count: %w", err)
		}
		pages += max(1, (repo.PullRequests.TotalCount+prsPerPage-1)/prsPerPage)
	}
	return limit, pages * max(prPageCost, int(c.prPageCost.Load())), nil
}

// FetchOpenPRs returns snapshots for every open PR in one repo, paginating
// until the connection is exhausted or the next page would breach the reserve.
func (c *Client) FetchOpenPRs(ctx context.Context, repo string, limit state.RateLimit, reserve int) ([]state.Snapshot, state.RateLimit, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, limit, err
	}

	var nodes []prNode
	var cursor any // nil on the first page: "after" is omitted
	for {
		if limit.Remaining-reserve < max(prPageCost, int(c.prPageCost.Load())) {
			return nil, limit, state.ErrRefreshBudget
		}
		var resp prQueryResponse
		err := c.gql.DoWithContext(ctx, openPRsQuery, map[string]any{
			"owner":  owner,
			"name":   name,
			"cursor": cursor,
		}, &resp)
		reported := state.RateLimit{
			Remaining: resp.RateLimit.Remaining,
			Limit:     resp.RateLimit.Limit,
			ResetAt:   resp.RateLimit.ResetAt,
		}
		if reported.Known() {
			limit = reported
		}
		if err != nil {
			return nil, limit, fmt.Errorf("fetching PRs for %s: %w", repo, err)
		}
		if !reported.Known() {
			return nil, limit, fmt.Errorf("fetching PRs for %s: GitHub did not report a GraphQL budget", repo)
		}
		if resp.RateLimit.Cost > 0 {
			c.prPageCost.Store(int64(resp.RateLimit.Cost))
		}
		page := resp.Repository.PullRequests
		nodes = append(nodes, page.Nodes...)
		if !page.PageInfo.HasNextPage {
			break
		}
		cursor = page.PageInfo.EndCursor
	}

	snaps := make([]state.Snapshot, 0, len(nodes))
	for _, pr := range nodes {
		snaps = append(snaps, snapshotFromNode(repo, pr))
	}
	return snaps, limit, nil
}

// splitRepo parses an "owner/name" repo spec, rejecting empty or
// over-segmented forms that would only confuse the API.
func splitRepo(repo string) (owner, name string, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("repo %q is not in owner/name form", repo)
	}
	return owner, name, nil
}

// snapshotFromNode maps one GraphQL PR node to a state snapshot. Pure, so
// the nil/empty-shape handling can be table-tested without a network.
func snapshotFromNode(repo string, pr prNode) state.Snapshot {
	s := state.Snapshot{
		Repo:    repo,
		Number:  pr.Number,
		NodeID:  pr.ID,
		Title:   sanitizeField(pr.Title),
		URL:     pr.URL,
		IsDraft: pr.IsDraft,
		HeadSHA: pr.HeadRefOid,
	}
	if len(pr.Commits.Nodes) > 0 {
		commit := pr.Commits.Nodes[0].Commit
		s.LastCommitAt = commit.CommittedDate
		if commit.Status != nil {
			for _, sc := range commit.Status.Contexts {
				s.Statuses = append(s.Statuses, state.CommitStatus{
					Context: sc.Context,
					State:   sc.State,
				})
			}
		}
	}
	for _, rr := range pr.ReviewRequests.Nodes {
		if rr.RequestedReviewer == nil {
			continue
		}
		if bot := state.IdentifyBot(rr.RequestedReviewer.Login); bot != state.BotOther {
			s.Requested = append(s.Requested, bot)
		}
	}
	for _, r := range pr.Reviews.Nodes {
		if r.Author == nil {
			continue
		}
		// Dismissed reviews are superseded verdicts; pending ones are
		// unsubmitted drafts. Neither counts as the agent's latest word.
		if r.State == "DISMISSED" || r.State == "PENDING" {
			continue
		}
		s.Reviews = append(s.Reviews, state.Review{
			Bot:         state.IdentifyBot(r.Author.Login),
			SubmittedAt: r.SubmittedAt,
			Comments:    r.Comments.TotalCount,
		})
	}
	for _, t := range pr.ReviewThreads.Nodes {
		if len(t.Comments.Nodes) == 0 || t.Comments.Nodes[0].Author == nil {
			continue
		}
		s.Threads = append(s.Threads, state.Thread{
			Bot:       state.IdentifyBot(t.Comments.Nodes[0].Author.Login),
			Resolved:  t.IsResolved,
			CreatedAt: t.Comments.Nodes[0].CreatedAt,
		})
	}
	return s
}

const visibleReposQuery = `
query {
  viewer {
    repositories(first: 100, orderBy: {field: PUSHED_AT, direction: DESC},
      affiliations: [OWNER, COLLABORATOR, ORGANIZATION_MEMBER],
      ownerAffiliations: [OWNER, COLLABORATOR, ORGANIZATION_MEMBER]) {
      nodes { nameWithOwner isArchived }
    }
  }
}`

// ListVisibleRepos returns the 100 most recently pushed repos the token can
// see — personal, collaborator, and approved-org — minus archived ones.
// No per-repo setup exists: visibility here mirrors `gh repo list`.
func (c *Client) ListVisibleRepos(ctx context.Context) ([]string, error) {
	var resp struct {
		Viewer struct {
			Repositories struct {
				Nodes []struct {
					NameWithOwner string `json:"nameWithOwner"`
					IsArchived    bool   `json:"isArchived"`
				} `json:"nodes"`
			} `json:"repositories"`
		} `json:"viewer"`
	}
	if err := c.gql.DoWithContext(ctx, visibleReposQuery, nil, &resp); err != nil {
		return nil, fmt.Errorf("listing visible repos: %w", err)
	}
	var names []string
	for _, r := range resp.Viewer.Repositories.Nodes {
		if !r.IsArchived {
			names = append(names, r.NameWithOwner)
		}
	}
	return names, nil
}

const requestReviewsMutation = `
mutation($prID: ID!, $botIDs: [ID!]!) {
  requestReviews(input: {pullRequestId: $prID, botIds: $botIDs, union: true}) {
    pullRequest { id }
  }
}`

// RequestCopilotReview asks Copilot to (re-)review a PR. This is the only
// call in the tool that spends the user's Copilot quota, and it only ever
// runs on an explicit user action.
func (c *Client) RequestCopilotReview(ctx context.Context, prNodeID string) error {
	var resp struct{}
	if err := c.gql.DoWithContext(ctx, requestReviewsMutation, map[string]any{
		"prID":   prNodeID,
		"botIDs": []string{copilotReviewerNodeID},
	}, &resp); err != nil {
		return fmt.Errorf("requesting copilot review: %w", err)
	}
	return nil
}

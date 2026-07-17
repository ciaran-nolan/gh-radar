package ghapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/state"
)

// Copilot's code-review bot, by GraphQL node ID. Stable across the login
// spellings GitHub uses on different API surfaces.
const copilotReviewerNodeID = "BOT_kgDOCnlnWA"

const openPRsQuery = `
query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 25, orderBy: {field: UPDATED_AT, direction: DESC}) {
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
              status { contexts { context state description } }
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
            isOutdated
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
}`

type prQueryResponse struct {
	Repository struct {
		PullRequests struct {
			Nodes []struct {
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
									Context     string `json:"context"`
									State       string `json:"state"`
									Description string `json:"description"`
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
						IsOutdated bool `json:"isOutdated"`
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
			} `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

// FetchOpenPRs returns snapshots for every open PR in one repo.
func (c *Client) FetchOpenPRs(ctx context.Context, repo string) ([]state.Snapshot, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, fmt.Errorf("repo %q is not in owner/name form", repo)
	}
	var resp prQueryResponse
	err := c.gql.DoWithContext(ctx, openPRsQuery, map[string]any{
		"owner": owner,
		"name":  name,
	}, &resp)
	if err != nil {
		return nil, fmt.Errorf("fetching PRs for %s: %w", repo, err)
	}

	var snaps []state.Snapshot
	for _, pr := range resp.Repository.PullRequests.Nodes {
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
						Context:     sc.Context,
						State:       sc.State,
						Description: sc.Description,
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
			s.Reviews = append(s.Reviews, state.Review{
				Bot:         state.IdentifyBot(r.Author.Login),
				Author:      r.Author.Login,
				State:       r.State,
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
				Outdated:  t.IsOutdated,
				CreatedAt: t.Comments.Nodes[0].CreatedAt,
			})
		}
		snaps = append(snaps, s)
	}
	return snaps, nil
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
	return c.gql.DoWithContext(ctx, requestReviewsMutation, map[string]any{
		"prID":   prNodeID,
		"botIDs": []string{copilotReviewerNodeID},
	}, &resp)
}

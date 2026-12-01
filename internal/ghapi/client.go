// Package ghapi talks to GitHub. Authentication is borrowed from the gh CLI
// (keyring or GH_TOKEN) via go-gh — this package never stores a credential.
package ghapi

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"
)

const (
	// graphqlTimeout bounds every GraphQL call; go-gh's default client has
	// no timeout at all, so without this a wedged connection would hang the
	// caller forever.
	graphqlTimeout = 30 * time.Second
	// heartbeatTimeout bounds the cheap conditional notifications request.
	heartbeatTimeout = 15 * time.Second
	// apiVersion pins the REST API version for the notifications feed.
	apiVersion = "2022-11-28"
)

// Client carries the per-process GitHub session: a GraphQL client, a small
// REST client for the notifications heartbeat, and the host they both target.
//
// The GraphQL methods are safe for concurrent use. HeartbeatChanged is not:
// it mutates conditional-request state and must be called from a single
// goroutine (the watcher's loop, in practice).
type Client struct {
	gql        *api.GraphQLClient
	httpClient *http.Client
	token      string
	feedURL    string
	prPageCost atomic.Int64 // latest cost GitHub reported for the PR query

	// Conditional-request state for the notifications heartbeat.
	lastModified      string
	notificationsETag string
	notifications     []notification
}

type notification struct {
	ID        string `json:"id"`
	UpdatedAt string `json:"updated_at"`
	Reason    string `json:"reason"`
}

// New builds a Client from the gh CLI's credentials, targeting whichever
// host gh is authenticated against (github.com or an Enterprise host).
func New() (*Client, error) {
	host, _ := auth.DefaultHost()
	gql, err := api.NewGraphQLClient(api.ClientOptions{Timeout: graphqlTimeout})
	if err != nil {
		return nil, fmt.Errorf("gh auth not available (run `gh auth login`): %w", err)
	}
	// TokenForHost reports failure as an empty token; the empty check below
	// is the error handling.
	token, _ := auth.TokenForHost(host)
	if token == "" {
		return nil, fmt.Errorf("no GitHub token found for %s (run `gh auth login`)", host)
	}
	return &Client{
		gql:        gql,
		httpClient: &http.Client{Timeout: heartbeatTimeout},
		token:      token,
		feedURL:    notificationsURL(host),
	}, nil
}

// notificationsURL locates the REST notifications feed for host, mirroring
// go-gh's own endpoint rules: Enterprise hosts serve REST under /api/v3,
// everything else under api.<host>.
func notificationsURL(host string) string {
	if auth.IsEnterprise(host) {
		return "https://" + host + "/api/v3/notifications"
	}
	return "https://api." + host + "/notifications"
}

// HeartbeatChanged makes one conditional request to the notifications feed.
// Some responses repeat the same notifications with status 200, even when
// sent a matching validator. Compare their activity before a GraphQL refresh.
// It also reports the server-directed minimum poll interval, if one is sent.
func (c *Client) HeartbeatChanged(ctx context.Context) (changed bool, pollInterval time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.feedURL, nil)
	if err != nil {
		return false, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	if c.lastModified != "" {
		req.Header.Set("If-Modified-Since", c.lastModified)
	}
	if c.notificationsETag != "" {
		req.Header.Set("If-None-Match", c.notificationsETag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()

	if v := resp.Header.Get("X-Poll-Interval"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil {
			pollInterval = time.Duration(secs) * time.Second
		}
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		return false, pollInterval, nil
	case http.StatusOK:
		var notifications []notification
		if err := json.NewDecoder(resp.Body).Decode(&notifications); err != nil {
			return false, pollInterval, fmt.Errorf("reading notifications heartbeat: %w", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		slices.SortFunc(notifications, func(a, b notification) int { return cmp.Compare(a.ID, b.ID) })
		changed := !slices.Equal(notifications, c.notifications)
		c.notifications = notifications
		c.lastModified = resp.Header.Get("Last-Modified")
		c.notificationsETag = resp.Header.Get("ETag")
		return changed, pollInterval, nil
	default:
		return false, pollInterval, fmt.Errorf("notifications heartbeat: HTTP %d", resp.StatusCode)
	}
}

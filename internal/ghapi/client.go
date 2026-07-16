// Package ghapi talks to GitHub. Authentication is borrowed from the gh CLI
// (keyring or GH_TOKEN) via go-gh — this package never stores a credential.
package ghapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"
)

const notificationsURL = "https://api.github.com/notifications"

type Client struct {
	gql   *api.GraphQLClient
	http  *http.Client
	token string

	// Conditional-request state for the notifications heartbeat.
	lastModified string
	// Server-directed minimum poll interval, when GitHub sends one.
	PollInterval time.Duration
}

func New() (*Client, error) {
	gql, err := api.DefaultGraphQLClient()
	if err != nil {
		return nil, fmt.Errorf("gh auth not available (run `gh auth login`): %w", err)
	}
	token, _ := auth.TokenForHost("github.com")
	if token == "" {
		return nil, fmt.Errorf("no GitHub token found for github.com (run `gh auth login`)")
	}
	return &Client{
		gql:   gql,
		http:  &http.Client{Timeout: 15 * time.Second},
		token: token,
	}, nil
}

// HeartbeatChanged makes one conditional request to the notifications feed.
// A 304 means nothing anywhere has changed and costs no rate limit; a 200
// means "something moved — go re-fetch and diff".
func (c *Client) HeartbeatChanged(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, notificationsURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if c.lastModified != "" {
		req.Header.Set("If-Modified-Since", c.lastModified)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if v := resp.Header.Get("X-Poll-Interval"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil {
			c.PollInterval = time.Duration(secs) * time.Second
		}
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		return false, nil
	case http.StatusOK:
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			c.lastModified = lm
		}
		return true, nil
	default:
		return false, fmt.Errorf("notifications heartbeat: HTTP %d", resp.StatusCode)
	}
}

package ghapi

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/cli/go-gh/v2/pkg/api"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestHeartbeatIgnoresRepeatedOK(t *testing.T) {
	const modified = "Mon, 01 Jan 2024 00:00:00 GMT"
	polls := []struct {
		status      int
		etag, body  string
		wantChanged bool
	}{
		{http.StatusOK, `"one"`, `[{"id":"1","unread":true},{"id":"2"}]`, true},
		{http.StatusOK, `"two"`, `[{"id":"2"},{"id":"1","unread":false}]`, false},
		{http.StatusOK, `"three"`, `[{"id":"1","updated_at":"2024-01-01T00:00:00Z"},{"id":"2"}]`, true},
		{http.StatusNotModified, `"three"`, ``, false},
	}
	calls := 0
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if calls > 0 {
			if got := req.Header.Get("If-Modified-Since"); got != modified {
				t.Errorf("If-Modified-Since = %q, want %q", got, modified)
			}
			if got, want := req.Header.Get("If-None-Match"), polls[calls-1].etag; got != want {
				t.Errorf("If-None-Match = %q, want %q", got, want)
			}
		}
		poll := polls[calls]
		calls++
		headers := make(http.Header)
		headers.Set("ETag", poll.etag)
		headers.Set("Last-Modified", modified)
		headers.Set("X-Poll-Interval", "120")
		return &http.Response{StatusCode: poll.status, Header: headers, Body: io.NopCloser(strings.NewReader(poll.body))}, nil
	})
	client := &Client{httpClient: &http.Client{Transport: transport}, feedURL: "https://example.com/notifications"}
	for i, poll := range polls {
		changed, interval, err := client.HeartbeatChanged(t.Context())
		if err != nil || changed != poll.wantChanged || interval != 2*time.Minute {
			t.Errorf("poll %d: changed=%v interval=%v err=%v", i, changed, interval, err)
		}
	}
}

func TestEstimateRefreshIncludesExtraPages(t *testing.T) {
	client := graphqlTestClient(t, func(*http.Request) string {
		return `{"data": {
			"rateLimit": {"limit":5000,"remaining":4999,"resetAt":"2024-01-01T01:00:00Z"},
			"repo0":{"pullRequests":{"totalCount":50}},
			"repo1":{"pullRequests":{"totalCount":27}},
			"repo2":{"pullRequests":{"totalCount":0}},
			"repo3":null
		}, "errors":[{"type":"NOT_FOUND","path":["repo3"]}]}`
	})
	limit, points, err := client.EstimateRefresh(t.Context(), []string{"o/one", "o/two", "o/three", "o/deleted"})
	if err != nil || points != 6*26 || limit.Remaining != 4999 || limit.ResetAt.IsZero() {
		t.Fatalf("estimate: budget=%+v points=%d err=%v", limit, points, err)
	}
}

func TestFetchOpenPRsChecksBudgetBetweenPages(t *testing.T) {
	calls := 0
	client := graphqlTestClient(t, func(*http.Request) string {
		calls++
		return `{"data": {
			"rateLimit":{"limit":5000,"remaining":226,"cost":27,"resetAt":"2024-01-01T01:00:00Z"},
			"repository":{"pullRequests":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"number":3}]}}
		}}`
	})
	limit := state.RateLimit{Remaining: 300, Limit: 5000}
	prs, after, err := client.FetchOpenPRs(t.Context(), "o/r", limit, 200)
	if !errors.Is(err, state.ErrRefreshBudget) || calls != 1 || prs != nil || after.Remaining != 226 {
		t.Fatalf("budget guard: calls=%d prs=%v budget=%+v err=%v", calls, prs, after, err)
	}
}

func graphqlTestClient(t *testing.T, respond func(*http.Request) string) *Client {
	t.Helper()
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(respond(req)))}, nil
	})
	gql, err := api.NewGraphQLClient(api.ClientOptions{Host: "github.com", AuthToken: "test", Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return &Client{gql: gql}
}

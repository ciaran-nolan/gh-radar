package ghapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/state"
)

// unmarshalPR builds a prNode from JSON, exercising the same tags the real
// GraphQL decoder uses.
func unmarshalPR(t *testing.T, body string) prNode {
	t.Helper()
	var resp prQueryResponse
	if err := json.Unmarshal([]byte(`{"repository":{"pullRequests":{"nodes":[`+body+`]}}}`), &resp); err != nil {
		t.Fatalf("bad fixture JSON: %v", err)
	}
	if len(resp.Repository.PullRequests.Nodes) != 1 {
		t.Fatalf("fixture must hold exactly one PR node")
	}
	return resp.Repository.PullRequests.Nodes[0]
}

func TestSnapshotFromNodeFull(t *testing.T) {
	pr := unmarshalPR(t, `{
		"id": "PR_1", "number": 42, "title": "Fix thing",
		"url": "https://github.com/o/r/pull/42", "isDraft": false, "headRefOid": "abc123",
		"commits": {"nodes": [{"commit": {
			"committedDate": "2026-07-16T10:00:00Z",
			"status": {"contexts": [{"context": "CodeRabbit", "state": "PENDING"}]}
		}}]},
		"reviewRequests": {"nodes": [
			{"requestedReviewer": {"__typename": "Bot", "login": "copilot-pull-request-reviewer"}},
			{"requestedReviewer": {"__typename": "User", "login": "some-human"}},
			{"requestedReviewer": null}
		]},
		"reviews": {"nodes": [
			{"author": {"login": "copilot-pull-request-reviewer"}, "state": "COMMENTED",
				"submittedAt": "2026-07-16T11:00:00Z", "comments": {"totalCount": 3}},
			{"author": {"login": "copilot-pull-request-reviewer"}, "state": "DISMISSED",
				"submittedAt": "2026-07-16T12:00:00Z", "comments": {"totalCount": 9}},
			{"author": {"login": "coderabbitai"}, "state": "PENDING",
				"submittedAt": null, "comments": {"totalCount": 0}},
			{"author": null, "state": "COMMENTED",
				"submittedAt": "2026-07-16T11:30:00Z", "comments": {"totalCount": 1}}
		]},
		"reviewThreads": {"nodes": [
			{"isResolved": false, "comments": {"nodes": [
				{"author": {"login": "coderabbitai[bot]"}, "createdAt": "2026-07-16T11:05:00Z"}]}},
			{"isResolved": true, "comments": {"nodes": [
				{"author": {"login": "copilot-pull-request-reviewer"}, "createdAt": "2026-07-16T11:06:00Z"}]}},
			{"isResolved": false, "comments": {"nodes": []}}
		]}
	}`)

	s := snapshotFromNode("o/r", pr)

	if s.Repo != "o/r" || s.Number != 42 || s.NodeID != "PR_1" || s.HeadSHA != "abc123" {
		t.Errorf("identity fields wrong: %+v", s)
	}
	wantCommit := time.Date(2026, 7, 16, 10, 0, 0, 0, time.UTC)
	if !s.LastCommitAt.Equal(wantCommit) {
		t.Errorf("LastCommitAt = %v, want %v", s.LastCommitAt, wantCommit)
	}

	if len(s.Statuses) != 1 || s.Statuses[0].Context != "CodeRabbit" || s.Statuses[0].State != "PENDING" {
		t.Errorf("statuses = %+v, want one CodeRabbit PENDING", s.Statuses)
	}

	if len(s.Requested) != 1 || s.Requested[0] != state.BotCopilot {
		t.Errorf("requested = %v, want [copilot] (human and nil reviewer skipped)", s.Requested)
	}

	// Only the COMMENTED review survives: DISMISSED and PENDING reviews are
	// not verdicts, and an authorless review can't be attributed to a bot.
	if len(s.Reviews) != 1 {
		t.Fatalf("reviews = %+v, want exactly the COMMENTED one", s.Reviews)
	}
	if r := s.Reviews[0]; r.Bot != state.BotCopilot || r.Comments != 3 {
		t.Errorf("review = %+v, want copilot with 3 comments", r)
	}

	// The thread with no first comment is skipped.
	if len(s.Threads) != 2 {
		t.Fatalf("threads = %+v, want 2", s.Threads)
	}
	if th := s.Threads[0]; th.Bot != state.BotCodeRabbit || th.Resolved {
		t.Errorf("thread[0] = %+v, want unresolved coderabbit", th)
	}
	if th := s.Threads[1]; th.Bot != state.BotCopilot || !th.Resolved {
		t.Errorf("thread[1] = %+v, want resolved copilot", th)
	}
}

func TestSnapshotFromNodeMinimal(t *testing.T) {
	pr := unmarshalPR(t, `{
		"id": "PR_2", "number": 7, "title": "", "url": "", "isDraft": true, "headRefOid": "",
		"commits": {"nodes": []},
		"reviewRequests": {"nodes": []},
		"reviews": {"nodes": []},
		"reviewThreads": {"nodes": []}
	}`)

	s := snapshotFromNode("o/r", pr)
	if !s.LastCommitAt.IsZero() {
		t.Errorf("LastCommitAt = %v, want zero with no commits", s.LastCommitAt)
	}
	if len(s.Statuses)+len(s.Requested)+len(s.Reviews)+len(s.Threads) != 0 {
		t.Errorf("expected all slices empty: %+v", s)
	}
	if !s.IsDraft {
		t.Error("IsDraft not carried through")
	}
}

func TestSnapshotFromNodeSanitizesTitle(t *testing.T) {
	pr := unmarshalPR(t, `{
		"id": "PR_3", "number": 1, "title": "bad\u001bb title", "url": "",
		"isDraft": false, "headRefOid": "",
		"commits": {"nodes": []}, "reviewRequests": {"nodes": []},
		"reviews": {"nodes": []}, "reviewThreads": {"nodes": []}
	}`)
	if s := snapshotFromNode("o/r", pr); s.Title != "badb title" {
		t.Errorf("title = %q, want ESC stripped", s.Title)
	}
}

func TestSplitRepo(t *testing.T) {
	cases := []struct {
		name, repo, wantOwner, wantName string
		wantErr                         bool
	}{
		{"plain", "owner/repo", "owner", "repo", false},
		{"no slash", "noslash", "", "", true},
		{"empty owner", "/repo", "", "", true},
		{"empty name", "owner/", "", "", true},
		{"extra segment", "a/b/c", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, name, err := splitRepo(tc.repo)
			if (err != nil) != tc.wantErr {
				t.Fatalf("splitRepo(%q) err = %v, wantErr %v", tc.repo, err, tc.wantErr)
			}
			if !tc.wantErr && (owner != tc.wantOwner || name != tc.wantName) {
				t.Errorf("splitRepo(%q) = %q, %q", tc.repo, owner, name)
			}
		})
	}
}

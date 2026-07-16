// Package state holds the per-PR review-agent state machine: raw snapshots
// fetched from GitHub, the per-agent phase derived from them, and the diff
// between successive snapshots that drives notifications.
package state

import (
	"fmt"
	"strings"
	"time"
)

// Bot identifies a review agent. Copilot appears under three login spellings
// across API surfaces, so identification normalises the login.
type Bot string

const (
	BotCopilot    Bot = "copilot"
	BotCodeRabbit Bot = "coderabbit"
	BotOther      Bot = "other"
)

func IdentifyBot(login string) Bot {
	l := strings.TrimSuffix(strings.ToLower(login), "[bot]")
	switch l {
	case "copilot", "copilot-pull-request-reviewer":
		return BotCopilot
	case "coderabbitai":
		return BotCodeRabbit
	}
	return BotOther
}

// Phase is where a review agent sits in its lifecycle on one PR.
type Phase string

const (
	PhaseIdle        Phase = "idle"        // agent not engaged on this PR
	PhaseRequested   Phase = "requested"   // review requested, nothing back yet
	PhaseWorking     Phase = "working"     // agent signalled it is reviewing (CodeRabbit commit status)
	PhaseStalled     Phase = "stalled"     // requested long ago, nothing back — likely errored
	PhaseOutstanding Phase = "outstanding" // unresolved threads authored by the agent
	PhaseAddressed   Phase = "addressed"   // it commented, all its threads resolved
	PhaseClean       Phase = "clean"       // latest review produced zero comments
)

// Snapshot is one PR's raw review-relevant state as fetched from GitHub.
type Snapshot struct {
	Repo         string
	Number       int
	NodeID       string
	Title        string
	URL          string
	IsDraft      bool
	HeadSHA      string
	LastCommitAt time.Time
	Reviews      []Review
	Threads      []Thread
	Requested    []Bot
	Statuses     []CommitStatus
}

type Review struct {
	Bot         Bot
	Author      string
	State       string
	SubmittedAt time.Time
	Comments    int
}

type Thread struct {
	Bot       Bot
	Resolved  bool
	Outdated  bool
	CreatedAt time.Time
}

type CommitStatus struct {
	Context     string
	State       string
	Description string
}

// Key uniquely identifies a PR across repos.
func (s Snapshot) Key() string { return fmt.Sprintf("%s#%d", s.Repo, s.Number) }

// AgentView is the derived, displayable state of one agent on one PR.
// Freshness is commit-relative: "new" means reviews/comments that arrived
// after the PR's latest commit, i.e. feedback the author hasn't responded
// to with code yet.
type AgentView struct {
	Bot                Bot
	Phase              Phase
	Comments           int // comments on the agent's latest review
	Unresolved         int // open threads authored by the agent
	Runs               int // reviews this agent has run on this PR (fetched window)
	RunsLast24h        int // reviews submitted in the last 24 hours
	ReviewsSinceCommit int // reviews submitted after the latest commit
	NewSinceCommit     int // comments across those reviews ("true fresh")
	LastReviewAt       time.Time
	CommitSinceReview  bool // has a commit landed after the agent's last review
}

// Row is what the TUI renders for one PR.
type Row struct {
	Repo         string
	Number       int
	NodeID       string
	Title        string
	URL          string
	IsDraft      bool
	LastCommitAt time.Time
	Agents       []AgentView
}

// IsRequested reports whether a review is currently requested from the bot.
func (s Snapshot) IsRequested(bot Bot) bool {
	for _, b := range s.Requested {
		if b == bot {
			return true
		}
	}
	return false
}

func latestReview(s Snapshot, bot Bot) *Review {
	var latest *Review
	for i := range s.Reviews {
		r := &s.Reviews[i]
		if r.Bot != bot {
			continue
		}
		if latest == nil || r.SubmittedAt.After(latest.SubmittedAt) {
			latest = r
		}
	}
	return latest
}

// Derive computes the per-agent views for a snapshot. reqSince carries when
// each bot's pending request was first observed (zero if untracked, e.g.
// requested before the tool started); a request older than stallAfter with
// nothing back is flagged as stalled.
func Derive(s Snapshot, reqSince map[Bot]time.Time, now time.Time, stallAfter time.Duration) Row {
	row := Row{
		Repo:         s.Repo,
		Number:       s.Number,
		NodeID:       s.NodeID,
		Title:        s.Title,
		URL:          s.URL,
		IsDraft:      s.IsDraft,
		LastCommitAt: s.LastCommitAt,
	}
	for _, bot := range []Bot{BotCopilot, BotCodeRabbit} {
		row.Agents = append(row.Agents, deriveAgent(s, bot, reqSince[bot], now, stallAfter))
	}
	return row
}

func deriveAgent(s Snapshot, bot Bot, since time.Time, now time.Time, stallAfter time.Duration) AgentView {
	v := AgentView{Bot: bot, Phase: PhaseIdle}

	latest := latestReview(s, bot)
	for _, r := range s.Reviews {
		if r.Bot != bot {
			continue
		}
		v.Runs++
		if now.Sub(r.SubmittedAt) < 24*time.Hour {
			v.RunsLast24h++
		}
		if r.SubmittedAt.After(s.LastCommitAt) {
			v.ReviewsSinceCommit++
			v.NewSinceCommit += r.Comments
		}
	}
	for _, t := range s.Threads {
		if t.Bot == bot && !t.Resolved {
			v.Unresolved++
		}
	}

	requested := s.IsRequested(bot)
	stalled := requested && !since.IsZero() && stallAfter > 0 && now.Sub(since) >= stallAfter

	// CodeRabbit exposes a real "working" signal via its commit status.
	working := false
	if bot == BotCodeRabbit {
		for _, st := range s.Statuses {
			if st.Context == "CodeRabbit" && strings.EqualFold(st.State, "PENDING") {
				working = true
			}
		}
	}

	switch {
	case latest == nil && working:
		v.Phase = PhaseWorking
	case latest == nil && requested:
		v.Phase = PhaseRequested
	case latest == nil:
		v.Phase = PhaseIdle
	default:
		v.Comments = latest.Comments
		v.LastReviewAt = latest.SubmittedAt
		v.CommitSinceReview = s.LastCommitAt.After(latest.SubmittedAt)
		switch {
		case working || requested:
			// A re-request supersedes the old verdict.
			if working {
				v.Phase = PhaseWorking
			} else {
				v.Phase = PhaseRequested
			}
		case v.Unresolved > 0:
			v.Phase = PhaseOutstanding
		case latest.Comments == 0:
			v.Phase = PhaseClean
		default:
			v.Phase = PhaseAddressed
		}
	}
	if stalled {
		v.Phase = PhaseStalled
	}
	return v
}

// Event is a state transition worth surfacing (chime, log line).
type Event interface{ String() string }

type ReviewArrived struct {
	Key      string
	Title    string
	Bot      Bot
	Comments int
}

func (e ReviewArrived) String() string {
	if e.Comments == 0 {
		return fmt.Sprintf("%s: %s review arrived — clean, no comments", e.Key, e.Bot)
	}
	return fmt.Sprintf("%s: %s review arrived — %d comment(s)", e.Key, e.Bot, e.Comments)
}

type CommitPushed struct {
	Key string
	SHA string
}

func (e CommitPushed) String() string {
	return fmt.Sprintf("%s: new commit %.7s", e.Key, e.SHA)
}

type PROpened struct {
	Key   string
	Title string
}

func (e PROpened) String() string { return fmt.Sprintf("%s opened: %s", e.Key, e.Title) }

type PRClosed struct{ Key string }

func (e PRClosed) String() string { return fmt.Sprintf("%s closed or merged", e.Key) }

// ReviewStalled fires once when a pending request crosses the stall threshold.
type ReviewStalled struct {
	Key   string
	Bot   Bot
	Since time.Time
}

func (e ReviewStalled) String() string {
	return fmt.Sprintf("%s: %s requested %s ago, nothing back — consider re-requesting",
		e.Key, e.Bot, time.Since(e.Since).Round(time.Minute))
}

// RequestVanished fires when a pending request disappears without a review —
// the agent most likely errored out.
type RequestVanished struct {
	Key string
	Bot Bot
}

func (e RequestVanished) String() string {
	return fmt.Sprintf("%s: %s request vanished with no review — likely errored, re-request", e.Key, e.Bot)
}

// Diff compares two snapshot sets and returns the transitions between them.
func Diff(prev, next map[string]Snapshot) []Event {
	var events []Event
	for key, n := range next {
		p, existed := prev[key]
		if !existed {
			if len(prev) > 0 { // suppress a storm of "opened" on first load
				events = append(events, PROpened{Key: key, Title: n.Title})
			}
			continue
		}
		if p.HeadSHA != n.HeadSHA {
			events = append(events, CommitPushed{Key: key, SHA: n.HeadSHA})
		}
		for _, bot := range []Bot{BotCopilot, BotCodeRabbit} {
			pr, nr := latestReview(p, bot), latestReview(n, bot)
			if nr != nil && (pr == nil || nr.SubmittedAt.After(pr.SubmittedAt)) {
				events = append(events, ReviewArrived{
					Key: key, Title: n.Title, Bot: bot, Comments: nr.Comments,
				})
			}
		}
	}
	for key := range prev {
		if _, still := next[key]; !still {
			events = append(events, PRClosed{Key: key})
		}
	}
	return events
}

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
type AgentView struct {
	Bot               Bot
	Phase             Phase
	Comments          int  // comments on the agent's latest review
	Unresolved        int  // open threads authored by the agent
	LastReviewAt      time.Time
	CommitSinceReview bool // has a commit landed after the agent's last review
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

// Derive computes the per-agent views for a snapshot.
func Derive(s Snapshot) Row {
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
		row.Agents = append(row.Agents, deriveAgent(s, bot))
	}
	return row
}

func deriveAgent(s Snapshot, bot Bot) AgentView {
	v := AgentView{Bot: bot, Phase: PhaseIdle}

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
	for _, t := range s.Threads {
		if t.Bot == bot && !t.Resolved {
			v.Unresolved++
		}
	}

	requested := false
	for _, b := range s.Requested {
		if b == bot {
			requested = true
		}
	}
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
			pv, nv := deriveAgent(p, bot), deriveAgent(n, bot)
			if nv.LastReviewAt.After(pv.LastReviewAt) {
				events = append(events, ReviewArrived{
					Key: key, Title: n.Title, Bot: bot, Comments: nv.Comments,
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

// Package state holds the per-PR review-agent state machine: raw snapshots
// fetched from GitHub, the per-agent phase derived from them, and the diff
// between successive snapshots that drives notifications.
package state

import (
	"errors"
	"fmt"
	"maps"
	"slices"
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

// TrackedBots is the set of agents the tool watches, in board column order.
// Everything that iterates agents — deriving, diffing, request tracking —
// ranges over this list, so adding an agent means editing one place.
var TrackedBots = []Bot{BotCopilot, BotCodeRabbit}

// recentWindow is how far back "last 24 hours" counters look.
const recentWindow = 24 * time.Hour

// IdentifyBot maps a reviewer login to a known review agent, normalising the
// several spellings Copilot uses across API surfaces. Unknown logins are BotOther.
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

// Phase is an agent's lifecycle activity on one PR — whether it is engaged,
// and where. The review outcome (fresh / clean / open / stale) is a separate,
// commit-relative concern derived for display in the TUI, not encoded here.
type Phase string

const (
	PhaseIdle      Phase = "idle"      // not engaged, or reviewed and now quiet
	PhaseRequested Phase = "requested" // review requested, nothing back yet
	PhaseWorking   Phase = "working"   // agent signalled it is reviewing (CodeRabbit commit status)
	PhaseStalled   Phase = "stalled"   // requested long ago, nothing back — likely errored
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

// Review is one submitted code review by an agent. Dismissed and pending
// (draft) reviews are filtered out at ingestion and never appear here.
type Review struct {
	Bot         Bot
	SubmittedAt time.Time
	Comments    int
}

// Thread is one review conversation authored by an agent.
type Thread struct {
	Bot       Bot
	Resolved  bool
	CreatedAt time.Time
}

// CommitStatus is one CI/status check context on the PR's latest commit.
// CodeRabbit uses one to signal it is mid-review.
type CommitStatus struct {
	Context string
	State   string
}

// RateLimit is the GraphQL API budget the server reports alongside a fetch,
// so the watcher can back off before exhausting it.
type RateLimit struct {
	Remaining int
	Limit     int
	ResetAt   time.Time
}

// ErrRefreshBudget means fetching another PR page would breach the reserve.
var ErrRefreshBudget = errors.New("not enough GraphQL budget for the next PR page")

// Known reports whether this holds a real reading (the zero value does not).
func (r RateLimit) Known() bool { return r.Limit > 0 }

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
	NewSinceCommit     int // unresolved threads opened since the last commit ("true fresh")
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

// LatestSubmittedAt returns when bot last submitted a review on s, or the
// zero time if it never has.
func LatestSubmittedAt(s Snapshot, bot Bot) time.Time {
	if r := latestReview(s, bot); r != nil {
		return r.SubmittedAt
	}
	return time.Time{}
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
	for _, bot := range TrackedBots {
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
		if now.Sub(r.SubmittedAt) < recentWindow {
			v.RunsLast24h++
		}
		if r.SubmittedAt.After(s.LastCommitAt) {
			v.ReviewsSinceCommit++
		}
	}
	// "New" is feedback still open since the last commit. Counting unresolved
	// threads (not a review's fixed comment total) means resolving a thread
	// clears it without needing a new commit — a stale count can't linger.
	for _, t := range s.Threads {
		if t.Bot != bot || t.Resolved {
			continue
		}
		v.Unresolved++
		if t.CreatedAt.After(s.LastCommitAt) {
			v.NewSinceCommit++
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

	requested := s.IsRequested(bot)
	// Stalled means "requested a while ago, nothing back". A live working
	// signal is direct evidence to the contrary, so it wins.
	stalled := requested && !working && !since.IsZero() && stallAfter > 0 && now.Sub(since) >= stallAfter

	if latest != nil {
		v.Comments = latest.Comments
	}

	// Phase is lifecycle activity only — is the agent engaged, and where. The
	// review outcome (fresh / clean / open / stale) is derived from the counts
	// above at render time, so it is never classified a second time here.
	switch {
	case working:
		v.Phase = PhaseWorking
	case stalled:
		v.Phase = PhaseStalled // a stalled request outranks a plain pending one
	case requested:
		v.Phase = PhaseRequested
	default:
		v.Phase = PhaseIdle
	}
	return v
}

// Event is a state transition worth surfacing (chime, log line).
type Event interface{ String() string }

// ReviewArrived fires when an agent submits a review it hadn't before.
type ReviewArrived struct {
	Key      string
	Bot      Bot
	Comments int
}

func (e ReviewArrived) String() string {
	if e.Comments == 0 {
		return fmt.Sprintf("%s: %s review arrived — clean, no comments", e.Key, e.Bot)
	}
	return fmt.Sprintf("%s: %s review arrived — %d comment(s)", e.Key, e.Bot, e.Comments)
}

// CommitPushed fires when a PR's head SHA changes between fetches.
type CommitPushed struct {
	Key string
	SHA string
}

func (e CommitPushed) String() string {
	return fmt.Sprintf("%s: new commit %.7s", e.Key, e.SHA)
}

// PROpened fires when a PR appears that wasn't in the previous snapshot set.
type PROpened struct {
	Key   string
	Title string
}

func (e PROpened) String() string { return fmt.Sprintf("%s opened: %s", e.Key, e.Title) }

// PRClosed fires when a PR vanishes from the open set. The diff can't
// distinguish closed from merged, so the message says both.
type PRClosed struct{ Key string }

func (e PRClosed) String() string { return fmt.Sprintf("%s closed or merged", e.Key) }

// ReviewStalled fires once when a pending request crosses the stall threshold.
type ReviewStalled struct {
	Key     string
	Bot     Bot
	Waiting time.Duration // how long the request had been unanswered at detection
}

func (e ReviewStalled) String() string {
	return fmt.Sprintf("%s: %s requested %s ago, nothing back — consider re-requesting",
		e.Key, e.Bot, e.Waiting.Round(time.Minute))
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

// Diff compares two snapshot sets and returns the transitions between them,
// in stable key order. A PR present only in next always fires PROpened —
// suppressing first-sight noise is the caller's job (the watcher tracks
// which repos it has already successfully fetched).
func Diff(prev, next map[string]Snapshot) []Event {
	var events []Event
	for _, key := range slices.Sorted(maps.Keys(next)) {
		n := next[key]
		p, existed := prev[key]
		if !existed {
			events = append(events, PROpened{Key: key, Title: n.Title})
			continue
		}
		if p.HeadSHA != n.HeadSHA {
			events = append(events, CommitPushed{Key: key, SHA: n.HeadSHA})
		}
		for _, bot := range TrackedBots {
			pr, nr := latestReview(p, bot), latestReview(n, bot)
			if nr != nil && (pr == nil || nr.SubmittedAt.After(pr.SubmittedAt)) {
				events = append(events, ReviewArrived{
					Key: key, Bot: bot, Comments: nr.Comments,
				})
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(prev)) {
		if _, still := next[key]; !still {
			events = append(events, PRClosed{Key: key})
		}
	}
	return events
}

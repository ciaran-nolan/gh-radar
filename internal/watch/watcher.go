// Package watch runs the polling loop: a cheap notifications heartbeat every
// tick, a real re-fetch and diff only when the heartbeat says something moved.
// It is headless — the TUI is just one subscriber to what it emits.
package watch

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/state"
)

// Messages emitted to subscribers.
type (
	// SnapshotMsg carries the full derived board after any re-fetch.
	SnapshotMsg struct{ Rows []state.Row }
	// EventMsg carries one state transition (chime-worthy or log-worthy).
	EventMsg struct{ Event state.Event }
	// RefreshingMsg fires when a board re-fetch starts; SnapshotMsg ends it.
	RefreshingMsg struct{}
	// ErrMsg carries a transient failure; the loop keeps running.
	ErrMsg struct{ Err error }
	// RateLimitMsg reports the GraphQL budget after a fetch. Paused is true
	// when the watcher has suspended fetches until RateLimit.ResetAt.
	RateLimitMsg struct {
		RateLimit state.RateLimit
		Paused    bool
	}
)

// rateLimitFloor is the GraphQL budget below which the watcher stops fetching
// until the window resets, so it can never fully exhaust the API.
const rateLimitFloor = 200

// GitHubClient is the slice of GitHub access the watcher needs. It is
// satisfied by *ghapi.Client and defined here so tests can substitute a fake.
type GitHubClient interface {
	HeartbeatChanged(ctx context.Context) (changed bool, pollInterval time.Duration, err error)
	FetchOpenPRs(ctx context.Context, repo string) ([]state.Snapshot, state.RateLimit, error)
}

// Watcher is the polling engine. Everything except the pending repo update
// is owned by the Run goroutine; all cross-goroutine influence flows through
// refreshCh and updateCh, so the struct needs no other synchronization.
type Watcher struct {
	cfg config.Config
	gh  GitHubClient

	prev      map[string]state.Snapshot
	refreshCh chan struct{}

	// reposMu guards pendingRepos, the one field written off the Run
	// goroutine (by UpdateRepos).
	reposMu      sync.Mutex
	pendingRepos []string
	updateCh     chan struct{}

	enabled []string // repos currently being watched
	// Repos that have completed one successful fetch. A repo's existing PRs
	// aren't news the first time we see them, so "opened" events are
	// suppressed until a repo is warm.
	warmed map[string]struct{}
	// Newly-enabled repos awaiting their first successful fetch; their
	// existing PRs aren't news either. An entry clears once the repo fetches
	// successfully — clearing on a failed fetch would let a later success
	// fire a storm of stale "opened" events.
	quiet map[string]struct{}

	// When each pending review request was first observed, keyed
	// "repo#num/bot". Requests already pending at startup are timed from
	// startup, so a stall alert is at worst delayed by one threshold.
	reqFirstSeen map[string]time.Time
	// Stall alerts already emitted, so each stall chimes once.
	stallAlerted map[string]struct{}

	// When the GraphQL budget ran low, fetches are suspended until this time
	// (the reported reset); the zero value means not paused.
	rlPausedUntil time.Time
}

// New builds a Watcher for the repos enabled in cfg.
func New(cfg config.Config, gh GitHubClient) *Watcher {
	return &Watcher{
		cfg:          cfg,
		gh:           gh,
		prev:         map[string]state.Snapshot{},
		refreshCh:    make(chan struct{}, 1),
		enabled:      cfg.EnabledRepos(),
		updateCh:     make(chan struct{}, 1),
		warmed:       map[string]struct{}{},
		quiet:        map[string]struct{}{},
		reqFirstSeen: map[string]time.Time{},
		stallAlerted: map[string]struct{}{},
	}
}

// UpdateRepos swaps the watched repo set at runtime and triggers a refresh.
// It never blocks the caller: rapid updates coalesce and the latest list wins.
func (w *Watcher) UpdateRepos(names []string) {
	w.reposMu.Lock()
	w.pendingRepos = slices.Clone(names)
	w.reposMu.Unlock()
	select {
	case w.updateCh <- struct{}{}:
	default: // an update is already queued; the pending list covers this one
	}
}

func trackKey(key string, bot state.Bot) string { return key + "/" + string(bot) }

// Run polls until ctx is cancelled, calling emit for every message.
// emit must be safe to call from this goroutine (tea.Program.Send is).
func (w *Watcher) Run(ctx context.Context, emit func(msg any)) {
	// Initial load renders the board before the first heartbeat.
	w.refresh(ctx, emit)

	interval := time.Duration(w.cfg.PollIntervalSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.refreshCh:
			w.refresh(ctx, emit)
		case <-w.updateCh:
			w.applyRepos(w.takePendingRepos())
			w.refresh(ctx, emit)
		case <-ticker.C:
			ticks++
			changed, pollInterval, err := w.gh.HeartbeatChanged(ctx)
			if err != nil {
				emit(ErrMsg{Err: err})
				continue
			}
			// Reconciliation: even with no notification, re-fetch
			// occasionally so nothing can stay stale forever.
			if changed || ticks%w.cfg.ReconcileEveryTicks == 0 {
				w.refresh(ctx, emit)
			}
			// Respect a server-raised poll interval.
			if pollInterval > interval {
				interval = pollInterval
				ticker.Reset(interval)
			}
		}
	}
}

// ForceRefresh lets the UI trigger an immediate re-fetch (e.g. after the
// user requests a Copilot review). Non-blocking; coalesces if one is pending.
func (w *Watcher) ForceRefresh() {
	select {
	case w.refreshCh <- struct{}{}:
	default:
	}
}

func (w *Watcher) takePendingRepos() []string {
	w.reposMu.Lock()
	defer w.reposMu.Unlock()
	names := w.pendingRepos
	w.pendingRepos = nil
	return names
}

func (w *Watcher) refresh(ctx context.Context, emit func(msg any)) {
	if now := time.Now(); w.rlPausedUntil.After(now) {
		// Out of GraphQL budget: skip the fetch, just report the pause.
		emit(RateLimitMsg{RateLimit: state.RateLimit{ResetAt: w.rlPausedUntil}, Paused: true})
		return
	}
	emit(RefreshingMsg{})
	next := map[string]state.Snapshot{}
	fetched := map[string]struct{}{}
	var rl state.RateLimit
	for _, repo := range w.enabled {
		snaps, repoRL, err := w.gh.FetchOpenPRs(ctx, repo)
		if err != nil {
			emit(ErrMsg{Err: err})
			// Keep the previous snapshots for this repo so a transient
			// failure doesn't report every PR as closed.
			for k, s := range w.prev {
				if s.Repo == repo {
					next[k] = s
				}
			}
			continue
		}
		if repoRL.Known() {
			rl = repoRL // the latest repo's reading is the freshest budget
		}
		fetched[repo] = struct{}{}
		for _, s := range snaps {
			next[s.Key()] = s
		}
	}

	for _, ev := range state.Diff(w.prev, next) {
		if opened, ok := ev.(state.PROpened); ok {
			repo := repoOfKey(opened.Key)
			if _, warm := w.warmed[repo]; !warm {
				continue // first successful sight of this repo — not news
			}
			if _, hushed := w.quiet[repo]; hushed {
				continue
			}
		}
		emit(EventMsg{Event: ev})
	}
	for repo := range fetched {
		w.warmed[repo] = struct{}{}
		delete(w.quiet, repo)
	}
	now := time.Now()
	stallAfter := time.Duration(w.cfg.StallAfterMinutes) * time.Minute
	w.trackRequests(next, now, stallAfter, emit)
	w.prev = next

	rows := make([]state.Row, 0, len(next))
	for _, s := range next {
		rows = append(rows, state.Derive(s, w.requestAges(s.Key()), now, stallAfter))
	}
	slices.SortFunc(rows, func(a, b state.Row) int {
		return cmp.Or(
			cmp.Compare(a.Repo, b.Repo),
			cmp.Compare(b.Number, a.Number), // newest PR first within a repo
		)
	})
	emit(SnapshotMsg{Rows: rows})

	if rl.Known() {
		emit(RateLimitMsg{RateLimit: rl})
		if rl.Remaining < rateLimitFloor {
			// Suspend fetches until the window resets so we can't exhaust it.
			w.rlPausedUntil = rl.ResetAt
		}
	}
}

// trackRequests maintains first-seen times for pending review requests and
// emits the transitions the API can't express directly: a request that has
// sat unanswered past the stall threshold, and a request that vanished
// without a review (the agent errored).
func (w *Watcher) trackRequests(next map[string]state.Snapshot, now time.Time, stallAfter time.Duration, emit func(msg any)) {
	live := map[string]struct{}{}
	for _, key := range slices.Sorted(maps.Keys(next)) {
		n := next[key]
		for _, bot := range state.TrackedBots {
			tk := trackKey(key, bot)
			if !n.IsRequested(bot) {
				if _, tracked := w.reqFirstSeen[tk]; tracked {
					if p, existed := w.prev[key]; existed && !state.LatestSubmittedAt(n, bot).After(state.LatestSubmittedAt(p, bot)) {
						emit(EventMsg{Event: state.RequestVanished{Key: key, Bot: bot}})
					}
					delete(w.reqFirstSeen, tk)
					delete(w.stallAlerted, tk)
				}
				continue
			}
			live[tk] = struct{}{}
			since, tracked := w.reqFirstSeen[tk]
			if !tracked {
				w.reqFirstSeen[tk] = now
				continue
			}
			if stallAfter > 0 && now.Sub(since) >= stallAfter {
				if _, alerted := w.stallAlerted[tk]; !alerted {
					w.stallAlerted[tk] = struct{}{}
					emit(EventMsg{Event: state.ReviewStalled{Key: key, Bot: bot, Waiting: now.Sub(since)}})
				}
			}
		}
	}
	// Anything tracked but no longer live belongs to a closed or merged PR
	// (still-open PRs with a lapsed request were untracked above).
	for tk := range w.reqFirstSeen {
		if _, ok := live[tk]; !ok {
			delete(w.reqFirstSeen, tk)
			delete(w.stallAlerted, tk)
		}
	}
}

// applyRepos swaps the watched set: drops state for repos switched off
// (silently — their PRs didn't "close") and marks newly-enabled repos quiet
// so their existing PRs don't fire "opened" events.
func (w *Watcher) applyRepos(names []string) {
	oldSet := map[string]struct{}{}
	for _, r := range w.enabled {
		oldSet[r] = struct{}{}
	}
	newSet := map[string]struct{}{}
	for _, r := range names {
		newSet[r] = struct{}{}
		if _, ok := oldSet[r]; !ok {
			w.quiet[r] = struct{}{}
		}
	}
	for key := range w.prev {
		if _, ok := newSet[repoOfKey(key)]; !ok {
			delete(w.prev, key)
		}
	}
	for repo := range w.warmed {
		if _, ok := newSet[repo]; !ok {
			delete(w.warmed, repo)
		}
	}
	for repo := range w.quiet {
		if _, ok := newSet[repo]; !ok {
			delete(w.quiet, repo)
		}
	}
	w.enabled = slices.Clone(names)
}

func repoOfKey(key string) string {
	if i := strings.LastIndex(key, "#"); i >= 0 {
		return key[:i]
	}
	return key
}

// requestAges returns the first-seen time per bot for one PR.
func (w *Watcher) requestAges(key string) map[state.Bot]time.Time {
	ages := map[state.Bot]time.Time{}
	for _, bot := range state.TrackedBots {
		if t, ok := w.reqFirstSeen[trackKey(key, bot)]; ok {
			ages[bot] = t
		}
	}
	return ages
}

// Package watch schedules notification polling and refreshes the PR board
// within the shared GraphQL budget. The TUI subscribes to its updates.
package watch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	// SnapshotMsg carries the derived board. Cached snapshots can change the
	// visible repos without advancing the last successful refresh time.
	SnapshotMsg struct {
		Rows   []state.Row
		Cached bool
	}
	// EventMsg carries one state transition (chime-worthy or log-worthy).
	EventMsg struct{ Event state.Event }
	// RefreshingMsg fires when a board re-fetch starts; SnapshotMsg ends it.
	RefreshingMsg struct{}
	// ErrMsg carries a transient failure; the loop keeps running.
	ErrMsg struct{ Err error }
	// RateLimitMsg reports the GraphQL budget and the resulting poll policy.
	RateLimitMsg struct {
		RateLimit  state.RateLimit
		Paused     bool
		ManualOnly bool
		Interval   time.Duration
	}
)

const (
	rateLimitReserve = 200
	// Each dashboard targets up to a quarter of the hourly allocation, so
	// multiple dashboards and interactive gh commands have room to coexist.
	autoBudgetDivisor   = 4
	maxAdaptiveInterval = 15 * time.Minute
)

// GitHubClient is the slice of GitHub access the watcher needs. It is
// satisfied by *ghapi.Client and defined here so tests can substitute a fake.
type GitHubClient interface {
	HeartbeatChanged(ctx context.Context) (changed bool, pollInterval time.Duration, err error)
	EstimateRefresh(ctx context.Context, repos []string) (state.RateLimit, int, error)
	FetchOpenPRs(ctx context.Context, repo string, limit state.RateLimit, reserve int) ([]state.Snapshot, state.RateLimit, error)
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

	rateLimit      state.RateLimit
	refreshCost    int
	serverInterval time.Duration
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
func (w *Watcher) Run(ctx context.Context, emit func(any)) {
	w.refresh(ctx, false, emit)
	timer := time.NewTimer(0)
	defer timer.Stop()

	ticks := 0
	for {
		status := w.pollingStatus(time.Now())
		delay := status.Interval
		switch {
		case status.Paused:
			delay = max(delay, time.Until(status.RateLimit.ResetAt))
		case status.ManualOnly:
			// Check the cheap PR counts periodically so automatic refresh can
			// resume when the workload shrinks.
			delay = max(delay, maxAdaptiveInterval)
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return
		case <-w.refreshCh:
			w.refresh(ctx, true, emit)
			ticks = 0
		case <-w.updateCh:
			names := w.selectedRepos()
			if slices.Equal(w.enabled, names) {
				continue
			}
			w.applyRepos(names)
			w.refreshCost = 0
			emit(SnapshotMsg{Rows: w.rows(time.Now()), Cached: true})
			w.refresh(ctx, false, emit)
			ticks = 0
		case <-timer.C:
			if len(w.enabled) == 0 {
				continue
			}
			if status.Paused || status.ManualOnly {
				w.refresh(ctx, false, emit)
				ticks = 0
				continue
			}
			ticks++
			changed, pollInterval, err := w.gh.HeartbeatChanged(ctx)
			if pollInterval > w.serverInterval {
				w.serverInterval = pollInterval
				emit(w.pollingStatus(time.Now()))
			}
			if err != nil {
				emit(ErrMsg{Err: err})
				continue
			}
			// Reconcile periodically even when notifications are quiet.
			if changed || ticks >= w.cfg.ReconcileEveryTicks {
				w.refresh(ctx, false, emit)
				ticks = 0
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

func (w *Watcher) selectedRepos() []string {
	w.reposMu.Lock()
	defer w.reposMu.Unlock()
	return w.pendingRepos
}

func (w *Watcher) pollingStatus(now time.Time) RateLimitMsg {
	base := time.Duration(w.cfg.PollIntervalSeconds) * time.Second
	status := RateLimitMsg{RateLimit: w.rateLimit, Interval: max(base, w.serverInterval)}
	if !w.rateLimit.Known() {
		return status
	}
	status.Paused = w.rateLimit.ResetAt.After(now) &&
		w.rateLimit.Remaining-rateLimitReserve < max(1, w.refreshCost)
	if w.refreshCost == 0 {
		return status
	}
	hourly := int64(max(1, w.rateLimit.Limit/autoBudgetDivisor))
	// Include the one-point count query when spacing automatic refreshes.
	seconds := (int64(w.refreshCost+1)*3600 + hourly - 1) / hourly
	adaptive := time.Duration(seconds) * time.Second
	status.ManualOnly = adaptive > max(base, maxAdaptiveInterval)
	if !status.ManualOnly {
		status.Interval = max(status.Interval, adaptive)
	}
	return status
}

func (w *Watcher) refresh(ctx context.Context, manual bool, emit func(any)) {
	defer func() { emit(w.pollingStatus(time.Now())) }()
	if len(w.enabled) == 0 || w.pollingStatus(time.Now()).Paused {
		return
	}
	limit, cost, err := w.gh.EstimateRefresh(ctx, w.enabled)
	if err != nil {
		emit(ErrMsg{Err: fmt.Errorf("checking PR refresh budget: %w", err)})
		emit(SnapshotMsg{Rows: w.rows(time.Now()), Cached: true})
		return
	}
	w.rateLimit, w.refreshCost = limit, cost
	status := w.pollingStatus(time.Now())
	if limit.Remaining-rateLimitReserve < cost || (status.ManualOnly && !manual) {
		return
	}

	emit(RefreshingMsg{})
	next := map[string]state.Snapshot{}
	fetched := map[string]struct{}{}
	for _, repo := range w.enabled {
		snaps, limit, err := w.gh.FetchOpenPRs(ctx, repo, w.rateLimit, rateLimitReserve)
		w.rateLimit = limit
		if errors.Is(err, state.ErrRefreshBudget) {
			break
		}
		if err != nil {
			emit(ErrMsg{Err: err})
			continue
		}
		fetched[repo] = struct{}{}
		for _, s := range snaps {
			next[s.Key()] = s
		}
	}
	// Keep previous snapshots for failed or skipped repos. Only a complete
	// fetch for a repo can tell us that a PR closed.
	for key, snapshot := range w.prev {
		if _, ok := fetched[snapshot.Repo]; !ok {
			next[key] = snapshot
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

	emit(SnapshotMsg{Rows: w.rows(now), Cached: len(fetched) == 0})
}

func (w *Watcher) rows(now time.Time) []state.Row {
	stallAfter := time.Duration(w.cfg.StallAfterMinutes) * time.Minute
	rows := make([]state.Row, 0, len(w.prev))
	for _, s := range w.prev {
		rows = append(rows, state.Derive(s, w.requestAges(s.Key()), now, stallAfter))
	}
	slices.SortFunc(rows, func(a, b state.Row) int {
		return cmp.Or(
			cmp.Compare(a.Repo, b.Repo),
			cmp.Compare(b.Number, a.Number), // newest PR first within a repo
		)
	})
	return rows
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

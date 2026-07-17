// Package watch runs the polling loop: a cheap notifications heartbeat every
// tick, a real re-fetch and diff only when the heartbeat says something moved.
// It is headless — the TUI is just one subscriber to what it emits.
package watch

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/ghapi"
	"github.com/ciaran-nolan/gh-radar/internal/state"
)

// Messages emitted to subscribers.
type (
	// SnapshotMsg carries the full derived board after any re-fetch.
	SnapshotMsg struct{ Rows []state.Row }
	// EventMsg carries one state transition (chime-worthy or log-worthy).
	EventMsg struct{ Event state.Event }
	// CheckedMsg reports each heartbeat, so the UI can show it's alive.
	CheckedMsg struct {
		At      time.Time
		Changed bool
	}
	// RefreshingMsg fires when a board re-fetch starts; SnapshotMsg ends it.
	RefreshingMsg struct{}
	// ErrMsg carries a transient failure; the loop keeps running.
	ErrMsg struct{ Err error }
)

type Watcher struct {
	cfg       config.Config
	gh        *ghapi.Client
	prev      map[string]state.Snapshot
	refreshCh chan struct{}

	// Repos currently being watched; updatable at runtime from the UI.
	enabled  []string
	updateCh chan []string
	// Repos whose PRs should not fire "opened" events on the next refresh
	// (just-enabled repos aren't news).
	quiet map[string]bool

	// When each pending review request was first observed, keyed
	// "repo#num/bot". Requests already pending at startup are timed from
	// startup, so a stall alert is at worst delayed by one threshold.
	reqFirstSeen map[string]time.Time
	// Stall alerts already emitted, so each stall chimes once.
	stallAlerted map[string]bool
}

func New(cfg config.Config, gh *ghapi.Client) *Watcher {
	return &Watcher{
		cfg:          cfg,
		gh:           gh,
		prev:         map[string]state.Snapshot{},
		refreshCh:    make(chan struct{}, 1),
		enabled:      cfg.EnabledRepos(),
		updateCh:     make(chan []string, 4),
		reqFirstSeen: map[string]time.Time{},
		stallAlerted: map[string]bool{},
	}
}

// UpdateRepos swaps the watched repo set at runtime and triggers a refresh.
func (w *Watcher) UpdateRepos(names []string) { w.updateCh <- names }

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
		case names := <-w.updateCh:
			w.applyRepos(names)
			w.refresh(ctx, emit)
		case <-ticker.C:
			ticks++
			changed, err := w.gh.HeartbeatChanged(ctx)
			if err != nil {
				emit(ErrMsg{Err: err})
				continue
			}
			emit(CheckedMsg{At: time.Now(), Changed: changed})
			// Reconciliation: even with no notification, re-fetch
			// occasionally so nothing can stay stale forever.
			if changed || ticks%w.cfg.ReconcileEveryTicks == 0 {
				w.refresh(ctx, emit)
			}
			// Respect a server-raised poll interval.
			if w.gh.PollInterval > interval {
				interval = w.gh.PollInterval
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

func (w *Watcher) refresh(ctx context.Context, emit func(msg any)) {
	emit(RefreshingMsg{})
	next := map[string]state.Snapshot{}
	for _, repo := range w.enabled {
		snaps, err := w.gh.FetchOpenPRs(ctx, repo)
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
		for _, s := range snaps {
			next[s.Key()] = s
		}
	}

	for _, ev := range state.Diff(w.prev, next) {
		if opened, ok := ev.(state.PROpened); ok && w.quiet[repoOfKey(opened.Key)] {
			continue
		}
		emit(EventMsg{Event: ev})
	}
	w.quiet = nil
	now := time.Now()
	stallAfter := time.Duration(w.cfg.StallAfterMinutes) * time.Minute
	w.trackRequests(next, now, stallAfter, emit)
	w.prev = next

	rows := make([]state.Row, 0, len(next))
	for _, s := range next {
		rows = append(rows, state.Derive(s, w.requestAges(s.Key()), now, stallAfter))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Repo != rows[j].Repo {
			return rows[i].Repo < rows[j].Repo
		}
		return rows[i].Number > rows[j].Number
	})
	emit(SnapshotMsg{Rows: rows})
}

// trackRequests maintains first-seen times for pending review requests and
// emits the transitions the API can't express directly: a request that has
// sat unanswered past the stall threshold, and a request that vanished
// without a review (the agent errored).
func (w *Watcher) trackRequests(next map[string]state.Snapshot, now time.Time, stallAfter time.Duration, emit func(msg any)) {
	live := map[string]bool{}
	for key, n := range next {
		for _, bot := range []state.Bot{state.BotCopilot, state.BotCodeRabbit} {
			tk := trackKey(key, bot)
			if !n.IsRequested(bot) {
				if _, tracked := w.reqFirstSeen[tk]; tracked {
					if p, existed := w.prev[key]; existed && !reviewAdvanced(p, n, bot) {
						emit(EventMsg{Event: state.RequestVanished{Key: key, Bot: bot}})
					}
					delete(w.reqFirstSeen, tk)
					delete(w.stallAlerted, tk)
				}
				continue
			}
			live[tk] = true
			since, tracked := w.reqFirstSeen[tk]
			if !tracked {
				w.reqFirstSeen[tk] = now
				continue
			}
			if stallAfter > 0 && now.Sub(since) >= stallAfter && !w.stallAlerted[tk] {
				w.stallAlerted[tk] = true
				emit(EventMsg{Event: state.ReviewStalled{Key: key, Bot: bot, Since: since}})
			}
		}
	}
	// Anything tracked but no longer live belongs to a closed or merged PR
	// (still-open PRs with a lapsed request were untracked above).
	for tk := range w.reqFirstSeen {
		if !live[tk] {
			delete(w.reqFirstSeen, tk)
			delete(w.stallAlerted, tk)
		}
	}
}

// applyRepos swaps the watched set: drops state for repos switched off
// (silently — their PRs didn't "close") and marks newly-enabled repos quiet
// so their existing PRs don't fire "opened" events.
func (w *Watcher) applyRepos(names []string) {
	oldSet := map[string]bool{}
	for _, r := range w.enabled {
		oldSet[r] = true
	}
	newSet := map[string]bool{}
	w.quiet = map[string]bool{}
	for _, r := range names {
		newSet[r] = true
		if !oldSet[r] {
			w.quiet[r] = true
		}
	}
	for key := range w.prev {
		if !newSet[repoOfKey(key)] {
			delete(w.prev, key)
		}
	}
	w.enabled = names
}

func repoOfKey(key string) string {
	if i := strings.LastIndex(key, "#"); i >= 0 {
		return key[:i]
	}
	return key
}

func reviewAdvanced(prev, next state.Snapshot, bot state.Bot) bool {
	var pt, nt time.Time
	for _, r := range prev.Reviews {
		if r.Bot == bot && r.SubmittedAt.After(pt) {
			pt = r.SubmittedAt
		}
	}
	for _, r := range next.Reviews {
		if r.Bot == bot && r.SubmittedAt.After(nt) {
			nt = r.SubmittedAt
		}
	}
	return nt.After(pt)
}

// requestAges returns the first-seen time per bot for one PR.
func (w *Watcher) requestAges(key string) map[state.Bot]time.Time {
	ages := map[state.Bot]time.Time{}
	for _, bot := range []state.Bot{state.BotCopilot, state.BotCodeRabbit} {
		if t, ok := w.reqFirstSeen[trackKey(key, bot)]; ok {
			ages[bot] = t
		}
	}
	return ages
}

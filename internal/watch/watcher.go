// Package watch runs the polling loop: a cheap notifications heartbeat every
// tick, a real re-fetch and diff only when the heartbeat says something moved.
// It is headless — the TUI is just one subscriber to what it emits.
package watch

import (
	"context"
	"sort"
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
	// ErrMsg carries a transient failure; the loop keeps running.
	ErrMsg struct{ Err error }
)

type Watcher struct {
	cfg       config.Config
	gh        *ghapi.Client
	prev      map[string]state.Snapshot
	refreshCh chan struct{}
}

func New(cfg config.Config, gh *ghapi.Client) *Watcher {
	return &Watcher{
		cfg:       cfg,
		gh:        gh,
		prev:      map[string]state.Snapshot{},
		refreshCh: make(chan struct{}, 1),
	}
}

// Run polls until ctx is cancelled, calling emit for every message.
// emit must be safe to call from this goroutine (tea.Program.Send is).
func (w *Watcher) Run(ctx context.Context, emit func(msg any)) {
	// Initial load renders the board before the first heartbeat.
	w.refresh(emit)

	interval := time.Duration(w.cfg.PollIntervalSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.refreshCh:
			w.refresh(emit)
		case <-ticker.C:
			ticks++
			changed, err := w.gh.HeartbeatChanged(ctx)
			if err != nil {
				emit(ErrMsg{Err: err})
				continue
			}
			// Reconciliation: even with no notification, re-fetch
			// occasionally so nothing can stay stale forever.
			if changed || ticks%w.cfg.ReconcileEveryTicks == 0 {
				w.refresh(emit)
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

func (w *Watcher) refresh(emit func(msg any)) {
	next := map[string]state.Snapshot{}
	for _, repo := range w.cfg.Repos {
		snaps, err := w.gh.FetchOpenPRs(repo)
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
		emit(EventMsg{Event: ev})
	}
	w.prev = next

	rows := make([]state.Row, 0, len(next))
	for _, s := range next {
		rows = append(rows, state.Derive(s))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Repo != rows[j].Repo {
			return rows[i].Repo < rows[j].Repo
		}
		return rows[i].Number > rows[j].Number
	})
	emit(SnapshotMsg{Rows: rows})
}

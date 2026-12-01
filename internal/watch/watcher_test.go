package watch

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/state"
)

var t0 = time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)

// fakeGH is a scripted GitHubClient: per-repo snapshots or errors, and a
// fixed heartbeat answer.
type fakeGH struct {
	prsByRepo     map[string][]state.Snapshot
	errByRepo     map[string]error
	changed       bool
	pollPeriod    time.Duration
	estimateLimit atomic.Pointer[state.RateLimit]
	refreshCost   atomic.Int32
	estimateCalls atomic.Int32
	watchCalls    atomic.Int32
	fetchCalls    atomic.Int32
}

func (f *fakeGH) HeartbeatChanged(context.Context) (bool, time.Duration, error) {
	f.watchCalls.Add(1)
	return f.changed, f.pollPeriod, nil
}

func (f *fakeGH) EstimateRefresh(_ context.Context, repos []string) (state.RateLimit, int, error) {
	f.estimateCalls.Add(1)
	limit := f.estimateLimit.Load()
	if limit == nil {
		limit = &state.RateLimit{Remaining: 4999, Limit: 5000, ResetAt: time.Now().Add(time.Hour)}
	}
	cost := int(f.refreshCost.Load())
	if cost == 0 {
		cost = 26 * len(repos)
	}
	return *limit, cost, nil
}

func (f *fakeGH) FetchOpenPRs(_ context.Context, repo string, limit state.RateLimit, _ int) ([]state.Snapshot, state.RateLimit, error) {
	f.fetchCalls.Add(1)
	if err := f.errByRepo[repo]; err != nil {
		return nil, limit, err
	}
	limit.Remaining -= 26
	return f.prsByRepo[repo], limit, nil
}

func newTestWatcher(gh GitHubClient, repos ...string) *Watcher {
	cfg := config.Default()
	cfg.Repos = nil
	for _, r := range repos {
		cfg.Repos = append(cfg.Repos, config.RepoConfig{Name: r, Enabled: true})
	}
	return New(cfg, gh)
}

// collect returns an emit func plus accessors for the messages it captured.
func collect() (emit func(any), events *[]state.Event, snapshots *int) {
	evs := []state.Event{}
	snaps := 0
	return func(msg any) {
		switch m := msg.(type) {
		case EventMsg:
			evs = append(evs, m.Event)
		case SnapshotMsg:
			snaps++
		}
	}, &evs, &snaps
}

func snap(repo string, num int) state.Snapshot {
	return state.Snapshot{Repo: repo, Number: num, HeadSHA: "sha"}
}

// The first successful fetch of a repo must not report its existing PRs as
// "opened" — only PRs that appear afterwards are news.
func TestRefreshFirstSightIsNotNews(t *testing.T) {
	gh := &fakeGH{prsByRepo: map[string][]state.Snapshot{
		"o/r": {snap("o/r", 1), snap("o/r", 2)},
	}}
	w := newTestWatcher(gh, "o/r")
	emit, events, snapshots := collect()

	w.refresh(context.Background(), true, emit)
	if len(*events) != 0 {
		t.Fatalf("first fetch fired events: %v", *events)
	}
	if *snapshots != 1 {
		t.Fatalf("no board snapshot emitted")
	}

	gh.prsByRepo["o/r"] = append(gh.prsByRepo["o/r"], snap("o/r", 3))
	w.refresh(context.Background(), true, emit)
	if len(*events) != 1 {
		t.Fatalf("events = %v, want just the new PR", *events)
	}
	opened, ok := (*events)[0].(state.PROpened)
	if !ok || opened.Key != "o/r#3" {
		t.Errorf("event = %+v, want PROpened o/r#3", (*events)[0])
	}
}

func startTestWatcher(ctx context.Context, w *Watcher) *atomic.Pointer[RateLimitMsg] {
	var status atomic.Pointer[RateLimitMsg]
	go w.Run(ctx, func(msg any) {
		if report, ok := msg.(RateLimitMsg); ok {
			status.Store(&report)
		}
	})
	return &status
}

func TestRefreshPausesBeforeSpendingReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &fakeGH{prsByRepo: map[string][]state.Snapshot{"o/r": {snap("o/r", 1)}}}
		gh.estimateLimit.Store(&state.RateLimit{Remaining: rateLimitReserve + 25, Limit: 5000, ResetAt: time.Now().Add(time.Hour)})
		w := newTestWatcher(gh, "o/r")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		status := startTestWatcher(ctx, w)
		synctest.Wait()
		if !status.Load().Paused || gh.fetchCalls.Load() != 0 {
			t.Fatalf("initial estimate should pause refresh: status=%+v fetches=%d", status.Load(), gh.fetchCalls.Load())
		}
		w.ForceRefresh()
		synctest.Wait()
		if gh.estimateCalls.Load() != 1 || gh.fetchCalls.Load() != 0 {
			t.Fatalf("manual refresh should respect pause: estimates=%d fetches=%d", gh.estimateCalls.Load(), gh.fetchCalls.Load())
		}
		gh.estimateLimit.Store(&state.RateLimit{Remaining: 4999, Limit: 5000, ResetAt: time.Now().Add(2 * time.Hour)})
		time.Sleep(time.Hour)
		synctest.Wait()
		if status.Load().Paused || gh.fetchCalls.Load() != 1 || gh.watchCalls.Load() != 0 {
			t.Fatalf("reset should refresh directly: status=%+v fetches=%d polls=%d", status.Load(), gh.fetchCalls.Load(), gh.watchCalls.Load())
		}
	})
}

func TestPollIntervalAdaptsToRefreshCost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &fakeGH{changed: true}
		gh.refreshCost.Store(104)
		w := newTestWatcher(gh, "o/a", "o/b", "o/c")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		status := startTestWatcher(ctx, w)
		synctest.Wait()

		want := 5*time.Minute + 3*time.Second
		if got := status.Load().Interval; got != want {
			t.Fatalf("interval = %v, want %v", got, want)
		}
		time.Sleep(want - time.Second)
		synctest.Wait()
		if gh.watchCalls.Load() != 0 || gh.fetchCalls.Load() != 3 {
			t.Fatalf("polled before budget interval: polls=%d fetches=%d", gh.watchCalls.Load(), gh.fetchCalls.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if gh.watchCalls.Load() != 1 || gh.fetchCalls.Load() != 6 {
			t.Fatalf("time for refresh: polls=%d fetches=%d", gh.watchCalls.Load(), gh.fetchCalls.Load())
		}
	})
}

func TestExpensiveBoardIsManualOnlyUntilItShrinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gh := &fakeGH{changed: true}
		gh.refreshCost.Store(13 * 26)
		w := newTestWatcher(gh, "o/r")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		status := startTestWatcher(ctx, w)
		synctest.Wait()
		if !status.Load().ManualOnly || gh.fetchCalls.Load() != 0 {
			t.Fatal("expensive board should skip startup fetch")
		}
		w.ForceRefresh()
		synctest.Wait()
		if gh.fetchCalls.Load() != 1 || !status.Load().ManualOnly {
			t.Fatal("manual refresh should load the board with auto-refresh still off")
		}
		time.Sleep(maxAdaptiveInterval)
		synctest.Wait()
		if gh.fetchCalls.Load() != 1 || gh.estimateCalls.Load() != 3 || gh.watchCalls.Load() != 0 {
			t.Fatalf("manual-only mode should only recheck counts: fetches=%d estimates=%d polls=%d", gh.fetchCalls.Load(), gh.estimateCalls.Load(), gh.watchCalls.Load())
		}
		gh.refreshCost.Store(26)
		time.Sleep(maxAdaptiveInterval)
		synctest.Wait()
		if gh.fetchCalls.Load() != 2 || status.Load().ManualOnly {
			t.Fatal("cheaper board should automatically reload and resume polling")
		}
	})
}

// A repo enabled at runtime whose first fetch fails must stay quiet: when
// the fetch later succeeds, its pre-existing PRs are still not news.
func TestRefreshQuietSurvivesFailedFetch(t *testing.T) {
	boom := errors.New("boom")
	gh := &fakeGH{
		prsByRepo: map[string][]state.Snapshot{},
		errByRepo: map[string]error{"o/new": boom},
	}
	w := newTestWatcher(gh, "o/r")
	emit, events, _ := collect()

	// Enable o/new at runtime, then fail its first fetch.
	w.applyRepos([]string{"o/r", "o/new"})
	w.refresh(context.Background(), true, emit)
	for _, ev := range *events {
		if _, ok := ev.(state.PROpened); ok {
			t.Fatalf("failed fetch produced PROpened: %v", ev)
		}
	}
	if _, quiet := w.quiet["o/new"]; !quiet {
		t.Fatal("quiet flag dropped after a failed fetch")
	}

	// The fetch recovers: o/new's existing PR is seen for the first time,
	// which must be suppressed; and the repo is now warm for the future.
	delete(gh.errByRepo, "o/new")
	gh.prsByRepo["o/new"] = []state.Snapshot{snap("o/new", 5)}
	w.refresh(context.Background(), true, emit)
	for _, ev := range *events {
		if _, ok := ev.(state.PROpened); ok {
			t.Fatalf("first successful fetch of a quiet repo fired %v", ev)
		}
	}
	if _, warm := w.warmed["o/new"]; !warm {
		t.Fatal("repo not marked warm after a successful fetch")
	}
	if _, quiet := w.quiet["o/new"]; quiet {
		t.Fatal("quiet flag not cleared after a successful fetch")
	}

	gh.prsByRepo["o/new"] = append(gh.prsByRepo["o/new"], snap("o/new", 6))
	w.refresh(context.Background(), true, emit)
	found := false
	for _, ev := range *events {
		if opened, ok := ev.(state.PROpened); ok && opened.Key == "o/new#6" {
			found = true
		}
	}
	if !found {
		t.Errorf("genuinely new PR in a warm repo did not fire PROpened: %v", *events)
	}
}

// A repo that drops out of the fetch (error) keeps its previous snapshots
// instead of reporting every PR as closed.
func TestRefreshFailedRepoKeepsPreviousSnapshots(t *testing.T) {
	gh := &fakeGH{prsByRepo: map[string][]state.Snapshot{
		"o/r": {snap("o/r", 1)},
	}}
	w := newTestWatcher(gh, "o/r")
	emit, events, snapshots := collect()

	w.refresh(context.Background(), true, emit)

	gh.errByRepo = map[string]error{"o/r": errors.New("boom")}
	*events = nil
	before := *snapshots
	w.refresh(context.Background(), true, emit)
	if *snapshots != before+1 {
		t.Fatal("expected a board snapshot even on fetch failure")
	}
	for _, ev := range *events {
		if closed, ok := ev.(state.PRClosed); ok {
			t.Errorf("transient failure reported %v as closed", closed.Key)
		}
	}
	if _, still := w.prev["o/r#1"]; !still {
		t.Error("previous snapshot dropped on fetch failure")
	}
}

func TestApplyRepos(t *testing.T) {
	gh := &fakeGH{prsByRepo: map[string][]state.Snapshot{
		"o/a": {snap("o/a", 1)},
		"o/b": {snap("o/b", 2)},
	}}
	w := newTestWatcher(gh, "o/a", "o/b")
	emit, _, _ := collect()
	w.refresh(context.Background(), true, emit)

	names := []string{"o/b", "o/c"}
	w.applyRepos(names)

	// State for removed repos is dropped; new repos are quiet.
	if _, ok := w.prev["o/a#1"]; ok {
		t.Error("prev still holds a PR from a removed repo")
	}
	if _, warm := w.warmed["o/a"]; warm {
		t.Error("removed repo still warm")
	}
	if _, quiet := w.quiet["o/c"]; !quiet {
		t.Error("newly-enabled repo not quiet")
	}

	// The watcher holds its own copy of the list.
	names[0] = "mutated"
	if w.enabled[0] != "o/b" {
		t.Error("watcher aliases the caller's slice")
	}
}

func TestTrackRequestsStallOnce(t *testing.T) {
	w := newTestWatcher(&fakeGH{}, "o/r")
	emit, events, _ := collect()

	requested := snap("o/r", 1)
	requested.Requested = []state.Bot{state.BotCopilot}
	next := map[string]state.Snapshot{"o/r#1": requested}
	stallAfter := 10 * time.Minute

	// First sight starts the clock; no alert.
	w.trackRequests(next, t0, stallAfter, emit)
	if len(*events) != 0 {
		t.Fatalf("events on first sight: %v", *events)
	}

	// Past the threshold: one alert, carrying the wait so far.
	w.trackRequests(next, t0.Add(11*time.Minute), stallAfter, emit)
	if len(*events) != 1 {
		t.Fatalf("events = %v, want one stall alert", *events)
	}
	stalled, ok := (*events)[0].(state.ReviewStalled)
	if !ok || stalled.Waiting != 11*time.Minute {
		t.Errorf("event = %+v, want ReviewStalled waiting 11m", (*events)[0])
	}

	// The same stall never alerts twice.
	w.trackRequests(next, t0.Add(20*time.Minute), stallAfter, emit)
	if len(*events) != 1 {
		t.Fatalf("stall alerted twice: %v", *events)
	}
}

// A request that disappears without a new review means the agent errored.
func TestTrackRequestsVanished(t *testing.T) {
	w := newTestWatcher(&fakeGH{}, "o/r")
	emit, events, _ := collect()
	stallAfter := 10 * time.Minute

	requested := snap("o/r", 1)
	requested.Requested = []state.Bot{state.BotCopilot}
	w.trackRequests(map[string]state.Snapshot{"o/r#1": requested}, t0, stallAfter, emit)

	// Same PR, request gone, no review ever arrived.
	w.prev = map[string]state.Snapshot{"o/r#1": requested}
	w.trackRequests(map[string]state.Snapshot{"o/r#1": snap("o/r", 1)}, t0.Add(time.Minute), stallAfter, emit)
	if len(*events) != 1 {
		t.Fatalf("events = %v, want RequestVanished", *events)
	}
	if _, ok := (*events)[0].(state.RequestVanished); !ok {
		t.Errorf("event = %T, want RequestVanished", (*events)[0])
	}

	// But if the request left because the review landed, that's not an error.
	w2 := newTestWatcher(&fakeGH{}, "o/r")
	emit2, events2, _ := collect()
	w2.trackRequests(map[string]state.Snapshot{"o/r#1": requested}, t0, stallAfter, emit2)
	reviewed := snap("o/r", 1)
	reviewed.Reviews = []state.Review{{Bot: state.BotCopilot, SubmittedAt: t0.Add(30 * time.Second)}}
	w2.prev = map[string]state.Snapshot{"o/r#1": requested}
	w2.trackRequests(map[string]state.Snapshot{"o/r#1": reviewed}, t0.Add(time.Minute), stallAfter, emit2)
	if len(*events2) != 0 {
		t.Errorf("review arrival reported as vanished: %v", *events2)
	}
}

// UpdateRepos must never block — rapid toggles coalesce, latest list wins.
func TestUpdateReposNeverBlocks(t *testing.T) {
	w := newTestWatcher(&fakeGH{}, "o/r")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			w.UpdateRepos([]string{"o/r", string(rune('a' + i%3))})
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("UpdateRepos blocked with no consumer")
	}
}

// Rapid updates coalesce to the latest list, applied once.
func TestUpdateReposLatestWins(t *testing.T) {
	w := newTestWatcher(&fakeGH{}, "o/r")
	w.UpdateRepos([]string{"o/r", "o/new"})
	w.UpdateRepos([]string{"o/new"})
	got := w.selectedRepos()
	if len(got) != 1 || got[0] != "o/new" {
		t.Errorf("pending = %v, want [o/new] (latest update wins)", got)
	}
	if again := w.selectedRepos(); len(again) != 1 || again[0] != "o/new" {
		t.Errorf("a redundant update signal lost the latest selection: %v", again)
	}
}

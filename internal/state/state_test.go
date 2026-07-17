package state

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)

// agentFor finds one bot's view in a derived row without depending on the
// slice order Derive happens to emit.
func agentFor(t *testing.T, row Row, bot Bot) AgentView {
	t.Helper()
	for _, a := range row.Agents {
		if a.Bot == bot {
			return a
		}
	}
	t.Fatalf("row has no agent view for %s", bot)
	return AgentView{}
}

func TestDeriveStalled(t *testing.T) {
	s := Snapshot{Repo: "o/r", Number: 1, Requested: []Bot{BotCopilot}}
	stallAfter := 10 * time.Minute

	cases := []struct {
		name  string
		since time.Time
		want  Phase
	}{
		{"untracked request stays requested", time.Time{}, PhaseRequested},
		{"young request stays requested", t0.Add(-5 * time.Minute), PhaseRequested},
		{"old request is stalled", t0.Add(-11 * time.Minute), PhaseStalled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := Derive(s, map[Bot]time.Time{BotCopilot: tc.since}, t0, stallAfter)
			if got := agentFor(t, row, BotCopilot).Phase; got != tc.want {
				t.Errorf("phase = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDeriveStalledAfterReRequest(t *testing.T) {
	// A re-request on a PR that already has an old review can stall too.
	s := Snapshot{
		Repo: "o/r", Number: 1,
		Requested: []Bot{BotCopilot},
		Reviews: []Review{
			{Bot: BotCopilot, SubmittedAt: t0.Add(-2 * time.Hour), Comments: 3},
		},
	}
	row := Derive(s, map[Bot]time.Time{BotCopilot: t0.Add(-15 * time.Minute)}, t0, 10*time.Minute)
	if got := agentFor(t, row, BotCopilot).Phase; got != PhaseStalled {
		t.Errorf("phase = %s, want %s", got, PhaseStalled)
	}
}

// A live "working" signal is evidence the agent hasn't stalled, even when
// the request has been pending longer than the threshold.
func TestDeriveWorkingBeatsStalled(t *testing.T) {
	s := Snapshot{
		Repo: "o/r", Number: 1,
		Requested: []Bot{BotCodeRabbit},
		Statuses:  []CommitStatus{{Context: "CodeRabbit", State: "PENDING"}},
	}
	row := Derive(s, map[Bot]time.Time{BotCodeRabbit: t0.Add(-30 * time.Minute)}, t0, 10*time.Minute)
	if got := agentFor(t, row, BotCodeRabbit).Phase; got != PhaseWorking {
		t.Errorf("phase = %s, want %s (working must override stalled)", got, PhaseWorking)
	}
}

// stallAfter of 0 is the config's kill-switch for stall detection.
func TestDeriveStallDetectionDisabled(t *testing.T) {
	s := Snapshot{Repo: "o/r", Number: 1, Requested: []Bot{BotCopilot}}
	row := Derive(s, map[Bot]time.Time{BotCopilot: t0.Add(-24 * time.Hour)}, t0, 0)
	if got := agentFor(t, row, BotCopilot).Phase; got != PhaseRequested {
		t.Errorf("phase = %s, want %s with stallAfter=0", got, PhaseRequested)
	}
}

func TestDerivePhases(t *testing.T) {
	cases := []struct {
		name string
		s    Snapshot
		bot  Bot
		want Phase
	}{
		{
			name: "idle with no engagement",
			s:    Snapshot{Repo: "o/r", Number: 1},
			bot:  BotCopilot,
			want: PhaseIdle,
		},
		{
			// Outcome (open threads, clean, etc.) is the cell's job now, not
			// the phase's — a reviewed PR sits at PhaseIdle lifecycle-wise.
			name: "idle after a review, regardless of outcome",
			s: Snapshot{
				Repo: "o/r", Number: 1, LastCommitAt: t0.Add(-time.Hour),
				Reviews: []Review{{Bot: BotCopilot, SubmittedAt: t0.Add(-2 * time.Hour), Comments: 2}},
				Threads: []Thread{{Bot: BotCopilot, CreatedAt: t0.Add(-2 * time.Hour)}},
			},
			bot:  BotCopilot,
			want: PhaseIdle,
		},
		{
			name: "requested with nothing back",
			s:    Snapshot{Repo: "o/r", Number: 1, Requested: []Bot{BotCopilot}},
			bot:  BotCopilot,
			want: PhaseRequested,
		},
		{
			name: "working from CodeRabbit commit status",
			s: Snapshot{
				Repo: "o/r", Number: 1,
				Statuses: []CommitStatus{{Context: "CodeRabbit", State: "PENDING"}},
			},
			bot:  BotCodeRabbit,
			want: PhaseWorking,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := Derive(tc.s, nil, t0, 10*time.Minute)
			if got := agentFor(t, row, tc.bot).Phase; got != tc.want {
				t.Errorf("phase = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDeriveRunsCounting(t *testing.T) {
	s := Snapshot{
		Repo: "o/r", Number: 1,
		Reviews: []Review{
			{Bot: BotCopilot, SubmittedAt: t0.Add(-3 * time.Hour)},
			{Bot: BotCopilot, SubmittedAt: t0.Add(-2 * time.Hour)},
			{Bot: BotCopilot, SubmittedAt: t0.Add(-1 * time.Hour), Comments: 2},
			{Bot: BotCopilot, SubmittedAt: t0.Add(-48 * time.Hour)}, // outside the 24h window
			{Bot: BotCodeRabbit, SubmittedAt: t0.Add(-1 * time.Hour)},
			{Bot: BotOther, SubmittedAt: t0.Add(-1 * time.Hour)},
		},
	}
	row := Derive(s, nil, t0, 10*time.Minute)
	cop := agentFor(t, row, BotCopilot)
	if got := cop.Runs; got != 4 {
		t.Errorf("copilot runs = %d, want 4", got)
	}
	if got := cop.RunsLast24h; got != 3 {
		t.Errorf("copilot runs last 24h = %d, want 3 (48h-old review excluded)", got)
	}
	if got := agentFor(t, row, BotCodeRabbit).Runs; got != 1 {
		t.Errorf("coderabbit runs = %d, want 1", got)
	}
}

func TestDeriveCommitRelativeFreshness(t *testing.T) {
	lastCommit := t0.Add(-1 * time.Hour)
	s := Snapshot{
		Repo: "o/r", Number: 1, LastCommitAt: lastCommit,
		Reviews: []Review{
			// Before the commit: addressed by it.
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(-30 * time.Minute), Comments: 5},
			// After the commit: re-reviewed.
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(10 * time.Minute), Comments: 2},
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(20 * time.Minute), Comments: 1},
		},
		Threads: []Thread{
			// Opened after the commit, still open → true fresh feedback.
			{Bot: BotCopilot, Resolved: false, CreatedAt: lastCommit.Add(12 * time.Minute)},
			{Bot: BotCopilot, Resolved: false, CreatedAt: lastCommit.Add(15 * time.Minute)},
			// Opened after the commit but resolved → not new, not open.
			{Bot: BotCopilot, Resolved: true, CreatedAt: lastCommit.Add(13 * time.Minute)},
			// Opened before the commit, still open → outstanding but not new.
			{Bot: BotCopilot, Resolved: false, CreatedAt: lastCommit.Add(-20 * time.Minute)},
		},
	}
	v := agentFor(t, Derive(s, nil, t0, 10*time.Minute), BotCopilot)
	if v.ReviewsSinceCommit != 2 {
		t.Errorf("ReviewsSinceCommit = %d, want 2", v.ReviewsSinceCommit)
	}
	if v.NewSinceCommit != 2 {
		t.Errorf("NewSinceCommit = %d, want 2", v.NewSinceCommit)
	}
	if v.Unresolved != 3 {
		t.Errorf("Unresolved = %d, want 3", v.Unresolved)
	}
}

// A review lands after the last commit, then every thread it opened is
// resolved without a new commit being pushed. Those comments must stop
// counting as "new" — the bug seen live on can-logger-data-service#279,
// where resolved Copilot/CodeRabbit comments still showed as fresh.
func TestDeriveResolvedCommentsAreNotNew(t *testing.T) {
	lastCommit := t0.Add(-1 * time.Hour)
	s := Snapshot{
		Repo: "o/r", Number: 279, LastCommitAt: lastCommit,
		Reviews: []Review{
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(5 * time.Minute), Comments: 1},
			{Bot: BotCodeRabbit, SubmittedAt: lastCommit.Add(6 * time.Minute), Comments: 2},
		},
		Threads: []Thread{
			{Bot: BotCopilot, Resolved: true, CreatedAt: lastCommit.Add(5 * time.Minute)},
			{Bot: BotCodeRabbit, Resolved: true, CreatedAt: lastCommit.Add(6 * time.Minute)},
			{Bot: BotCodeRabbit, Resolved: true, CreatedAt: lastCommit.Add(6 * time.Minute)},
		},
	}
	for _, bot := range TrackedBots {
		v := agentFor(t, Derive(s, nil, t0, 10*time.Minute), bot)
		if v.NewSinceCommit != 0 {
			t.Errorf("%s NewSinceCommit = %d, want 0 (all resolved)", v.Bot, v.NewSinceCommit)
		}
		if v.Unresolved != 0 {
			t.Errorf("%s Unresolved = %d, want 0", v.Bot, v.Unresolved)
		}
		if v.ReviewsSinceCommit == 0 {
			t.Errorf("%s ReviewsSinceCommit = 0, want > 0", v.Bot)
		}
	}
}

func TestDiffReviewArrived(t *testing.T) {
	prev := map[string]Snapshot{
		"o/r#1": {Repo: "o/r", Number: 1},
	}
	next := map[string]Snapshot{
		"o/r#1": {Repo: "o/r", Number: 1, Reviews: []Review{
			{Bot: BotCopilot, SubmittedAt: t0, Comments: 4},
		}},
	}
	events := Diff(prev, next)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %v", len(events), events)
	}
	arrived, ok := events[0].(ReviewArrived)
	if !ok || arrived.Bot != BotCopilot || arrived.Comments != 4 {
		t.Errorf("unexpected event: %+v", events[0])
	}
}

// Diff's contract: first-sight PRs always fire PROpened; suppressing the
// initial-load storm is the caller's job (the watcher's warm-up logic).
func TestDiffOpenedFiresEvenOnFirstLoad(t *testing.T) {
	events := Diff(map[string]Snapshot{}, map[string]Snapshot{
		"o/r#1": {Repo: "o/r", Number: 1, Title: "one"},
	})
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1: %v", len(events), events)
	}
	if _, ok := events[0].(PROpened); !ok {
		t.Errorf("event = %T, want PROpened", events[0])
	}
}

func TestDiffTransitions(t *testing.T) {
	prev := map[string]Snapshot{
		"o/r#1": {Repo: "o/r", Number: 1, HeadSHA: "aaa"},
		"o/r#2": {Repo: "o/r", Number: 2, HeadSHA: "bbb"},
	}
	next := map[string]Snapshot{
		"o/r#1": {Repo: "o/r", Number: 1, HeadSHA: "ccc"}, // pushed
		"o/r#3": {Repo: "o/r", Number: 3, Title: "three"}, // opened
	}
	events := Diff(prev, next)

	var got []string
	for _, ev := range events {
		got = append(got, ev.String())
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"o/r#1: new commit ccc", "o/r#2 closed or merged", "o/r#3 opened: three"} {
		if !strings.Contains(joined, want) {
			t.Errorf("events missing %q:\n%s", want, joined)
		}
	}
}

func TestDiffEventOrderIsDeterministic(t *testing.T) {
	next := map[string]Snapshot{}
	for _, n := range []int{9, 3, 7, 1} {
		next["o/r#"+string(rune('0'+n))] = Snapshot{Repo: "o/r", Number: n, Title: "t"}
	}
	first := Diff(map[string]Snapshot{}, next)
	for range 5 {
		again := Diff(map[string]Snapshot{}, next)
		if len(again) != len(first) {
			t.Fatal("event count changed between runs")
		}
		for i := range first {
			if first[i].String() != again[i].String() {
				t.Fatalf("event order not deterministic:\n%v\nvs\n%v", first, again)
			}
		}
	}
}

func TestReviewStalledString(t *testing.T) {
	e := ReviewStalled{Key: "o/r#1", Bot: BotCopilot, Waiting: 15 * time.Minute}
	if got, want := e.String(), "o/r#1: copilot requested 15m0s ago"; !strings.Contains(got, want) {
		t.Errorf("String() = %q, want it to contain %q", got, want)
	}
}

func TestLatestSubmittedAt(t *testing.T) {
	s := Snapshot{Repo: "o/r", Number: 1, Reviews: []Review{
		{Bot: BotCopilot, SubmittedAt: t0.Add(-time.Hour)},
		{Bot: BotCopilot, SubmittedAt: t0},
	}}
	if got := LatestSubmittedAt(s, BotCopilot); !got.Equal(t0) {
		t.Errorf("LatestSubmittedAt = %v, want %v", got, t0)
	}
	if got := LatestSubmittedAt(s, BotCodeRabbit); !got.IsZero() {
		t.Errorf("LatestSubmittedAt = %v, want zero for a bot with no reviews", got)
	}
}

func TestIdentifyBotSpellings(t *testing.T) {
	for _, login := range []string{"Copilot", "copilot-pull-request-reviewer", "copilot-pull-request-reviewer[bot]"} {
		if IdentifyBot(login) != BotCopilot {
			t.Errorf("IdentifyBot(%q) != copilot", login)
		}
	}
	if IdentifyBot("coderabbitai[bot]") != BotCodeRabbit {
		t.Error("coderabbitai[bot] not identified")
	}
	if IdentifyBot("some-human") != BotOther {
		t.Error("human misidentified as bot")
	}
}

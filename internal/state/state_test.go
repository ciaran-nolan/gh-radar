package state

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)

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
		row := Derive(s, map[Bot]time.Time{BotCopilot: tc.since}, t0, stallAfter)
		if got := row.Agents[0].Phase; got != tc.want {
			t.Errorf("%s: phase = %s, want %s", tc.name, got, tc.want)
		}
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
	if got := row.Agents[0].Phase; got != PhaseStalled {
		t.Errorf("phase = %s, want %s", got, PhaseStalled)
	}
}

func TestDeriveRunsCounting(t *testing.T) {
	s := Snapshot{
		Repo: "o/r", Number: 1,
		Reviews: []Review{
			{Bot: BotCopilot, SubmittedAt: t0.Add(-3 * time.Hour)},
			{Bot: BotCopilot, SubmittedAt: t0.Add(-2 * time.Hour)},
			{Bot: BotCopilot, SubmittedAt: t0.Add(-1 * time.Hour), Comments: 2},
			{Bot: BotCodeRabbit, SubmittedAt: t0.Add(-1 * time.Hour)},
			{Bot: BotOther, SubmittedAt: t0.Add(-1 * time.Hour)},
		},
	}
	row := Derive(s, nil, t0, 10*time.Minute)
	if got := row.Agents[0].Runs; got != 3 {
		t.Errorf("copilot runs = %d, want 3", got)
	}
	if got := row.Agents[1].Runs; got != 1 {
		t.Errorf("coderabbit runs = %d, want 1", got)
	}
}

func TestDeriveCommitRelativeFreshness(t *testing.T) {
	lastCommit := t0.Add(-1 * time.Hour)
	s := Snapshot{
		Repo: "o/r", Number: 1, LastCommitAt: lastCommit,
		Reviews: []Review{
			// Before the commit: addressed by it, not fresh.
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(-30 * time.Minute), Comments: 5},
			// After the commit: true fresh feedback.
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(10 * time.Minute), Comments: 2},
			{Bot: BotCopilot, SubmittedAt: lastCommit.Add(20 * time.Minute), Comments: 1},
		},
		Threads: []Thread{
			{Bot: BotCopilot, Resolved: false},
			{Bot: BotCopilot, Resolved: false},
			{Bot: BotCopilot, Resolved: true},
		},
	}
	v := Derive(s, nil, t0, 10*time.Minute).Agents[0]
	if v.ReviewsSinceCommit != 2 {
		t.Errorf("ReviewsSinceCommit = %d, want 2", v.ReviewsSinceCommit)
	}
	if v.NewSinceCommit != 3 {
		t.Errorf("NewSinceCommit = %d, want 3", v.NewSinceCommit)
	}
	if v.Unresolved != 2 {
		t.Errorf("Unresolved = %d, want 2", v.Unresolved)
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

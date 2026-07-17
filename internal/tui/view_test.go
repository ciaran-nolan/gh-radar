package tui

import (
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/ciaran-nolan/gh-radar/internal/state"
)

func TestTruncate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"fits untouched", "hello", 5, "hello"},
		{"cut gains ellipsis", "hello world", 8, "hello w…"},
		{"wide runes never overflow", "日本語テスト", 7, "日本語…"},
		{"wide rune exactly at boundary", "日本語", 6, "日本語"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncate(tc.in, tc.n)
			if got != tc.want {
				t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
			if w := lipgloss.Width(got); w > tc.n {
				t.Errorf("truncate(%q, %d) is %d cells wide, exceeds %d", tc.in, tc.n, w, tc.n)
			}
		})
	}
}

func TestPadAndPadLeft(t *testing.T) {
	if got := pad("ab", 5); got != "ab   " {
		t.Errorf("pad = %q", got)
	}
	if got := padLeft("ab", 5); got != "   ab" {
		t.Errorf("padLeft = %q", got)
	}
	// A two-cell rune counts once per cell, not once per rune.
	if got := pad("日", 3); lipgloss.Width(got) != 3 {
		t.Errorf("pad(日, 3) = %q (%d cells)", got, lipgloss.Width(got))
	}
	// Over-wide input is truncated, never returned wider than n.
	if got := pad("abcdef", 3); lipgloss.Width(got) != 3 {
		t.Errorf("pad(abcdef, 3) = %q (%d cells)", got, lipgloss.Width(got))
	}
}

// The bug this guards: fmt's %-*s pads by rune count, so CJK text used to
// shove every later column sideways. The whole segment must hold its
// display width regardless of content.
func TestFormatLeftHoldsWidthWithWideRunes(t *testing.T) {
	repoW, titleW := 8, 16
	want := 1 + repoW + len(colGap) + numWidth + len(colGap) + titleW
	for _, in := range [][3]string{
		{"repo", "#1", "plain title"},
		{"日本語", "#12", "タイトル"},
		{"ab", "#300", "mix 日本語 tail"},
	} {
		got := formatLeft(in[0], in[1], in[2], repoW, titleW)
		if w := lipgloss.Width(got); w != want {
			t.Errorf("formatLeft(%v) is %d cells, want %d", in, w, want)
		}
	}
}

func TestAgentCell(t *testing.T) {
	cases := []struct {
		name string
		v    state.AgentView
		want string
	}{
		{"working", state.AgentView{Phase: state.PhaseWorking}, "…working"},
		{"queued", state.AgentView{Phase: state.PhaseRequested}, "…queued"},
		{"stalled", state.AgentView{Phase: state.PhaseStalled}, "⚠stalled"},
		{"no runs", state.AgentView{Phase: state.PhaseIdle}, "–"},
		{
			"fresh feedback counts open threads",
			state.AgentView{NewSinceCommit: 2, Unresolved: 3, Runs: 1},
			"2 new · 3 open",
		},
		{
			"clean pass on latest commit",
			state.AgentView{ReviewsSinceCommit: 1, Runs: 1},
			"✓ clean",
		},
		{
			"re-reviewed, older threads still open",
			state.AgentView{ReviewsSinceCommit: 1, Unresolved: 2, Runs: 2},
			"✓0 new · 2 open",
		},
		{
			"open threads, no fresh review",
			state.AgentView{Unresolved: 4, Runs: 1},
			"4 open",
		},
		{
			"clean verdict predating HEAD",
			state.AgentView{Runs: 1},
			"clean (stale)",
		},
		{
			"quiet after addressed comments",
			state.AgentView{Runs: 1, Comments: 3},
			"idle",
		},
		{
			"working with open threads",
			state.AgentView{Phase: state.PhaseWorking, Unresolved: 1},
			"…working · 1 open",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := agentCell(tc.v)
			if got != tc.want {
				t.Errorf("agentCell(%+v) = %q, want %q", tc.v, got, tc.want)
			}
		})
	}
}

func TestClamp(t *testing.T) {
	if got := clamp(5, 0); got != 0 {
		t.Errorf("clamp with empty list = %d, want 0", got)
	}
	if got := clamp(-1, 3); got != 0 {
		t.Errorf("clamp below 0 = %d, want 0", got)
	}
	if got := clamp(9, 3); got != 2 {
		t.Errorf("clamp past end = %d, want 2", got)
	}
}

func TestShortRepo(t *testing.T) {
	if got := shortRepo("owner/name"); got != "name" {
		t.Errorf("shortRepo = %q", got)
	}
	if got := shortRepo("noslash"); got != "noslash" {
		t.Errorf("shortRepo without slash = %q", got)
	}
}

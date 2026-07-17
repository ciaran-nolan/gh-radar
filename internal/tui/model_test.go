package tui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/ciaran-nolan/gh-radar/internal/watch"
)

// testModel builds a model with a real (isolated) config file and a watcher
// that never talks to the network, so repo toggles run end to end.
func testModel(t *testing.T, repoNames []string) Model {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfgPath := filepath.Join(dir, "gh-radar", "config.yml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "repos:\n"
	for _, r := range repoNames {
		body += "  - " + r + "\n"
	}
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	for _, r := range repoNames {
		cfg.Repos = append(cfg.Repos, config.RepoConfig{Name: r, Enabled: true})
	}
	m := New(nil, watch.New(cfg, nil), cfg)
	m.width, m.height = 100, 10
	return m
}

func click(y int) tea.MouseClickMsg {
	return tea.MouseClickMsg{X: 1, Y: y, Button: tea.MouseLeft}
}

// Regression: clicking the "… N more below" hint must not toggle the first
// hidden repo — the hint is text, not a row.
func TestClickHintLineDoesNotToggle(t *testing.T) {
	m := testModel(t, []string{"o/a", "o/b", "o/c", "o/d", "o/e", "o/f", "o/g", "o/h"})
	m.screen = screenRepos
	visible := m.visibleRepoRows()
	if visible >= m.repoCount() {
		t.Fatalf("test needs the hint line: %d visible of %d", visible, m.repoCount())
	}

	nm, _ := m.Update(click(reposHeaderLines + visible))
	m = nm.(Model)
	for i, rc := range m.cfg.Repos {
		if !rc.Enabled {
			t.Errorf("repo %d (%s) was toggled by a click on the hint line", i, rc.Name)
		}
	}
}

// A click on a genuinely rendered row still toggles it.
func TestClickRenderedRepoRowToggles(t *testing.T) {
	m := testModel(t, []string{"o/a", "o/b", "o/c", "o/d", "o/e", "o/f", "o/g", "o/h"})
	m.screen = screenRepos

	nm, _ := m.Update(click(reposHeaderLines + 1))
	m = nm.(Model)
	if m.cfg.Repos[1].Enabled {
		t.Error("click on rendered row 1 did not toggle it")
	}
	if !m.cfg.Repos[0].Enabled {
		t.Error("row 0 changed too")
	}
}

func TestBoardClickMapsThroughScrollOffset(t *testing.T) {
	m := testModel(t, nil)
	m.rows = make([]state.Row, 20)
	for i := range m.rows {
		m.rows[i] = state.Row{Repo: "o/r", Number: i + 1}
	}
	m.boardOffset = 3

	nm, _ := m.Update(click(boardHeaderLines + 2))
	m = nm.(Model)
	if m.cursor != 5 {
		t.Errorf("cursor = %d, want 5 (offset 3 + row 2)", m.cursor)
	}
}

// Rows beyond the visible window aren't rendered, so clicking there must
// not select a hidden PR.
func TestBoardClickBelowWindowIgnored(t *testing.T) {
	m := testModel(t, nil)
	m.rows = make([]state.Row, 30)
	for i := range m.rows {
		m.rows[i] = state.Row{Repo: "o/r", Number: i + 1}
	}
	visible := m.visibleBoardRows()
	if visible >= len(m.rows) {
		t.Fatalf("test needs overflow: %d visible of %d", visible, len(m.rows))
	}

	nm, _ := m.Update(click(boardHeaderLines + visible))
	m = nm.(Model)
	if m.cursor != 0 {
		t.Errorf("cursor = %d, want 0 — click below the window must not select", m.cursor)
	}
}

func TestSyncBoardScrollFollowsCursor(t *testing.T) {
	m := testModel(t, nil)
	m.rows = make([]state.Row, 30)
	for i := range m.rows {
		m.rows[i] = state.Row{Repo: "o/r", Number: i + 1}
	}
	visible := m.visibleBoardRows()

	for range 15 {
		nm, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		m = nm.(Model)
	}
	if m.cursor != 15 {
		t.Fatalf("cursor = %d, want 15", m.cursor)
	}
	if m.boardOffset != 15-visible+1 {
		t.Errorf("boardOffset = %d, want %d so the cursor stays visible", m.boardOffset, 15-visible+1)
	}

	// Scrolling back up past the window pulls the offset along.
	for range 15 {
		nm, _ := m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
		m = nm.(Model)
	}
	if m.boardOffset != 0 {
		t.Errorf("boardOffset = %d after returning to top, want 0", m.boardOffset)
	}
}

// Only discovery outcomes may clear the discovering flag; an unrelated
// status line arriving mid-discovery must not re-arm a duplicate fetch.
func TestStatusMsgKeepsDiscovering(t *testing.T) {
	m := testModel(t, nil)
	m.discovering = true

	nm, _ := m.Update(statusMsg("opened https://example.com"))
	m = nm.(Model)
	if !m.discovering {
		t.Error("unrelated statusMsg cleared the discovering flag")
	}

	nm, _ = m.Update(discoverFailedMsg{errors.New("boom")})
	m = nm.(Model)
	if m.discovering {
		t.Error("discoverFailedMsg did not clear the discovering flag")
	}
}

func TestFilterKnown(t *testing.T) {
	m := testModel(t, []string{"o/a", "o/b"})
	got := m.filterKnown([]string{"o/b", "o/c", "o/d"})
	if len(got) != 2 || got[0] != "o/c" || got[1] != "o/d" {
		t.Errorf("filterKnown = %v, want [o/c o/d]", got)
	}
}

// A stale spinner tick from an earlier refresh must not fork a second loop.
func TestStaleSpinnerTickDies(t *testing.T) {
	m := testModel(t, nil)
	m.refreshing = true
	m.spinnerGen = 2

	nm, cmd := m.Update(spinnerTickMsg{gen: 1})
	m = nm.(Model)
	if cmd != nil {
		t.Error("stale-generation tick re-armed the spinner")
	}
	if m.spinnerFrame != 0 {
		t.Error("stale tick advanced the frame")
	}

	nm, cmd = m.Update(spinnerTickMsg{gen: 2})
	m = nm.(Model)
	if cmd == nil {
		t.Error("current-generation tick did not re-arm the spinner")
	}
	if m.spinnerFrame != 1 {
		t.Errorf("spinnerFrame = %d, want 1", m.spinnerFrame)
	}
}

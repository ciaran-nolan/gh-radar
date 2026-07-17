// Package tui renders the radar board with Bubble Tea v2. Keyboard-first;
// mouse clicks are an enhancement, never the only path to an action.
package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/cli/browser"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/ciaran-nolan/gh-radar/internal/watch"
)

// screen identifies which page the UI is showing.
type screen int

// Screens.
const (
	screenBoard screen = iota
	screenRepos
)

// Lines above the first row on each screen; used to map clicks to rows.
const (
	boardHeaderLines = 3 // app header, column names, separator
	reposHeaderLines = 2 // header, separator
)

// maxLogLines shown in the footer event log.
const maxLogLines = 5

// Layout fallbacks and bounds.
const (
	defaultWidth    = 100 // before the first WindowSizeMsg
	defaultHeight   = 30
	minRepoWidth    = 8
	maxRepoWidth    = 24
	spinnerInterval = 120 * time.Millisecond
)

// ghClient is the slice of GitHub access the UI needs, defined here so tests
// can substitute a fake. Every call is bounded by the client's own timeout.
type ghClient interface {
	ListVisibleRepos(ctx context.Context) ([]string, error)
	RequestCopilotReview(ctx context.Context, prNodeID string) error
}

type statusMsg string

// discoveredMsg carries repos the token can see that aren't in the config.
type discoveredMsg struct{ names []string }

// discoverFailedMsg reports a repo-discovery failure. It is deliberately
// distinct from statusMsg: only discovery outcomes may clear the
// discovering flag, so an unrelated status line can't re-arm a duplicate
// fetch.
type discoverFailedMsg struct{ err error }

// spinnerTickMsg advances the refresh spinner while a re-fetch is running.
// gen identifies the spinner generation that scheduled the tick, so a stale
// tick left over from a previous refresh can't fork a second loop.
type spinnerTickMsg struct{ gen int }

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Model is the Bubble Tea model for the radar board. Per Bubble Tea's
// value-model idiom, Update works on a copy; the few mutating helpers take
// pointer receivers but are only ever called on that local copy.
type Model struct {
	rows        []state.Row
	cursor      int
	boardOffset int // scroll offset for the board screen
	width       int
	height      int

	screen     screen
	repoCursor int
	repoOffset int // scroll offset for the repos screen

	discovered    []string // visible repos not (yet) in the config
	discovering   bool
	discoveryDone bool

	cfg     config.Config
	gh      ghClient
	watcher *watch.Watcher

	lastUpdated time.Time // most recent board re-fetch

	refreshing   bool // a re-fetch is in flight; spinner shows while true
	spinnerFrame int
	spinnerGen   int // incremented each time the spinner loop (re)starts

	logs    []string
	started bool

	rateLimit state.RateLimit // latest GraphQL budget, shown in the footer
	rlPaused  bool            // fetches suspended until rateLimit.ResetAt
}

// New builds a Model from the GitHub client, watcher, and config.
func New(gh ghClient, watcher *watch.Watcher, cfg config.Config) Model {
	return Model{gh: gh, watcher: watcher, cfg: cfg}
}

func (m Model) Init() tea.Cmd { return nil }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.syncBoardScroll()
		m.syncRepoScroll()
		return m, nil

	case watch.SnapshotMsg:
		m.rows = msg.Rows
		m.started = true
		m.refreshing = false
		m.lastUpdated = time.Now()
		if m.cursor >= len(m.rows) {
			m.cursor = max(0, len(m.rows)-1)
		}
		m.syncBoardScroll()
		return m, nil

	case watch.RefreshingMsg:
		if m.refreshing {
			return m, nil // spinner loop already running
		}
		m.refreshing = true
		m.spinnerGen++
		return m, spinTick(m.spinnerGen)

	case spinnerTickMsg:
		if !m.refreshing || msg.gen != m.spinnerGen {
			return m, nil // stale tick, or the fetch finished; let the loop die
		}
		m.spinnerFrame++
		return m, spinTick(m.spinnerGen)

	case watch.EventMsg:
		m.pushLog(msg.Event.String())
		return m, nil

	case watch.ErrMsg:
		m.pushLog("error: " + msg.Err.Error())
		return m, nil

	case watch.RateLimitMsg:
		m.rateLimit = msg.RateLimit
		m.rlPaused = msg.Paused
		return m, nil

	case statusMsg:
		m.pushLog(string(msg))
		return m, nil

	case discoverFailedMsg:
		m.pushLog("repo discovery failed: " + msg.err.Error())
		m.discovering = false
		return m, nil

	case discoveredMsg:
		m.discovering = false
		m.discoveryDone = true
		m.discovered = m.filterKnown(msg.names)
		return m, nil

	case tea.KeyPressMsg:
		if m.screen == screenRepos {
			return m.updateRepos(msg)
		}
		return m.updateBoard(msg)

	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		if m.screen == screenRepos {
			// Only rows actually rendered are clickable — the "… N more
			// below" hint line must not act on a hidden repo.
			if idx := m.repoOffset + msg.Y - reposHeaderLines; idx >= m.repoOffset &&
				idx < min(m.repoOffset+m.visibleRepoRows(), m.repoCount()) {
				m.repoCursor = idx
				m.toggleRepo()
				m.syncRepoScroll()
			}
		} else if idx := m.boardOffset + msg.Y - boardHeaderLines; idx >= m.boardOffset &&
			idx < min(m.boardOffset+m.visibleBoardRows(), len(m.rows)) {
			m.cursor = idx
		}
		return m, nil

	case tea.MouseWheelMsg:
		delta := 0
		switch msg.Button {
		case tea.MouseWheelUp:
			delta = -1
		case tea.MouseWheelDown:
			delta = 1
		}
		if m.screen == screenRepos {
			m.repoCursor = clamp(m.repoCursor+delta, m.repoCount())
			m.syncRepoScroll()
		} else {
			m.cursor = clamp(m.cursor+delta, len(m.rows))
			m.syncBoardScroll()
		}
		return m, nil
	}
	return m, nil
}

func (m Model) updateBoard(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.cursor = clamp(m.cursor+1, len(m.rows))
		m.syncBoardScroll()
	case "k", "up":
		m.cursor = clamp(m.cursor-1, len(m.rows))
		m.syncBoardScroll()
	case "enter", "o":
		return m, m.openSelected()
	case "c":
		return m, m.requestCopilot()
	case "r":
		m.watcher.ForceRefresh()
	case "x":
		m.logs = nil
	case "R":
		m.screen = screenRepos
		if !m.discoveryDone && !m.discovering {
			m.discovering = true
			return m, m.fetchVisibleRepos()
		}
	}
	return m, nil
}

func (m Model) updateRepos(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.repoCursor = clamp(m.repoCursor+1, m.repoCount())
	case "k", "up":
		m.repoCursor = clamp(m.repoCursor-1, m.repoCount())
	case "space", "enter":
		m.toggleRepo()
	case "R", "esc":
		m.screen = screenBoard
	}
	m.syncRepoScroll()
	return m, nil
}

// syncBoardScroll keeps the board cursor inside the visible window. Update
// owns the offset so mouse-click row math always agrees with what the view
// rendered.
func (m *Model) syncBoardScroll() {
	visible := m.visibleBoardRows()
	if m.cursor < m.boardOffset {
		m.boardOffset = m.cursor
	}
	if m.cursor >= m.boardOffset+visible {
		m.boardOffset = m.cursor - visible + 1
	}
	m.boardOffset = min(max(m.boardOffset, 0), max(len(m.rows)-visible, 0))
}

// syncRepoScroll keeps the repos-screen cursor inside the visible window.
func (m *Model) syncRepoScroll() {
	visible := m.visibleRepoRows()
	if m.repoCursor < m.repoOffset {
		m.repoOffset = m.repoCursor
	}
	if m.repoCursor >= m.repoOffset+visible {
		m.repoOffset = m.repoCursor - visible + 1
	}
	m.repoOffset = min(max(m.repoOffset, 0), max(m.repoCount()-visible, 0))
}

// repoCount is the combined length of the repos screen: configured repos
// first, then discovered-but-untracked ones.
func (m Model) repoCount() int { return len(m.cfg.Repos) + len(m.discovered) }

func (m Model) fetchVisibleRepos() tea.Cmd {
	gh := m.gh
	return func() tea.Msg {
		names, err := gh.ListVisibleRepos(context.Background())
		if err != nil {
			return discoverFailedMsg{err}
		}
		return discoveredMsg{names: names}
	}
}

// filterKnown drops discovered repos that are already configured.
func (m Model) filterKnown(names []string) []string {
	known := map[string]struct{}{}
	for _, rc := range m.cfg.Repos {
		known[rc.Name] = struct{}{}
	}
	var out []string
	for _, n := range names {
		if _, ok := known[n]; !ok {
			out = append(out, n)
		}
	}
	return out
}

// toggleRepo acts on the repo under the cursor: configured repos flip their
// enabled flag; discovered repos get added to the config, switched on. Both
// persist to the config file and repoint the watcher.
func (m *Model) toggleRepo() {
	if m.repoCursor >= m.repoCount() {
		return
	}
	if di := m.repoCursor - len(m.cfg.Repos); di >= 0 {
		name := m.discovered[di]
		if err := config.AddRepo(name); err != nil {
			m.pushLog("config write failed: " + err.Error())
			return
		}
		m.cfg.Repos = append(m.cfg.Repos, config.RepoConfig{Name: name, Enabled: true})
		m.discovered = append(m.discovered[:di], m.discovered[di+1:]...)
		m.repoCursor = len(m.cfg.Repos) - 1 // follow the repo to its new row
		m.pushLog(name + " added to config and switched on")
		m.watcher.UpdateRepos(m.cfg.EnabledRepos())
		return
	}

	rc := &m.cfg.Repos[m.repoCursor]
	rc.Enabled = !rc.Enabled
	if err := config.SetRepoEnabled(rc.Name, rc.Enabled); err != nil {
		rc.Enabled = !rc.Enabled // config file is the source of truth
		m.pushLog("config write failed: " + err.Error())
		return
	}
	onOff := "off"
	if rc.Enabled {
		onOff = "on"
	}
	m.pushLog(fmt.Sprintf("%s switched %s (saved to config)", rc.Name, onOff))
	m.watcher.UpdateRepos(m.cfg.EnabledRepos())
}

func (m Model) openSelected() tea.Cmd {
	if m.cursor >= len(m.rows) {
		return nil
	}
	url := m.rows[m.cursor].URL
	return func() tea.Msg {
		if err := browser.OpenURL(url); err != nil {
			return statusMsg("open failed: " + err.Error())
		}
		return statusMsg("opened " + url)
	}
}

func (m Model) requestCopilot() tea.Cmd {
	if m.cursor >= len(m.rows) {
		return nil
	}
	row := m.rows[m.cursor]
	gh, watcher := m.gh, m.watcher
	return func() tea.Msg {
		if err := gh.RequestCopilotReview(context.Background(), row.NodeID); err != nil {
			return statusMsg(fmt.Sprintf("%s#%d: copilot request failed: %v", row.Repo, row.Number, err))
		}
		watcher.ForceRefresh()
		return statusMsg(fmt.Sprintf("%s#%d: copilot review requested", row.Repo, row.Number))
	}
}

func (m *Model) pushLog(line string) {
	stamp := time.Now().Format("15:04:05")
	m.logs = append(m.logs, stamp+"  "+line)
	if len(m.logs) > maxLogLines {
		m.logs = m.logs[len(m.logs)-maxLogLines:]
	}
}

func clamp(v, n int) int {
	if n == 0 {
		return 0
	}
	return min(max(v, 0), n-1)
}

func spinTick(gen int) tea.Cmd {
	return tea.Tick(spinnerInterval, func(time.Time) tea.Msg {
		return spinnerTickMsg{gen}
	})
}

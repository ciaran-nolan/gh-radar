// Package tui renders the radar board with Bubble Tea v2. Keyboard-first;
// mouse clicks are an enhancement, never the only path to an action.
package tui

import (
	"fmt"
	"os/exec"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/ghapi"
	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/ciaran-nolan/gh-radar/internal/watch"
)

// Screens.
const (
	screenBoard = iota
	screenRepos
)

// Lines above the first row on each screen; used to map clicks to rows.
const (
	boardHeaderLines = 3 // app header, column names, separator
	reposHeaderLines = 2 // header, separator
)

// maxLogLines shown in the footer event log.
const maxLogLines = 4

type statusMsg string

type Model struct {
	rows   []state.Row
	cursor int
	width  int
	height int

	screen     int
	repoCursor int

	cfg     config.Config
	gh      *ghapi.Client
	watcher *watch.Watcher

	lastChecked time.Time // most recent heartbeat
	lastUpdated time.Time // most recent board re-fetch

	logs    []string
	started bool
}

func New(gh *ghapi.Client, watcher *watch.Watcher, cfg config.Config) Model {
	return Model{gh: gh, watcher: watcher, cfg: cfg}
}

func (m Model) Init() tea.Cmd { return nil }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case watch.SnapshotMsg:
		m.rows = msg.Rows
		m.started = true
		m.lastUpdated = time.Now()
		if m.cursor >= len(m.rows) {
			m.cursor = max(0, len(m.rows)-1)
		}
		return m, nil

	case watch.CheckedMsg:
		m.lastChecked = msg.At
		return m, nil

	case watch.EventMsg:
		m.pushLog(msg.Event.String())
		return m, nil

	case watch.ErrMsg:
		m.pushLog("error: " + msg.Err.Error())
		return m, nil

	case statusMsg:
		m.pushLog(string(msg))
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
			if idx := msg.Y - reposHeaderLines; idx >= 0 && idx < len(m.cfg.Repos) {
				m.repoCursor = idx
				m.toggleRepo()
			}
		} else if idx := msg.Y - boardHeaderLines; idx >= 0 && idx < len(m.rows) {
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
			m.repoCursor = clamp(m.repoCursor+delta, len(m.cfg.Repos))
		} else {
			m.cursor = clamp(m.cursor+delta, len(m.rows))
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
	case "k", "up":
		m.cursor = clamp(m.cursor-1, len(m.rows))
	case "enter", "o":
		return m, m.openSelected()
	case "c":
		return m, m.requestCopilot()
	case "r":
		m.pushLog("refresh requested…")
		m.watcher.ForceRefresh()
	case "R":
		m.screen = screenRepos
	}
	return m, nil
}

func (m Model) updateRepos(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		m.repoCursor = clamp(m.repoCursor+1, len(m.cfg.Repos))
	case "k", "up":
		m.repoCursor = clamp(m.repoCursor-1, len(m.cfg.Repos))
	case "space", "enter":
		m.toggleRepo()
	case "R", "esc":
		m.screen = screenBoard
	}
	return m, nil
}

// toggleRepo flips the repo under the cursor, persists it to the config
// file, and points the watcher at the new set.
func (m *Model) toggleRepo() {
	if m.repoCursor >= len(m.cfg.Repos) {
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
		if err := exec.Command("open", url).Start(); err != nil {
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
		if err := gh.RequestCopilotReview(row.NodeID); err != nil {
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

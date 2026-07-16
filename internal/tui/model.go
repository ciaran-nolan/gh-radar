// Package tui renders the radar board with Bubble Tea v2. Keyboard-first;
// mouse clicks are an enhancement, never the only path to an action.
package tui

import (
	"fmt"
	"os/exec"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ciaran-nolan/gh-radar/internal/ghapi"
	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/ciaran-nolan/gh-radar/internal/watch"
)

// headerLines is how many lines sit above the first PR row; used to map
// mouse clicks to rows.
const headerLines = 2

// maxLogLines shown in the footer event log.
const maxLogLines = 4

type statusMsg string

type Model struct {
	rows   []state.Row
	cursor int
	width  int
	height int

	acks    *state.AckStore
	gh      *ghapi.Client
	watcher *watch.Watcher
	// Premium requests one Copilot review costs; drives the spend counter.
	copilotReqPerReview int

	logs    []string
	started bool
}

func New(gh *ghapi.Client, watcher *watch.Watcher, acks *state.AckStore, copilotReqPerReview int) Model {
	return Model{gh: gh, watcher: watcher, acks: acks, copilotReqPerReview: copilotReqPerReview}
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
		if m.cursor >= len(m.rows) {
			m.cursor = max(0, len(m.rows)-1)
		}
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
		switch msg.String() {
		case "q", "ctrl+c":
			_ = m.acks.Save()
			return m, tea.Quit
		case "j", "down":
			return m.moveCursor(1), nil
		case "k", "up":
			return m.moveCursor(-1), nil
		case "enter", "o":
			return m, m.openSelected()
		case "c":
			return m, m.requestCopilot()
		case "r":
			m.watcher.ForceRefresh()
			return m, nil
		}
		return m, nil

	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			if idx := msg.Y - headerLines; idx >= 0 && idx < len(m.rows) {
				m.cursor = idx
				m.ack()
			}
		}
		return m, nil

	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			return m.moveCursor(-1), nil
		case tea.MouseWheelDown:
			return m.moveCursor(1), nil
		}
		return m, nil
	}
	return m, nil
}

func (m Model) moveCursor(delta int) Model {
	if len(m.rows) == 0 {
		return m
	}
	m.cursor = min(max(m.cursor+delta, 0), len(m.rows)-1)
	// Landing on a row counts as viewing it: fresh activity is acknowledged.
	m.ack()
	return m
}

func (m *Model) ack() {
	if m.cursor < len(m.rows) {
		row := m.rows[m.cursor]
		m.acks.Mark(fmt.Sprintf("%s#%d", row.Repo, row.Number))
		_ = m.acks.Save()
	}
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

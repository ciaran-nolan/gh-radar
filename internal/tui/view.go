package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/ciaran-nolan/gh-radar/internal/state"
)

var (
	titleStyle    = lipgloss.NewStyle().Bold(true)
	dimStyle      = lipgloss.NewStyle().Faint(true)
	selectedStyle = lipgloss.NewStyle().Reverse(true)

	phaseStyles = map[state.Phase]lipgloss.Style{
		state.PhaseIdle:        lipgloss.NewStyle().Faint(true),
		state.PhaseRequested:   lipgloss.NewStyle().Foreground(lipgloss.Blue),
		state.PhaseWorking:     lipgloss.NewStyle().Foreground(lipgloss.Blue).Bold(true),
		state.PhaseStalled:     lipgloss.NewStyle().Foreground(lipgloss.Red).Bold(true),
		state.PhaseOutstanding: lipgloss.NewStyle().Foreground(lipgloss.Yellow),
		state.PhaseAddressed:   lipgloss.NewStyle().Foreground(lipgloss.Cyan),
		state.PhaseClean:       lipgloss.NewStyle().Foreground(lipgloss.Green),
	}
	freshStyle = lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true)
)

func (m Model) View() tea.View {
	var b strings.Builder

	header := titleStyle.Render(" gh-radar ")
	if m.started {
		header += dimStyle.Render(fmt.Sprintf(" %d open PRs", len(m.rows)))
		if runs := m.copilotRuns(); runs > 0 {
			header += dimStyle.Render(fmt.Sprintf(" · copilot spend: %d reviews ≈ %d premium req",
				runs, runs*m.copilotReqPerReview))
		}
	} else {
		header += dimStyle.Render(" loading…")
	}
	b.WriteString(header + "\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", max(m.width, 20))) + "\n")

	for i, row := range m.rows {
		b.WriteString(m.renderRow(i, row) + "\n")
	}

	if len(m.logs) > 0 {
		b.WriteString(dimStyle.Render(strings.Repeat("─", max(m.width, 20))) + "\n")
		for _, line := range m.logs {
			b.WriteString(dimStyle.Render(" "+line) + "\n")
		}
	}
	b.WriteString(dimStyle.Render(" q quit · j/k move · enter open · c request copilot · r refresh"))

	v := tea.NewView(b.String())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "gh-radar"
	return v
}

func (m Model) renderRow(i int, row state.Row) string {
	key := fmt.Sprintf("%s#%d", row.Repo, row.Number)

	left := fmt.Sprintf(" %-38s", truncate(fmt.Sprintf("%s  %s", key, row.Title), 38))
	if row.IsDraft {
		left = dimStyle.Render(left)
	}

	var cells []string
	for _, agent := range row.Agents {
		cells = append(cells, m.renderAgent(key, agent))
	}
	line := left + "  " + strings.Join(cells, "  ")

	if i == m.cursor {
		return selectedStyle.Render(line)
	}
	return line
}

// renderAgent shows one agent's phase, e.g. "copilot ●3 fresh ↻".
func (m Model) renderAgent(key string, v state.AgentView) string {
	style, ok := phaseStyles[v.Phase]
	if !ok {
		style = dimStyle
	}

	label := fmt.Sprintf("%s %s", v.Bot, phaseGlyph(v))
	// Spend visibility: each Copilot run costs premium requests, so show
	// how many rounds this PR has consumed.
	if v.Bot == state.BotCopilot && v.Runs > 0 {
		label += fmt.Sprintf(" ×%d", v.Runs)
	}
	if m.acks.Fresh(key, v) {
		label += " fresh"
		style = freshStyle
	}
	if v.CommitSinceReview {
		// A commit landed after this agent's last look.
		label += " ↻"
	}
	return style.Render(label)
}

func phaseGlyph(v state.AgentView) string {
	switch v.Phase {
	case state.PhaseIdle:
		return "–"
	case state.PhaseRequested:
		return "…queued"
	case state.PhaseWorking:
		return "…working"
	case state.PhaseStalled:
		return "⚠stalled"
	case state.PhaseOutstanding:
		return fmt.Sprintf("●%d open", v.Unresolved)
	case state.PhaseAddressed:
		return "✓addressed"
	case state.PhaseClean:
		return "✓clean"
	}
	return "?"
}

func (m Model) copilotRuns() int {
	total := 0
	for _, row := range m.rows {
		for _, a := range row.Agents {
			if a.Bot == state.BotCopilot {
				total += a.Runs
			}
		}
	}
	return total
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

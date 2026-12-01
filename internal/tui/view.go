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

	freshStyle    = lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true)
	openStyle     = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	progressStyle = lipgloss.NewStyle().Foreground(lipgloss.Blue).Bold(true)
	stalledStyle  = lipgloss.NewStyle().Foreground(lipgloss.Red).Bold(true)
	cleanStyle    = lipgloss.NewStyle().Foreground(lipgloss.Green)
	// A clean verdict that predates HEAD: same green, muted, no ✓.
	staleCleanStyle = lipgloss.NewStyle().Foreground(lipgloss.Green).Faint(true)
)

// Column widths. Repo and title flex with the window; the rest are fixed.
const (
	numWidth   = 5
	agentWidth = 19
	colGap     = "  "
	minTitleW  = 16
)

func (m Model) View() tea.View {
	width := m.width
	if width <= 0 {
		width = defaultWidth
	}

	var body string
	if m.screen == screenRepos {
		body = m.reposView(width)
	} else {
		body = m.boardView(width)
	}

	v := tea.NewView(body)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "gh-radar"
	return v
}

func (m Model) boardView(width int) string {
	var b strings.Builder
	repoW, titleW := m.flexWidths(width)

	// App header: name plus a rolling 24h Copilot spend, since each review
	// costs premium requests.
	header := titleStyle.Render(" gh-radar ")
	if !m.started && !m.polling.Paused && !m.polling.ManualOnly {
		header += dimStyle.Render(" loading…")
	} else if runs := m.copilotRuns(); runs > 0 {
		header += dimStyle.Render(fmt.Sprintf("copilot spend (24hr): %d reviews ≈ %d req",
			runs, runs*m.cfg.CopilotReqPerReview))
	}
	b.WriteString(header + "\n")

	// Column headers + separator.
	b.WriteString(dimStyle.Render(m.formatLine(
		"REPO", "#", "TITLE", "COPILOT", "CODERABBIT", repoW, titleW)) + "\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", width)) + "\n")

	// Rows scroll to fit the window: render only the visible slice, keeping
	// the click-to-row math in Update valid.
	visible := m.visibleBoardRows()
	end := min(m.boardOffset+visible, len(m.rows))
	for i := m.boardOffset; i < end; i++ {
		b.WriteString(m.renderRow(i, m.rows[i], repoW, titleW) + "\n")
	}
	if hidden := len(m.rows) - end; hidden > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf(" … %d more below (j/k to scroll)", hidden)) + "\n")
	}

	// Status line above the legend: PR count with the last-updated time.
	status := fmt.Sprintf(" %d open PRs", len(m.rows))
	if !m.lastUpdated.IsZero() {
		status += " · updated " + m.lastUpdated.Format("15:04:05")
	}
	status += m.rateLimitStatus()
	b.WriteString(m.footer(width, status,
		" q quit · j/k move · enter open · c copilot · r refresh · x clear · R repos"))
	return b.String()
}

// reposView lists configured repos (toggleable) followed by every other repo
// the token can see (selectable to add). Scrolls to fit the window.
func (m Model) reposView(width int) string {
	var b strings.Builder
	subtitle := " toggles are saved to the config file"
	if m.discovering {
		subtitle = " discovering visible repos…"
	}
	b.WriteString(titleStyle.Render(" gh-radar repos ") + dimStyle.Render(subtitle) + "\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", width)) + "\n")

	total := m.repoCount()
	visible := m.visibleRepoRows()
	offset := m.repoOffset

	for i := offset; i < min(offset+visible, total); i++ {
		var line string
		if i < len(m.cfg.Repos) {
			rc := m.cfg.Repos[i]
			mark := "[ ]"
			if rc.Enabled {
				mark = "[x]"
			}
			line = fmt.Sprintf(" %s %s", mark, rc.Name)
			if i == m.repoCursor {
				line = selectedStyle.Render(line)
			} else if !rc.Enabled {
				line = dimStyle.Render(line)
			}
		} else {
			name := m.discovered[i-len(m.cfg.Repos)]
			line = fmt.Sprintf(" [ ] %s · not tracked", name)
			if i == m.repoCursor {
				line = selectedStyle.Render(line)
			} else {
				line = dimStyle.Render(line)
			}
		}
		b.WriteString(line + "\n")
	}
	if hidden := total - min(offset+visible, total); hidden > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf(" … %d more below", hidden)) + "\n")
	}

	b.WriteString(m.footer(width, "",
		" space/enter toggle or add · j/k move · R back to board · q quit"))
	return b.String()
}

// visibleRepoRows is how many list rows fit between header and footer.
func (m Model) visibleRepoRows() int {
	height := m.height
	if height <= 0 {
		height = defaultHeight
	}
	footer := 1 /*divider*/ + len(m.logs) + 1 /*legend*/
	if m.refreshing {
		footer++ // spinner line
	}
	return max(height-reposHeaderLines-footer-2, 3) // -2: overflow hint + slack
}

// visibleBoardRows is how many PR rows fit between header and footer.
func (m Model) visibleBoardRows() int {
	height := m.height
	if height <= 0 {
		height = defaultHeight
	}
	footer := 1 /*divider*/ + len(m.logs) + 1 /*status*/ + 1 /*legend*/
	if m.refreshing {
		footer++ // spinner line
	}
	return max(height-boardHeaderLines-footer-1, 3) // -1: overflow hint
}

// footer renders the shared bottom: a divider, the event log, an optional
// status line, the key legend, and — underneath the legend — the refresh
// spinner while a re-fetch is running.
func (m Model) footer(width int, status, help string) string {
	var b strings.Builder
	b.WriteString(dimStyle.Render(strings.Repeat("─", width)) + "\n")
	for _, line := range m.logs {
		b.WriteString(dimStyle.Render(" "+line) + "\n")
	}
	if status != "" {
		b.WriteString(dimStyle.Render(status) + "\n")
	}
	b.WriteString(dimStyle.Render(help))
	if m.refreshing {
		b.WriteString("\n" + progressStyle.Render(
			" "+spinnerFrames[m.spinnerFrame%len(spinnerFrames)]+" refreshing"))
	}
	return b.String()
}

// flexWidths sizes the repo and title columns to the window.
func (m Model) flexWidths(width int) (repoW, titleW int) {
	repoW = minRepoWidth
	for _, row := range m.rows {
		if w := lipgloss.Width(shortRepo(row.Repo)); w > repoW {
			repoW = w
		}
	}
	repoW = min(repoW, maxRepoWidth)
	fixed := repoW + numWidth + 2*agentWidth + 4*len(colGap) + 1
	titleW = max(width-fixed, minTitleW)
	return repoW, titleW
}

// formatLeft renders the repo / number / title segment at fixed widths.
// Padding is display-width aware (pad/padLeft), so wide runes in a repo
// name or title can't shove the agent columns sideways.
func formatLeft(repo, num, title string, repoW, titleW int) string {
	return " " + pad(repo, repoW) + colGap +
		padLeft(num, numWidth) + colGap +
		pad(title, titleW)
}

func (m Model) formatLine(repo, num, title, cop, cr string, repoW, titleW int) string {
	return formatLeft(repo, num, title, repoW, titleW) +
		colGap + pad(cop, agentWidth) +
		colGap + pad(cr, agentWidth)
}

func (m Model) renderRow(i int, row state.Row, repoW, titleW int) string {
	copCell, copStyle := agentCell(agentFor(row, state.BotCopilot))
	crCell, crStyle := agentCell(agentFor(row, state.BotCodeRabbit))

	title := row.Title
	if row.IsDraft {
		title = "[draft] " + title
	}
	repo, num := shortRepo(row.Repo), fmt.Sprintf("#%d", row.Number)

	// Selected rows render plain text under reverse video, so per-cell
	// colours don't fight the highlight.
	if i == m.cursor {
		return selectedStyle.Render(m.formatLine(repo, num, title, copCell, crCell, repoW, titleW))
	}

	left := formatLeft(repo, num, title, repoW, titleW)
	if row.IsDraft {
		left = dimStyle.Render(left)
	}
	return left +
		colGap + copStyle.Render(pad(copCell, agentWidth)) +
		colGap + crStyle.Render(pad(crCell, agentWidth))
}

func agentFor(row state.Row, bot state.Bot) state.AgentView {
	for _, a := range row.Agents {
		if a.Bot == bot {
			return a
		}
	}
	return state.AgentView{Bot: bot}
}

// agentCell renders one agent's story: any new reviews since the last
// commit (and how many comments), plus total unresolved threads.
func agentCell(v state.AgentView) (string, lipgloss.Style) {
	switch v.Phase {
	case state.PhaseWorking:
		return withOpen("…working", v.Unresolved), progressStyle
	case state.PhaseRequested:
		return withOpen("…queued", v.Unresolved), progressStyle
	case state.PhaseStalled:
		return withOpen("⚠stalled", v.Unresolved), stalledStyle
	}
	if v.Runs == 0 {
		return "–", dimStyle
	}

	switch {
	case v.NewSinceCommit > 0:
		// Fresh feedback: reviewed since the last commit, with comments.
		return withOpen(fmt.Sprintf("%d new", v.NewSinceCommit), v.Unresolved), freshStyle
	case v.ReviewsSinceCommit > 0 && v.Unresolved == 0:
		// Explicit clean pass: it reviewed the latest commit and had
		// nothing to say.
		return "✓ clean", cleanStyle
	case v.ReviewsSinceCommit > 0:
		// Re-reviewed the latest commit, no new comments, older threads open.
		return withOpen("✓0 new", v.Unresolved), openStyle
	case v.Unresolved > 0:
		// Not re-reviewed since the last commit, but threads remain open —
		// the actionable fact is the open count, not the missing re-review.
		return fmt.Sprintf("%d open", v.Unresolved), openStyle
	case v.Comments == 0:
		// Its last review was a clean pass, but a commit has landed since —
		// the all-clear stands but predates HEAD. No ✓: that mark is
		// reserved for "reviewed your current commit".
		return "clean (stale)", staleCleanStyle
	default:
		// Reviewed an earlier commit that had comments (since resolved),
		// and hasn't re-reviewed the latest push. Quiet — just idle.
		return "idle", dimStyle
	}
}

func withOpen(label string, unresolved int) string {
	if unresolved == 0 {
		return label
	}
	return fmt.Sprintf("%s · %d open", label, unresolved)
}

func shortRepo(full string) string {
	if _, name, ok := strings.Cut(full, "/"); ok {
		return name
	}
	return full
}

// rateLimitStatus reports the budget and whether the board will poll again.
func (m Model) rateLimitStatus() string {
	if !m.polling.RateLimit.Known() {
		return ""
	}
	limit := m.polling.RateLimit
	status := fmt.Sprintf(" · api %d/%d", limit.Remaining, limit.Limit)
	switch {
	case m.polling.Paused:
		return status + " · preserving budget until " + limit.ResetAt.Local().Format("15:04")
	case m.polling.ManualOnly:
		return status + " · manual refresh only (r)"
	default:
		return status + " · poll " + m.polling.Interval.String()
	}
}

// copilotRuns totals Copilot reviews across the board in the last 24 hours.
// It counts open watched PRs only, so it is a floor on real billing spend
// (reviews on since-merged PRs aren't included), but it tracks the day's
// activity you can still see.
func (m Model) copilotRuns() int {
	total := 0
	for _, row := range m.rows {
		for _, a := range row.Agents {
			if a.Bot == state.BotCopilot {
				total += a.RunsLast24h
			}
		}
	}
	return total
}

// pad right-pads s with spaces to n display columns, or truncates if it is
// already wider. Widths are measured in terminal cells, so wide runes (CJK,
// emoji) stay aligned.
func pad(s string, n int) string {
	if w := lipgloss.Width(s); w < n {
		return s + strings.Repeat(" ", n-w)
	}
	return truncate(s, n)
}

// padLeft left-pads s with spaces to n display columns, or truncates if it
// is already wider — pad's right-aligned sibling.
func padLeft(s string, n int) string {
	if w := lipgloss.Width(s); w < n {
		return strings.Repeat(" ", n-w) + s
	}
	return truncate(s, n)
}

// truncate shortens s to at most n display columns, adding an ellipsis when it
// cuts. Width-aware so a two-cell rune can't overflow the column by one.
func truncate(s string, n int) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	w := 0
	var b strings.Builder
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > n-1 { // reserve one cell for the ellipsis
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String() + "…"
}

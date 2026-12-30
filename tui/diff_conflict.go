package tui

import (
	"fmt"
	"strings"

	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/audit"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/git"
	"github.com/Tzamun-Arabia-IT-Co/auxly-memory-cli/internal/pending"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	runewidth "github.com/mattn/go-runewidth"
)

const (
	conflictSideBySideMinWidth = 100
	conflictUnknownFirstText   = "Changed outside Auxly, or by an edit that is no longer in the log"
)

type diffConflictLoadedMsg struct {
	name     string
	info     pending.Info
	conflict *pending.Conflict
	err      error
}

type diffResolveMsg struct {
	name string
	info pending.Info
	keep pending.Keep
	err  error
}

func loadConflictCmd(mgr *pending.Manager, name string, info pending.Info) tea.Cmd {
	return func() tea.Msg {
		if info.Name == "" {
			if loaded, err := mgr.Info(name); err == nil {
				info = loaded
			}
		}
		c, err := mgr.Conflict(name)
		return diffConflictLoadedMsg{name: name, info: info, conflict: c, err: err}
	}
}

func resolveConflictCmd(mgr *pending.Manager, logger *audit.Logger, name string, info pending.Info, keep pending.Keep) tea.Cmd {
	return func() tea.Msg {
		if err := mgr.ResolveThen(name, keep, func(appliedDiff string) {
			if keep == pending.KeepFirst {
				logPendingDecision(logger, info, "pending_reject", "human rejected")
			} else {
				info.Diff = appliedDiff
				logPendingDecision(logger, info, "pending_approve", "human approved")
			}
		}); err != nil {
			return diffResolveMsg{name: name, info: info, keep: keep, err: err}
		}
		if keep != pending.KeepFirst {
			git.MaybeAutoBackup(mgr.MemoryRoot())
		}
		return diffResolveMsg{name: name, info: info, keep: keep}
	}
}

func conflictStatusText(keep pending.Keep) string {
	switch keep {
	case pending.KeepFirst:
		return "Kept the first version"
	case pending.KeepSecond:
		return "Kept the second version"
	case pending.KeepBoth:
		return "Kept both versions"
	default:
		return "Resolved conflict"
	}
}

func (m diffModel) handleConflictLoaded(msg diffConflictLoadedMsg) (diffModel, tea.Cmd) {
	if msg.err != nil {
		m.status = msg.err.Error()
		return m, nil
	}
	if msg.conflict == nil {
		m.status = "no conflict found"
		return m, m.Refresh()
	}
	m.conflictName = msg.name
	m.conflictInfo = msg.info
	m.conflict = msg.conflict
	m.resolving = false
	m.viewing = ""
	m.status = ""
	return m, nil
}

func (m diffModel) handleConflictResolve(msg diffResolveMsg) (diffModel, tea.Cmd) {
	m.resolving = false
	if msg.err != nil {
		m.status = msg.err.Error()
		return m, nil
	}
	m.conflict = nil
	m.conflictName = ""
	m.conflictInfo = pending.Info{}
	m.viewing = ""
	m.status = conflictStatusText(msg.keep)
	return m, m.Refresh()
}

func (m diffModel) handleConflictKey(key string) (diffModel, tea.Cmd) {
	if m.resolving {
		return m, nil
	}
	switch key {
	case "1":
		m.resolving = true
		return m, resolveConflictCmd(m.mgr, m.logger, m.conflictName, m.conflictInfo, pending.KeepFirst)
	case "2":
		m.resolving = true
		return m, resolveConflictCmd(m.mgr, m.logger, m.conflictName, m.conflictInfo, pending.KeepSecond)
	case "3":
		m.resolving = true
		return m, resolveConflictCmd(m.mgr, m.logger, m.conflictName, m.conflictInfo, pending.KeepBoth)
	case "esc":
		m.conflict = nil
		m.conflictName = ""
		m.conflictInfo = pending.Info{}
		m.status = ""
	}
	return m, nil
}

func (m diffModel) renderConflictView() string {
	totalW := m.effectiveWidth()
	c := m.conflict
	info := m.conflictInfo

	target := info.Target
	if target == "" {
		target = m.conflictName
	}

	titleLines := wrapLinesNoTrunc(fmt.Sprintf("Two agents changed the same fact in %s", pending.DisplayText(target)), totalW)
	var b strings.Builder
	b.WriteString(StyleTitle.Render(strings.Join(titleLines, "\n")))
	b.WriteString("\n\n")

	sideBySide := totalW >= conflictSideBySideMinWidth
	var leftOuterW, rightOuterW int
	const gap = "  "
	if sideBySide {
		rem := totalW - visibleWidth(gap)
		leftOuterW = rem / 2
		rightOuterW = rem - leftOuterW
	} else {
		leftOuterW = totalW
		rightOuterW = totalW
	}

	leftBody := buildConflictPanel1Body(c, leftOuterW-4)
	rightBody := buildConflictPanel2Body(c, info, rightOuterW-4)

	if sideBySide {
		leftLines := strings.Split(leftBody, "\n")
		rightLines := strings.Split(rightBody, "\n")
		for len(leftLines) < len(rightLines) {
			leftLines = append(leftLines, "")
		}
		for len(rightLines) < len(leftLines) {
			rightLines = append(rightLines, "")
		}
		leftBody = strings.Join(leftLines, "\n")
		rightBody = strings.Join(rightLines, "\n")
	}

	panel1 := renderConflictPanel(leftBody, leftOuterW, ColorWarning)
	panel2 := renderConflictPanel(rightBody, rightOuterW, ColorPrimary)

	if sideBySide {
		b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, panel1, gap, panel2))
	} else {
		b.WriteString(lipgloss.JoinVertical(lipgloss.Left, panel1, panel2))
	}
	b.WriteString("\n")

	if len(c.Old) > 0 {
		dim := lipgloss.NewStyle().Foreground(ColorDim)
		for _, oldLine := range c.Old {
			wrapped := wrapLinesNoTrunc("Replaces: "+pending.DisplayText(oldLine), totalW)
			for _, wl := range wrapped {
				b.WriteString(dim.Render(wl))
				b.WriteString("\n")
			}
		}
	}

	if m.status != "" {
		errStyle := lipgloss.NewStyle().Foreground(ColorWarning)
		errLines := wrapLinesNoTrunc("⚠ "+pending.DisplayText(m.status), totalW)
		b.WriteString("\n")
		b.WriteString(errStyle.Render(strings.Join(errLines, "\n")))
	}

	return strings.TrimSuffix(b.String(), "\n")
}

func renderConflictPanel(body string, outerW int, borderColor lipgloss.Color) string {
	innerW := outerW - 2 // rounded border left + right
	if innerW < 3 {
		innerW = 3
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Width(innerW).
		Render(body)
}

func buildConflictPanel1Body(c *pending.Conflict, textW int) string {
	if textW < 1 {
		textW = 1
	}
	header := lipgloss.NewStyle().Bold(true).Foreground(ColorWarning)
	metaStyle := lipgloss.NewStyle().Foreground(ColorDim)

	var lines []string
	const heading = "1  In the note now"
	if visibleWidth(heading) <= textW {
		lines = append(lines, header.Render(heading))
	} else {
		for _, wl := range wrapLinesNoTrunc(heading, textW) {
			lines = append(lines, header.Render(wl))
		}
	}
	if len(c.First) == 0 {
		lines = append(lines, "")
		lines = append(lines, wrapLinesNoTrunc(conflictUnknownFirstText, textW)...)
		return strings.Join(lines, "\n")
	}

	agent := c.FirstAgent
	if agent == "" {
		agent = "unknown"
	}
	meta := pending.DisplayText(agent)
	if !c.FirstAt.IsZero() {
		meta += ", " + c.FirstAt.Local().Format("2 Jan 15:04")
	}
	for _, wl := range wrapLinesNoTrunc(meta, textW) {
		lines = append(lines, metaStyle.Render(wl))
	}
	lines = append(lines, "")
	for _, fl := range c.First {
		lines = append(lines, wrapLinesNoTrunc(pending.DisplayText(fl), textW)...)
	}
	return strings.Join(lines, "\n")
}

func buildConflictPanel2Body(c *pending.Conflict, info pending.Info, textW int) string {
	if textW < 1 {
		textW = 1
	}
	header := lipgloss.NewStyle().Bold(true).Foreground(ColorPrimary)
	metaStyle := lipgloss.NewStyle().Foreground(ColorDim)

	var lines []string
	const heading = "2  Waiting"
	if visibleWidth(heading) <= textW {
		lines = append(lines, header.Render(heading))
	} else {
		for _, wl := range wrapLinesNoTrunc(heading, textW) {
			lines = append(lines, header.Render(wl))
		}
	}
	agent := c.SecondAgent
	if agent == "" {
		agent = info.Agent
	}
	if agent == "" {
		agent = "unknown"
	}
	meta := pending.DisplayText(agent)
	if !info.Created.IsZero() {
		meta += ", " + info.Created.Local().Format("2 Jan 15:04")
	}
	for _, wl := range wrapLinesNoTrunc(meta, textW) {
		lines = append(lines, metaStyle.Render(wl))
	}
	lines = append(lines, "")
	for _, sl := range c.Second {
		lines = append(lines, wrapLinesNoTrunc(pending.DisplayText(sl), textW)...)
	}
	return strings.Join(lines, "\n")
}

// wrapLinesNoTrunc wraps text to limit visible columns without ever dropping
// characters or inserting ellipses. Words that exceed limit are hard-broken on
// rune boundaries so bordered panels never overflow the terminal width.
func wrapLinesNoTrunc(text string, limit int) []string {
	if limit <= 0 {
		return strings.Split(text, "\n")
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		words := strings.Fields(para)
		cur := ""
		for _, w := range words {
			ww := visibleWidth(w)
			if cur == "" {
				if ww <= limit {
					cur = w
				} else {
					chunks := breakByWidth(w, limit)
					out = append(out, chunks[:len(chunks)-1]...)
					cur = chunks[len(chunks)-1]
				}
			} else if visibleWidth(cur)+1+ww <= limit {
				cur += " " + w
			} else {
				out = append(out, cur)
				if ww <= limit {
					cur = w
				} else {
					chunks := breakByWidth(w, limit)
					out = append(out, chunks[:len(chunks)-1]...)
					cur = chunks[len(chunks)-1]
				}
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	return out
}

func breakByWidth(s string, limit int) []string {
	if limit <= 0 {
		return []string{s}
	}
	var chunks []string
	var cur strings.Builder
	curW := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if rw > limit {
			rw = limit
		}
		if curW > 0 && curW+rw > limit {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curW = 0
		}
		cur.WriteRune(r)
		curW += rw
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

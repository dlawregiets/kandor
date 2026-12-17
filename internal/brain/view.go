package brain

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/dlawregiets/kandor/internal/attach"
)

var (
	styleTitle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("57")).Padding(0, 1)
	styleSubtitle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	stylePanel    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("62")).Padding(0, 1)
	styleHeader   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	styleID       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
	styleAgent    = lipgloss.NewStyle().Foreground(lipgloss.Color("213"))
	styleAge      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	styleProject  = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	styleSelected = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("231")).Background(lipgloss.Color("57"))
	styleHint     = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	styleKey      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	styleDot      = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	styleError    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("203"))
	styleWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	styleNotice   = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	styleDir      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
	styleUse      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("114"))
	styleDim      = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
)

// View renders the brain on the alternate screen.
func (m model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m model) render() string {
	width, height := m.width, m.height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	panelWidth := clamp(width-2, 30, 120)

	var body, keys string
	switch m.screen {
	case screenPick:
		body = m.pickPanel(panelWidth, height)
		keys = keysHint("↑↓", "move", "enter", "open / choose", "←", "parent", "esc", "back", "q", "quit")
	case screenConfirmCreate:
		body = m.confirmCreatePanel(panelWidth)
		keys = keysHint("y", "create .kandor.toml", "n", "skip", "esc", "back")
	case screenPickAgent:
		body = m.agentPanel(panelWidth, height)
		keys = keysHint("↑↓", "move", "enter", "create instance", "esc", "back", "q", "quit")
	case screenConfirmKill:
		body = m.confirmKillPanel(panelWidth)
		keys = keysHint("y", "stop", "n", "cancel")
	default:
		body = m.listPanel(panelWidth, height)
		keys = keysHint("↑↓", "move", "enter", "attach", "n", "new", "d", "stop", "r", "refresh", "q", "quit")
	}

	lines := []string{m.titleLine(), body}
	lines = append(lines, m.messages()...)
	lines = append(lines, keys)
	return strings.Join(lines, "\n")
}

func (m model) titleLine() string {
	count := fmt.Sprintf("%d running", len(m.instances))
	// attach uses the key recorded with the instance, so the header must too.
	key := m.sys.detachKey
	if len(m.instances) > 0 {
		key = m.instances[m.sel].DetachKey
	}
	return styleTitle.Render(" KANDOR BRAIN ") + " " + styleSubtitle.Render(count+"  ·  "+detachLabel(key))
}

// detachLabel names the detach key recorded for the instance that attach
// would use next, for example "detach: Ctrl-a d".
func detachLabel(key string) string {
	prefix, err := attach.ParsePrefix(key)
	if err != nil || prefix == 0 {
		return "detach key off"
	}
	return "detach: Ctrl-" + string(rune('a'+prefix-1)) + " d"
}

func (m model) listPanel(width, height int) string {
	inner := max(width-4, 10)
	header := styleHeader.Render("  " + fmt.Sprintf("%-6s  %-9s  %-10s  %s", "ID", "AGENT", "STARTED", "PROJECT"))
	if len(m.instances) == 0 {
		content := header + "\n\n" +
			styleDim.Render("No running instances yet — press ") + styleKey.Render("n") + styleDim.Render(" to start one.")
		return stylePanel.Width(width).Render(content)
	}
	lines := []string{header}
	maxRows := max(height-11, 3)
	start := 0
	if m.sel >= maxRows {
		start = m.sel - maxRows + 1
	}
	end := min(start+maxRows, len(m.instances))
	projectWidth := max(inner-2-6-2-9-2-10-2, 8)
	for i := start; i < end; i++ {
		in := m.instances[i]
		age := humanAge(time.Since(in.Started))
		if i == m.sel {
			row := "▶ " + fmt.Sprintf("%-6s  %-9s  %-10s  %s", in.ID, in.Agent, age, shortenHome(in.Project))
			lines = append(lines, styleSelected.Width(inner).Render(ansi.Truncate(row, inner, "…")))
			continue
		}
		lines = append(lines, "  "+
			styleID.Render(pad(in.ID, 6))+"  "+
			styleAgent.Render(pad(in.Agent, 9))+"  "+
			styleAge.Render(pad(age, 10))+"  "+
			styleProject.Render(ansi.Truncate(shortenHome(in.Project), projectWidth, "…")))
	}
	if start > 0 || end < len(m.instances) {
		lines = append(lines, styleDim.Render(fmt.Sprintf("showing %d–%d of %d", start+1, end, len(m.instances))))
	}
	return stylePanel.Width(width).Render(strings.Join(lines, "\n"))
}

func (m model) pickPanel(width, height int) string {
	inner := max(width-4, 10)
	lines := []string{
		styleDim.Render("Directory: ") + styleDir.Render(shortenHome(m.pickDir)),
		"",
	}
	maxRows := max(height-12, 4)
	total := m.pickRows()
	start := 0
	if m.pickSel >= maxRows {
		start = m.pickSel - maxRows + 1
	}
	end := min(start+maxRows, total)
	for i := start; i < end; i++ {
		var label, styled string
		switch i {
		case 0:
			label = "  ✓ Use this directory"
			styled = "  " + styleUse.Render("✓ Use this directory")
		case 1:
			label = "  ↑ Parent directory"
			styled = "  " + styleDim.Render("↑ Parent directory")
		default:
			name := m.pickSubs[i-2]
			label = "  ▸ " + name + "/"
			styled = "  " + styleDir.Render("▸ "+name+"/")
		}
		if i == m.pickSel {
			lines = append(lines, styleSelected.Width(inner).Render(ansi.Truncate(label, inner, "…")))
			continue
		}
		lines = append(lines, styled)
	}
	if len(m.pickSubs) == 0 {
		lines = append(lines, styleDim.Render("  (no subdirectories)"))
	}
	return stylePanel.Width(width).Render(strings.Join(lines, "\n"))
}

func (m model) agentPanel(width, height int) string {
	inner := max(width-4, 10)
	lines := []string{
		styleDim.Render("Directory: ") + styleDir.Render(shortenHome(m.pending)),
		"",
	}
	maxRows := max(height-12, 4)
	total := 1 + len(m.agentList)
	start := 0
	if m.agentSel >= maxRows {
		start = m.agentSel - maxRows + 1
	}
	end := min(start+maxRows, total)
	for i := start; i < end; i++ {
		var label, styled string
		if i == 0 {
			label = "  Default (" + m.agentDefault + ")"
			styled = "  " + styleUse.Render("Default") + styleDim.Render(" ("+m.agentDefault+")")
		} else {
			name := m.agentList[i-1]
			label = "  " + name
			styled = "  " + styleAgent.Render(name)
		}
		if i == m.agentSel {
			lines = append(lines, styleSelected.Width(inner).Render(ansi.Truncate(label, inner, "…")))
			continue
		}
		lines = append(lines, styled)
	}
	return stylePanel.Width(width).Render(strings.Join(lines, "\n"))
}

func (m model) confirmCreatePanel(width int) string {
	content := styleWarn.Render("No .kandor.toml in this directory:") + "\n\n" +
		styleDir.Render(m.pending) + "\n\n" +
		"Create one now with " + styleKey.Render("kandor --init-project") + "?"
	return stylePanel.Width(width).Render(content)
}

func (m model) confirmKillPanel(width int) string {
	in := m.pendingKill
	content := styleWarn.Render("Stop this instance?") + "\n\n" +
		styleID.Render(in.ID) + "  " + styleAgent.Render(in.Agent) + "  " + styleProject.Render(shortenHome(in.Project)) + "\n\n" +
		styleDim.Render("The agent is stopped and the instance is removed.")
	return stylePanel.Width(width).Render(content)
}

func (m model) messages() []string {
	var out []string
	if m.failure != "" {
		out = append(out, styleError.Render("✗ "+m.failure))
	}
	for _, n := range m.notices {
		out = append(out, styleWarn.Render("! "+n))
	}
	if m.status != "" {
		out = append(out, styleNotice.Render("• "+m.status))
	}
	return out
}

func keysHint(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, styleKey.Render(pairs[i])+" "+styleHint.Render(pairs[i+1]))
	}
	return strings.Join(parts, styleDot.Render("  •  "))
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func shortenHome(p string) string {
	home := os.Getenv("HOME")
	if home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.Join("~", rel)
	}
	return p
}

// pad right-pads s to width columns, truncating with an ellipsis.
func pad(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	if n := ansi.StringWidth(s); n < width {
		s += strings.Repeat(" ", width-n)
	}
	return s
}

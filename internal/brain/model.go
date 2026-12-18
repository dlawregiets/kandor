package brain

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/dlawregiets/kandor/internal/instance"
)

type screen int

const (
	screenList screen = iota
	screenPick
	screenConfirmCreate
	screenPickAgent
	screenConfirmKill
)

type tickMsg time.Time

type createdMsg struct {
	id      string
	notices []string
	err     error
}

type attachedMsg struct {
	id      string
	notices []string
	err     error
}

type initDoneMsg struct {
	dir string
	err error
}

type killedMsg struct {
	id  string
	err error
}

type model struct {
	sys system

	width, height int
	screen        screen

	instances []instance.Info
	sel       int
	selID     string

	pickDir     string
	pickSubs    []string
	pickSel     int
	pending     string
	pendingKill instance.Info

	agentDefault string
	agentList    []string
	agentSel     int

	status  string
	notices []string
	failure string
}

func newModel(sys system) model {
	m := model{sys: sys}
	m.reload()
	return m
}

func (m model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		if m.screen == screenList {
			m.reload()
		}
		return m, tick()
	case createdMsg:
		return m.handleCreated(msg)
	case attachedMsg:
		return m.handleAttached(msg)
	case initDoneMsg:
		return m.handleInitDone(msg)
	case killedMsg:
		m.reload()
		if msg.err != nil {
			m.failure = msg.err.Error()
			m.status = ""
		} else {
			m.failure = ""
			m.status = "stopped " + msg.id
		}
		return m, nil
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		switch m.screen {
		case screenPick:
			return m.updatePick(msg)
		case screenConfirmCreate:
			return m.updateConfirmCreate(msg)
		case screenPickAgent:
			return m.updatePickAgent(msg)
		case screenConfirmKill:
			return m.updateConfirmKill(msg)
		default:
			return m.updateList(msg)
		}
	}
	return m, nil
}

func (m model) updateList(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.sel > 0 {
			m.sel--
			m.selID = m.instances[m.sel].ID
		}
	case "down", "j":
		if m.sel < len(m.instances)-1 {
			m.sel++
			m.selID = m.instances[m.sel].ID
		}
	case "r":
		m.reload()
		m.failure = ""
		m.notices = nil
		m.status = "refreshed"
	case "n":
		return m.openPicker()
	case "d":
		if len(m.instances) > 0 {
			m.pendingKill = m.instances[m.sel]
			m.notices = nil
			m.screen = screenConfirmKill
		}
	case "enter":
		if len(m.instances) > 0 {
			in := m.instances[m.sel]
			m.status, m.failure, m.notices = "", "", nil
			return m, m.sys.attach(in.ID)
		}
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func (m model) openPicker() (tea.Model, tea.Cmd) {
	cwd, err := os.Getwd()
	if err != nil {
		m.failure = err.Error()
		return m, nil
	}
	m.screen = screenPick
	m.status, m.failure, m.notices = "", "", nil
	m.loadDir(cwd)
	return m, nil
}

func (m *model) loadDir(dir string) {
	m.pickDir = filepath.Clean(dir)
	m.pickSel = 0
	entries, err := m.sys.readDir(m.pickDir)
	if err != nil {
		m.failure = fmt.Sprintf("cannot read %s: %v", m.pickDir, err)
		m.pickSubs = nil
		return
	}
	m.failure = ""
	subs := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			subs = append(subs, e.Name())
		}
	}
	sort.Strings(subs)
	m.pickSubs = subs
}

func (m model) pickRows() int { return 2 + len(m.pickSubs) }

func (m model) updatePick(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.pickSel > 0 {
			m.pickSel--
		}
	case "down", "j":
		if m.pickSel < m.pickRows()-1 {
			m.pickSel++
		}
	case "enter":
		switch m.pickSel {
		case 0:
			return m.chooseDir(m.pickDir)
		case 1:
			m.goParent()
		default:
			m.loadDir(filepath.Join(m.pickDir, m.pickSubs[m.pickSel-2]))
		}
	case "left", "backspace":
		m.goParent()
	case "esc":
		m.screen = screenList
		m.failure = ""
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func (m *model) goParent() {
	parent := filepath.Dir(m.pickDir)
	if parent == m.pickDir {
		return
	}
	m.loadDir(parent)
}

func (m model) chooseDir(dir string) (tea.Model, tea.Cmd) {
	if m.sys.projectExists(dir) {
		return m.openAgentPicker(dir)
	}
	m.pending = dir
	m.screen = screenConfirmCreate
	return m, nil
}

// openAgentPicker offers the default agent plus every known and configured
// agent for dir.
func (m model) openAgentPicker(dir string) (tea.Model, tea.Cmd) {
	def, known, err := m.sys.agentChoices(dir)
	if err != nil {
		m.screen = screenList
		m.status = ""
		m.failure = "cannot read the agent configuration: " + err.Error()
		return m, nil
	}
	m.pending = dir
	m.agentDefault = def
	m.agentList = known
	m.agentSel = 0
	m.screen = screenPickAgent
	return m, nil
}

func (m model) updatePickAgent(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.agentSel > 0 {
			m.agentSel--
		}
	case "down", "j":
		if m.agentSel < len(m.agentList) {
			m.agentSel++
		}
	case "enter":
		agentName := ""
		if m.agentSel > 0 {
			agentName = m.agentList[m.agentSel-1]
		}
		return m.beginCreate(m.pending, agentName)
	case "esc":
		m.screen = screenPick
		m.loadDir(m.pending)
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func (m model) beginCreate(dir, agentName string) (tea.Model, tea.Cmd) {
	m.screen = screenList
	m.failure = ""
	with := ""
	if agentName != "" {
		with = " with " + agentName
	}
	m.status = "starting an instance" + with + " in " + shortenHome(dir) + "…"
	m.pending = ""
	create := m.sys.create
	return m, func() tea.Msg {
		id, notices, err := create(dir, agentName)
		return createdMsg{id: id, notices: notices, err: err}
	}
}

func (m model) handleCreated(msg createdMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.reload()
		m.failure = "cannot start an instance: " + msg.err.Error()
		m.status = ""
		return m, nil
	}
	m.reload()
	m.selID = msg.id
	m.sel = indexOf(m.instances, msg.id, m.sel)
	m.status = "started " + msg.id
	m.notices = msg.notices
	m.failure = ""
	return m, m.sys.attach(msg.id)
}

func (m model) handleAttached(msg attachedMsg) (tea.Model, tea.Cmd) {
	m.reload()
	if len(msg.notices) > 0 {
		// Keep the notices a just-created instance reported when attach
		// printed none of its own.
		m.notices = msg.notices
	}
	if msg.err != nil {
		m.failure = "attach failed: " + msg.err.Error()
		m.status = ""
		return m, nil
	}
	m.failure = ""
	if slices.ContainsFunc(m.instances, func(in instance.Info) bool { return in.ID == msg.id }) {
		m.status = "detached from " + msg.id + " (still running)"
	} else {
		m.status = "instance " + msg.id + " has ended"
	}
	return m, nil
}

func (m model) handleInitDone(msg initDoneMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.failure = "kandor --init-project failed: " + msg.err.Error()
		m.screen = screenPick
		m.status = ""
		return m, nil
	}
	return m.openAgentPicker(msg.dir)
}

func (m model) updateConfirmCreate(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y", "enter":
		m.screen = screenList
		m.failure = ""
		m.status = "creating .kandor.toml…"
		return m, m.sys.initProject(m.pending)
	case "n", "N":
		return m.openAgentPicker(m.pending)
	case "esc":
		m.screen = screenPick
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

func (m model) updateConfirmKill(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		in := m.pendingKill
		m.screen = screenList
		m.status, m.failure = "", ""
		kill := m.sys.kill
		return m, func() tea.Msg {
			return killedMsg{id: in.ID, err: kill(in.Socket)}
		}
	case "n", "N", "esc":
		m.screen = screenList
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

// reload refreshes the instance list, keeping the selected instance selected
// when it still exists.
func (m *model) reload() {
	list, err := m.sys.list()
	if err != nil {
		m.failure = err.Error()
		return
	}
	m.instances = list
	m.sel = indexOf(list, m.selID, m.sel)
	if len(list) > 0 {
		m.selID = list[m.sel].ID
	}
}

// indexOf finds id in list, falling back to fallback clamped to the list.
func indexOf(list []instance.Info, id string, fallback int) int {
	for i, in := range list {
		if in.ID == id {
			return i
		}
	}
	return clamp(fallback, 0, len(list)-1)
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	return max(lo, min(v, hi))
}

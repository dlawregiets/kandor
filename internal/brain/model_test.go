package brain

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/dlawregiets/kandor/internal/instance"
)

type fake struct {
	instances     []instance.Info
	listErr       error
	newID         string
	createErr     error
	killErr       error
	initErr       error
	notices       []string
	attached      []string
	createdDirs   []string
	createdAgents []string
	killed        []string
	inited        []string
	hasProject    map[string]bool
	defaultAgent  string
	knownAgents   []string
	agentsErr     error
}

func fakeSystem(f *fake) system {
	return system{
		instDir:   "/run/kandor",
		detachKey: "",
		list:      func() ([]instance.Info, error) { return f.instances, f.listErr },
		kill: func(socket string) error {
			f.killed = append(f.killed, socket)
			return f.killErr
		},
		attach: func(id string) tea.Cmd {
			f.attached = append(f.attached, id)
			return func() tea.Msg { return attachedMsg{id: id} }
		},
		initProject: func(dir string) tea.Cmd {
			f.inited = append(f.inited, dir)
			err := f.initErr
			return func() tea.Msg { return initDoneMsg{dir: dir, err: err} }
		},
		agentChoices: func(dir string) (string, []string, error) {
			if f.agentsErr != nil {
				return "", nil, f.agentsErr
			}
			def := f.defaultAgent
			if def == "" {
				def = "opencode"
			}
			known := f.knownAgents
			if known == nil {
				known = []string{"opencode", "pi"}
			}
			return def, known, nil
		},
		create: func(dir, agentName string) (string, []string, error) {
			f.createdDirs = append(f.createdDirs, dir)
			f.createdAgents = append(f.createdAgents, agentName)
			if f.createErr != nil {
				return "", nil, f.createErr
			}
			id := f.newID
			f.instances = append([]instance.Info{{
				ID: id, Agent: "pi", Project: dir, Socket: "/s/" + id, Started: time.Now(),
			}}, f.instances...)
			return id, f.notices, nil
		},
		readDir: os.ReadDir,
		projectExists: func(dir string) bool {
			return f.hasProject[dir]
		},
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func send(t *testing.T, m model, msg tea.Msg) (model, tea.Cmd) {
	t.Helper()
	out, cmd := m.Update(msg)
	mm, ok := out.(model)
	if !ok {
		t.Fatalf("Update returned %T", out)
	}
	return mm, cmd
}

func run(t *testing.T, m model, k string) (model, tea.Cmd) {
	t.Helper()
	return send(t, m, key(k))
}

func view(m model) string { return m.View().Content }

func TestListShowsInstancesAndAttaches(t *testing.T) {
	f := &fake{instances: []instance.Info{
		{ID: "aaa111", Agent: "pi", Project: "/home/me/one", Started: time.Now()},
		{ID: "bbb222", Agent: "claude", Project: "/home/me/two", Started: time.Now().Add(-2 * time.Hour)},
	}}
	m := newModel(fakeSystem(f))
	m, _ = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	if got := view(m); !strings.Contains(got, "KANDOR BRAIN") || !strings.Contains(got, "aaa111") || !strings.Contains(got, "/home/me/two") {
		t.Errorf("list view:\n%s", got)
	}

	m, _ = run(t, m, "down")
	if m.sel != 1 || m.selID != "bbb222" {
		t.Fatalf("sel = %d %q, want second instance", m.sel, m.selID)
	}
	m, cmd := run(t, m, "enter")
	if cmd == nil {
		t.Fatal("enter on an instance returned no attach command")
	}
	if len(f.attached) != 1 || f.attached[0] != "bbb222" {
		t.Fatalf("attached = %v", f.attached)
	}
	// The fake attach command produces the message the real exec callback
	// would send after the terminal comes back.
	m, _ = send(t, m, cmd())
	if !strings.Contains(m.status, "detached from bbb222") {
		t.Errorf("status = %q", m.status)
	}

	// Once the instance is gone, attaching reports that it ended.
	f.instances = f.instances[:0]
	m, _ = send(t, m, attachedMsg{id: "bbb222"})
	if !strings.Contains(m.status, "has ended") {
		t.Errorf("status = %q", m.status)
	}
}

func TestTickRefreshesAndKeepsSelection(t *testing.T) {
	f := &fake{instances: []instance.Info{
		{ID: "aaa111", Agent: "pi", Project: "/p/one"},
		{ID: "bbb222", Agent: "pi", Project: "/p/two"},
	}}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "down")
	if m.selID != "bbb222" {
		t.Fatalf("selID = %q", m.selID)
	}
	f.instances = append([]instance.Info{{ID: "ccc333", Agent: "pi", Project: "/p/three"}}, f.instances...)
	m, cmd := send(t, m, tickMsg(time.Now()))
	if cmd == nil {
		t.Error("tick did not reschedule")
	}
	if len(m.instances) != 3 || m.selID != "bbb222" {
		t.Errorf("after refresh: %d instances, selID = %q", len(m.instances), m.selID)
	}
	if m.sel != 2 {
		t.Errorf("sel = %d, want bbb222 at index 2", m.sel)
	}
}

func TestCreateFlowWithAndWithoutProjectFile(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	empty := filepath.Join(root, "empty")
	for _, d := range []string{proj, empty} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	f := &fake{newID: "new123", hasProject: map[string]bool{proj: true}}
	m := newModel(fakeSystem(f))

	// Directory with a project file: choose it and create directly.
	m, _ = run(t, m, "n")
	if m.screen != screenPick || m.pickDir != root {
		t.Fatalf("picker: screen = %v dir = %q", m.screen, m.pickDir)
	}
	if got := view(m); !strings.Contains(got, "Use this directory") || !strings.Contains(got, "▸ empty/") || !strings.Contains(got, "▸ proj/") {
		t.Errorf("picker view:\n%s", got)
	}
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "down") // empty (sorted first)
	m, _ = run(t, m, "enter")
	if m.pickDir != empty {
		t.Fatalf("enter did not descend into empty: %q", m.pickDir)
	}
	m, _ = run(t, m, "enter") // choose empty: no project file
	if m.screen != screenConfirmCreate || m.pending != empty {
		t.Fatalf("screen = %v pending = %q", m.screen, m.pending)
	}
	if got := view(m); !strings.Contains(got, "No .kandor.toml") || !strings.Contains(got, empty) {
		t.Errorf("confirm view:\n%s", got)
	}

	// Skipping the project file goes to the agent picker, then creates with
	// the default agent.
	m, _ = run(t, m, "n")
	if m.screen != screenPickAgent || m.pending != empty {
		t.Fatalf("agent picker: screen = %v pending = %q", m.screen, m.pending)
	}
	if got := view(m); !strings.Contains(got, "Default (opencode)") || !strings.Contains(got, "pi") {
		t.Errorf("agent view:\n%s", got)
	}
	m, cmd := run(t, m, "enter")
	if cmd == nil {
		t.Fatal("agent picker returned no create command")
	}
	created, ok := cmd().(createdMsg)
	if !ok || created.err != nil || created.id != "new123" {
		t.Fatalf("create message = %+v", cmd())
	}
	if len(f.createdDirs) != 1 || f.createdDirs[0] != empty || f.createdAgents[0] != "" {
		t.Errorf("created %v with %v, want default agent", f.createdDirs, f.createdAgents)
	}
	m, cmd = send(t, m, created)
	if m.screen != screenList || !strings.Contains(m.status, "started new123") {
		t.Errorf("after create: screen = %v status = %q", m.screen, m.status)
	}
	if cmd == nil || len(f.attached) != 1 || f.attached[0] != "new123" {
		t.Errorf("created instance was not attached: %v", f.attached)
	}

	// Answering yes runs kandor --init-project, then offers the agents
	// configured for that directory; picking one passes --agent.
	f.knownAgents = []string{"aider", "opencode", "pi"}
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "enter") // descend into empty
	m, _ = run(t, m, "enter")
	m, cmd = run(t, m, "y")
	if cmd == nil || len(f.inited) != 1 || f.inited[0] != empty {
		t.Fatalf("initProject not scheduled: %v", f.inited)
	}
	m, _ = send(t, m, cmd())
	if m.screen != screenPickAgent {
		t.Fatalf("after init: screen = %v", m.screen)
	}
	m, _ = run(t, m, "down") // Default -> aider
	m, cmd = run(t, m, "enter")
	if cmd == nil {
		t.Fatal("agent picker returned no create command")
	}
	created, ok = cmd().(createdMsg)
	if !ok || created.err != nil || len(f.createdDirs) != 2 || f.createdDirs[1] != empty {
		t.Fatalf("created = %+v dirs = %v", created, f.createdDirs)
	}
	if len(f.createdAgents) != 2 || f.createdAgents[1] != "aider" {
		t.Errorf("createdAgents = %v, want aider", f.createdAgents)
	}
	m, _ = send(t, m, created)
	if m.failure != "" {
		t.Errorf("failure after init = %q", m.failure)
	}
}

func TestAgentPickerProjectAgentsAndBack(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	f := &fake{newID: "new123", hasProject: map[string]bool{proj: true}, defaultAgent: "pi", knownAgents: []string{"aider", "pi"}}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "down") // proj
	m, _ = run(t, m, "enter")
	m, _ = run(t, m, "enter") // use this directory; project file exists
	if m.screen != screenPickAgent {
		t.Fatalf("screen = %v, want agent picker", m.screen)
	}
	if got := view(m); !strings.Contains(got, "Default (pi)") || !strings.Contains(got, "aider") {
		t.Errorf("agent view:\n%s", got)
	}
	m, _ = run(t, m, "esc")
	if m.screen != screenPick || m.pickDir != proj {
		t.Fatalf("esc from agent picker: screen = %v dir = %q", m.screen, m.pickDir)
	}
	m, _ = run(t, m, "enter") // agent picker again
	m, _ = run(t, m, "down")
	m, cmd := run(t, m, "enter")
	if cmd == nil {
		t.Fatal("no create command")
	}
	if msg, ok := cmd().(createdMsg); !ok || msg.err != nil {
		t.Fatalf("create message = %+v", cmd())
	}
	if len(f.createdAgents) != 1 || f.createdAgents[0] != "aider" {
		t.Errorf("createdAgents = %v, want aider", f.createdAgents)
	}
}

func TestAgentChoicesError(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := &fake{hasProject: map[string]bool{dir: true}, agentsErr: fmt.Errorf("bad config")}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "enter")
	if m.screen != screenList || !strings.Contains(m.failure, "cannot read the agent configuration") {
		t.Errorf("screen = %v failure = %q", m.screen, m.failure)
	}
}

func TestCreateErrorAndInitError(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := &fake{createErr: fmt.Errorf("refusing to use HOME as the project directory")}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "enter") // choose dir; no project file
	m, _ = run(t, m, "n")     // skip .kandor.toml
	m, cmd := run(t, m, "enter")
	if cmd == nil {
		t.Fatal("no create command")
	}
	m, _ = send(t, m, cmd())
	if !strings.Contains(m.failure, "refusing to use HOME") {
		t.Errorf("failure = %q", m.failure)
	}

	f = &fake{initErr: fmt.Errorf("exit status 1")}
	m = newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "enter")
	m, cmd = run(t, m, "y")
	if cmd == nil {
		t.Fatal("no init command")
	}
	m, _ = send(t, m, cmd())
	if m.screen != screenPick || !strings.Contains(m.failure, "init-project failed") {
		t.Errorf("screen = %v failure = %q", m.screen, m.failure)
	}
}

func TestPickerParentAndEscape(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "proj")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	f := &fake{}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "enter") // parent
	if m.pickDir != root {
		t.Errorf("pickDir = %q, want %q", m.pickDir, root)
	}
	m, _ = run(t, m, "backspace")
	if m.pickDir != filepath.Dir(root) {
		t.Errorf("backspace: pickDir = %q", m.pickDir)
	}
	m, _ = run(t, m, "esc")
	if m.screen != screenList {
		t.Errorf("esc: screen = %v", m.screen)
	}
}

func TestKillConfirm(t *testing.T) {
	f := &fake{instances: []instance.Info{{ID: "aaa111", Agent: "pi", Project: "/p", Socket: "/s/aaa111"}}}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "d")
	if m.screen != screenConfirmKill {
		t.Fatalf("screen = %v", m.screen)
	}
	if got := view(m); !strings.Contains(got, "Stop this instance?") || !strings.Contains(got, "aaa111") {
		t.Errorf("confirm view:\n%s", got)
	}
	m, _ = run(t, m, "n")
	if m.screen != screenList || len(f.killed) != 0 {
		t.Fatalf("cancel: screen = %v killed = %v", m.screen, f.killed)
	}
	m, _ = run(t, m, "d")
	m, cmd := run(t, m, "y")
	if cmd == nil {
		t.Fatal("no kill command")
	}
	f.instances = nil
	m, _ = send(t, m, cmd())
	if len(f.killed) != 1 || f.killed[0] != "/s/aaa111" {
		t.Errorf("killed = %v", f.killed)
	}
	if !strings.Contains(m.status, "stopped aaa111") {
		t.Errorf("status = %q", m.status)
	}
}

func TestEmptyListAndQuit(t *testing.T) {
	m := newModel(fakeSystem(&fake{}))
	if got := view(m); !strings.Contains(got, "No running instances") {
		t.Errorf("empty view:\n%s", got)
	}
	_, cmd := run(t, m, "q")
	if cmd == nil {
		t.Fatal("q returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Errorf("q command = %T, want QuitMsg", cmd())
	}
	_, cmd = run(t, m, "ctrl+c")
	if cmd == nil {
		t.Fatal("ctrl+c returned no command")
	}
}

func TestNoticesAndFailuresRender(t *testing.T) {
	f := &fake{
		instances: []instance.Info{{ID: "aaa111", Agent: "pi", Project: "/p"}},
		notices:   []string{"widens the sandbox: env.pass"},
		newID:     "new123",
	}
	m := newModel(fakeSystem(f))
	m.notices = f.notices
	m.failure = "boom"
	got := view(m)
	if !strings.Contains(got, "boom") || !strings.Contains(got, "widens the sandbox") {
		t.Errorf("messages missing from view:\n%s", got)
	}
}

func TestShortenHomeAndAge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := shortenHome(filepath.Join(home, "code", "proj")); got != filepath.Join("~", "code", "proj") {
		t.Errorf("shortenHome = %q", got)
	}
	if got := shortenHome(home); got != "~" {
		t.Errorf("shortenHome(home) = %q", got)
	}
	if got := shortenHome("/elsewhere/x"); got != "/elsewhere/x" {
		t.Errorf("shortenHome outside home = %q", got)
	}
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{10 * time.Second, "just now"},
		{5 * time.Minute, "5m ago"},
		{3 * time.Hour, "3h ago"},
		{50 * time.Hour, "2d ago"},
	} {
		if got := humanAge(c.d); got != c.want {
			t.Errorf("humanAge(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

package brain

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/dlawregiets/kandor/internal/attach"
	"github.com/dlawregiets/kandor/internal/instance"
)

type fake struct {
	instances   []instance.Info
	listErr     error
	newID       string
	createErr   error
	killErr     error
	initErr     error
	notices     []string
	attached    []string
	createdDirs []string
	killed      []string
	inited      []string
	hasProject  map[string]bool
}

func fakeSystem(f *fake) system {
	return system{
		instDir: "/run/kandor",
		prefix:  attach.DefaultPrefix,
		list:    func() ([]instance.Info, error) { return f.instances, f.listErr },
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
		create: func(dir string) (string, []string, error) {
			f.createdDirs = append(f.createdDirs, dir)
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

	// Skipping the project file offers --init-project first, then creates.
	m, cmd := run(t, m, "n")
	if cmd == nil {
		t.Fatal("skip returned no create command")
	}
	created, ok := cmd().(createdMsg)
	if !ok || created.err != nil || created.id != "new123" {
		t.Fatalf("create message = %+v", cmd())
	}
	if len(f.createdDirs) != 1 || f.createdDirs[0] != empty {
		t.Errorf("createdDirs = %v", f.createdDirs)
	}
	m, cmd = send(t, m, created)
	if m.screen != screenList || !strings.Contains(m.status, "started new123") {
		t.Errorf("after create: screen = %v status = %q", m.screen, m.status)
	}
	if cmd == nil || len(f.attached) != 1 || f.attached[0] != "new123" {
		t.Errorf("created instance was not attached: %v", f.attached)
	}

	// Answering yes runs kandor --init-project, then creates.
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "down")
	m, _ = run(t, m, "enter") // descend into empty
	m, _ = run(t, m, "enter")
	m, cmd = run(t, m, "y")
	if cmd == nil || len(f.inited) != 1 || f.inited[0] != empty {
		t.Fatalf("initProject not scheduled: %v", f.inited)
	}
	m, cmd = send(t, m, cmd())
	if cmd == nil {
		t.Fatal("init did not lead to a create")
	}
	created, ok = cmd().(createdMsg)
	if !ok || created.err != nil || len(f.createdDirs) != 2 || f.createdDirs[1] != empty {
		t.Fatalf("created = %+v dirs = %v", created, f.createdDirs)
	}
	m, _ = send(t, m, created)
	if m.failure != "" {
		t.Errorf("failure after init = %q", m.failure)
	}
}

func TestCreateErrorAndInitError(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	f := &fake{createErr: fmt.Errorf("refusing to use HOME as the project directory")}
	m := newModel(fakeSystem(f))
	m, _ = run(t, m, "n")
	m, _ = run(t, m, "enter") // choose dir; no project file
	m, cmd := run(t, m, "n")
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

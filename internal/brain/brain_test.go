package brain

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dlawregiets/kandor/internal/attach"
	"github.com/dlawregiets/kandor/internal/instance"
)

// stubExe writes a kandor stand-in script and returns its path.
func stubExe(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStartInstanceParsesIDNoticesAndErrors(t *testing.T) {
	dir := t.TempDir()
	exe := stubExe(t, "kandor", "printf 'abc123\\n'\nprintf 'kandor: warning: widens the sandbox: env.pass\\n' >&2\n")
	id, notices, err := startInstance(exe, dir, "")
	if err != nil || id != "abc123" {
		t.Fatalf("startInstance = %q, %v, %v", id, notices, err)
	}
	if len(notices) != 1 || notices[0] != "warning: widens the sandbox: env.pass" {
		t.Errorf("notices = %v", notices)
	}

	// A failed launch reports kandor's own line, not the exit status.
	fail := stubExe(t, "fail", "printf 'kandor: error: refusing to use HOME as the project directory\\n' >&2\nexit 1\n")
	if _, _, err := startInstance(fail, dir, ""); err == nil || !strings.Contains(err.Error(), "refusing to use HOME") {
		t.Errorf("failure error = %v", err)
	}

	// A silent launch without an id is a failure too.
	silent := stubExe(t, "silent", "exit 0\n")
	if _, _, err := startInstance(silent, dir, ""); err == nil || !strings.Contains(err.Error(), "did not report an id") {
		t.Errorf("missing id error = %v", err)
	}

	if _, _, err := startInstance(filepath.Join(dir, "missing"), dir, ""); err == nil {
		t.Error("a missing kandor executable did not fail")
	}
}

func TestRunRefusesNonTerminalAndSandbox(t *testing.T) {
	comm := filepath.Join(t.TempDir(), "comm")
	if err := os.WriteFile(comm, []byte("systemd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := procComm
	procComm = comm
	t.Cleanup(func() { procComm = old })

	var errw bytes.Buffer
	if code := Run(t.TempDir(), strings.NewReader(""), io.Discard, &errw); code != 1 ||
		!strings.Contains(errw.String(), "brain needs an interactive terminal") {
		t.Errorf("non-terminal run: code = %d, stderr = %q", code, errw.String())
	}

	if err := os.WriteFile(comm, []byte("bwrap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errw.Reset()
	if code := Run(t.TempDir(), os.Stdin, os.Stdout, &errw); code != 1 ||
		!strings.Contains(errw.String(), "must run on the host") {
		t.Errorf("sandboxed run: code = %d, stderr = %q", code, errw.String())
	}
}

func TestAttachResult(t *testing.T) {
	exitErr := func(script string) error {
		return exec.Command("/bin/sh", "-c", script).Run()
	}
	// An instance's own exit code is not an attach failure.
	if msg := attachResult("abc123", "", exitErr("exit 1")); msg.err != nil || msg.id != "abc123" {
		t.Errorf("agent exit: %+v", msg.err)
	}

	// A client killed by a signal is one.
	if msg := attachResult("abc123", "", exitErr("kill -TERM $$")); msg.err == nil {
		t.Error("a killed client looked like a clean detach")
	}

	// kandor's own error line is, and is not repeated as a notice.
	msg := attachResult("abc123", "kandor: warning: widens the sandbox: env\nkandor: error: already attached\n", exitErr("exit 1"))
	if msg.err == nil || !strings.Contains(msg.err.Error(), "already attached") {
		t.Errorf("failed attach: %v", msg.err)
	}
	if len(msg.notices) != 1 || msg.notices[0] != "warning: widens the sandbox: env" {
		t.Errorf("notices = %v", msg.notices)
	}

	// A clean detach leaves no notice: the status line says it already.
	if msg := attachResult("abc123", "kandor: detached (instance still running)\n", exitErr("exit 0")); msg.err != nil || len(msg.notices) != 0 {
		t.Errorf("clean detach: %v, %v", msg.err, msg.notices)
	}

	// A client that never started is reported as it is.
	if msg := attachResult("abc123", "", &exec.Error{Name: "kandor", Err: exec.ErrNotFound}); msg.err == nil {
		t.Error("a client start failure was dropped")
	}
}

func TestDetachLabel(t *testing.T) {
	for _, c := range []struct{ key, want string }{
		{"", "detach: Ctrl-b d"},
		{"ctrl-a", "detach: Ctrl-a d"},
		{"none", "detach key off"},
	} {
		if got := detachLabel(c.key); got != c.want {
			t.Errorf("detachLabel(%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

func TestTitleUsesRecordedDetachKey(t *testing.T) {
	f := &fake{instances: []instance.Info{
		{ID: "aaa111", Agent: "pi", Project: "/p/one", DetachKey: "ctrl-a"},
		{ID: "bbb222", Agent: "pi", Project: "/p/two"},
	}}
	m := newModel(fakeSystem(f))
	if got := view(m); !strings.Contains(got, "detach: Ctrl-a d") {
		t.Errorf("title for the selected instance:\n%s", got)
	}
	m, _ = run(t, m, "down")
	if got := view(m); !strings.Contains(got, "detach: Ctrl-b d") {
		t.Errorf("title did not fall back to the configured key:\n%s", got)
	}
}

func TestCreatedNoticesSurviveAttach(t *testing.T) {
	f := &fake{instances: []instance.Info{{ID: "new123", Agent: "pi", Project: "/p"}}}
	m := newModel(fakeSystem(f))
	m, cmd := send(t, m, createdMsg{id: "new123", notices: []string{"widens the sandbox: env.pass"}})
	if cmd == nil {
		t.Fatal("create did not attach")
	}
	if got := view(m); !strings.Contains(got, "widens the sandbox") {
		t.Fatalf("creation notice missing:\n%s", got)
	}
	m, _ = send(t, m, attachedMsg{id: "new123"}) // a clean detach reports no notices
	if got := view(m); !strings.Contains(got, "widens the sandbox") {
		t.Errorf("the creation notice was dropped after a detach:\n%s", got)
	}
}

func TestPickerClearsStaleReadFailure(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	sys := fakeSystem(&fake{})
	sys.readDir = func(dir string) ([]os.DirEntry, error) {
		if dir == root {
			return nil, os.ErrPermission
		}
		return os.ReadDir(dir)
	}
	m := newModel(sys)
	m, _ = run(t, m, "n")
	if m.screen != screenPick || !strings.Contains(view(m), "cannot read") {
		t.Fatalf("screen = %v failure = %q", m.screen, m.failure)
	}
	m, _ = run(t, m, "left") // to the parent directory
	if m.failure != "" || strings.Contains(view(m), "cannot read") {
		t.Errorf("stale failure after a readable directory: %q", m.failure)
	}
}

func TestAttachCommandNamesProjectAndUsesOwnGroup(t *testing.T) {
	cmd := attachCommand("kandor", "abc123", "/home/me/myapp")
	if len(cmd.Args) != 3 || cmd.Args[0] != "kandor:myapp" || cmd.Args[1] != "attach" || cmd.Args[2] != "abc123" {
		t.Errorf("args = %v", cmd.Args)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Error("the attach client did not get its own process group")
	}
	for _, want := range []string{"KANDOR_NO_SUSPEND=1", "KANDOR_TITLE_SET=1", attach.ForegroundEnv + "=1"} {
		if !slices.Contains(cmd.Env, want) {
			t.Errorf("env %v missing %s", cmd.Env, want)
		}
	}
	if got := attachCommand("kandor", "abc123", "").Args[0]; got != "kandor" {
		t.Errorf("empty project title = %q, want kandor", got)
	}
}

// The brain pins the arguments of the instance it starts: kandor infers the
// rest (interactivity, pseudo-terminal) from --detach.
// The launch must not hand the brain's terminal to the child: bubbletea reads
// that fd too.
func TestInstanceCommandLeavesStdinNil(t *testing.T) {
	if cmd := instanceCommand("kandor", "/tmp/proj", "aider"); cmd.Stdin != nil {
		t.Errorf("the child inherited stdin %T", cmd.Stdin)
	}
	if got := instanceCommand("kandor", "/tmp/proj", "").Args; len(got) != 4 || got[3] != "--detach" {
		t.Errorf("args = %v", got)
	}
}

func TestStartInstancePassesAgentArgs(t *testing.T) {
	for _, c := range []struct{ agentName, want string }{
		{"aider", "/dev/null notty -C /tmp/proj --agent aider --detach"},
		{"", "/dev/null notty -C /tmp/proj --detach"},
	} {
		// The child must not inherit the brain's terminal: bubbletea reads it
		// too, and the instance gets its own pseudo-terminal anyway, so stdin
		// stays nil and the child gets /dev/null.
		script := stubExe(t, "fake-kandor",
			`printf '%s ' "$(readlink /proc/self/fd/0)"; if [ -t 0 ]; then printf 'tty'; else printf 'notty'; fi; printf ' %s\n' "$*"`+"\n")
		id, _, err := startInstance(script, "/tmp/proj", c.agentName)
		if err != nil {
			t.Fatalf("startInstance(%q): %v", c.agentName, err)
		}
		if id != c.want {
			t.Errorf("args = %q, want %q", id, c.want)
		}
	}
}

// Package brain runs the kandor brain: a host-side terminal UI that lists,
// creates and attaches to kandor instances.
package brain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	tea "charm.land/bubbletea/v2"

	"github.com/dlawregiets/kandor/internal/agent"
	"github.com/dlawregiets/kandor/internal/attach"
	"github.com/dlawregiets/kandor/internal/config"
	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

// Run starts the brain TUI.  It must run on the host, not inside a sandbox:
// it reads the host's instance registry, spawns new kandor instances and
// attaches the terminal to them.
func Run(instDir string, in io.Reader, out, errw io.Writer) int {
	if insideSandbox() {
		_, _ = fmt.Fprintln(errw, "kandor: error: kandor brain must run on the host, not inside a sandbox")
		return 1
	}
	fin, ok := in.(*os.File)
	fout, okOut := out.(*os.File)
	if !ok || !okOut || !pty.IsTerminal(fin.Fd()) {
		_, _ = fmt.Fprintln(errw, "kandor: error: brain needs an interactive terminal")
		return 1
	}
	file, err := config.Load(config.Locate(os.Getenv).TOML)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "kandor: error: %v\n", err)
		return 1
	}
	if _, err := attach.ParsePrefix(file.Instances.DetachKey); err != nil {
		_, _ = fmt.Fprintf(errw, "kandor: error: %v\n", err)
		return 1
	}
	m := newModel(newSystem(instDir, file.Instances.DetachKey))
	p := tea.NewProgram(m, tea.WithInput(fin), tea.WithOutput(fout))
	if _, err := p.Run(); err != nil {
		_, _ = fmt.Fprintf(errw, "kandor: error: %v\n", err)
		return 1
	}
	return 0
}

// procComm is the PID 1 command name; tests point it at a stub file.
var procComm = "/proc/1/comm"

// insideSandbox reports whether this process runs inside a bubblewrap
// sandbox: kandor's sandbox makes bwrap PID 1.
func insideSandbox() bool {
	comm, err := os.ReadFile(procComm)
	return err == nil && strings.TrimSpace(string(comm)) == "bwrap"
}

// system is the host side of the brain.  Tests replace its functions.
type system struct {
	instDir   string
	detachKey string

	list          func() ([]instance.Info, error)
	kill          func(socket string) error
	attach        func(id string) tea.Cmd
	initProject   func(dir string) tea.Cmd
	agentChoices  func(dir string) (defaultAgent string, known []string, err error)
	create        func(dir, agentName string) (id string, notices []string, err error)
	readDir       func(dir string) ([]os.DirEntry, error)
	projectExists func(dir string) bool
}

func newSystem(instDir, detachKey string) system {
	exe, _ := os.Executable()
	return system{
		instDir:   instDir,
		detachKey: detachKey,
		list:      func() ([]instance.Info, error) { return instance.List(instDir) },
		kill:      attach.Kill,
		attach: func(id string) tea.Cmd {
			// As a child process, the attach client owns its terminal, its
			// input reader and its own holding of the instance's detach key.
			// Its stderr is collected, so the TUI can show the warnings and
			// errors the child printed before the terminal came back.
			var noise bytes.Buffer
			project := ""
			if in, err := instance.Load(instDir, id); err == nil {
				project = in.Project
			}
			cmd := attachCommand(exe, id, project)
			cmd.Stderr = &noise
			return tea.Exec(&foregroundCmd{cmd: cmd}, func(err error) tea.Msg {
				return attachResult(id, noise.String(), err)
			})
		},
		initProject: func(dir string) tea.Cmd {
			cmd := exec.Command(exe, "-C", dir, "--init-project")
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return initDoneMsg{dir: dir, err: err}
			})
		},
		agentChoices: agentChoices,
		create: func(dir, agentName string) (string, []string, error) {
			return startInstance(exe, dir, agentName)
		},
		readDir: os.ReadDir,
		projectExists: func(dir string) bool {
			_, err := os.Stat(config.ProjectPath(dir))
			return err == nil
		},
	}
}

// attachCommand builds the attach client for the brain.  It runs in its own
// process group so tmux names the pane after the attached project instead of
// the brain, and attach takes the terminal foreground itself.
func attachCommand(exe, id, project string) *exec.Cmd {
	cmd := exec.Command(exe, "attach", id)
	title := "kandor"
	if project != "" {
		title += ":" + filepath.Base(project)
	}
	cmd.Args[0] = title
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), "KANDOR_NO_SUSPEND=1", "KANDOR_TITLE_SET=1", attach.ForegroundEnv+"=1")
	return cmd
}

// foregroundCmd runs the attach client and gives the terminal foreground back
// to the brain when the client exits, before bubbletea restores its terminal.
// This also covers a client killed without running its own cleanup.
type foregroundCmd struct {
	cmd   *exec.Cmd
	stdin io.Reader
}

func (c *foregroundCmd) SetStdin(r io.Reader) {
	if c.cmd.Stdin == nil {
		c.cmd.Stdin = r
	}
	c.stdin = r
}

func (c *foregroundCmd) SetStdout(w io.Writer) {
	if c.cmd.Stdout == nil {
		c.cmd.Stdout = w
	}
}

func (c *foregroundCmd) SetStderr(w io.Writer) {
	if c.cmd.Stderr == nil {
		c.cmd.Stderr = w
	}
}

func (c *foregroundCmd) Run() error {
	err := c.cmd.Run()
	if f, ok := c.stdin.(*os.File); ok && pty.IsTerminal(f.Fd()) {
		restoreForeground(f.Fd())
	}
	return err
}

func restoreForeground(fd uintptr) {
	mine := syscall.Getpgrp()
	cur, err := pty.ForegroundPgrp(fd)
	if err != nil || cur == mine {
		return
	}
	signal.Ignore(syscall.SIGTTOU)
	_ = pty.SetForegroundPgrp(fd, mine)
	signal.Reset(syscall.SIGTTOU)
}

// attachResult turns the attach child's exit status and stderr into the
// message the TUI shows.  An instance's own exit code is not an attach
// failure; kandor's own error line, or a killed client, is.
func attachResult(id, stderr string, err error) attachedMsg {
	msg := attachedMsg{id: id}
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if line == "" || line == "kandor: detached (instance still running)" {
			// The status line already says the instance is still running.
			continue
		}
		if text, ok := strings.CutPrefix(line, "kandor: error: "); ok {
			msg.err = errors.New(text)
			continue
		}
		msg.notices = append(msg.notices, strings.TrimPrefix(line, "kandor: "))
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
		err = nil
	}
	if msg.err == nil {
		msg.err = err
	}
	return msg
}

// agentChoices returns the default agent and the selectable agents for a
// project directory: built-ins plus any configured [agents.<name>] section
// from the user and project files.
func agentChoices(dir string) (string, []string, error) {
	user, err := config.Load(config.Locate(os.Getenv).TOML)
	if err != nil {
		return "", nil, err
	}
	proj, _, err := config.LoadProject(dir)
	if err != nil {
		return "", nil, err
	}
	def := "opencode"
	switch {
	case os.Getenv("KANDOR_AGENT") != "":
		def = os.Getenv("KANDOR_AGENT")
	case proj.DefaultAgent != "":
		def = proj.DefaultAgent
	case user.DefaultAgent != "":
		def = user.DefaultAgent
	}
	return def, agent.Known(user.Agents, proj.Agents), nil
}

// instanceCommand builds the `kandor -C DIR [--agent NAME] --detach` launch of
// a new instance.  Stdin stays nil, which gives the child /dev/null: the
// brain's terminal belongs to the TUI, and launchInstance gives a --detach
// instance its own pseudo-terminal anyway.
func instanceCommand(exe, dir, agentName string) *exec.Cmd {
	args := []string{"-C", dir}
	if agentName != "" {
		args = append(args, "--agent", agentName)
	}
	args = append(args, "--detach")
	return exec.Command(exe, args...)
}

// startInstance launches a detached kandor in dir, optionally with a
// specific agent, and returns its instance id plus any lines kandor printed
// to stderr (warnings, notices).
func startInstance(exe, dir, agentName string) (string, []string, error) {
	cmd := instanceCommand(exe, dir, agentName)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if notices := noticeLines(errb.String()); len(notices) > 0 {
			return "", nil, errors.New(strings.Join(notices, "; "))
		}
		return "", nil, err
	}
	id := strings.TrimSpace(out.String())
	if id == "" {
		return "", nil, errors.New("the new instance did not report an id")
	}
	return id, noticeLines(errb.String()), nil
}

// noticeLines splits kandor's stderr into one-line notices without the
// "kandor: " and "error: " prefixes.
func noticeLines(s string) []string {
	var lines []string
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); line != "" {
			line = strings.TrimPrefix(strings.TrimPrefix(line, "kandor: "), "error: ")
			lines = append(lines, line)
		}
	}
	return lines
}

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
	"strings"

	tea "charm.land/bubbletea/v2"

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
	prefix, err := attach.ParsePrefix(file.Instances.DetachKey)
	if err != nil {
		_, _ = fmt.Fprintf(errw, "kandor: error: %v\n", err)
		return 1
	}
	m := newModel(newSystem(instDir, prefix))
	p := tea.NewProgram(m, tea.WithInput(fin), tea.WithOutput(fout))
	if _, err := p.Run(); err != nil {
		_, _ = fmt.Fprintf(errw, "kandor: error: %v\n", err)
		return 1
	}
	return 0
}

// insideSandbox reports whether this process runs inside a bubblewrap
// sandbox: kandor's sandbox makes bwrap PID 1.
func insideSandbox() bool {
	comm, err := os.ReadFile("/proc/1/comm")
	return err == nil && strings.TrimSpace(string(comm)) == "bwrap"
}

// system is the host side of the brain.  Tests replace its functions.
type system struct {
	instDir string
	prefix  byte
	exe     string

	list          func() ([]instance.Info, error)
	kill          func(socket string) error
	attach        func(id string) tea.Cmd
	initProject   func(dir string) tea.Cmd
	create        func(dir string) (id string, notices []string, err error)
	readDir       func(dir string) ([]os.DirEntry, error)
	projectExists func(dir string) bool
}

func newSystem(instDir string, prefix byte) system {
	exe, _ := os.Executable()
	return system{
		instDir: instDir,
		prefix:  prefix,
		exe:     exe,
		list:    func() ([]instance.Info, error) { return instance.List(instDir) },
		kill:    attach.Kill,
		attach: func(id string) tea.Cmd {
			return tea.Exec(&attachSession{instDir: instDir, id: id, prefix: prefix}, func(err error) tea.Msg {
				return attachedMsg{id: id, err: err}
			})
		},
		initProject: func(dir string) tea.Cmd {
			cmd := exec.Command(exe, "-C", dir, "--init-project")
			return tea.ExecProcess(cmd, func(err error) tea.Msg {
				return initDoneMsg{dir: dir, err: err}
			})
		},
		create: func(dir string) (string, []string, error) {
			return startInstance(exe, dir)
		},
		readDir: os.ReadDir,
		projectExists: func(dir string) bool {
			_, err := os.Stat(config.ProjectPath(dir))
			return err == nil
		},
	}
}

// attachSession is a tea.ExecCommand that attaches the terminal to one
// instance in-process.  The detach notice is swallowed; the TUI reports the
// outcome after the terminal is handed back.
type attachSession struct {
	instDir        string
	id             string
	prefix         byte
	stdin          io.Reader
	stdout, stderr io.Writer
}

func (a *attachSession) SetStdin(r io.Reader)  { a.stdin = r }
func (a *attachSession) SetStdout(w io.Writer) { a.stdout = w }
func (a *attachSession) SetStderr(w io.Writer) { a.stderr = w }

func (a *attachSession) Run() error {
	info, err := instance.Load(a.instDir, a.id)
	if err != nil {
		return err
	}
	var noise bytes.Buffer
	_, err = attach.Run(info.Socket, a.prefix, a.stdin, a.stdout, &noise)
	return err
}

// startInstance launches a detached kandor in dir and returns its instance
// id plus any lines kandor printed to stderr (warnings, notices).
func startInstance(exe, dir string) (string, []string, error) {
	cmd := exec.Command(exe, "-C", dir, "--detach")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var notices []string
		for line := range strings.Lines(errb.String()) {
			if line = strings.TrimSpace(line); line != "" {
				notices = append(notices, strings.TrimPrefix(line, "kandor: error: "))
			}
		}
		if len(notices) > 0 {
			return "", nil, errors.New(strings.Join(notices, "; "))
		}
		return "", nil, err
	}
	id := strings.TrimSpace(out.String())
	if id == "" {
		return "", nil, errors.New("the new instance did not report an id")
	}
	var notices []string
	for line := range strings.Lines(errb.String()) {
		if line = strings.TrimSpace(line); line != "" {
			notices = append(notices, strings.TrimPrefix(line, "kandor: "))
		}
	}
	return id, notices, nil
}

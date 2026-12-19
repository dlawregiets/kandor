package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"text/tabwriter"

	"github.com/dlawregiets/kandor/internal/attach"
	"github.com/dlawregiets/kandor/internal/brain"
	"github.com/dlawregiets/kandor/internal/cli"
	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/paths"
	"github.com/dlawregiets/kandor/internal/pty"
)

// instanceDir is the registry directory for this user; it matches the
// runtime directory the sandbox gets inside.
func instanceDir() string {
	uid := os.Getuid()
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = "/run/user/" + strconv.Itoa(uid)
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "/"
	}
	runtimeDir = paths.ResolveMaybe(runtimeDir, cwd)
	if st, err := os.Stat(runtimeDir); err != nil || !st.IsDir() {
		runtimeDir = "/tmp/kandor-runtime"
	}
	return instance.Dir(runtimeDir, uid)
}

// terminalSize reports the caller's terminal size and whether stdin is an
// interactive terminal, so the instance starts with the right terminal modes.
// Only stdin decides interactivity: with a redirected stdout such as
// `kandor run > log` the attach client still raw-modes the terminal on stdin,
// so the instance needs its own pseudo-terminal to echo and edit lines.  The
// size is refined from stdout when it is a terminal too, and stays the
// 24x80 default otherwise, as for `kandor --detach </dev/null`.
func terminalSize(stdin io.Reader, stdout io.Writer) (rows, cols uint16, tty bool) {
	rows, cols = 24, 80
	in, ok := stdin.(*os.File)
	if !ok || !pty.IsTerminal(in.Fd()) {
		return rows, cols, false
	}
	if out, ok := stdout.(*os.File); ok && pty.IsTerminal(out.Fd()) {
		if r, c, ok := pty.GetWinsize(out.Fd()); ok {
			return r, c, true
		}
	}
	if r, c, ok := pty.GetWinsize(in.Fd()); ok {
		return r, c, true
	}
	return rows, cols, true
}

func resolveInstance(dir, id string) (instance.Info, error) {
	if id != "" {
		return instance.Load(dir, id)
	}
	list, err := instance.List(dir)
	if err != nil {
		return instance.Info{}, err
	}
	if len(list) == 0 {
		return instance.Info{}, errors.New("no running instances")
	}
	return list[0], nil
}

// detachPrefix returns the attach detach prefix recorded when the instance
// started. Entries from before the key was recorded use the default.
func detachPrefix(info instance.Info) (byte, error) {
	return attach.ParsePrefix(info.DetachKey)
}

// runCommand handles kandor list, attach and kill, which need no sandbox
// configuration and work without a project directory.
func runCommand(pre cli.Request, stdin io.Reader, stdout, stderr io.Writer) int {
	o := output{stdout, stderr}
	dir := instanceDir()
	switch pre.Command {
	case "list":
		list, err := instance.List(dir)
		if err != nil {
			return o.fail(err)
		}
		if len(list) == 0 {
			_, _ = fmt.Fprintln(stdout, "no running instances")
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tAGENT\tSTARTED\tPROJECT")
		for _, in := range list {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", in.ID, in.Agent, in.Started.Format("2006-01-02 15:04:05"), in.Project)
		}
		if err := tw.Flush(); err != nil {
			return o.fail(err)
		}
		return 0
	case "attach":
		info, err := resolveInstance(dir, pre.Instance)
		if err != nil {
			return o.fail(err)
		}
		prefix, err := detachPrefix(info)
		if err != nil {
			return o.fail(err)
		}
		code, err := attach.Run(info.Socket, prefix, stdin, stdout, stderr)
		if err != nil {
			return o.fail(err)
		}
		return code
	case "brain":
		return brain.Run(dir, stdin, stdout, stderr)
	case "kill":
		if pre.Instance == "" {
			return o.fail(errors.New("kill requires an instance id"))
		}
		info, err := resolveInstance(dir, pre.Instance)
		if err != nil {
			return o.fail(err)
		}
		if err := attach.Kill(info.Socket); err != nil {
			return o.fail(err)
		}
		return 0
	}
	return o.fail(errors.New("unknown command"))
}

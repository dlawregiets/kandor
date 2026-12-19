package brain

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"

	"github.com/dlawregiets/kandor/internal/pty"
)

func TestHelperBrainForegroundSession(t *testing.T) {
	if os.Getenv("KANDOR_BRAIN_FG_SESSION") == "" {
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperBrainForegroundChild$")
	cmd.Env = append(os.Environ(), "KANDOR_BRAIN_FG_CHILD=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := (&foregroundCmd{cmd: cmd, stdin: os.Stdin}).Run(); err == nil {
		os.Exit(2)
	}
	pgrp, err := pty.ForegroundPgrp(0)
	if err != nil || pgrp != syscall.Getpgrp() {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestHelperBrainForegroundChild(t *testing.T) {
	if os.Getenv("KANDOR_BRAIN_FG_CHILD") == "" {
		return
	}
	signal.Ignore(syscall.SIGTTOU)
	if err := pty.SetForegroundPgrp(0, syscall.Getpgrp()); err != nil {
		os.Exit(4)
	}
	signal.Reset(syscall.SIGTTOU)
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	os.Exit(5)
}

// foregroundCmd gives the terminal foreground back to the brain even when the
// attach client dies while holding it.
func TestForegroundCmdRestoresAfterChildKilled(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperBrainForegroundSession$")
	cmd.Env = append(os.Environ(), "KANDOR_BRAIN_FG_SESSION=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper failed: %v", err)
	}
}

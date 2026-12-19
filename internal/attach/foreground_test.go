package attach

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/dlawregiets/kandor/internal/pty"
)

func TestHelperForegroundSession(t *testing.T) {
	if os.Getenv("KANDOR_ATTACH_FG_SESSION") == "" {
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperForegroundChild$")
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_FG_CHILD=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestHelperForegroundChild(t *testing.T) {
	if os.Getenv("KANDOR_ATTACH_FG_CHILD") == "" {
		return
	}
	restore := takeForeground(0)
	got, err := pty.ForegroundPgrp(0)
	if err != nil || got != syscall.Getpgrp() {
		os.Exit(2)
	}
	restore()
	restored, err := pty.ForegroundPgrp(0)
	if err != nil || restored == syscall.Getpgrp() || restored <= 0 {
		os.Exit(3)
	}
	os.Exit(0)
}

// The brain's attach client takes the terminal foreground from the session
// leader and gives it back when it returns.
func TestTakeForegroundSwitchesAndRestores(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperForegroundSession$")
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_FG_SESSION=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper failed: %v", err)
	}
}

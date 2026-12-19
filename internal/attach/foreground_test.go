package attach

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

func TestHelperForegroundSession(t *testing.T) {
	if os.Getenv("KANDOR_ATTACH_FG_SESSION") == "" {
		return
	}
	childTest := "^TestHelperForegroundChild$"
	if os.Getenv("KANDOR_ATTACH_FG_RUN") != "" {
		childTest = "^TestHelperAttachProcess$"
	}
	cmd := exec.Command(os.Args[0], "-test.run="+childTest)
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_FG_CHILD=1")
	if os.Getenv("KANDOR_ATTACH_FG_RUN") != "" {
		cmd.Env = append(cmd.Env, "KANDOR_ATTACH_HELPER=1")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
	if os.Getenv("KANDOR_ATTACH_FG_RUN") != "" {
		pgrp, err := pty.ForegroundPgrp(0)
		if err != nil || pgrp != syscall.Getpgrp() {
			os.Exit(5)
		}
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

// Run with ForegroundEnv moves the terminal foreground to the attach client
// and restores it to the parent when the detach key returns.
func TestRunWithForegroundEnvTakesAndRestoresForeground(t *testing.T) {
	sock, done := startFake(t, func(conn net.Conn, _ instance.Control) {
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
		br := bufio.NewReader(conn)
		for {
			if _, _, err := instance.ReadFrame(br); err != nil {
				return
			}
		}
	})
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperForegroundSession$")
	cmd.Env = append(os.Environ(),
		"KANDOR_ATTACH_FG_SESSION=1", "KANDOR_ATTACH_FG_RUN=1",
		"KANDOR_ATTACH_SOCK="+sock, "KANDOR_ATTACH_PREFIX=ctrl-b", ForegroundEnv+"=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(waitDone)
	}()
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		fg, err := pty.ForegroundPgrp(master.Fd())
		if err == nil && fg != cmd.Process.Pid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the attach client did not take the terminal foreground")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := master.Write([]byte{0x02, 'd'}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waitDone:
		reaped = true
		if waitErr != nil {
			t.Fatalf("session helper failed: %v", waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the attach client did not exit after the detach key")
	}
	<-done
}

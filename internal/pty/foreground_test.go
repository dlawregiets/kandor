package pty

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperWinchChild(t *testing.T) {
	if os.Getenv("KANDOR_PTY_HELPER") == "" {
		return
	}
	pgrp, err := ForegroundPgrp(0)
	if err != nil || pgrp != syscall.Getpgrp() {
		fmt.Fprintf(os.Stderr, "ForegroundPgrp(0) = %d, %v; want %d\n", pgrp, err, syscall.Getpgrp())
		os.Exit(1)
	}
	if err := SetForegroundPgrp(0, pgrp); err != nil {
		fmt.Fprintf(os.Stderr, "SetForegroundPgrp: %v\n", err)
		os.Exit(1)
	}
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	fmt.Println("ready")
	<-winch
	fmt.Println("got")
	os.Exit(0)
}

func TestSignalForeground(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	var reaped bool
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWinchChild$")
	cmd.Env = append(os.Environ(), "KANDOR_PTY_HELPER=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	lines := make(chan string, 4)
	go func() {
		br := bufio.NewReader(master)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			lines <- strings.TrimSpace(line)
		}
	}()
	waitLine := func(want string) {
		t.Helper()
		select {
		case got := <-lines:
			if got != want {
				t.Fatalf("line = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %q", want)
		}
	}
	waitLine("ready")
	if err := SignalForeground(master.Fd(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	waitLine("got")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	reaped = true
}

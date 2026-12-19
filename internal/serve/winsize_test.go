package serve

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

	"github.com/dlawregiets/kandor/internal/pty"
)

func TestHelperWinchChild(t *testing.T) {
	if os.Getenv("KANDOR_SERVE_HELPER") == "" {
		return
	}
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	fmt.Println("ready")
	<-winch
	fmt.Println("got")
	os.Exit(0)
}

func TestApplyWinsizeRedrawsOnSameSize(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	if err := pty.SetWinsize(master.Fd(), 30, 100); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWinchChild$")
	cmd.Env = append(os.Environ(), "KANDOR_SERVE_HELPER=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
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
	applyWinsize(master, 30, 100)
	waitLine("got")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	reaped = true
}

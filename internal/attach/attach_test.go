package attach

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

func startFake(t *testing.T, handle func(conn net.Conn, ctl instance.Control)) (string, <-chan struct{}) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			return
		}
		var ctl instance.Control
		if json.Unmarshal(line, &ctl) != nil {
			return
		}
		handle(conn, ctl)
	}()
	return sock, done
}

func TestAttachOutputAndExit(t *testing.T) {
	sock, done := startFake(t, func(conn net.Conn, ctl instance.Control) {
		if ctl.Cmd != "attach" {
			t.Errorf("cmd = %q", ctl.Cmd)
		}
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
		_ = instance.WriteFrame(conn, instance.FrameOutput, []byte("hello"))
		ex, _ := json.Marshal(instance.Exit{Code: 7, Warnings: []string{"careful"}})
		_ = instance.WriteFrame(conn, instance.FrameExit, ex)
	})
	var out, errs bytes.Buffer
	code, err := Run(sock, DefaultPrefix, strings.NewReader(""), &out, &errs)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if code != 7 {
		t.Errorf("code = %d, want 7", code)
	}
	if out.String() != "hello" {
		t.Errorf("output = %q", out.String())
	}
	if !strings.Contains(errs.String(), "careful") {
		t.Errorf("warning missing from %q", errs.String())
	}
}

func TestParsePrefix(t *testing.T) {
	for _, c := range []struct {
		in   string
		want byte
		err  bool
	}{
		{"", DefaultPrefix, false},
		{"ctrl-a", 0x01, false},
		{"C-b", 0x02, false},
		{"CTRL-Z", 0x1a, false},
		{"none", 0, false},
		{"off", 0, false},
		{"ctrl-1", 0, true},
		{"ctrl-h", 0, true},
		{"ctrl-i", 0, true},
		{"ctrl-j", 0, true},
		{"ctrl-m", 0, true},
		{"bogus", 0, true},
	} {
		got, err := ParsePrefix(c.in)
		if (err != nil) != c.err || (err == nil && got != c.want) {
			t.Errorf("ParsePrefix(%q) = %v, %v; want %v, err=%v", c.in, got, err, c.want, c.err)
		}
	}
}

func TestKill(t *testing.T) {
	sock, done := startFake(t, func(conn net.Conn, ctl instance.Control) {
		if ctl.Cmd != "kill" {
			t.Errorf("cmd = %q", ctl.Cmd)
		}
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
	})
	if err := Kill(sock); err != nil {
		t.Fatal(err)
	}
	<-done
}

// A supervisor that never confirms the stop must not block kill forever.
func TestKillTimesOut(t *testing.T) {
	old := killWait
	killWait = 200 * time.Millisecond
	t.Cleanup(func() { killWait = old })
	hold := make(chan struct{})
	// The fake keeps the connection open, so only the deadline ends the wait.
	time.AfterFunc(5*killWait, func() { close(hold) })
	sock, done := startFake(t, func(net.Conn, instance.Control) { <-hold })
	start := time.Now()
	err := Kill(sock)
	waited := time.Since(start)
	<-done
	if err == nil || !strings.Contains(err.Error(), "did not confirm the stop") {
		t.Fatalf("Kill = %v, want a confirmation timeout", err)
	}
	if waited > 3*killWait {
		t.Errorf("Kill waited %v, want the killWait deadline", waited)
	}
}

// Ctrl-z must not stop an attach client that no shell job can resume, such as
// one kandor brain started.
func TestAttachSuspendDisabledByEnv(t *testing.T) {
	t.Setenv("KANDOR_NO_SUSPEND", "1")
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
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	// The notice the client writes to the terminal appears on the master.
	typed := make(chan string, 1)
	go func() {
		var seen strings.Builder
		buf := make([]byte, 1024)
		for {
			n, err := master.Read(buf)
			seen.Write(buf[:n])
			if strings.Contains(seen.String(), "suspend is off") {
				typed <- seen.String()
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = master.Write([]byte{0x1a}) // Ctrl-z
		time.Sleep(100 * time.Millisecond)
		_, _ = master.Write([]byte{0x02, 'd'}) // the default detach key
	}()
	var errs bytes.Buffer
	if code, err := Run(sock, DefaultPrefix, slave, slave, &errs); err != nil || code != 0 {
		t.Fatalf("Run = %d, %v", code, err)
	}
	<-done
	select {
	case s := <-typed:
		if !strings.Contains(s, "kandor: Ctrl-z suspend is off inside kandor brain; use the detach key") {
			t.Errorf("terminal output = %q", s)
		}
	case <-time.After(2 * time.Second):
		t.Error("no suspend notice reached the terminal")
	}
}

// A redirected stdout must not turn off terminal handling on stdin: the
// detach key still works with `kandor attach ID > log`.
func TestAttachDetachKeyWithRedirectedStdout(t *testing.T) {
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
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = master.Write([]byte{0x02, 'd'}) // the default detach key
	}()
	var out, errs bytes.Buffer
	doneRun := make(chan error, 1)
	go func() {
		_, err := Run(sock, DefaultPrefix, slave, &out, &errs)
		doneRun <- err
	}()
	select {
	case err := <-doneRun:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the detach key did not detach with a redirected stdout")
	}
	<-done
	if !strings.Contains(errs.String(), "detached") {
		t.Errorf("stderr = %q, want the detach notice", errs.String())
	}
	// Raw mode turns off the local echo, and the child's echo follows stdout,
	// so the user must be told why typing looks dead.
	if !strings.Contains(errs.String(), "stdout is redirected") {
		t.Errorf("stderr = %q, want the redirected-stdout warning", errs.String())
	}
}

func TestAttachDetachFrame(t *testing.T) {
	sock, done := startFake(t, func(conn net.Conn, _ instance.Control) {
		_, _ = conn.Write([]byte("{\"ok\":true}\n"))
		_ = instance.WriteFrame(conn, instance.FrameDetach, []byte("output queue full"))
	})
	var out, errs bytes.Buffer
	code, err := Run(sock, DefaultPrefix, strings.NewReader(""), &out, &errs)
	<-done
	if err != nil || code != 0 {
		t.Errorf("Run = %d, %v, want a normal detach", code, err)
	}
	if !strings.Contains(errs.String(), "output queue full") || !strings.Contains(errs.String(), "instance still running") {
		t.Errorf("detach notice = %q", errs.String())
	}
}

func TestAttachRefused(t *testing.T) {
	sock, done := startFake(t, func(conn net.Conn, _ instance.Control) {
		_, _ = conn.Write([]byte("{\"error\":\"already attached\"}\n"))
	})
	code, err := Run(sock, DefaultPrefix, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	<-done
	if code == 0 || err == nil || !strings.Contains(err.Error(), "already attached") {
		t.Errorf("Run = %d, %v", code, err)
	}
}

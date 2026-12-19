package attach

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

func TestHelperAttachProcess(t *testing.T) {
	if os.Getenv("KANDOR_ATTACH_HELPER") == "" {
		return
	}
	prefix, err := ParsePrefix(os.Getenv("KANDOR_ATTACH_PREFIX"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code, err := Run(os.Getenv("KANDOR_ATTACH_SOCK"), prefix, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func TestAttachSuspendsOnCtrlZ(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var done chan struct{}
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	})
	got := make(chan []byte, 16)
	resizes := make(chan [2]uint16, 1)
	done = make(chan struct{})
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
		if json.Unmarshal(line, &ctl) != nil || ctl.Cmd != "attach" {
			t.Errorf("handshake = %q", line)
			return
		}
		if _, err := conn.Write([]byte("{\"ok\":true}\n")); err != nil {
			return
		}
		for {
			typ, payload, err := instance.ReadFrame(conn)
			if err != nil {
				return
			}
			switch typ {
			case instance.FrameInput:
				select {
				case got <- append([]byte(nil), payload...):
				default:
				}
			case instance.FrameResize:
				if rows, cols, ok := instance.DecodeResize(payload); ok {
					resizes <- [2]uint16{rows, cols}
				}
			}
		}
	}()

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
	go func() { _, _ = io.Copy(io.Discard, master) }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAttachProcess$")
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_HELPER=1", "KANDOR_ATTACH_PREFIX=ctrl-k", "KANDOR_ATTACH_SOCK="+sock)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			var ws syscall.WaitStatus
			_, _ = syscall.Wait4(pid, &ws, 0, nil)
		}
	})

	wait := func(flags int) (syscall.WaitStatus, error) {
		type result struct {
			ws  syscall.WaitStatus
			err error
		}
		ch := make(chan result, 1)
		go func() {
			var ws syscall.WaitStatus
			_, err := syscall.Wait4(pid, &ws, flags, nil)
			ch <- result{ws, err}
		}()
		select {
		case r := <-ch:
			return r.ws, r.err
		case <-time.After(5 * time.Second):
			return 0, fmt.Errorf("timed out waiting for the attach client")
		}
	}
	expectInput := func(want string) {
		t.Helper()
		select {
		case p := <-got:
			if string(p) != want {
				t.Fatalf("input frame = %q, want %q", p, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for input %q", want)
		}
	}

	if _, err := master.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	expectInput("a")
	if _, err := master.Write([]byte("\x1b[122;5:1u")); err != nil {
		t.Fatal(err)
	}
	ws, err := wait(syscall.WUNTRACED)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Stopped() {
		t.Fatalf("attach client did not stop: status %#x", ws)
	}
	if term, err := pty.GetTermios(slave.Fd()); err != nil {
		t.Fatal(err)
	} else if term.Lflag&syscall.ICANON == 0 {
		t.Errorf("terminal still raw while client is stopped")
	}

	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Write([]byte("b")); err != nil {
		t.Fatal(err)
	}
	select {
	case gotSize := <-resizes:
		if gotSize != [2]uint16{30, 100} {
			t.Errorf("resize after resume = %v", gotSize)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for resize after resume")
	}
	expectInput("b")
	if term, err := pty.GetTermios(slave.Fd()); err != nil {
		t.Fatal(err)
	} else if term.Lflag&(syscall.ICANON|syscall.ECHO) != 0 {
		t.Errorf("terminal not raw after resume")
	}
	if _, err := master.Write([]byte("\x1b[120;1u")); err != nil {
		t.Fatal(err)
	}
	expectInput("\x1b[120;1u")

	// Prefix press, its release, then plain-key d (all CSI u with events).
	if _, err := master.Write([]byte("\x1b[107;5:1u\x1b[107;5:3u\x1b[100;1u")); err != nil {
		t.Fatal(err)
	}
	ws, err = wait(0)
	if err != nil {
		t.Fatal(err)
	}
	reaped = true
	if !ws.Exited() || ws.ExitStatus() != 0 {
		t.Errorf("attach exit status = %v", ws)
	}
}

func inputServer(t *testing.T) (string, chan string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	connDone := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case <-connDone:
		case <-time.After(time.Second):
		}
	})
	got := make(chan string, 8)
	go func() {
		defer close(connDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		br := bufio.NewReader(conn)
		line, err := br.ReadBytes('\n')
		if err != nil {
			return
		}
		var ctl instance.Control
		if json.Unmarshal(line, &ctl) != nil || ctl.Cmd != "attach" {
			return
		}
		if _, err := conn.Write([]byte("{\"ok\":true}\n")); err != nil {
			return
		}
		for {
			typ, payload, err := instance.ReadFrame(br)
			if err != nil {
				return
			}
			if typ == instance.FrameInput {
				select {
				case got <- string(payload):
				default:
				}
			}
		}
	}()
	return sock, got
}

func startAttachClient(t *testing.T, sock, prefix string) (*os.File, func() (syscall.WaitStatus, error)) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, master) }()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAttachProcess$")
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_HELPER=1", "KANDOR_ATTACH_PREFIX="+prefix, "KANDOR_ATTACH_SOCK="+sock)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	reaped := false
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
		if !reaped {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			var ws syscall.WaitStatus
			_, _ = syscall.Wait4(pid, &ws, 0, nil)
		}
	})
	wait := func() (syscall.WaitStatus, error) {
		type result struct {
			ws  syscall.WaitStatus
			err error
		}
		ch := make(chan result, 1)
		go func() {
			var ws syscall.WaitStatus
			_, err := syscall.Wait4(pid, &ws, 0, nil)
			ch <- result{ws, err}
		}()
		select {
		case r := <-ch:
			if r.err == nil {
				reaped = true
			}
			return r.ws, r.err
		case <-time.After(5 * time.Second):
			return 0, fmt.Errorf("timed out waiting for the attach client")
		}
	}
	return master, wait
}

func expectAttachInput(t *testing.T, got <-chan string, want string) {
	t.Helper()
	select {
	case p := <-got:
		if p != want {
			t.Fatalf("input = %q, want %q", p, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for input %q", want)
	}
}

// With the detach key disabled, Ctrl-z must reach the sandboxed process
// instead of suspending the attach client.
func TestAttachForwardsCtrlZWithNoDetachPrefix(t *testing.T) {
	sock, got := inputServer(t)
	master, _ := startAttachClient(t, sock, "none")
	if _, err := master.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "a")
	for _, seq := range []string{"\x1a", "\x1b[122;5u"} {
		if _, err := master.Write([]byte(seq)); err != nil {
			t.Fatal(err)
		}
		expectAttachInput(t, got, seq)
	}
}

// The raw-byte default detach path: a doubled prefix passes one literal
// prefix, an unknown prefixed key is dropped, and prefix+d detaches cleanly.
func TestAttachRawPrefixForwardAndDetach(t *testing.T) {
	sock, got := inputServer(t)
	master, wait := startAttachClient(t, sock, "ctrl-b")
	if _, err := master.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "a")
	if _, err := master.Write([]byte("\x02\x02")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "\x02")
	if _, err := master.Write([]byte("\x02xz")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "z")
	// An unknown key after the prefix is swallowed whole, including multi-byte
	// runes and escape sequences.
	if _, err := master.Write([]byte("\x02é")); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Write([]byte("z")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "z")
	if _, err := master.Write([]byte("\x02\x1b[A")); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Write([]byte("z")); err != nil {
		t.Fatal(err)
	}
	expectAttachInput(t, got, "z")
	if _, err := master.Write([]byte("\x02d")); err != nil {
		t.Fatal(err)
	}
	ws, err := wait()
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Exited() || ws.ExitStatus() != 0 {
		t.Errorf("attach exit status = %v", ws)
	}
}

// A raw ESC sequence must not hide a detach prefix that follows it in the
// same read.
func TestAttachRawPrefixAfterEscapeSequence(t *testing.T) {
	for _, tc := range []struct {
		name string
		seq  string
	}{
		{"escape sequence", "\x1bOP"},
		{"lone escape", "\x1b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock, got := inputServer(t)
			master, wait := startAttachClient(t, sock, "ctrl-b")
			if _, err := master.Write([]byte("a")); err != nil {
				t.Fatal(err)
			}
			expectAttachInput(t, got, "a")
			if _, err := master.Write([]byte(tc.seq + "\x02\x02")); err != nil {
				t.Fatal(err)
			}
			expectAttachInput(t, got, tc.seq)
			expectAttachInput(t, got, "\x02")
			if _, err := master.Write([]byte(tc.seq + "\x02d")); err != nil {
				t.Fatal(err)
			}
			ws, err := wait()
			if err != nil {
				t.Fatal(err)
			}
			if !ws.Exited() || ws.ExitStatus() != 0 {
				t.Errorf("attach exit status = %v", ws)
			}
		})
	}
}

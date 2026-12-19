package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/cli"
	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

func TestCommandListEmpty(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	code, out, errs := call(t, "list")
	if code != 0 || !strings.Contains(out, "no running instances") {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
}

func TestCommandListShowsInstance(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	dir := instance.Dir(run, os.Getuid())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := instance.Info{
		ID:      "abc123",
		PID:     os.Getpid(),
		Socket:  filepath.Join(dir, "abc123.sock"),
		Project: "/tmp/project",
		Agent:   "opencode",
		Started: time.Now(),
	}
	if err := instance.Save(dir, in); err != nil {
		t.Fatal(err)
	}
	code, out, errs := call(t, "list")
	if code != 0 || !strings.Contains(out, "abc123") || !strings.Contains(out, "opencode") || !strings.Contains(out, "/tmp/project") {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
}

func TestInvalidDetachKey(t *testing.T) {
	configFile(t, "")
	code, _, errs := call(t, "--dry-run", "--detach-key", "bogus")
	if code != 1 || !strings.Contains(errs, "invalid detach key") {
		t.Errorf("invalid detach key = %d, %q", code, errs)
	}
}

func TestCommandAttachNoInstance(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	code, _, errs := call(t, "attach")
	if code != 1 || !strings.Contains(errs, "no running instances") {
		t.Errorf("attach = %d, %q", code, errs)
	}
	code, _, errs = call(t, "kill", "nope")
	if code != 1 || !strings.Contains(errs, `no instance "nope"`) {
		t.Errorf("kill = %d, %q", code, errs)
	}
}

func TestDetachPrefix(t *testing.T) {
	// Attach uses the key recorded by the instance; precedence over the
	// current configuration is covered by TestAttachUsesRecordedDetachKey.
	prefix, err := detachPrefix(instance.Info{DetachKey: "ctrl-a"})
	if err != nil || prefix != 0x01 {
		t.Errorf("recorded key: prefix = %v, err = %v, want ctrl-a", prefix, err)
	}
	// Entries written before the key was stored use the default.
	prefix, err = detachPrefix(instance.Info{})
	if err != nil || prefix != 0x02 {
		t.Errorf("default key: prefix = %v, err = %v, want ctrl-b", prefix, err)
	}
	if _, err := detachPrefix(instance.Info{DetachKey: "bogus"}); err == nil {
		t.Error("an invalid recorded key was accepted")
	}
}

func TestTerminalSize(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if err := pty.SetWinsize(slave.Fd(), 30, 100); err != nil {
		t.Fatal(err)
	}
	// A redirected stdout must not make the instance non-interactive: the
	// attach client raw-modes this terminal, so the child has to echo.
	rows, cols, tty := terminalSize(slave, &bytes.Buffer{})
	if !tty {
		t.Error("a terminal on stdin with a redirected stdout reported non-interactive")
	}
	// Without a terminal on stdout the size comes from stdin.
	if rows != 30 || cols != 100 {
		t.Errorf("size = %dx%d, want 30x100 from stdin", rows, cols)
	}
	if _, _, tty := terminalSize(strings.NewReader(""), slave); tty {
		t.Error("piped stdin reported interactive")
	}
	if _, _, tty := terminalSize(slave, slave); !tty {
		t.Error("terminal stdout not reported interactive")
	}
}

func TestAttachUsesRecordedDetachKey(t *testing.T) {
	configFile(t, "[instances]\ndetach_key = \"ctrl-x\"\n")
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	dir := instance.Dir(run, os.Getuid())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "abc123"
	sock := instance.SocketPath(dir, id)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	start, err := instance.ProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Save(dir, instance.Info{
		ID: id, PID: os.Getpid(), PIDStart: start, Socket: sock, DetachKey: "ctrl-a",
	}); err != nil {
		t.Fatal(err)
	}
	inputs := make(chan string, 8)
	go func() {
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
				inputs <- string(payload)
			}
		}
	}()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	go func() { _, _ = io.Copy(io.Discard, master) }()
	code := make(chan int, 1)
	go func() {
		var errs strings.Builder
		code <- runCommand(cli.Request{Command: "attach", Instance: id}, slave, slave, &errs)
	}()
	if _, err := master.Write([]byte("z")); err != nil {
		t.Fatal(err)
	}
	if got := <-inputs; got != "z" {
		t.Fatalf("input = %q, want z", got)
	}
	// The recorded ctrl-a prefix wins: ctrl-x from the config is literal input.
	if _, err := master.Write([]byte("\x18")); err != nil {
		t.Fatal(err)
	}
	if got := <-inputs; got != "\x18" {
		t.Fatalf("input = %q, want literal ctrl-x", got)
	}
	if _, err := master.Write([]byte("\x01d")); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("attach exit = %d, want 0", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not detach with the recorded key")
	}
}

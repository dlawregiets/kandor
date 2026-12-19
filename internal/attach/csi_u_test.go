package attach

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

// On a terminal that encodes Ctrl-b as a CSI u sequence, pressing the detach
// prefix twice must forward one literal prefix and disarm, so the next key
// reaches the agent instead of detaching or being swallowed.
func TestAttachDecodedDoublePrefixForwardsLiteral(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	done := make(chan struct{})
	connDone := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case <-connDone:
		case <-time.After(time.Second):
		}
	})
	go func() {
		defer close(done)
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
		var input strings.Builder
		for {
			typ, payload, err := instance.ReadFrame(br)
			if err != nil {
				return
			}
			if typ != instance.FrameInput {
				continue
			}
			input.Write(payload)
			if strings.Contains(input.String(), "d") {
				select {
				case got <- input.String():
				default:
				}
				_ = instance.WriteFrame(conn, instance.FrameExit, []byte(`{"code":0}`))
				return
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
	go func() { _, _ = io.Copy(io.Discard, master) }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAttachProcess$")
	cmd.Env = append(os.Environ(), "KANDOR_ATTACH_HELPER=1", "KANDOR_ATTACH_PREFIX=ctrl-b", "KANDOR_ATTACH_SOCK="+sock)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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

	// Two CSI u Ctrl-b sequences, then a letter 'd' that must reach the
	// agent as input, not detach.
	seq := []byte("\x1b[98;5u\x1b[98;5u" + "d")
	if _, err := master.Write(seq); err != nil {
		t.Fatal(err)
	}
	select {
	case in := <-got:
		want := "\x02" + "d"
		if in != want {
			t.Errorf("instance received %q, want %q", in, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for input forwarded to the instance")
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case err := <-waitDone:
		reaped = true
		if err != nil {
			t.Errorf("attach client exited with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach client did not exit after the instance exit frame")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

package attach

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dlawregiets/kandor/internal/instance"
)

func startFake(t *testing.T, handle func(conn net.Conn, ctl instance.Control)) (string, <-chan struct{}) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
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

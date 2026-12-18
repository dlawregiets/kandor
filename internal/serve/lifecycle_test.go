package serve

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
)

// startSupervisor launches a supervisor for argv in a temporary instance
// directory and returns it with its exit status channel.
func startSupervisor(t *testing.T, argv []string, tty bool) (*supervisor, chan int) {
	t.Helper()
	return startSupervisorReq(t, Request{Argv: argv, Tty: tty})
}

func startSupervisorReq(t *testing.T, req Request) (*supervisor, chan int) {
	t.Helper()
	if req.Project == "" {
		req.Project = t.TempDir()
	}
	if req.InstanceDir == "" {
		req.InstanceDir = req.Project
	}
	if req.Rows == 0 {
		req.Rows, req.Cols = 24, 80
	}
	s, err := launch(req)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	done := make(chan int, 1)
	finished := make(chan struct{})
	go func() {
		done <- s.run()
		close(finished)
	}()
	t.Cleanup(func() {
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			_ = s.child.Process.Kill()
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
			}
		}
	})
	return s, done
}

// attachTo connects to an instance's socket and sends an attach control line.
func attachTo(t *testing.T, s *supervisor) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("unix", s.sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// A read that never arrives must fail the test, not hang it.
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	t.Cleanup(func() { _ = conn.Close() })
	buf := make([]byte, 0, 16)
	ctl := instance.Control{Cmd: "attach", Rows: 24, Cols: 80}
	buf = append(buf, mustJSON(t, ctl)...)
	buf = append(buf, '\n')
	if _, err := conn.Write(buf); err != nil {
		t.Fatalf("write control: %v", err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	var reply instance.Reply
	if err := json.Unmarshal(line, &reply); err != nil || !reply.OK {
		t.Fatalf("attach reply = %q, %v", line, err)
	}
	return conn, br
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// readUntilExit collects output frames until the exit frame arrives.
func readUntilExit(t *testing.T, br *bufio.Reader) (string, instance.Exit) {
	t.Helper()
	var out strings.Builder
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		switch typ {
		case instance.FrameOutput:
			out.Write(payload)
		case instance.FrameExit:
			var ex instance.Exit
			if err := json.Unmarshal(payload, &ex); err != nil {
				t.Fatalf("exit frame: %v", err)
			}
			return out.String(), ex
		}
	}
}

func waitExit(t *testing.T, done chan int, want int) {
	t.Helper()
	select {
	case code := <-done:
		if code != want {
			t.Errorf("supervisor exit = %d, want %d", code, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not exit")
	}
}

func TestSupervisorDeliversOutputAndExitCode(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sh", "-c", "printf hello; exit 3"}, false)
	_, br := attachTo(t, s)
	out, ex := readUntilExit(t, br)
	if !strings.Contains(out, "hello") {
		t.Errorf("output = %q", out)
	}
	if ex.Code != 3 {
		t.Errorf("exit code = %d, want 3", ex.Code)
	}
	waitExit(t, done, 0)
	if _, err := os.Stat(filepath.Join(s.req.InstanceDir, s.id+".json")); !os.IsNotExist(err) {
		t.Errorf("instance registry entry was not removed: %v", err)
	}
}

func TestSupervisorReplaysScrollbackOnReattach(t *testing.T) {
	// The child prints "first", then blocks on stdin; the first client
	// detaches after reading it, and the second must receive it again from
	// the scrollback before feeding the input that lets the child exit.
	s, done := startSupervisor(t, []string{"/bin/sh", "-c", "printf first; read x; printf second"}, false)
	conn, br := attachTo(t, s)
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ == instance.FrameOutput && strings.Contains(string(payload), "first") {
			break
		}
	}
	_ = conn.Close()

	conn2, br2 := attachTo(t, s)
	if err := instance.WriteFrame(conn2, instance.FrameInput, []byte("ok\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if err := instance.WriteFrame(conn2, instance.FrameEOF, nil); err != nil {
		t.Fatalf("write eof: %v", err)
	}
	out, ex := readUntilExit(t, br2)
	if !strings.Contains(out, "first") {
		t.Errorf("replayed output = %q, want the earlier output", out)
	}
	if !strings.Contains(out, "second") {
		t.Errorf("output = %q, want the child's reply", out)
	}
	if ex.Code != 0 {
		t.Errorf("exit code = %d", ex.Code)
	}
	waitExit(t, done, 0)
}

func TestSupervisorPipedEOFReachesChild(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/cat"}, false)
	conn, br := attachTo(t, s)
	if err := instance.WriteFrame(conn, instance.FrameInput, []byte("typed\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if err := instance.WriteFrame(conn, instance.FrameEOF, nil); err != nil {
		t.Fatalf("write eof: %v", err)
	}
	out, ex := readUntilExit(t, br)
	if !strings.Contains(out, "typed") {
		t.Errorf("output = %q, want the written line", out)
	}
	if ex.Code != 0 {
		t.Errorf("exit code = %d, want 0: cat did not see EOF", ex.Code)
	}
	waitExit(t, done, 0)
}

func TestSupervisorKillSkipsExitGrace(t *testing.T) {
	// No client ever attaches: that is the --detach case where the exit
	// grace period used to block every kill for two seconds.
	s, done := startSupervisor(t, []string{"/bin/sleep", "30"}, false)
	start := time.Now()
	killInstance(t, s)
	if elapsed := time.Since(start); elapsed > graceAfterExit {
		t.Errorf("kill took %v; it waited the %v exit grace period", elapsed, graceAfterExit)
	}
	waitExit(t, done, 0)
	if _, err := os.Stat(s.sock); !os.IsNotExist(err) {
		t.Errorf("socket was not removed: %v", err)
	}
}

// killInstance sends a kill control request and waits for its reply.
func killInstance(t *testing.T, s *supervisor) {
	t.Helper()
	conn, err := net.Dial("unix", s.sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(append(mustJSON(t, instance.Control{Cmd: "kill"}), '\n')); err != nil {
		t.Fatalf("write kill: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read kill reply: %v", err)
	}
	var reply instance.Reply
	if err := json.Unmarshal(line, &reply); err != nil || !reply.OK {
		t.Fatalf("kill reply = %q, %v", line, err)
	}
}

func TestSupervisorTTYOutputAndExit(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sh", "-c", "printf hi; exit 2"}, true)
	_, br := attachTo(t, s)
	out, ex := readUntilExit(t, br)
	if !strings.Contains(out, "hi") {
		t.Errorf("output = %q", out)
	}
	if ex.Code != 2 {
		t.Errorf("exit code = %d, want 2", ex.Code)
	}
	waitExit(t, done, 0)
}

// A piped attach to an interactive instance delivers EOF through the pty's
// VEOF character; a partial last line must still reach the child.
func TestSupervisorTTYPipedEOF(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"complete line", "hi\n"},
		{"partial line", "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, done := startSupervisor(t, []string{"/bin/cat"}, true)
			conn, br := attachTo(t, s)
			if err := instance.WriteFrame(conn, instance.FrameInput, []byte(tc.input)); err != nil {
				t.Fatalf("write input: %v", err)
			}
			if err := instance.WriteFrame(conn, instance.FrameEOF, nil); err != nil {
				t.Fatalf("write eof: %v", err)
			}
			out, ex := readUntilExit(t, br)
			if !strings.Contains(out, strings.TrimSuffix(tc.input, "\n")) {
				t.Errorf("output = %q, want the input echoed back", out)
			}
			if ex.Code != 0 {
				t.Errorf("exit code = %d, want 0: the child did not see EOF", ex.Code)
			}
			waitExit(t, done, 0)
		})
	}
}

// A detached instance started without a terminal must see EOF on stdin
// instead of keeping its pipe open forever.
func TestSupervisorStdinEOFForDetachedInstance(t *testing.T) {
	s, done := startSupervisorReq(t, Request{Argv: []string{"/bin/cat"}, Tty: false, StdinEOF: true})
	_, br := attachTo(t, s)
	_, ex := readUntilExit(t, br)
	if ex.Code != 0 {
		t.Errorf("exit code = %d, want 0: cat did not see EOF", ex.Code)
	}
	waitExit(t, done, 0)
}

func TestSupervisorRegistryRecordsDetachKey(t *testing.T) {
	s, done := startSupervisorReq(t, Request{
		Argv:      []string{"/bin/sleep", "30"},
		Tty:       false,
		DetachKey: "ctrl-a",
	})
	info, err := instance.Load(s.req.InstanceDir, s.id)
	if err != nil {
		t.Fatalf("instance.Load: %v", err)
	}
	if info.DetachKey != "ctrl-a" {
		t.Errorf("DetachKey = %q, want ctrl-a", info.DetachKey)
	}
	killInstance(t, s)
	waitExit(t, done, 0)
}

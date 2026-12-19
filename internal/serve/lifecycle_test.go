package serve

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

// startSupervisor launches a supervisor for argv in a temporary instance
// directory and returns it with its exit status channel.
func startSupervisor(t *testing.T, argv []string, tty bool) (*supervisor, chan int) {
	t.Helper()
	return startSupervisorReq(t, Request{Argv: argv, Tty: tty})
}

func startSupervisorReq(t *testing.T, req Request) (*supervisor, chan int) {
	t.Helper()
	return startSupervisorSetup(t, req, nil)
}

func startSupervisorSetup(t *testing.T, req Request, setup func(*supervisor)) (*supervisor, chan int) {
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
	if setup != nil {
		setup(s)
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

// attachReply connects to an instance's socket and sends an attach control
// line, returning the server's reply without requiring it to succeed.
func attachReply(t *testing.T, s *supervisor) (net.Conn, *bufio.Reader, instance.Reply) {
	t.Helper()
	conn, err := net.Dial("unix", s.sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// A read that never arrives must fail the test, not hang it.
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	ctl := instance.Control{Cmd: "attach", Rows: 24, Cols: 80}
	buf := append(mustJSON(t, ctl), '\n')
	if _, err := conn.Write(buf); err != nil {
		_ = conn.Close()
		t.Fatalf("write control: %v", err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read reply: %v", err)
	}
	var reply instance.Reply
	if err := json.Unmarshal(line, &reply); err != nil {
		_ = conn.Close()
		t.Fatalf("attach reply = %q, %v", line, err)
	}
	return conn, br, reply
}

// attachTo connects to an instance's socket and requires a successful attach.
func attachTo(t *testing.T, s *supervisor) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, br, reply := attachReply(t, s)
	if !reply.OK {
		_ = conn.Close()
		t.Fatalf("attach refused: %s", reply.Error)
	}
	t.Cleanup(func() { _ = conn.Close() })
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

func TestSupervisorRefusesSecondAttach(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sleep", "30"}, false)
	first, _ := attachTo(t, s)
	second, _, reply := attachReply(t, s)
	_ = second.Close()
	if reply.OK || reply.Error != "already attached" {
		t.Errorf("second attach reply = %+v, want already attached", reply)
	}
	_ = first.Close()
	killInstance(t, s)
	waitExit(t, done, 0)
}

func TestBroadcastDetachesSlowClient(t *testing.T) {
	clientConn, peer := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	defer func() { _ = peer.Close() }()
	c := &client{
		conn:    clientConn,
		pending: []outFrame{{instance.FrameOutput, []byte("stale")}},
		out:     make(chan outFrame),
	}
	s := &supervisor{
		clients:  map[*client]struct{}{c: {}},
		retiring: map[*client]struct{}{},
	}
	s.mu.Lock()
	s.broadcastLocked(instance.FrameOutput, []byte("output"))
	s.mu.Unlock()
	if _, ok := s.clients[c]; ok {
		t.Fatal("a slow client remained in the active client set")
	}
	if _, ok := s.retiring[c]; !ok {
		t.Fatal("a slow client was not retired for a detach frame")
	}
	done := make(chan struct{})
	s.writers.Add(1)
	go func() {
		s.writeLoop(c)
		close(done)
	}()
	_ = peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := instance.ReadFrame(peer)
	if err != nil {
		t.Fatalf("read detach frame: %v", err)
	}
	if typ != instance.FrameDetach || string(payload) != "output queue full" {
		t.Errorf("frame = %q %q, want detach with output queue full", typ, payload)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("slow client writer did not finish")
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
	// Closing a connection does not synchronously remove the server's client.
	// Wait for the read loop to observe EOF before testing reattachment.
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		remaining := len(s.clients)
		s.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first client was not removed after disconnect")
		}
		runtime.Gosched()
	}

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

// Terminal VEOF is not sticky, so an interactive instance must get a fresh
// one for every FrameEOF; only the pipe close is one-shot.
func TestDeliverEOFForTTYIsRepeatable(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if _, err := pty.Raw(slave.Fd()); err != nil {
		t.Fatal(err)
	}
	s := &supervisor{master: master, emptyLine: true}
	s.deliverEOF()
	s.deliverEOF()
	got := make(chan []byte, 1)
	go func() {
		b := make([]byte, 2)
		_, _ = io.ReadFull(slave, b)
		got <- b
	}()
	select {
	case b := <-got:
		if b[0] != 0x04 || b[1] != 0x04 {
			t.Errorf("VEOF bytes = %v, want two 0x04 writes", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the second VEOF was not delivered")
	}
}

func TestWriteSharedPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSharedPID(path); err != nil {
		t.Fatalf("writeSharedPID: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != fmt.Sprint(os.Getpid()) {
		t.Errorf("pid file = %q, want %d", data, os.Getpid())
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("pid file mode = %o, want 0600", st.Mode().Perm())
	}
}

func TestWriteSharedPIDFailurePreservesDestination(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "pid")
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeSharedPID(destination); err == nil {
		t.Fatal("writeSharedPID succeeded with a directory destination")
	}
	st, err := os.Stat(destination)
	if err != nil || !st.IsDir() {
		t.Errorf("destination was changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pid-") {
			t.Errorf("temporary PID file was not removed: %s", entry.Name())
		}
	}
}

func TestLaunchRejectsSharedPIDWriteFailure(t *testing.T) {
	dir := t.TempDir()
	_, err := launch(Request{
		Argv:        []string{"/bin/true"},
		Project:     dir,
		InstanceDir: dir,
		SharedPID:   filepath.Join(dir, "missing", "pid"),
	})
	if err == nil {
		t.Fatal("launch succeeded with an unwritable shared PID file")
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") || strings.HasSuffix(entry.Name(), ".sock") {
			t.Errorf("launch left registry entry %s behind", entry.Name())
		}
	}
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

func TestSupervisorLogsUnexpectedExit(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "instances.log")
	_, done := startSupervisorReq(t, Request{
		Argv:    []string{"/bin/sh", "-c", "printf boom >&2; exit 7"},
		LogPath: logPath,
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not exit")
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "exited with code 7") || !strings.Contains(string(data), "boom") {
		t.Errorf("log = %q, want code and child output", data)
	}
}

// A full pty input queue must not leave the handler stuck in Write and keep a
// disconnected client registered forever.
func TestSupervisorInputBackpressureReleasesClient(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sleep", "30"}, true)
	conn, _ := attachTo(t, s)
	go func() {
		payload := make([]byte, 1<<20)
		for range 16 {
			if instance.WriteFrame(conn, instance.FrameInput, payload) != nil {
				return
			}
		}
	}()
	time.Sleep(500 * time.Millisecond)
	_ = conn.Close()
	deadline := time.Now().Add(8 * time.Second)
	for {
		s.mu.Lock()
		remaining := len(s.clients)
		s.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("disconnected client stayed attached while pty input was full")
		}
		runtime.Gosched()
	}
	second, _, reply := attachReply(t, s)
	_ = second.Close()
	if !reply.OK {
		t.Errorf("reattach reply = %+v, want OK", reply)
	}
	killInstance(t, s)
	waitExit(t, done, 0)
}

// A client that attaches to a finished instance and stops reading must not
// keep the supervisor alive forever.
func TestSupervisorFinishedReplayHasWriteDeadline(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sh", "-c", "head -c 300000 /dev/zero | tr '\\0' a"}, false)
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not finish")
		}
		runtime.Gosched()
	}
	conn, err := net.Dial("unix", s.sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	ctl := append(mustJSON(t, instance.Control{Cmd: "attach", Rows: 24, Cols: 80}), '\n')
	if _, err := conn.Write(ctl); err != nil {
		t.Fatalf("write control: %v", err)
	}
	// Do not read the replay: the deadline must close the handler.
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("supervisor wedged replaying scrollback to a non-reading client")
	}
}

// An exit the user watched through an attached client must not copy terminal
// output into the log file.
func TestSupervisorDoesNotLogAttachedFailure(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "instances.log")
	s, done := startSupervisorReq(t, Request{
		Argv:    []string{"/bin/sh", "-c", "read x; printf secret >&2; exit 7"},
		LogPath: logPath,
	})
	conn, br := attachTo(t, s)
	if err := instance.WriteFrame(conn, instance.FrameInput, []byte("go\n")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if err := instance.WriteFrame(conn, instance.FrameEOF, nil); err != nil {
		t.Fatalf("write eof: %v", err)
	}
	_, ex := readUntilExit(t, br)
	if ex.Code != 7 {
		t.Errorf("exit code = %d, want 7", ex.Code)
	}
	waitExit(t, done, 0)
	if data, err := os.ReadFile(logPath); err == nil && strings.Contains(string(data), "secret") {
		t.Errorf("log contains attached output: %q", data)
	}
}

// Output a client already watched before detaching must not be copied into
// the exit log; only output produced while detached is recorded.
func TestSupervisorDoesNotLogOutputSeenBeforeDetach(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "instances.log")
	s, done := startSupervisorReq(t, Request{
		Argv:    []string{"/bin/sh", "-c", "printf secret; sleep 0.3; exit 7"},
		LogPath: logPath,
	})
	conn, br := attachTo(t, s)
	var out strings.Builder
	for !strings.Contains(out.String(), "secret") {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ == instance.FrameOutput {
			out.Write(payload)
		}
	}
	_ = conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		remaining := len(s.clients)
		s.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the client was not removed after detach")
		}
		runtime.Gosched()
	}
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("supervisor did not exit")
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Errorf("log contains output seen while attached: %q", data)
	}
	if !strings.Contains(string(data), "exited with code 7") {
		t.Errorf("log = %q, want the exit code", data)
	}
}

// A client that attaches after a fast failure and replays the output must
// also keep that output out of the exit log.
func TestSupervisorDoesNotLogReplayedExit(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "instances.log")
	s, done := startSupervisorReq(t, Request{
		Argv:    []string{"/bin/sh", "-c", "printf secret; exit 7"},
		LogPath: logPath,
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not finish")
		}
		runtime.Gosched()
	}
	_, br := attachTo(t, s)
	out, ex := readUntilExit(t, br)
	if !strings.Contains(out, "secret") || ex.Code != 7 {
		t.Errorf("replay = %q, code %d; want secret and 7", out, ex.Code)
	}
	waitExit(t, done, 0)
	if data, err := os.ReadFile(logPath); err == nil && strings.Contains(string(data), "secret") {
		t.Errorf("log contains replayed output: %q", data)
	}
}

// Input written as the child exits must not detach the client before the
// exit frame (and its status) arrives.
func TestSupervisorInputAfterChildExitDeliversExit(t *testing.T) {
	s, done := startSupervisorReq(t, Request{
		Argv: []string{"/bin/sh", "-c", "sleep 0.1; exit 7"},
		Tty:  false,
	})
	conn, br := attachTo(t, s)
	go func() {
		for {
			if instance.WriteFrame(conn, instance.FrameInput, []byte("x")) != nil {
				return
			}
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ == instance.FrameDetach {
			t.Fatalf("client detached instead of receiving exit: %q", payload)
		}
		if typ == instance.FrameExit {
			var ex instance.Exit
			if err := json.Unmarshal(payload, &ex); err != nil {
				t.Fatalf("exit frame: %v", err)
			}
			if ex.Code != 7 {
				t.Errorf("exit code = %d, want 7", ex.Code)
			}
			break
		}
	}
	_ = conn.Close()
	waitExit(t, done, 0)
}

func TestSupervisorLogsExitAfterDetach(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "instances.log")
	s, done := startSupervisorReq(t, Request{
		Argv:    []string{"/bin/sh", "-c", "sleep 1; printf failed >&2; exit 7"},
		LogPath: logPath,
	})
	conn, _ := attachTo(t, s)
	_ = conn.Close()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("supervisor did not exit")
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "exited with code 7") || !strings.Contains(string(data), "failed") {
		t.Errorf("log = %q, want code and output after detach", data)
	}
}

// Input sent after an EOF closed stdin must detach with a message instead of
// silently discarding keystrokes.
func TestSupervisorReportsClosedStdinInput(t *testing.T) {
	s, done := startSupervisorReq(t, Request{
		Argv: []string{"/bin/sleep", "30"},
		Tty:  false,
	})
	conn, br := attachTo(t, s)
	if err := instance.WriteFrame(conn, instance.FrameEOF, nil); err != nil {
		t.Fatalf("write eof: %v", err)
	}
	if err := instance.WriteFrame(conn, instance.FrameInput, []byte("x")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ == instance.FrameDetach {
			if !strings.Contains(string(payload), "stdin") {
				t.Errorf("detach payload = %q, want stdin message", payload)
			}
			break
		}
	}
	killInstance(t, s)
	waitExit(t, done, 0)
}

// Input that cannot be written before the deadline must detach with a clear
// message instead of silently dropping the rest of the paste.
func TestSupervisorReportsInputBackpressure(t *testing.T) {
	s, done := startSupervisorReq(t, Request{
		Argv: []string{"/bin/sleep", "30"},
		Tty:  false,
	})
	conn, br := attachTo(t, s)
	if err := instance.WriteFrame(conn, instance.FrameInput, make([]byte, 1<<20)); err != nil {
		t.Fatalf("write input: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ == instance.FrameDetach {
			if !strings.Contains(string(payload), "not consuming input") {
				t.Errorf("detach payload = %q, want backpressure message", payload)
			}
			break
		}
	}
	killInstance(t, s)
	waitExit(t, done, 0)
}

// A detached supervisor writes unexpected stderr (for example a panic) to
// the configured log file rather than /dev/null.
func TestOpenSupervisorLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instances.log")
	f, err := openSupervisorLog(path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("boom\n")
	_ = f.Close()
	if data, err := os.ReadFile(path); err != nil || string(data) != "boom\n" {
		t.Errorf("log = %q, %v", data, err)
	}
	f, err = openSupervisorLog("")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := openSupervisorLog(t.TempDir()); err == nil {
		t.Error("openSupervisorLog accepted a directory")
	}
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSupervisorLog(filepath.Join(parent, "instances.log")); err == nil {
		t.Error("openSupervisorLog ignored a missing parent directory")
	}
}

// A client that stops reading must not block writeLoop forever and keep the
// single attach slot pinned.
func TestSupervisorWriteLoopDeadlineReleasesClient(t *testing.T) {
	s, done := startSupervisor(t, []string{"/bin/sh", "-c",
		"head -c 1000000 /dev/zero | tr '\\0' a; exec sleep 30"}, false)
	attachTo(t, s)
	// Do not read from conn: the server's socket buffer fills and its writer
	// must hit the frame deadline and drop the client.
	deadline := time.Now().Add(6 * time.Second)
	for {
		s.mu.Lock()
		remaining := len(s.clients) + len(s.retiring)
		s.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stalled client stayed attached past the write deadline")
		}
		runtime.Gosched()
	}
	second, _, reply := attachReply(t, s)
	_ = second.Close()
	if !reply.OK {
		t.Errorf("reattach reply = %+v, want OK", reply)
	}
	killInstance(t, s)
	waitExit(t, done, 0)
}

// A slow but steady reader must still receive the whole finished-instance
// replay and exit code; each frame has its own deadline.
func TestSupervisorFinishedReplaySlowReader(t *testing.T) {
	const outputSize = 512 << 10
	s, done := startSupervisor(t, []string{"/bin/sh", "-c",
		"head -c 524288 /dev/zero | tr '\\0' a"}, false)
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not finish")
		}
		runtime.Gosched()
	}
	conn, br, reply := attachReply(t, s)
	t.Cleanup(func() { _ = conn.Close() })
	if !reply.OK {
		t.Fatalf("attach refused: %s", reply.Error)
	}
	got := 0
	for {
		time.Sleep(80 * time.Millisecond)
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame after %d output bytes: %v", got, err)
		}
		switch typ {
		case instance.FrameOutput:
			got += len(payload)
		case instance.FrameExit:
			var ex instance.Exit
			if err := json.Unmarshal(payload, &ex); err != nil {
				t.Fatalf("exit frame: %v", err)
			}
			if ex.Code != 0 {
				t.Errorf("exit code = %d, want 0", ex.Code)
			}
			if got != outputSize {
				t.Errorf("replayed %d output bytes, want %d", got, outputSize)
			}
			waitExit(t, done, 0)
			return
		}
	}
}

// The finished-replay wait is bounded: a stalled client does not pin the
// supervisor beyond replayTimeout.
func TestSupervisorBoundsFinishedReplayWait(t *testing.T) {
	s, done := startSupervisorSetup(t, Request{
		Argv: []string{"/bin/sh", "-c", "head -c 524288 /dev/zero | tr '\\0' a"},
		Tty:  false,
	}, func(s *supervisor) {
		s.replayWait = 150 * time.Millisecond
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not finish")
		}
		runtime.Gosched()
	}
	conn, _, reply := attachReply(t, s)
	t.Cleanup(func() { _ = conn.Close() })
	if !reply.OK {
		t.Fatalf("attach refused: %s", reply.Error)
	}
	// Do not read the replay; the bounded handler wait must still end soon.
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("supervisor stayed pinned by a slow finished replay")
	}
}

// Once shutdown hits its writer budget, queued output is skipped so the
// client still gets the exit frame instead of a truncated stream.
func TestSupervisorSkipsBacklogForExitFrame(t *testing.T) {
	clientConn, peer := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	defer func() { _ = peer.Close() }()
	c := &client{
		conn: clientConn,
		pending: []outFrame{
			{instance.FrameOutput, []byte("one")},
			{instance.FrameOutput, []byte("two")},
		},
		exit: []byte(`{"code":0}`),
	}
	s := &supervisor{
		clients:  map[*client]struct{}{c: {}},
		retiring: map[*client]struct{}{},
	}
	s.skipOutput = true
	s.writers.Add(1)
	go s.writeLoop(c)
	_ = peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := instance.ReadFrame(peer)
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if typ != instance.FrameExit {
		t.Fatalf("frame = %q %q, want exit frame skipping output backlog", typ, payload)
	}
	var ex instance.Exit
	if err := json.Unmarshal(payload, &ex); err != nil {
		t.Fatalf("exit frame: %v", err)
	}
	if ex.Code != 0 || len(ex.Warnings) == 0 || !strings.Contains(ex.Warnings[0], "truncated") {
		t.Errorf("exit = %+v, want code 0 with truncation warning", ex)
	}
}

// A slow reader during shutdown gets an exit frame that warns about the
// truncated output instead of a silent clean exit.
func TestSupervisorShutdownReportsTruncatedOutput(t *testing.T) {
	s, done := startSupervisorSetup(t, Request{
		Argv: []string{"/bin/sh", "-c",
			"sleep 0.05; head -c 131072 /dev/zero | tr '\\0' a"},
		Tty: false,
	}, func(s *supervisor) {
		s.replayWait = 80 * time.Millisecond
	})
	_, br := attachTo(t, s)
	// Keep the socket buffer small so the writer backs up and hits the short
	// shutdown budget while the client drains frames slowly.
	s.mu.Lock()
	for c := range s.clients {
		if uc, ok := c.conn.(*net.UnixConn); ok {
			_ = uc.SetWriteBuffer(4096)
		}
	}
	s.mu.Unlock()
	var sawWarning bool
	got := 0
	for {
		time.Sleep(10 * time.Millisecond)
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ != instance.FrameExit {
			got += len(payload)
			continue
		}
		var ex instance.Exit
		if err := json.Unmarshal(payload, &ex); err != nil {
			t.Fatalf("exit frame: %v", err)
		}
		for _, w := range ex.Warnings {
			if strings.Contains(w, "truncated") {
				sawWarning = true
			}
		}
		break
	}
	if !sawWarning {
		t.Error("exit frame did not warn about truncated output")
	}
	if got >= 131072 {
		t.Errorf("received all %d output bytes; the test did not exercise truncation", got)
	}
	waitExit(t, done, 0)
}

func TestSupervisorFinishedReplayReportsTruncatedOutput(t *testing.T) {
	s, done := startSupervisorSetup(t, Request{
		Argv: []string{"/bin/sh", "-c",
			"head -c 1048576 /dev/zero | tr '\\0' a"},
		Tty: false,
	}, func(s *supervisor) {
		s.replayWait = 80 * time.Millisecond
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		finished := s.finished
		s.mu.Unlock()
		if finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not finish")
		}
		runtime.Gosched()
	}
	conn, br, reply := attachReply(t, s)
	t.Cleanup(func() { _ = conn.Close() })
	if !reply.OK {
		t.Fatalf("attach refused: %s", reply.Error)
	}
	var sawWarning bool
	for {
		time.Sleep(5 * time.Millisecond)
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		if typ != instance.FrameExit {
			continue
		}
		var ex instance.Exit
		if err := json.Unmarshal(payload, &ex); err != nil {
			t.Fatalf("exit frame: %v", err)
		}
		for _, w := range ex.Warnings {
			if strings.Contains(w, "truncated") {
				sawWarning = true
			}
		}
		break
	}
	if !sawWarning {
		t.Error("finished replay exit frame did not warn about truncated output")
	}
	waitExit(t, done, 0)
}

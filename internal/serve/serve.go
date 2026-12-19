package serve

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
	"github.com/dlawregiets/kandor/internal/sandbox"
)

const (
	scrollbackLimit   = 1 << 20
	graceAfterExit    = 2 * time.Second
	killTimeout       = 5 * time.Second
	flushTimeout      = 2 * time.Second
	replayTimeout     = 10 * time.Second
	inputExitWait     = time.Second
	exitLogTail       = 4096
	truncationWarning = "output was truncated: the client was not reading fast enough"
)

type outFrame struct {
	typ     byte
	payload []byte
}

type client struct {
	conn    net.Conn
	pending []outFrame
	out     chan outFrame
	// exit is the final frame written after the queued output has drained.
	exit []byte
	// detach is sent instead of exit when the output queue overflowed.
	detach []byte
}

type supervisor struct {
	req        Request
	id         string
	sock       string
	ln         *net.UnixListener
	master     *os.File
	child      *exec.Cmd
	childDone  chan error
	childExit  chan struct{}
	outputDone chan struct{}
	shutdown   chan struct{}
	finished   bool // set under mu; the lock also guards finish's done below
	finishedCh chan struct{}
	attachedCh chan struct{}
	attached   sync.Once
	sigs       chan os.Signal

	mu      sync.Mutex
	clients map[*client]struct{}
	// retiring contains clients whose output queue overflowed.  Their writer
	// sends a detach frame and then closes the connection.
	retiring map[*client]struct{}
	// replaying tracks handlers writing finished-instance scrollback.
	replaying   map[net.Conn]struct{}
	stopReplays bool
	skipOutput  bool
	scrollback  []byte
	// unseen is output produced while no client is attached, for the exit log.
	unseen []byte
	// replayed records a client attaching after the child exited.
	replayed bool
	exit     *instance.Exit

	// stdin is the write end of a non-interactive instance's stdin pipe
	// (nil for an interactive one, which reads its pseudo-terminal); only
	// closing it is one-shot.  emptyLine tracks whether the terminal input
	// line is complete, for the pty VEOF path.
	stdin       *os.File
	stdinMu     sync.Once
	stdinClosed bool
	emptyLine   bool

	writers  sync.WaitGroup
	handlers sync.WaitGroup
	acceptCh chan struct{}
	// replayWait bounds how long shutdown waits for replaying handlers and
	// client writers before closing their connections.
	replayWait time.Duration
}

func readControlLine(br *bufio.Reader) ([]byte, error) {
	line := make([]byte, 0, 64)
	for len(line) <= 4096 {
		b, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == '\n' {
			return line, nil
		}
		line = append(line, b)
	}
	return nil, errors.New("control line too long")
}

func replyLine(w io.Writer, r instance.Reply) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func writeStartReply(r Response) {
	data, _ := json.Marshal(r)
	_, _ = os.Stdout.Write(append(data, '\n'))
	_ = os.Stdout.Close()
}

// Main is the supervisor entry point, run as "kandor __serve".
func Main() int {
	var req Request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		writeStartReply(Response{Error: "invalid start request"})
		return 1
	}
	_ = os.Stdin.Close()
	srv, err := launch(req)
	if err != nil {
		writeStartReply(Response{Error: err.Error()})
		return 1
	}
	writeStartReply(Response{OK: true, ID: srv.id, Socket: srv.sock})
	return srv.run()
}

func launch(req Request) (_ *supervisor, err error) {
	if len(req.Argv) == 0 || req.InstanceDir == "" {
		return nil, errors.New("incomplete start request")
	}
	var cleanup []func()
	defer func() {
		if err != nil {
			for _, c := range slices.Backward(cleanup) {
				c()
			}
		}
	}()
	if err := instance.EnsureDir(req.InstanceDir, os.Getuid()); err != nil {
		return nil, err
	}
	id, err := instance.NewID(req.InstanceDir)
	if err != nil {
		return nil, err
	}
	sock := instance.SocketPath(req.InstanceDir, id)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("cannot listen on the instance socket: %w", err)
	}
	ln.SetUnlinkOnClose(true)
	cleanup = append(cleanup, func() { _ = ln.Close() })
	master, slave, err := pty.Open()
	if err != nil {
		return nil, fmt.Errorf("cannot allocate a pseudo-terminal: %w", err)
	}
	cleanup = append(cleanup, func() { _ = master.Close() })

	setWinsize := func() error {
		return pty.Control(master, func(fd uintptr) error {
			return pty.SetWinsize(fd, req.Rows, req.Cols)
		})
	}
	if req.Tty {
		if err := setWinsize(); err != nil {
			_ = slave.Close()
			return nil, err
		}
	} else {
		if _, err := pty.Raw(slave.Fd()); err != nil {
			_ = slave.Close()
			return nil, err
		}
		_ = setWinsize()
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = slave.Close()
		return nil, err
	}
	// A non-interactive instance reads stdin from a pipe, so a piped EOF can
	// be delivered by closing the write end (see deliverEOF); an interactive
	// one reads the instance's own pseudo-terminal.
	var stdin, writeStdin *os.File
	if req.Tty {
		stdin = slave
	} else {
		r, w, perr := os.Pipe()
		if perr != nil {
			_ = slave.Close()
			return nil, perr
		}
		stdin, writeStdin = r, w
		cleanup = append(cleanup, func() { _ = r.Close(); _ = writeStdin.Close() })
	}

	s := &supervisor{
		req:        req,
		id:         id,
		sock:       sock,
		ln:         ln,
		master:     master,
		shutdown:   make(chan struct{}, 1),
		finishedCh: make(chan struct{}),
		attachedCh: make(chan struct{}),
		acceptCh:   make(chan struct{}),
		clients:    map[*client]struct{}{},
		retiring:   map[*client]struct{}{},
		replaying:  map[net.Conn]struct{}{},
		replayWait: replayTimeout,
		sigs:       make(chan os.Signal, 1),
		stdin:      writeStdin,
		emptyLine:  true,
	}

	pidStart, err := instance.ProcessStart(os.Getpid())
	if err != nil {
		_ = slave.Close()
		return nil, fmt.Errorf("cannot determine the supervisor process start: %w", err)
	}
	info := instance.Info{
		ID:        id,
		PID:       os.Getpid(),
		PIDStart:  pidStart,
		Socket:    sock,
		Project:   req.Project,
		Agent:     req.Agent,
		Started:   time.Now(),
		DetachKey: req.DetachKey,
	}
	if err := instance.Save(req.InstanceDir, info); err != nil {
		_ = slave.Close()
		return nil, err
	}
	cleanup = append(cleanup, func() {
		_ = instance.Remove(req.InstanceDir, id)
		_ = os.Remove(sock)
	})

	if req.SharedPID != "" {
		if err := writeSharedPID(req.SharedPID); err != nil {
			_ = slave.Close()
			return nil, fmt.Errorf("cannot write the shared profile PID file: %w", err)
		}
	}

	child := exec.Command(req.Argv[0], req.Argv[1:]...)
	child.Env = req.Env
	child.Dir = req.Dir
	child.Stdin, child.Stdout, child.Stderr = stdin, slave, slave
	// The controlling terminal is the child's slave: stdin (fd 0) when that
	// is the slave, stdout (fd 1) when stdin is the non-interactive pipe.
	ctty := 1
	if req.Tty {
		ctty = 0
	}
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: ctty}
	if err := child.Start(); err != nil {
		_ = slave.Close()
		return nil, fmt.Errorf("cannot start the sandbox: %w", err)
	}
	_ = slave.Close()
	if !req.Tty {
		// The child holds its own copy of the read end; close the parent's so
		// a write to a dead reader fails with EPIPE instead of blocking.
		_ = stdin.Close()
	}
	s.child = child
	s.childDone = make(chan error, 1)
	s.childExit = make(chan struct{})
	go func() {
		err := child.Wait()
		close(s.childExit)
		s.childDone <- err
	}()
	s.outputDone = make(chan struct{})
	go s.pump()
	signal.Notify(s.sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	go s.accept()
	return s, nil
}

// writeSharedPID atomically replaces path with the supervisor's PID.  A
// failed write must not leave the foreground PID in place, which could make
// a live shared profile look stale to a later run.
func writeSharedPID(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pid-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}()
	if _, err := f.WriteString(strconv.Itoa(os.Getpid()) + "\n"); err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *supervisor) accept() {
	defer close(s.acceptCh)
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.handlers.Go(func() {
			s.handle(conn)
		})
	}
}

func sameUser(conn net.Conn) bool {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var gerr error
	if err := raw.Control(func(fd uintptr) {
		cred, gerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return false
	}
	return gerr == nil && cred != nil && int(cred.Uid) == os.Getuid()
}

func (s *supervisor) handle(conn net.Conn) {
	if !sameUser(conn) {
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	line, err := readControlLine(br)
	if err != nil {
		_ = conn.Close()
		return
	}
	var ctl instance.Control
	if err := json.Unmarshal(line, &ctl); err != nil {
		_ = replyLine(conn, instance.Reply{Error: "invalid request"})
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	switch ctl.Cmd {
	case "kill":
		s.requestShutdown()
		<-s.finishedCh
		_ = replyLine(conn, instance.Reply{OK: true})
		_ = conn.Close()
	case "attach":
		s.attach(conn, br, ctl)
	default:
		_ = replyLine(conn, instance.Reply{Error: "unknown command"})
		_ = conn.Close()
	}
}

func (s *supervisor) markAttachedLocked() {
	s.attached.Do(func() { close(s.attachedCh) })
}

func replayFrames(data []byte) []outFrame {
	const chunk = 16 << 10
	var frames []outFrame
	for len(data) > 0 {
		n := min(len(data), chunk)
		frames = append(frames, outFrame{instance.FrameOutput, append([]byte(nil), data[:n]...)})
		data = data[n:]
	}
	return frames
}

func (s *supervisor) attach(conn net.Conn, br *bufio.Reader, ctl instance.Control) {
	s.mu.Lock()
	if s.finished {
		if s.stopReplays {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.replaying[conn] = struct{}{}
		exit := *s.exit
		snapshot := append([]byte(nil), s.scrollback...)
		wait := s.replayWait
		s.replayed = true
		s.markAttachedLocked()
		s.mu.Unlock()
		truncated := false
		defer func() {
			s.mu.Lock()
			delete(s.replaying, conn)
			s.mu.Unlock()
		}()
		// A client that stops reading must not block the supervisor forever.
		// Each frame has its own deadline, and the whole replay is bounded;
		// when the budget runs out, skip the tail and still send FrameExit.
		_ = conn.SetWriteDeadline(time.Now().Add(flushTimeout))
		if replyLine(conn, instance.Reply{OK: true}) != nil {
			_ = conn.Close()
			return
		}
		// Finish early enough to send FrameExit before run's handler wait ends.
		deadline := time.Now().Add(wait / 2)
		for _, f := range replayFrames(snapshot) {
			if time.Now().After(deadline) {
				truncated = true
				break
			}
			if writeClientFrame(conn, f.typ, f.payload) != nil {
				_ = conn.Close()
				return
			}
		}
		if truncated {
			exit.Warnings = append(exit.Warnings, truncationWarning)
		}
		payload, _ := json.Marshal(exit)
		_ = writeClientFrame(conn, instance.FrameExit, payload)
		_ = conn.Close()
		return
	}
	if len(s.clients) > 0 {
		s.mu.Unlock()
		_ = replyLine(conn, instance.Reply{Error: "already attached"})
		_ = conn.Close()
		return
	}
	c := &client{
		conn:    conn,
		pending: replayFrames(s.scrollback),
		out:     make(chan outFrame, 64),
	}
	if replyLine(conn, instance.Reply{OK: true}) != nil {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.clients[c] = struct{}{}
	s.unseen = nil
	s.markAttachedLocked()
	s.writers.Add(1)
	if ctl.Rows > 0 && ctl.Cols > 0 {
		applyWinsize(s.master, ctl.Rows, ctl.Cols)
	}
	s.mu.Unlock()

	go s.writeLoop(c)
	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			s.removeClient(c)
			return
		}
		// A client retired for a full output queue (or a closed stdin) must
		// not keep writing input alongside a new attachment.
		s.mu.Lock()
		_, active := s.clients[c]
		s.mu.Unlock()
		if !active {
			return
		}
		switch typ {
		case instance.FrameInput:
			if len(payload) == 0 {
				continue
			}
			target := s.master
			if s.stdin != nil {
				target = s.stdin
			}
			if err := writeAll(target, payload); err != nil {
				switch {
				case errors.Is(err, os.ErrDeadlineExceeded):
					s.detachClient(c, "input queue full; the child is not consuming input")
					return
				case s.stdinIsClosed(), errors.Is(err, os.ErrClosed), errors.Is(err, syscall.EBADF):
					s.detachClient(c, "stdin is closed; input cannot be delivered")
					return
				}
				// A closed pipe or pty means the child has exited. Leave the
				// client attached so the exit frame, not a detach, reaches it.
				select {
				case <-s.childExit:
					return
				case <-time.After(inputExitWait):
				}
				s.detachClient(c, "cannot deliver input")
				return
			}
			if s.stdin != nil {
				continue
			}
			last := payload[len(payload)-1]
			s.mu.Lock()
			s.emptyLine = last == '\n' || last == '\r'
			s.mu.Unlock()
		case instance.FrameEOF:
			s.deliverEOF()
		case instance.FrameResize:
			if rows, cols, ok := instance.DecodeResize(payload); ok {
				applyWinsize(s.master, rows, cols)
			}
		}
	}
}

// applyWinsize updates the sandbox terminal size and forces SIGWINCH when
// the size did not change, so an agent redraws after an attach or resume.
func applyWinsize(master *os.File, rows, cols uint16) {
	if rows == 0 {
		rows = 24
	}
	if cols == 0 {
		cols = 80
	}
	_ = pty.Control(master, func(fd uintptr) error {
		oldRows, oldCols, ok := pty.GetWinsize(fd)
		if err := pty.SetWinsize(fd, rows, cols); err != nil {
			return err
		}
		if ok && oldRows == rows && oldCols == cols {
			_ = pty.SignalForeground(fd, syscall.SIGWINCH)
		}
		return nil
	})
}

func (s *supervisor) stdinIsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stdinClosed
}

// deliverEOF delivers EOF to the child's stdin: closing the pipe for a
// non-interactive instance, once, or writing the terminal's VEOF character
// for an interactive one (the terminal has no half-close).  A terminal's
// VEOF is not sticky, so every frame needs its own write.  A piped command
// such as `cat` then sees EOF and exits instead of hanging.
func (s *supervisor) deliverEOF() {
	if s.stdin != nil {
		s.stdinMu.Do(func() {
			s.mu.Lock()
			s.stdinClosed = true
			s.mu.Unlock()
			_ = s.stdin.Close()
		})
		return
	}
	eof := byte(0x04)
	if t, err := fileTermios(s.master); err == nil && t.Cc[syscall.VEOF] != 0 {
		eof = t.Cc[syscall.VEOF]
	}
	s.mu.Lock()
	empty := s.emptyLine
	s.mu.Unlock()
	// On an empty line one VEOF makes read return 0. With a partial line
	// pending the first delivers the line and the second ends the read.
	buf := []byte{eof}
	if !empty {
		buf = append(buf, eof)
	}
	_ = writeAll(s.master, buf)
}

// writeAll writes input to the child with a deadline so a full pty or pipe
// cannot wedge the attach handler and hide a client disconnect.
func fileTermios(f *os.File) (syscall.Termios, error) {
	var t syscall.Termios
	err := pty.Control(f, func(fd uintptr) (err error) {
		t, err = pty.GetTermios(fd)
		return err
	})
	return t, err
}

func writeAll(f *os.File, p []byte) error {
	if err := f.SetWriteDeadline(time.Now().Add(flushTimeout)); err != nil {
		return err
	}
	defer func() { _ = f.SetWriteDeadline(time.Time{}) }()
	for len(p) > 0 {
		n, err := f.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func writeClientFrame(conn net.Conn, typ byte, payload []byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(flushTimeout)); err != nil {
		return err
	}
	return instance.WriteFrame(conn, typ, payload)
}

func (s *supervisor) finishClient(c *client) {
	_ = c.conn.Close()
	s.mu.Lock()
	delete(s.clients, c)
	delete(s.retiring, c)
	s.mu.Unlock()
}

// sendRetiredDetach writes the detach frame to a retiring client, dropping
// any queued output so a slow reader sees why it detached.
func (s *supervisor) sendRetiredDetach(c *client) bool {
	s.mu.Lock()
	msg := append([]byte(nil), c.detach...)
	s.mu.Unlock()
	if msg == nil {
		return false
	}
	_ = writeClientFrame(c.conn, instance.FrameDetach, msg)
	s.finishClient(c)
	return true
}

func (s *supervisor) shouldSkipOutput() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skipOutput
}

func exitWithWarning(payload []byte, msg string) []byte {
	var ex instance.Exit
	if json.Unmarshal(payload, &ex) != nil {
		return payload
	}
	ex.Warnings = append(ex.Warnings, msg)
	data, err := json.Marshal(ex)
	if err != nil {
		return payload
	}
	return data
}

func (s *supervisor) writeLoop(c *client) {
	defer s.writers.Done()
	if s.sendRetiredDetach(c) {
		return
	}
	truncated := false
	skip := false
	for _, f := range c.pending {
		if s.sendRetiredDetach(c) {
			return
		}
		if s.shouldSkipOutput() {
			truncated = true
			skip = true
			break
		}
		if writeClientFrame(c.conn, f.typ, f.payload) != nil {
			s.removeClient(c)
			return
		}
	}
	if !skip {
		for f := range c.out {
			if s.sendRetiredDetach(c) {
				return
			}
			if s.shouldSkipOutput() {
				truncated = true
				break
			}
			if writeClientFrame(c.conn, f.typ, f.payload) != nil {
				s.removeClient(c)
				return
			}
		}
	}
	if s.sendRetiredDetach(c) {
		return
	}
	s.mu.Lock()
	exit := c.exit
	s.mu.Unlock()
	if exit != nil {
		if truncated {
			exit = exitWithWarning(exit, truncationWarning)
		}
		_ = writeClientFrame(c.conn, instance.FrameExit, exit)
	}
	s.finishClient(c)
}

func (s *supervisor) removeClient(c *client) {
	s.mu.Lock()
	if _, ok := s.clients[c]; ok {
		delete(s.clients, c)
		close(c.out)
	}
	delete(s.retiring, c)
	s.mu.Unlock()
	_ = c.conn.Close()
}

// retireClientLocked moves a slow client out of the active set.  Its writer
// sends FrameDetach immediately, dropping queued output, and closes the
// connection.
func (s *supervisor) retireClientLocked(c *client) {
	s.detachClientLocked(c, "output queue full")
}

func (s *supervisor) detachClient(c *client, msg string) {
	s.mu.Lock()
	s.detachClientLocked(c, msg)
	s.mu.Unlock()
}

func (s *supervisor) detachClientLocked(c *client, msg string) {
	if _, ok := s.clients[c]; !ok || c.detach != nil {
		return
	}
	delete(s.clients, c)
	if s.retiring == nil {
		s.retiring = make(map[*client]struct{})
	}
	s.retiring[c] = struct{}{}
	c.detach = []byte(msg)
	close(c.out)
}

func (s *supervisor) pump() {
	defer close(s.outputDone)
	buf := make([]byte, 32<<10)
	for {
		n, err := s.master.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.broadcastLocked(instance.FrameOutput, buf[:n])
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (s *supervisor) broadcastLocked(typ byte, payload []byte) {
	if typ == instance.FrameOutput {
		s.scrollback = append(s.scrollback, payload...)
		if len(s.scrollback) > scrollbackLimit {
			s.scrollback = append([]byte(nil), s.scrollback[len(s.scrollback)-scrollbackLimit:]...)
		}
		if len(s.clients) == 0 {
			s.unseen = append(s.unseen, payload...)
			if len(s.unseen) > exitLogTail {
				s.unseen = append([]byte(nil), s.unseen[len(s.unseen)-exitLogTail:]...)
			}
		}
	}
	f := outFrame{typ, append([]byte(nil), payload...)}
	for c := range s.clients {
		select {
		case c.out <- f:
		default:
			s.retireClientLocked(c)
		}
	}
}

func (s *supervisor) requestShutdown() {
	select {
	case s.shutdown <- struct{}{}:
	default:
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return exit.ExitCode()
	}
	return 1
}

func waitFor(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func appendLog(path, id, format string, args ...any) {
	if path == "" {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%s kandor[%s] "+format+"\n", append([]any{time.Now().Format(time.RFC3339), id}, args...)...)
}

func logWarnings(path, id string, warnings []string) {
	for _, w := range warnings {
		appendLog(path, id, "warning: %s", w)
	}
}

// logExit records a failure that happened after the supervisor started and
// before any client watched its output.
func logExit(path, id string, code int, output []byte) {
	if len(output) > exitLogTail {
		output = output[len(output)-exitLogTail:]
	}
	if msg := strings.TrimSpace(string(output)); msg != "" {
		appendLog(path, id, "exited with code %d: %s", code, msg)
		return
	}
	appendLog(path, id, "exited with code %d", code)
}

func (s *supervisor) run() int {
	defer signal.Stop(s.sigs)
	var waitErr error
	shuttingDown := false
	select {
	case waitErr = <-s.childDone:
	case <-s.shutdown:
		shuttingDown = true
	case <-s.sigs:
		shuttingDown = true
	}
	if shuttingDown {
		_ = s.child.Process.Signal(syscall.SIGTERM)
		select {
		case waitErr = <-s.childDone:
		case <-time.After(killTimeout):
			_ = s.child.Process.Kill()
			waitErr = <-s.childDone
		}
	}
	code := exitCode(waitErr)

	select {
	case <-s.outputDone:
	case <-time.After(2 * time.Second):
		_ = s.master.Close()
		<-s.outputDone
	}

	var warnings []string
	sandbox.Audit(s.req.Git, s.req.Project, func(msg string) { warnings = append(warnings, msg) })
	logWarnings(s.req.LogPath, s.id, warnings)
	for _, p := range s.req.Cleanup {
		_ = os.RemoveAll(p)
	}

	s.mu.Lock()
	s.finished = true
	s.exit = &instance.Exit{Code: code, Warnings: warnings}
	payload, _ := json.Marshal(*s.exit)
	var clients []*client
	for c := range s.clients {
		c.exit = payload
		clients = append(clients, c)
		delete(s.clients, c)
	}
	var retiring []*client
	for c := range s.retiring {
		retiring = append(retiring, c)
		delete(s.retiring, c)
	}
	unseen := append([]byte(nil), s.unseen...)
	s.mu.Unlock()

	// The instance may exit before the launching client connects; keep the
	// socket and scrollback alive briefly for it. A shutdown (kill or a
	// supervisor signal) has already consumed the token and nobody is
	// arriving to attach, so it must not wait.
	if !shuttingDown {
		select {
		case <-s.attachedCh:
		default:
			select {
			case <-s.attachedCh:
			case <-s.shutdown:
			case <-time.After(graceAfterExit):
			}
		}
	}
	s.mu.Lock()
	replayed := s.replayed
	s.mu.Unlock()
	if code != 0 && !shuttingDown && len(clients) == 0 && len(retiring) == 0 && !replayed {
		logExit(s.req.LogPath, s.id, code, unseen)
	}

	for _, c := range clients {
		close(c.out)
	}
	// Clients that attach after the finished state was set get the exit
	// frame synchronously in attach and close their own connection.

	_ = s.ln.Close()
	<-s.acceptCh
	_ = instance.Remove(s.req.InstanceDir, s.id)
	_ = os.Remove(s.sock)
	close(s.finishedCh)
	s.mu.Lock()
	wait := s.replayWait
	s.mu.Unlock()
	// A slow reader gets the replay wait to drain its writer. If it is still
	// going, skip the remaining output and send the exit/detach frame; only
	// close the connection if that also cannot complete.
	if !waitFor(&s.writers, wait) {
		s.mu.Lock()
		s.skipOutput = true
		s.mu.Unlock()
		_ = waitFor(&s.writers, 2*flushTimeout)
	}
	for _, c := range clients {
		_ = c.conn.Close()
	}
	for _, c := range retiring {
		_ = c.conn.Close()
	}
	_ = waitFor(&s.writers, flushTimeout)
	// Give a slow but steady finished-instance replay time to complete, then
	// close what remains so a stalled replay cannot pin the supervisor.
	_ = waitFor(&s.handlers, wait)
	s.mu.Lock()
	s.stopReplays = true
	replays := make([]net.Conn, 0, len(s.replaying))
	for conn := range s.replaying {
		replays = append(replays, conn)
	}
	s.mu.Unlock()
	for _, conn := range replays {
		_ = conn.Close()
	}
	s.handlers.Wait()
	s.deliverEOF()
	_ = s.master.Close()
	return 0
}

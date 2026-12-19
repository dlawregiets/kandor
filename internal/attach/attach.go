// Package attach connects the current terminal to a running instance.
package attach

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
)

// DefaultPrefix is Ctrl-b, the default tmux-style detach prefix.
const DefaultPrefix byte = 0x02

// ForegroundEnv marks an attach client that kandor brain started. The client
// takes the terminal foreground so tmux names the pane after the attached
// project instead of the brain.
const ForegroundEnv = "KANDOR_ATTACH_FOREGROUND"

// ParsePrefix parses a detach prefix: "ctrl-a".."ctrl-z" (or "C-a".."C-z"),
// or "none" to disable the detach key. Empty means the default (Ctrl-b).
func ParsePrefix(s string) (byte, error) {
	if s == "" {
		return DefaultPrefix, nil
	}
	name := strings.ToLower(strings.TrimSpace(s))
	switch name {
	case "none", "off":
		return 0, nil
	}
	for _, p := range []string{"ctrl-", "c-"} {
		if rest, ok := strings.CutPrefix(name, p); ok && len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z' {
			b := rest[0] - 'a' + 1
			switch b {
			case 0x08, 0x09, 0x0a, 0x0d:
				return 0, fmt.Errorf("detach key %q is not usable (ctrl-h, ctrl-i, ctrl-j and ctrl-m are terminal keys)", s)
			}
			return b, nil
		}
	}
	return 0, fmt.Errorf("invalid detach key %q (use ctrl-a..ctrl-z or none)", s)
}

// Run attaches to the instance listening on socket and copies the terminal
// both ways until the instance exits or the user detaches. A zero prefix
// disables the detach key. It returns the instance's exit code, or 0 after a
// detach.
func Run(socket string, detachPrefix byte, in io.Reader, out, errw io.Writer) (int, error) {
	// Only stdin decides whether the terminal must be handled: raw mode, the
	// detach prefix and Ctrl-z all act on it. A redirected stdout such as
	// `kandor attach ID > log` must not turn them off.
	interactive := false
	var inFd uintptr
	rows, cols := uint16(0), uint16(0)
	if f, ok := in.(*os.File); ok && pty.IsTerminal(f.Fd()) {
		interactive = true
		inFd = f.Fd()
		if r, c, ok := pty.GetWinsize(inFd); ok {
			rows, cols = r, c
		}
		// The child echoes and edits lines on its own pseudo-terminal, and
		// that output follows stdout. Raw mode turns off the local echo,
		// so with a redirected stdout typing looks dead.
		if f, ok := out.(*os.File); !ok || !pty.IsTerminal(f.Fd()) {
			_, _ = fmt.Fprintln(errw, "kandor: warning: stdout is redirected, so typed input is not echoed here; the agent draws into it")
		}
	}

	conn, err := net.Dial("unix", socket)
	if err != nil {
		return 1, fmt.Errorf("instance is not reachable: %w", err)
	}
	if !sameUser(conn) {
		_ = conn.Close()
		return 1, errors.New("instance socket belongs to another user")
	}
	defer func() { _ = conn.Close() }()

	ctl, err := json.Marshal(instance.Control{Cmd: "attach", Rows: rows, Cols: cols})
	if err != nil {
		return 1, err
	}
	if _, err := conn.Write(append(ctl, '\n')); err != nil {
		return 1, err
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return 1, errors.New("instance closed the connection during attach")
	}
	var reply instance.Reply
	if err := json.Unmarshal(line, &reply); err != nil {
		return 1, errors.New("invalid attach reply")
	}
	if !reply.OK {
		msg := reply.Error
		if msg == "" {
			msg = "attach refused"
		}
		return 1, errors.New(msg)
	}

	var writeMu sync.Mutex
	send := func(typ byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return instance.WriteFrame(conn, typ, payload)
	}

	var termMu sync.Mutex
	var suspended atomic.Bool
	var old syscall.Termios
	rawOn := false
	var suspendLocal func() error
	restore := func() {
		termMu.Lock()
		var err error
		if rawOn {
			rawOn = false
			err = pty.SetTermios(inFd, old)
		}
		termMu.Unlock()
		if err != nil {
			_, _ = fmt.Fprintf(errw, "kandor: warning: cannot restore the terminal: %v (run 'stty sane' or 'reset')\n", err)
		}
	}
	if interactive {
		if os.Getenv(ForegroundEnv) != "" {
			// Take the foreground only after dialing and the handshake, so a
			// slow or failed attach never leaves the terminal in the wrong
			// process group. The deferred restore runs before the parent gives
			// the foreground back to itself.
			restorePgrp := takeForeground(inFd)
			defer restorePgrp()
		}
		var err error
		old, err = pty.Raw(inFd)
		if err != nil {
			return 1, fmt.Errorf("cannot switch the terminal to raw mode: %w", err)
		}
		rawOn = true
		defer restore()
		// Ctrl-z suspends the attach client like a normal foreground program:
		// restore the terminal, stop so the shell can take over, then re-enter
		// raw mode and sync the window size after `fg`.
		// shortcut: no escape to forward a literal Ctrl-z to the sandbox, and
		// output produced while suspended may be skipped; upgrade with
		// per-client flow control if that loss matters.
		suspendLocal = func() error {
			termMu.Lock()
			if rawOn {
				if err := pty.SetTermios(inFd, old); err != nil {
					termMu.Unlock()
					return fmt.Errorf("cannot restore the terminal: %w", err)
				}
				rawOn = false
			}
			suspended.Store(true)
			termMu.Unlock()
			runtime.LockOSThread()
			killErr := syscall.Tgkill(os.Getpid(), syscall.Gettid(), syscall.SIGTSTP)
			runtime.UnlockOSThread()
			newOld, rawErr := pty.Raw(inFd)
			termMu.Lock()
			if rawErr == nil {
				old = newOld
				rawOn = true
			}
			suspended.Store(false)
			termMu.Unlock()
			if rawErr != nil {
				return fmt.Errorf("cannot switch the terminal back to raw mode: %w", rawErr)
			}
			if killErr != nil {
				return fmt.Errorf("cannot suspend: %w", killErr)
			}
			if r, c, ok := pty.GetWinsize(inFd); ok {
				if err := send(instance.FrameResize, instance.EncodeResize(r, c)); err != nil {
					return fmt.Errorf("cannot sync the terminal size: %w", err)
				}
			}
			return nil
		}
		// No shell job owns the client when a parent such as kandor brain
		// runs it: nothing could resume a stopped client, so Ctrl-z says so on
		// the terminal and leaves the client attached.
		// shortcut: the notice can split a frame the output loop is writing,
		// and the agent's next redraw may overprint it; upgrade with a status
		// channel if that garbling matters.
		if os.Getenv("KANDOR_NO_SUSPEND") != "" {
			suspendLocal = func() error {
				termMu.Lock()
				defer termMu.Unlock()
				_, _ = fmt.Fprintln(out, "kandor: Ctrl-z suspend is off inside kandor brain; use the detach key")
				return nil
			}
		}
	}

	stop := make(chan struct{})
	defer close(stop)
	detach := make(chan string, 1)
	requestDetach := func(msg string) {
		select {
		case detach <- msg:
		default:
		}
		_ = conn.Close()
	}

	// Terminal input, the detach prefix and Ctrl-z.
	go func() {
		buf := make([]byte, 32*1024)
		prefix := false
		var dec keyDecoder
		for {
			n, rerr := in.Read(buf)
			if n > 0 {
				if interactive {
					var pending []byte
					flush := func() bool {
						if len(pending) == 0 {
							return true
						}
						if send(instance.FrameInput, pending) != nil {
							return false
						}
						pending = pending[:0]
						return true
					}
					detached := false
					for _, ev := range dec.feed(buf[:n]) {
						switch {
						case ev.ctrl != 0:
							isPrefix := detachPrefix != 0 && ev.ctrl == detachPrefix
							isSuspend := ev.ctrl == 0x1a && detachPrefix != 0 && detachPrefix != 0x1a
							if ev.release {
								if isPrefix || isSuspend || prefix {
									continue
								}
								pending = append(pending, ev.raw...)
								continue
							}
							if isPrefix {
								if prefix {
									// A second prefix byte is a literal prefix,
									// as in the raw-byte path.
									pending = append(pending, ev.ctrl)
									prefix = false
								} else {
									if !flush() {
										return
									}
									prefix = true
								}
							} else if isSuspend {
								if !flush() {
									return
								}
								prefix = false
								if err := suspendLocal(); err != nil {
									_, _ = fmt.Fprintf(errw, "kandor: %v\n", err)
								}
							} else if prefix {
								prefix = false
							} else {
								pending = append(pending, ev.raw...)
							}
						case ev.letter != 0:
							if ev.release {
								if !prefix {
									pending = append(pending, ev.raw...)
								}
								continue
							}
							if prefix {
								if ev.letter == 'd' || ev.letter == 'D' {
									if !flush() {
										return
									}
									detached = true
									requestDetach("detached")
								} else {
									prefix = false
								}
								continue
							}
							pending = append(pending, ev.raw...)
						default:
							for i := 0; i < len(ev.raw); {
								end := nextRawUnit(ev.raw, i)
								unit := ev.raw[i:end]
								i = end
								if len(unit) == 1 {
									b := unit[0]
									switch {
									case detachPrefix != 0 && b == detachPrefix && !prefix:
										if !flush() {
											return
										}
										prefix = true
										continue
									case detachPrefix != 0 && prefix && (b == 'd' || b == 'D'):
										if !flush() {
											return
										}
										detached = true
										requestDetach("detached")
									case detachPrefix != 0 && prefix && b == detachPrefix:
										pending = append(pending, b)
										prefix = false
										continue
									case b == 0x1a && detachPrefix != 0 && detachPrefix != 0x1a:
										if !flush() {
											return
										}
										prefix = false
										if err := suspendLocal(); err != nil {
											_, _ = fmt.Fprintf(errw, "kandor: %v\n", err)
										}
										continue
									}
								}
								if detached {
									break
								}
								if detachPrefix != 0 && prefix {
									prefix = false
								} else {
									pending = append(pending, unit...)
								}
							}
						}
						if detached {
							break
						}
					}
					if detached {
						return
					}
					if !flush() {
						return
					}
				} else if send(instance.FrameInput, buf[:n]) != nil {
					return
				}
			}
			if rerr != nil {
				// A piped stdin ends before the instance does: deliver the
				// EOF to the child and keep reading the instance's output.
				// A terminal never reaches this path (it reads until exit).
				if !interactive {
					_ = send(instance.FrameEOF, nil)
				}
				return
			}
		}
	}()

	// Window size changes.
	if interactive {
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-winch:
					if r, c, ok := pty.GetWinsize(inFd); ok {
						_ = send(instance.FrameResize, instance.EncodeResize(r, c))
					}
				}
			}
		}()
	}

	// Signals that end the client detach it; the instance keeps running.
	sigs := make(chan os.Signal, 1)
	captured := []os.Signal{syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT}
	signal.Notify(sigs, captured...)
	defer signal.Stop(sigs)
	go func() {
		select {
		case <-stop:
		case <-sigs:
			requestDetach("detached")
		}
	}()

	for {
		typ, payload, err := instance.ReadFrame(br)
		if err != nil {
			select {
			case msg := <-detach:
				restore()
				_, _ = fmt.Fprintf(errw, "kandor: %s (instance still running)\n", msg)
				return 0, nil
			default:
			}
			return 1, errors.New("instance connection closed unexpectedly")
		}
		switch typ {
		case instance.FrameOutput:
			termMu.Lock()
			if suspended.Load() {
				termMu.Unlock()
				continue
			}
			err := writeAll(out, payload)
			termMu.Unlock()
			if err != nil {
				return 1, err
			}
		case instance.FrameDetach:
			restore()
			msg := string(payload)
			if msg == "" {
				msg = "detached"
			}
			_, _ = fmt.Fprintf(errw, "kandor: %s (instance still running)\n", msg)
			return 0, nil
		case instance.FrameExit:
			var ex instance.Exit
			if err := json.Unmarshal(payload, &ex); err != nil {
				return 1, errors.New("invalid exit frame")
			}
			restore()
			for _, w := range ex.Warnings {
				_, _ = fmt.Fprintf(errw, "kandor: warning: %s\n", w)
			}
			return ex.Code, nil
		}
	}
}

// takeForeground makes this process group the terminal's foreground group
// when it is not already, so tmux names the pane after the attach client
// rather than its parent, and returns a function that restores the old group.
// It is best-effort: losing the name is not worth failing the attach.
func takeForeground(fd uintptr) func() {
	noop := func() {}
	cur, err := pty.ForegroundPgrp(fd)
	if err != nil {
		return noop
	}
	mine := syscall.Getpgrp()
	if cur == mine {
		return noop
	}
	signal.Ignore(syscall.SIGTTOU)
	err = pty.SetForegroundPgrp(fd, mine)
	signal.Reset(syscall.SIGTTOU)
	if err != nil {
		return noop
	}
	return func() {
		now, err := pty.ForegroundPgrp(fd)
		if err != nil || now != mine {
			return
		}
		// Do not point the terminal at a dead group, for example when the
		// brain was killed while the client was attached.
		if err := syscall.Kill(-cur, 0); err != nil && !errors.Is(err, syscall.EPERM) {
			return
		}
		_ = pty.SetForegroundPgrp(fd, cur)
	}
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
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

// killWait bounds how long Kill waits for the supervisor to confirm the
// stop.  A shutdown can legitimately take over half a minute (child kill,
// replay and flush waits), so the deadline sits well above that; a wedged
// supervisor (a child stuck in D state) must not block kill forever.
//
// Tests lower it.
var killWait = time.Minute

// Kill asks the instance listening on socket to stop its sandbox and waits
// until the supervisor has finished cleaning up.
func Kill(socket string) error {
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return fmt.Errorf("instance is not reachable: %w", err)
	}
	if !sameUser(conn) {
		_ = conn.Close()
		return errors.New("instance socket belongs to another user")
	}
	defer func() { _ = conn.Close() }()
	ctl, _ := json.Marshal(instance.Control{Cmd: "kill"})
	if _, err := conn.Write(append(ctl, '\n')); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(killWait))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("instance did not confirm the stop: %w", err)
	}
	var reply instance.Reply
	if json.Unmarshal(line, &reply) != nil {
		return errors.New("invalid kill reply")
	}
	if !reply.OK {
		return errors.New(reply.Error)
	}
	return nil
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

// nextRawUnit returns the end of one key unit in a raw event: a complete
// escape sequence/escape-prefixed key or one UTF-8 rune, so a pending detach
// prefix swallows the whole key instead of splitting it.
func nextRawUnit(raw []byte, i int) int {
	if raw[i] == 0x1b {
		if i+1 < len(raw) && raw[i+1] == '[' {
			j := csiParamsEnd(raw, i)
			if j < len(raw) && raw[j] >= 0x40 && raw[j] <= 0x7e {
				return j + 1
			}
			return len(raw)
		}
		if i+1 < len(raw) && raw[i+1] == 'O' {
			if i+2 < len(raw) && raw[i+2] >= 0x20 && raw[i+2] != 0x7f {
				return i + 3
			}
			if i+2 < len(raw) {
				return i + 2
			}
			return len(raw)
		}
		if i+1 < len(raw) {
			r, size := utf8.DecodeRune(raw[i+1:])
			// ESC followed by a control byte is a lone Escape, not an
			// escape-prefixed key; leave the control byte for prefix handling.
			if r < 0x20 || r == 0x7f {
				return i + 1
			}
			return i + 1 + size
		}
		return i + 1
	}
	_, size := utf8.DecodeRune(raw[i:])
	return i + size
}

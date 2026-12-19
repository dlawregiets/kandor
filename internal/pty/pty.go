// Package pty allocates pseudo-terminals and changes terminal modes.
package pty

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// Winsize is the kernel's terminal size structure.
type Winsize struct {
	Rows, Cols, Xpixel, Ypixel uint16
}

// Open allocates a pseudo-terminal pair.  The master is the kandor side; the
// slave is the sandbox's terminal.
func Open() (master, slave *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if err := Control(m, func(fd uintptr) error {
		return ioctl(fd, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock))
	}); err != nil {
		_ = m.Close()
		return nil, nil, err
	}
	var n uint32
	if err := Control(m, func(fd uintptr) error {
		return ioctl(fd, syscall.TIOCGPTN, unsafe.Pointer(&n))
	}); err != nil {
		_ = m.Close()
		return nil, nil, err
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = m.Close()
		return nil, nil, err
	}
	return m, s, nil
}

// Control invokes fn with f's descriptor without calling Fd, which would
// switch the file to blocking mode and disable runtime poller deadlines.
func Control(f *os.File, fn func(fd uintptr) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(fd) }); err != nil {
		return err
	}
	return ferr
}

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

// GetWinsize returns a terminal's size, or false when fd is not a terminal
// or the size is unset.
func GetWinsize(fd uintptr) (rows, cols uint16, ok bool) {
	var ws Winsize
	if ioctl(fd, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil {
		return 0, 0, false
	}
	return ws.Rows, ws.Cols, ws.Rows > 0 && ws.Cols > 0
}

// SetWinsize sets a terminal's size (and sends SIGWINCH to its foreground
// process group, if any).
func SetWinsize(fd uintptr, rows, cols uint16) error {
	ws := Winsize{Rows: rows, Cols: cols}
	if ws.Rows == 0 {
		ws.Rows = 24
	}
	if ws.Cols == 0 {
		ws.Cols = 80
	}
	return ioctl(fd, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

// ForegroundPgrp returns the terminal's foreground process group.
func ForegroundPgrp(fd uintptr) (int, error) {
	var pgrp int32
	if err := ioctl(fd, syscall.TIOCGPGRP, unsafe.Pointer(&pgrp)); err != nil {
		return 0, err
	}
	if pgrp <= 0 {
		return 0, fmt.Errorf("terminal has no foreground process group")
	}
	return int(pgrp), nil
}

// SetForegroundPgrp makes pgrp the terminal's foreground process group.
func SetForegroundPgrp(fd uintptr, pgrp int) error {
	p := int32(pgrp)
	return ioctl(fd, syscall.TIOCSPGRP, unsafe.Pointer(&p))
}

// SignalForeground sends sig to the terminal's foreground process group.
func SignalForeground(fd uintptr, sig syscall.Signal) error {
	pgrp, err := ForegroundPgrp(fd)
	if err != nil {
		return err
	}
	return syscall.Kill(-pgrp, sig)
}

// GetTermios reads the terminal modes of fd.
func GetTermios(fd uintptr) (syscall.Termios, error) {
	var t syscall.Termios
	if err := ioctl(fd, syscall.TCGETS, unsafe.Pointer(&t)); err != nil {
		return t, err
	}
	return t, nil
}

// SetTermios writes terminal modes on fd.
func SetTermios(fd uintptr, t syscall.Termios) error {
	return ioctl(fd, syscall.TCSETS, unsafe.Pointer(&t))
}

// IsTerminal reports whether fd is a terminal.
func IsTerminal(fd uintptr) bool {
	_, err := GetTermios(fd)
	return err == nil
}

// Raw turns off line buffering, echo, signal generation and output
// processing on fd and returns the previous modes so the caller can restore
// them.
func Raw(fd uintptr) (syscall.Termios, error) {
	old, err := GetTermios(fd)
	if err != nil {
		return old, err
	}
	t := old
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN] = 1
	t.Cc[syscall.VTIME] = 0
	if err := SetTermios(fd, t); err != nil {
		return old, err
	}
	return old, nil
}

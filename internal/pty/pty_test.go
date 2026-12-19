package pty

import (
	"io"
	"syscall"
	"testing"
	"time"
)

func TestOpenAndWinsize(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if err := SetWinsize(master.Fd(), 33, 120); err != nil {
		t.Fatal(err)
	}
	rows, cols, ok := GetWinsize(slave.Fd())
	if !ok || rows != 33 || cols != 120 {
		t.Errorf("winsize on slave = %d, %d, %v", rows, cols, ok)
	}
	if _, err := master.WriteString("ping\n"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(slave, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ping\n" {
		t.Errorf("slave read %q", buf)
	}
}

func TestRawRestores(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	old, err := Raw(slave.Fd())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := GetTermios(slave.Fd())
	if err != nil {
		t.Fatal(err)
	}
	if old.Lflag == raw.Lflag && old.Oflag == raw.Oflag {
		t.Error("Raw did not change the terminal modes")
	}
	if err := SetTermios(slave.Fd(), old); err != nil {
		t.Fatal(err)
	}
	restored, err := GetTermios(slave.Fd())
	if err != nil {
		t.Fatal(err)
	}
	if restored.Lflag != old.Lflag || restored.Oflag != old.Oflag {
		t.Error("terminal modes were not restored")
	}
}

// Open and the Control ioctl helper must not call Fd, which switches the
// master to blocking mode and makes write deadlines ineffective.
func TestMasterStaysNonBlocking(t *testing.T) {
	m, s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	defer func() { _ = s.Close() }()
	flags := func() uintptr {
		t.Helper()
		rc, err := m.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var fl uintptr
		if err := rc.Control(func(fd uintptr) {
			f, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
			if errno != 0 {
				t.Fatalf("fcntl: %v", errno)
			}
			fl = f
		}); err != nil {
			t.Fatal(err)
		}
		return fl
	}
	if flags()&syscall.O_NONBLOCK == 0 {
		t.Fatal("master is blocking after Open")
	}
	if err := Control(m, func(fd uintptr) error { return SetWinsize(fd, 24, 80) }); err != nil {
		t.Fatal(err)
	}
	if flags()&syscall.O_NONBLOCK == 0 {
		t.Fatal("master became blocking after Control ioctl")
	}
	if err := m.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetWriteDeadline: %v", err)
	}
}

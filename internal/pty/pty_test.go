package pty

import (
	"io"
	"testing"
)

func TestOpenAndWinsize(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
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
	defer master.Close()
	defer slave.Close()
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

package instance

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRegistryRoundTrip(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	old := Info{ID: "aaa111", PID: 1, Socket: SocketPath(dir, "aaa111"), Project: "/p/a", Agent: "opencode", Started: now}
	newer := Info{ID: "bbb222", PID: 1, Socket: SocketPath(dir, "bbb222"), Project: "/p/b", Agent: "shell", Started: now.Add(time.Second)}
	for _, in := range []Info{old, newer} {
		if err := Save(dir, in); err != nil {
			t.Fatal(err)
		}
	}
	list, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != newer.ID || list[1].ID != old.ID {
		t.Fatalf("List = %+v, want newest first", list)
	}
	got, err := Load(dir, "aaa")
	if err != nil || got.ID != old.ID {
		t.Fatalf("Load(prefix) = %+v, %v", got, err)
	}
	if err := Remove(dir, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, old.ID); err == nil {
		t.Error("removed instance was still found")
	}
}

func TestRegistryDropsStaleEntry(t *testing.T) {
	dir := t.TempDir()
	stale := Info{ID: "dead01", PID: 1 << 29, Socket: SocketPath(dir, "dead01"), Started: time.Now()}
	if err := Save(dir, stale); err != nil {
		t.Fatal(err)
	}
	list, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("List = %+v, want stale entry dropped", list)
	}
}

func TestRegistryDropsRecycledPID(t *testing.T) {
	dir := t.TempDir()
	start, err := ProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	live := Info{ID: "live01", PID: os.Getpid(), PIDStart: start, Socket: SocketPath(dir, "live01"), Started: time.Now()}
	recycled := Info{ID: "old01", PID: os.Getpid(), PIDStart: start + 1, Socket: SocketPath(dir, "old01"), Started: time.Now()}
	for _, in := range []Info{live, recycled} {
		if err := Save(dir, in); err != nil {
			t.Fatal(err)
		}
	}
	list, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != live.ID {
		t.Fatalf("List = %+v, want only the matching process", list)
	}
	if _, err := os.Stat(jsonPath(dir, recycled.ID)); !os.IsNotExist(err) {
		t.Errorf("recycled process entry was not removed: %v", err)
	}
}

func TestAliveProcessKeepsEntryOnStartError(t *testing.T) {
	if !aliveProcess(os.Getpid(), 1, func(int) (uint64, error) {
		return 0, errors.New("temporary /proc error")
	}) {
		t.Error("a live process was rejected because its start time could not be read")
	}
}

func TestLoadPrefix(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"abc001", "abc002"} {
		if err := Save(dir, Info{ID: id, PID: 1, Socket: SocketPath(dir, id), Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(dir, "abc0"); err == nil {
		t.Error("ambiguous prefix was accepted")
	}
	if got, err := Load(dir, "abc001"); err != nil || got.ID != "abc001" {
		t.Errorf("exact id = %+v, %v", got, err)
	}
}

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, FrameOutput, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if typ != FrameOutput || string(payload) != "hello" {
		t.Errorf("ReadFrame = %q, %q", typ, payload)
	}
	rows, cols, ok := DecodeResize(EncodeResize(24, 80))
	if !ok || rows != 24 || cols != 80 {
		t.Errorf("resize = %d, %d, %v", rows, cols, ok)
	}
}

func TestReadFrameRejectsOversize(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(FrameOutput)
	buf.Write([]byte{0x7f, 0xff, 0xff, 0xff})
	if _, _, err := ReadFrame(&buf); err == nil {
		t.Error("oversize frame was accepted")
	}
}

func TestEnsureDirKeepsExistingParentPerms(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "kandor")
	if err := EnsureDir(dir, os.Getuid()); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	st, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Errorf("parent perms = %o, want 0755 untouched", st.Mode().Perm())
	}
	dst, _ := os.Stat(dir)
	if dst.Mode().Perm() != 0o700 {
		t.Errorf("registry dir perms = %o, want 0700", dst.Mode().Perm())
	}
}

func TestEnsureDirRejectsWritableParent(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(filepath.Join(parent, "kandor"), os.Getuid()); err == nil {
		t.Error("a world-writable non-sticky parent was accepted")
	}
}

func TestEnsureDirCreatesMissingParentPrivate(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "runtime")
	dir := filepath.Join(parent, "kandor")
	if err := EnsureDir(dir, os.Getuid()); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	st, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("created parent perms = %o, want 0700", st.Mode().Perm())
	}
}

func TestEnsureDirConcurrentStarts(t *testing.T) {
	for range 20 {
		root := t.TempDir()
		dir := filepath.Join(root, "runtime", "kandor")
		start := make(chan struct{})
		errs := make(chan error, 8)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- EnsureDir(dir, os.Getuid())
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent EnsureDir: %v", err)
			}
		}
	}
}

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
)

func TestCommandListEmpty(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	code, out, errs := call(t, "list")
	if code != 0 || !strings.Contains(out, "no running instances") {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
}

func TestCommandListShowsInstance(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	dir := instance.Dir(run, os.Getuid())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	in := instance.Info{
		ID:      "abc123",
		PID:     os.Getpid(),
		Socket:  filepath.Join(dir, "abc123.sock"),
		Project: "/tmp/project",
		Agent:   "opencode",
		Started: time.Now(),
	}
	if err := instance.Save(dir, in); err != nil {
		t.Fatal(err)
	}
	code, out, errs := call(t, "list")
	if code != 0 || !strings.Contains(out, "abc123") || !strings.Contains(out, "opencode") || !strings.Contains(out, "/tmp/project") {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
}

func TestInvalidDetachKey(t *testing.T) {
	configFile(t, "")
	code, _, errs := call(t, "--dry-run", "--detach-key", "bogus")
	if code != 1 || !strings.Contains(errs, "invalid detach key") {
		t.Errorf("invalid detach key = %d, %q", code, errs)
	}
}

func TestCommandAttachNoInstance(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	code, _, errs := call(t, "attach")
	if code != 1 || !strings.Contains(errs, "no running instances") {
		t.Errorf("attach = %d, %q", code, errs)
	}
	code, _, errs = call(t, "kill", "nope")
	if code != 1 || !strings.Contains(errs, `no instance "nope"`) {
		t.Errorf("kill = %d, %q", code, errs)
	}
}

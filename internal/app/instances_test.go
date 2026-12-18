package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dlawregiets/kandor/internal/instance"
	"github.com/dlawregiets/kandor/internal/pty"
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

func TestDetachPrefix(t *testing.T) {
	// The key recorded by the instance wins over the current configuration,
	// so a start with --detach-key, a section or a project file keeps working
	// after re-attaching.
	configFile(t, "[instances]\ndetach_key = \"ctrl-x\"\n")
	prefix, err := detachPrefix(instance.Info{DetachKey: "ctrl-a"})
	if err != nil || prefix != 0x01 {
		t.Errorf("recorded key: prefix = %v, err = %v, want ctrl-a", prefix, err)
	}
	// Entries written before the key was stored fall back to the user file.
	prefix, err = detachPrefix(instance.Info{})
	if err != nil || prefix != 0x18 {
		t.Errorf("fallback key: prefix = %v, err = %v, want ctrl-x", prefix, err)
	}
	if _, err := detachPrefix(instance.Info{DetachKey: "bogus"}); err == nil {
		t.Error("an invalid recorded key was accepted")
	}
	configFile(t, "[sandbox]\nnope = 1\n")
	if _, err := detachPrefix(instance.Info{}); err == nil {
		t.Error("an invalid config file was not reported")
	}
}

func TestInitialTerminalSizeRequiresStdoutTerminal(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	if _, _, tty := initialTerminalSize(slave, &bytes.Buffer{}); tty {
		t.Error("piped stdout reported interactive")
	}
	if _, _, tty := initialTerminalSize(slave, slave); !tty {
		t.Error("terminal stdout not reported interactive")
	}
}

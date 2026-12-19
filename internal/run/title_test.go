package run

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestSetProcessTitle runs the helper in a child test binary: the helper
// replaces its own image, so the printed name comes from the renamed process.
func TestSetProcessTitle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestSetProcessTitleHelper")
	cmd.Env = append(os.Environ(), "KANDOR_TEST_TITLE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "name=kandor:example\n") {
		t.Errorf("process name not set; output:\n%s", out)
	}
}

func TestSetProcessTitleHelper(t *testing.T) {
	if os.Getenv("KANDOR_TEST_TITLE") != "1" {
		t.Skip("helper for TestSetProcessTitle")
	}
	SetProcessTitle("kandor:example")
	_, _ = os.Stdout.WriteString("name=" + os.Args[0] + "\n")
}

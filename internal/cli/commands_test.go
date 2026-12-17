package cli

import "testing"

func TestParseInstanceCommands(t *testing.T) {
	r := parse(t, "list")
	if r.Command != "list" || r.Instance != "" {
		t.Errorf("list = %+v", r)
	}
	r = parse(t, "ls")
	if r.Command != "list" {
		t.Errorf("ls = %+v", r)
	}
	r = parse(t, "attach", "abc123")
	if r.Command != "attach" || r.Instance != "abc123" {
		t.Errorf("attach = %+v", r)
	}
	r = parse(t, "attach")
	if r.Command != "attach" || r.Instance != "" {
		t.Errorf("attach without id = %+v", r)
	}
	r = parse(t, "at", "abc123")
	if r.Command != "attach" || r.Instance != "abc123" {
		t.Errorf("at = %+v", r)
	}
	r = parse(t, "kill", "abc123")
	if r.Command != "kill" || r.Instance != "abc123" {
		t.Errorf("kill = %+v", r)
	}
	r = parse(t, "brain")
	if r.Command != "brain" {
		t.Errorf("brain = %+v", r)
	}
	if _, err := Parse([]string{"brain", "extra"}, isSub); err == nil {
		t.Error("brain with argument was accepted")
	}
	if _, err := Parse([]string{"kill"}, isSub); err == nil {
		t.Error("kill without id was accepted")
	}
	if _, err := Parse([]string{"list", "extra"}, isSub); err == nil {
		t.Error("list with argument was accepted")
	}
	if _, err := Parse([]string{"kill", ""}, isSub); err == nil {
		t.Error("kill with an empty id was accepted")
	}
	r = parse(t, "--dry-run", "kill", "abc123")
	if r.Command != "" || !r.DryRun || len(r.AgentArgs) != 2 {
		t.Errorf("--dry-run kill = %+v, want agent args", r)
	}
	// After -- the token goes to the agent, not to kandor.
	r = parse(t, "--", "attach")
	if r.Command != "" || len(r.AgentArgs) != 1 || r.AgentArgs[0] != "attach" {
		t.Errorf("-- attach = %+v", r)
	}
	// Agent arguments after a subcommand-looking token still work when the
	// token is an agent subcommand.
	r = parse(t, "run", "list")
	if r.Command != "" || len(r.AgentArgs) != 2 {
		t.Errorf("run list = %+v", r)
	}
	for _, args := range [][]string{{"attach", "--help"}, {"kill", "-h"}} {
		if r := parse(t, args...); !r.Help {
			t.Errorf("%v did not set Help", args)
		}
	}
	for _, args := range [][]string{{"attach", "-d"}, {"kill", "--bogus"}} {
		if _, err := Parse(args, isSub); err == nil {
			t.Errorf("%v accepted an option as instance id", args)
		}
	}
	if r := parse(t, "attach", "--", "--weird"); r.Instance != "--weird" {
		t.Errorf("attach -- --weird = %+v", r)
	}
}

func TestParseDetachKey(t *testing.T) {
	r := parse(t, "--detach-key", "ctrl-a")
	if r.Overrides.DetachKey != "ctrl-a" {
		t.Errorf("DetachKey = %q", r.Overrides.DetachKey)
	}
	if _, err := Parse([]string{"--detach-key"}, isSub); err == nil || err.Error() != "--detach-key requires a key name" {
		t.Errorf("missing detach-key error = %v", err)
	}
}

func TestParseDetach(t *testing.T) {
	for _, args := range [][]string{{"--detach"}, {"-d"}} {
		if r := parse(t, args...); !r.Detach {
			t.Errorf("%v did not set Detach", args)
		}
	}
}

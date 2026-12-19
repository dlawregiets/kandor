package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dlawregiets/kandor/internal/agent"
	"github.com/dlawregiets/kandor/internal/config"
	"github.com/dlawregiets/kandor/internal/effects"
	"github.com/dlawregiets/kandor/internal/paths"
)

// indexSeq returns the position of seq in args, or -1.
func indexSeq(args []string, seq ...string) int {
	for i := 0; i+len(seq) <= len(args); i++ {
		if slices.Equal(args[i:i+len(seq)], seq) {
			return i
		}
	}
	return -1
}

func hasSeq(args []string, seq ...string) bool { return indexSeq(args, seq...) >= 0 }

type env struct {
	home, project, runtime string
	in                     Input
	warns                  []string
	vars                   map[string]string
}

// newEnv builds a fake HOME and project under t.TempDir().  The temporary
// directory is resolved so it matches what Resolve returns.
func newEnv(t *testing.T) *env {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	e := &env{
		home:    filepath.Join(root, "home"),
		runtime: filepath.Join(root, "run"),
		vars:    map[string]string{},
	}
	e.project = filepath.Join(e.home, "code", "proj")
	for _, d := range []string{e.project, e.runtime, filepath.Join(root, "bin")} {
		_ = os.MkdirAll(d, 0o755)
	}
	e.in = Input{
		Settings: config.Settings{ProjectDir: e.project, Network: true, ProtectGit: false, MountGitConfig: true},
		Host:     paths.Host{Home: e.home, RuntimeDir: e.runtime, UID: os.Getuid()},
		Features: Features{Chmod: true},
		Binary:   filepath.Join(root, "bin", "opencode"),
		Getenv:   func(k string) string { return e.vars[k] },
		Warn:     func(s string) { e.warns = append(e.warns, s) },
	}
	return e
}

func (e *env) build(t *testing.T) ([]string, Result) {
	t.Helper()
	p := NewPlan(e.in.Features)
	r, err := BuildMounts(p, e.in)
	if err != nil {
		t.Fatalf("BuildMounts error: %v", err)
	}
	return p.Args(), r
}

func (e *env) buildErr(t *testing.T) error {
	t.Helper()
	_, err := BuildMounts(NewPlan(e.in.Features), e.in)
	if err == nil {
		t.Fatal("BuildMounts succeeded, want error")
	}
	return err
}

func TestParseFeatures(t *testing.T) {
	f := ParseFeatures("usage: bwrap [OPTIONS...]\n    --chmod OCTAL PATH\n    --disable-userns  Forbid...\n")
	if f != (Features{Chmod: true, DisableUserns: true}) {
		t.Errorf("ParseFeatures = %+v", f)
	}
	all := ParseFeatures("--unshare-user-try --disable-userns --chmod --unshare-cgroup-try --new-session --die-with-parent --cap-drop --dev-bind")
	if all != (Features{true, true, true, true, true, true, true, true}) {
		t.Errorf("ParseFeatures(all) = %+v", all)
	}
}

func TestPlanDedupesByDestination(t *testing.T) {
	p := NewPlan(Features{})
	p.RW("/a", "/d")
	p.RO("/b", "/d")
	p.Bind("/c", "/c", false)
	p.Bind("/c", "/c", true)
	want := []string{"--bind", "/a", "/d", "--ro-bind", "/c", "/c", "--bind", "/c", "/c"}
	if !slices.Equal(p.Args(), want) {
		t.Errorf("Args = %q, want %q", p.Args(), want)
	}
}

func TestPlanTmpfsChmod(t *testing.T) {
	dir := t.TempDir()
	p := NewPlan(Features{Chmod: true})
	p.Tmpfs(dir, "1777")
	p.Tmpfs(filepath.Join(dir, "missing"), "")
	p.PrivateDir("/x", "0700")
	want := []string{"--tmpfs", dir, "--chmod", "1777", dir, "--dir", "/x", "--tmpfs", "/x", "--chmod", "0700", "/x"}
	if !slices.Equal(p.Args(), want) {
		t.Errorf("Args = %q", p.Args())
	}
	p = NewPlan(Features{})
	p.PrivateDir("/x", "0700")
	if hasSeq(p.Args(), "--chmod") {
		t.Error("--chmod used without the feature")
	}
}

func TestMountsBaseLayout(t *testing.T) {
	e := newEnv(t)
	args, _ := e.build(t)
	for _, seq := range [][]string{
		{"--ro-bind", "/", "/"}, {"--dev", "/dev"}, {"--proc", "/proc"},
		{"--tmpfs", "/tmp", "--chmod", "1777", "/tmp"}, {"--dir", e.home},
		{"--dir", e.runtime, "--tmpfs", e.runtime, "--chmod", "0700", e.runtime},
		{"--bind", e.project, e.project},
	} {
		if !hasSeq(args, seq...) {
			t.Errorf("args missing %q:\n%q", seq, args)
		}
	}
	if indexSeq(args, "--tmpfs", "/tmp") > indexSeq(args, "--bind", e.project, e.project) {
		t.Error("home is hidden after the project is mounted")
	}
	if hasSeq(args, "--tmpfs", "/var/tmp") == false && dirExists("/var/tmp") {
		t.Error("/var/tmp not hidden")
	}
}

func dirExists(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

func TestMountsAgentBinds(t *testing.T) {
	e := newEnv(t)
	rw, ro := filepath.Join(e.home, "state"), filepath.Join(e.home, "bin-cache")
	_ = os.MkdirAll(rw, 0o755)
	_ = os.MkdirAll(ro, 0o755)
	e.in.AgentBinds = []agent.Bind{{Src: rw, Dest: rw, Writable: true}, {Src: ro, Dest: "/dest", FollowSymlinks: true}}
	args, _ := e.build(t)
	if !hasSeq(args, "--bind", rw, rw) || !hasSeq(args, "--ro-bind", ro, "/dest") {
		t.Errorf("agent binds missing: %q", args)
	}
}

// A child bind must be applied after its parent even when the caller lists
// them in the other order.
func TestMountsAgentBindsParentBeforeChild(t *testing.T) {
	e := newEnv(t)
	parent := filepath.Join(e.home, "state")
	child := filepath.Join(parent, "bin")
	e.in.AgentBinds = []agent.Bind{
		{Src: child, Dest: child, Writable: true},
		{Src: parent, Dest: parent, Writable: true},
	}
	args, _ := e.build(t)
	parentAt, childAt := indexSeq(args, "--bind", parent, parent), indexSeq(args, "--bind", child, child)
	if parentAt < 0 || childAt < 0 || parentAt > childAt {
		t.Errorf("parent bind is not before the child bind: %q", args)
	}
}

func TestMountsSettingsOrder(t *testing.T) {
	e := newEnv(t)
	x := filepath.Join(e.home, "go")
	_ = os.MkdirAll(x, 0o755)
	e.in.Settings.Mounts = []config.MountSpec{{Path: x}, {Path: x, Writable: true}}
	args, _ := e.build(t)
	ro, rw := indexSeq(args, "--ro-bind", x, x), indexSeq(args, "--bind", x, x)
	if ro < 0 || rw < 0 || ro > rw {
		t.Errorf("want --ro-bind then --bind of %s: %q", x, args)
	}
}

func TestMountsDeviceBind(t *testing.T) {
	// /dev/null is a character device on every Linux, so mounting it
	// exercises the device path without privileges to create a node.
	e := newEnv(t)
	e.in.Features.DevBind = true
	e.in.Settings.Mounts = []config.MountSpec{{Path: "/dev/null", Writable: true}}
	args, _ := e.build(t)
	if !hasSeq(args, "--dev-bind", "/dev/null", "/dev/null") {
		t.Errorf("no --dev-bind for /dev/null: %q", args)
	}
	if indexSeq(args, "--dev", "/dev") > indexSeq(args, "--dev-bind", "/dev/null", "/dev/null") {
		t.Error("--dev-bind is before --dev, so the minimal /dev would hide the device")
	}
	if e.warned("/dev/null") {
		t.Errorf("unexpected warning for world-accessible /dev/null: %q", e.warns)
	}

	// Without --dev-bind support the mount falls back to a plain bind,
	// which cannot be opened, so kandor must say so.
	e = newEnv(t)
	e.in.Settings.Mounts = []config.MountSpec{{Path: "/dev/null", Writable: true}}
	args, _ = e.build(t)
	if !hasSeq(args, "--bind", "/dev/null", "/dev/null") {
		t.Errorf("no fallback --bind for /dev/null: %q", args)
	}
	if !e.warned("no --dev-bind") {
		t.Errorf("no warning about the missing --dev-bind: %q", e.warns)
	}
}

func TestDeviceAccessible(t *testing.T) {
	for _, tc := range []struct {
		name     string
		st       syscall.Stat_t
		uid, gid uint32
		writable bool
		want     bool
	}{
		{"owner rw", syscall.Stat_t{Uid: 1000, Mode: 0o600}, 1000, 1000, true, true},
		{"owner read on writable mount", syscall.Stat_t{Uid: 1000, Mode: 0o400}, 1000, 1000, true, false},
		{"owner read on read-only mount", syscall.Stat_t{Uid: 1000, Mode: 0o400}, 1000, 1000, false, true},
		{"group rw", syscall.Stat_t{Gid: 20, Mode: 0o660}, 1000, 20, true, true},
		{"group read on writable mount", syscall.Stat_t{Gid: 20, Mode: 0o640}, 1000, 20, true, false},
		{"other rw", syscall.Stat_t{Mode: 0o666}, 1000, 1000, true, true},
		{"group device for outsider", syscall.Stat_t{Gid: 20, Mode: 0o660}, 1000, 1000, true, false},
		{"owner class wins over group", syscall.Stat_t{Uid: 1000, Gid: 20, Mode: 0o060}, 1000, 20, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := deviceAccessible(&tc.st, tc.uid, tc.gid, tc.writable); got != tc.want {
				t.Errorf("deviceAccessible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMountsProjectReadOnlyIgnored(t *testing.T) {
	e := newEnv(t)
	e.in.Settings.Mounts = []config.MountSpec{{Path: e.project}}
	args, _ := e.build(t)
	if hasSeq(args, "--ro-bind", e.project, e.project) {
		t.Error("a configured read-only mount of the project was kept")
	}
	if !hasSeq(args, "--bind", e.project, e.project) {
		t.Error("the project is not mounted read-write")
	}

	e.in.Settings.Mounts = []config.MountSpec{{Path: e.project, Explicit: true}}
	args, _ = e.build(t)
	if !hasSeq(args, "--ro-bind", e.project, e.project) {
		t.Error("an explicit read-only mount of the project was ignored")
	}
}

func TestMountsMissingPath(t *testing.T) {
	e := newEnv(t)
	missing := filepath.Join(e.home, "missing")
	e.in.Settings.Mounts = []config.MountSpec{{Path: missing}}
	if err := e.buildErr(t); err.Error() != "ro path does not exist: "+missing {
		t.Errorf("err = %q", err)
	}
	e.in.Settings.Mounts = []config.MountSpec{{Path: missing, Writable: true}}
	if err := e.buildErr(t); err.Error() != "rw path does not exist: "+missing {
		t.Errorf("err = %q", err)
	}
}

func TestMountsRefusesBroad(t *testing.T) {
	e := newEnv(t)
	e.in.Settings.Mounts = []config.MountSpec{{Path: e.home, Writable: true}}
	if err := e.buildErr(t); !strings.Contains(err.Error(), "refusing to mount") {
		t.Errorf("err = %q", err)
	}
	e.in.Settings.Mounts = []config.MountSpec{{Path: "/usr"}}
	if err := e.buildErr(t); !strings.Contains(err.Error(), "refusing to mount top-level directory '/usr'") {
		t.Errorf("err = %q", err)
	}
}

func TestMountsWorktreeBase(t *testing.T) {
	e := newEnv(t)
	_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
	base := filepath.Join(e.home, "worktrees")
	dir := filepath.Join(base, "proj")
	e.in.Settings.WorktreeBase = base
	args, _ := e.build(t)
	if !dirExists(dir) {
		t.Errorf("worktree directory %s was not created", dir)
	}
	if !hasSeq(args, "--bind", dir, dir) {
		t.Errorf("args missing worktree bind: %q", args)
	}
	if hasSeq(args, "--bind", base, base) {
		t.Errorf("worktree base itself was mounted: %q", args)
	}
}

func TestMountsWorktreeSkipped(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, project string)
	}{
		{"no repository", func(*testing.T, string) {}},
		{"git file", func(t *testing.T, project string) {
			if err := os.WriteFile(filepath.Join(project, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.setup(t, e.project)
			base := filepath.Join(e.home, "worktrees")
			e.in.Settings.WorktreeBase = base
			args, _ := e.build(t)
			if exists(filepath.Join(base, "proj")) {
				t.Error("worktree directory created")
			}
			if hasSeq(args, "--bind", filepath.Join(base, "proj"), filepath.Join(base, "proj")) {
				t.Errorf("worktree bind planned: %q", args)
			}
		})
	}
}

func TestMountsWorktreeDryRun(t *testing.T) {
	e := newEnv(t)
	_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
	base := filepath.Join(e.home, "worktrees")
	dir := filepath.Join(base, "proj")
	e.in.Settings.WorktreeBase = base
	e.in.Effects = effects.Plan{}
	args, _ := e.build(t)
	if exists(dir) {
		t.Error("dry run created the worktree directory")
	}
	if !hasSeq(args, "--bind", dir, dir) {
		t.Errorf("dry run did not plan the worktree bind: %q", args)
	}
	if !slices.ContainsFunc(e.warns, func(w string) bool { return strings.Contains(w, "does not exist yet") }) {
		t.Errorf("warnings = %q", e.warns)
	}
}

func TestMountsWorktreeRefusesBroadBase(t *testing.T) {
	e := newEnv(t)
	_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
	e.in.Settings.WorktreeBase = e.home
	if err := e.buildErr(t); !strings.Contains(err.Error(), "refusing worktree base") {
		t.Errorf("err = %q", err)
	}
}

func TestMountsWorktreeExistingPathRefused(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
		want  string
	}{
		{"symlink to directory", func(t *testing.T, dir string) {
			if err := os.Symlink(t.TempDir(), dir); err != nil {
				t.Fatal(err)
			}
		}, "is a symlink"},
		{"dangling symlink", func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), dir); err != nil {
				t.Fatal(err)
			}
		}, "is a symlink"},
		{"regular file", func(t *testing.T, dir string) {
			if err := os.WriteFile(dir, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "exists but is not a directory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
			base := filepath.Join(e.home, "worktrees")
			_ = os.MkdirAll(base, 0o755)
			c.setup(t, filepath.Join(base, "proj"))
			e.in.Settings.WorktreeBase = base
			if err := e.buildErr(t); !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %q, want %q", err, c.want)
			}
		})
	}
}

func TestMountsWorktreeBaseNotADirectory(t *testing.T) {
	e := newEnv(t)
	_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
	base := filepath.Join(e.home, "notes.txt")
	if err := os.WriteFile(base, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.in.Settings.WorktreeBase = base
	if err := e.buildErr(t); !strings.Contains(err.Error(), "cannot inspect worktree directory") {
		t.Errorf("err = %q", err)
	}
}

func TestMountsWorktreeBeforeExtraMounts(t *testing.T) {
	e := newEnv(t)
	_ = os.MkdirAll(filepath.Join(e.project, ".git"), 0o755)
	base := filepath.Join(e.home, "worktrees")
	dir := filepath.Join(base, "proj")
	e.in.Settings.WorktreeBase = base
	e.in.Settings.Mounts = []config.MountSpec{{Path: dir}}
	args, _ := e.build(t)
	rw, ro := indexSeq(args, "--bind", dir, dir), indexSeq(args, "--ro-bind", dir, dir)
	if rw < 0 || ro < 0 || rw > ro {
		t.Errorf("want worktree bind before the explicit read-only mount: %q", args)
	}
}

func TestMountsSymlinkToProjectParentSkipped(t *testing.T) {
	e := newEnv(t)
	bin := filepath.Join(e.home, ".local", "bin")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.Symlink(filepath.Join(e.home, "code"), filepath.Join(bin, "code"))
	tool := filepath.Join(e.home, "tools", "t")
	_ = os.MkdirAll(filepath.Dir(tool), 0o755)
	_ = os.WriteFile(tool, nil, 0o755)
	_ = os.Symlink(tool, filepath.Join(bin, "t"))
	args, _ := e.build(t)
	if hasSeq(args, "--ro-bind", filepath.Join(e.home, "code"), filepath.Join(e.home, "code")) {
		t.Error("symlink target containing the project was mounted")
	}
	if !hasSeq(args, "--ro-bind", tool, tool) {
		t.Error("ordinary symlink target not mounted")
	}
	if !slices.ContainsFunc(e.warns, func(w string) bool { return strings.Contains(w, "parent of the project") }) {
		t.Errorf("warnings = %q", e.warns)
	}
}

func TestMountsBinaryInHomeRefused(t *testing.T) {
	e := newEnv(t)
	e.in.Binary = filepath.Join(e.home, "opencode")
	if err := e.buildErr(t); !strings.Contains(err.Error(), "refusing to mount the binary's directory") {
		t.Errorf("err = %q", err)
	}
	e = newEnv(t)
	e.in.Binary = "/usr/bin/opencode"
	args, _ := e.build(t)
	if !hasSeq(args, "--ro-bind", "/usr/bin", "/usr/bin") {
		t.Errorf("binary directory not mounted: %q", args)
	}
	e = newEnv(t)
	e.in.Binary = "/bin/sh"
	if args, _ := e.build(t); hasSeq(args, "--ro-bind", "/bin", "/bin") {
		t.Error("top-level binary directory was mounted again")
	}
}

func TestMountsBinaryInProject(t *testing.T) {
	e := newEnv(t)
	e.in.Binary = filepath.Join(e.project, "opencode")
	args, _ := e.build(t)
	if !hasSeq(args, "--bind", e.project, e.project) {
		t.Errorf("project not mounted read-write: %q", args)
	}
}

func TestMountsEmptyPath(t *testing.T) {
	e := newEnv(t)
	e.in.Settings.Mounts = []config.MountSpec{{Path: ""}}
	if err := e.buildErr(t); err.Error() != "ro mount path is empty" {
		t.Errorf("err = %q", err)
	}
	// Run from the project, where Resolve("") would land on the project:
	// the empty path must still be an error, not silently ignored.
	t.Chdir(e.project)
	if err := e.buildErr(t); err.Error() != "ro mount path is empty" {
		t.Errorf("err = %q", err)
	}
}

func TestMountsCredentialsOptIn(t *testing.T) {
	e := newEnv(t)
	ssh := filepath.Join(e.home, ".ssh")
	_ = os.MkdirAll(ssh, 0o700)
	_ = os.WriteFile(filepath.Join(e.home, ".netrc"), nil, 0o600)
	args, _ := e.build(t)
	if hasSeq(args, "--ro-bind", ssh, ssh) || slices.Contains(args, filepath.Join(e.home, ".netrc")) {
		t.Error("credentials mounted without opting in")
	}
	e.in.Settings.SSH, e.in.Settings.Netrc, e.in.Settings.Npmrc = true, true, true
	args, _ = e.build(t)
	if !hasSeq(args, "--ro-bind", ssh, ssh) || !hasSeq(args, "--ro-bind", e.home+"/.netrc", e.home+"/.netrc") {
		t.Errorf("opted-in credentials missing: %q", args)
	}
	if !slices.ContainsFunc(e.warns, func(w string) bool { return strings.Contains(w, "--npmrc was requested") }) {
		t.Errorf("no warning for a missing ~/.npmrc: %q", e.warns)
	}
}

func TestMountsCredentialEnvFiles(t *testing.T) {
	e := newEnv(t)
	cert := filepath.Join(e.home, "ca.pem")
	_ = os.WriteFile(cert, nil, 0o644)
	e.vars["SSL_CERT_FILE"] = cert
	e.vars["AWS_CONFIG_FILE"] = filepath.Join(e.home, "nope")
	args, _ := e.build(t)
	if !hasSeq(args, "--ro-bind", cert, cert) {
		t.Errorf("SSL_CERT_FILE not mounted: %q", args)
	}
	if !slices.ContainsFunc(e.warns, func(w string) bool {
		return strings.HasPrefix(w, "AWS_CONFIG_FILE points to a path that does not exist")
	}) {
		t.Errorf("warnings = %q", e.warns)
	}
}

func TestMountsGitConfig(t *testing.T) {
	e := newEnv(t)
	gitconfig := filepath.Join(e.home, ".gitconfig")
	_ = os.WriteFile(gitconfig, nil, 0o644)
	xdgGit := filepath.Join(e.home, ".config", "git")
	_ = os.MkdirAll(xdgGit, 0o755)
	_ = os.WriteFile(filepath.Join(xdgGit, "config"), nil, 0o644)
	e.in.XDGConfig = filepath.Join(e.home, ".config")
	args, r := e.build(t)
	if !hasSeq(args, "--ro-bind", gitconfig, gitconfig) || !hasSeq(args, "--ro-bind", xdgGit, xdgGit) {
		t.Errorf("git config not mounted: %q", args)
	}
	if r.GitConfigGlobal != filepath.Join(xdgGit, "config") {
		t.Errorf("GitConfigGlobal = %q", r.GitConfigGlobal)
	}
	e.in.Settings.MountGitConfig = false
	if args, _ := e.build(t); slices.Contains(args, gitconfig) {
		t.Error("--no-gitconfig still mounted ~/.gitconfig")
	}
}

func TestMountsSSHAgent(t *testing.T) {
	e := newEnv(t)
	e.in.Settings.SSHAgent = true
	e.vars["SSH_AUTH_SOCK"] = filepath.Join(e.home, "not-a-socket")
	_, r := e.build(t)
	if r.SSHAuthSock != "" || !slices.ContainsFunc(e.warns, func(w string) bool { return strings.Contains(w, "SSH_AUTH_SOCK is not a socket") }) {
		t.Errorf("SSHAuthSock = %q, warnings = %q", r.SSHAuthSock, e.warns)
	}
}

// maskEnv has a host service.json under HOME and a private replacement.
func maskEnv(t *testing.T) (e *env, dir, secret, private string) {
	e = newEnv(t)
	dir = filepath.Join(e.home, ".config", "opencode")
	_ = os.MkdirAll(dir, 0o755)
	secret = filepath.Join(dir, "service.json")
	_ = os.WriteFile(secret, []byte(`{"password":"host"}`), 0o600)
	private = filepath.Join(filepath.Dir(e.home), "private.json")
	_ = os.WriteFile(private, []byte("{}\n"), 0o600)
	e.in.AgentMasks = []agent.Mask{{Src: private, Dest: secret, Placeholder: "{}\n"}}
	return e, dir, secret, private
}

func TestMaskCoversMountedFile(t *testing.T) {
	for _, writable := range []bool{false, true} {
		e, dir, secret, private := maskEnv(t)
		e.in.Settings.Mounts = []config.MountSpec{{Path: dir, Writable: writable}}
		args, _ := e.build(t)
		kind := map[bool]string{false: "--ro-bind", true: "--bind"}[writable]
		mount, mask := indexSeq(args, kind, dir, dir), indexSeq(args, "--bind", private, secret)
		if mount < 0 || mask < mount {
			t.Errorf("writable=%v: mask missing or before the mount: %q", writable, args)
		}
	}
}

func TestMaskCoversParentMount(t *testing.T) {
	e, _, secret, private := maskEnv(t)
	e.in.Settings.Mounts = []config.MountSpec{{Path: filepath.Join(e.home, ".config")}}
	if args, _ := e.build(t); !hasSeq(args, "--bind", private, secret) {
		t.Errorf("mask missing under a parent mount: %q", args)
	}
}

func TestMaskSkipsHiddenFile(t *testing.T) {
	e, _, secret, _ := maskEnv(t)
	if args, _ := e.build(t); slices.Contains(args, secret) {
		t.Errorf("masked a file the sandbox cannot see: %q", args)
	}
}

// A missing file in a writable directory would let the sandbox create it,
// so a placeholder is created and masked; a read-only directory needs none.
func TestMaskPlaceholder(t *testing.T) {
	e, dir, secret, private := maskEnv(t)
	_ = os.Remove(secret)
	e.in.Settings.Mounts = []config.MountSpec{{Path: dir}}
	if args, _ := e.build(t); slices.Contains(args, secret) || exists(secret) {
		t.Errorf("read-only directory: placeholder or mask added: %q", args)
	}
	e.in.Settings.Mounts = []config.MountSpec{{Path: dir, Writable: true}}
	args, _ := e.build(t)
	if data, _ := os.ReadFile(secret); string(data) != "{}\n" || !hasSeq(args, "--bind", private, secret) {
		t.Errorf("writable directory: placeholder %q, args %q", data, args)
	}
}

// Mounts use resolved paths, so the mask must cover the resolved path of a
// symlinked directory too.
func TestMaskResolvesSymlinks(t *testing.T) {
	e, dir, _, private := maskEnv(t)
	real := filepath.Join(e.home, "dotfiles", "opencode")
	_ = os.MkdirAll(filepath.Dir(real), 0o755)
	_ = os.Rename(dir, real)
	_ = os.Symlink(real, dir)
	e.in.Settings.Mounts = []config.MountSpec{{Path: dir}}
	if args, _ := e.build(t); !hasSeq(args, "--bind", private, filepath.Join(real, "service.json")) {
		t.Errorf("mask missing at the resolved path: %q", args)
	}
}

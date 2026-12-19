package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/dlawregiets/kandor/internal/agent"
	"github.com/dlawregiets/kandor/internal/config"
	"github.com/dlawregiets/kandor/internal/effects"
	"github.com/dlawregiets/kandor/internal/paths"
)

// Input is everything the mount planner needs, already resolved.
type Input struct {
	Settings   config.Settings
	Host       paths.Host
	Features   Features
	AgentBinds []agent.Bind
	AgentMasks []agent.Mask
	// Binary is the resolved agent (or debug shell) executable.
	Binary string
	// AgentName names the running agent, for its own tool directory.
	AgentName string
	XDGConfig string
	Getenv    func(string) string
	Warn      func(string)
	// Effects is the run's host-write behaviour (mask placeholders, git
	// hooks).  Nil means Real.
	Effects effects.Effects
}

func (in Input) fx() effects.Effects {
	if in.Effects != nil {
		return in.Effects
	}
	return effects.Real{}
}

// Result carries what later steps need from the mount planner.
type Result struct {
	Git GitState
	// GitConfigGlobal is set inside the sandbox before any --env, so an
	// explicit --env GIT_CONFIG_GLOBAL still wins.
	GitConfigGlobal string
	// SSHAuthSock is the resolved agent socket, "" when not forwarded.
	SSHAuthSock string
}

// Files named by these variables are mounted read-only so providers can use
// them.
var credentialFileVars = []string{
	"GOOGLE_APPLICATION_CREDENTIALS", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE",
	"CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "AWS_SHARED_CREDENTIALS_FILE",
	"AWS_CONFIG_FILE", "AWS_CA_BUNDLE", "GIT_SSL_CAINFO", "GIT_SSL_CAPATH",
}

// BuildMounts plans the filesystem: a read-only host, a hidden home, private
// scratch and runtime directories, the project, the agent's state, tools,
// opt-in credentials and the configured extra mounts, in that order.
func BuildMounts(p *Plan, in Input) (Result, error) {
	var r Result
	s, h := in.Settings, in.Host
	home, project := h.Home, s.ProjectDir

	p.Bind("/", "/", false)
	p.Arg("--dev", "/dev", "--proc", "/proc")

	// Hide the home directory.  bwrap resolves mount sources before applying
	// mounts, so binding paths below HOME afterwards still works.
	homeParent := home
	for _, parent := range []string{"/home", "/var/home", "/root", "/tmp", "/var/tmp", "/mnt", "/media", "/srv"} {
		if strings.HasPrefix(home, parent+"/") {
			homeParent = parent
		}
	}
	mode := ""
	if homeParent == "/tmp" || homeParent == "/var/tmp" {
		mode = "1777"
	}
	p.Tmpfs(homeParent, mode)
	p.Arg("--dir", home)

	for _, d := range []struct{ path, mode string }{
		{"/root", ""}, {"/tmp", "1777"}, {"/var/tmp", "1777"}, {"/mnt", ""}, {"/media", ""}, {"/srv", ""},
	} {
		// Never hide a directory that contains HOME.
		if !paths.Contains(d.path, home) {
			p.Tmpfs(d.path, d.mode)
		}
	}

	// Hide host runtime sockets (system DBus, journal, keyrings, ...) but keep
	// the resolver configuration /etc/resolv.conf points at, or DNS breaks on
	// systemd-resolved systems.
	p.Tmpfs("/run", "")
	// In case HOME lives under /run, recreate it after the tmpfs.
	p.Arg("--dir", home)
	if target, err := paths.Resolve("/etc/resolv.conf"); err == nil && strings.HasPrefix(target, "/run/") {
		// Recreate only the resolver file, not the rest of its directory
		// (journal, varlink and other host sockets).
		p.PrivateDir(filepath.Dir(target), "")
		p.RO(target, target)
	}

	// A private runtime directory: host DBus, keyring and agent sockets stay
	// out unless explicitly requested below.
	p.PrivateDir(h.RuntimeDir, "0700")

	p.RW(project, project)

	r.Git = DiscoverGit(project, h, p, in.Warn)
	if s.ProtectGit && r.Git.Trusted {
		r.Git.Protect(p, project, in.Warn, in.fx())
	}
	if s.ProtectGit {
		if _, err := os.Lstat(filepath.Join(project, ".git")); err != nil {
			r.Git.AuditNewRepo = true
		}
	}
	if err := mountWorktree(p, in); err != nil {
		return Result{}, err
	}

	// A child bind must land inside an earlier parent bind, whatever
	// produced them (Prepare and materialisation each sort their own lists, but
	// a user path can be a parent of a prepared one).
	binds := slices.Clone(in.AgentBinds)
	slices.SortStableFunc(binds, func(a, b agent.Bind) int {
		return mountDepth(a.Dest) - mountDepth(b.Dest)
	})
	for _, b := range binds {
		if b.Writable {
			p.RW(b.Src, b.Dest)
		} else {
			p.RO(b.Src, b.Dest)
		}
		if b.FollowSymlinks {
			roSymlinkTargets(p, in, b.Src)
		}
	}

	if err := mountBinaryDir(p, in, homeParent); err != nil {
		return Result{}, err
	}
	if isDir(filepath.Join(home, ".bun")) {
		p.RO(filepath.Join(home, ".bun"), filepath.Join(home, ".bun"))
	}
	toolDirs := []string{".local/bin", "bin", "go/bin", ".cargo/bin"}
	if in.AgentName != "" {
		toolDirs = append(toolDirs, "."+in.AgentName+"/bin")
	}
	for _, d := range toolDirs {
		d = filepath.Join(home, d)
		if isDir(d) {
			p.RO(d, d)
			roSymlinkTargets(p, in, d)
		}
	}

	// Git configuration.  Without it, commits inside the sandbox have no
	// author.
	if s.MountGitConfig {
		for _, f := range []string{".gitconfig", ".gitignore_global"} {
			if f = filepath.Join(home, f); isFile(f) {
				p.RO(f, f)
			}
		}
		xdgGit := filepath.Join(in.XDGConfig, "git")
		if g := in.Getenv("GIT_CONFIG_GLOBAL"); g != "" && exists(g) {
			if resolved, err := paths.Resolve(g); err == nil {
				p.RO(resolved, resolved)
				r.GitConfigGlobal = resolved
			}
		} else if in.XDGConfig != "" && isDir(xdgGit) {
			// Keep the host path: Git follows symlinks inside this directory,
			// and their targets live at their original host paths.
			p.RO(xdgGit, xdgGit)
			roSymlinkTargets(p, in, xdgGit)
			if isFile(filepath.Join(xdgGit, "config")) {
				r.GitConfigGlobal = filepath.Join(xdgGit, "config")
			}
		}
	}

	// Opt-in credentials.
	if s.SSH {
		if ssh := filepath.Join(home, ".ssh"); isDir(ssh) {
			p.RO(ssh, ssh)
			roSymlinkTargets(p, in, ssh)
		} else {
			in.Warn(fmt.Sprintf("--ssh was requested but %s does not exist", ssh))
		}
	}
	if s.SSHAgent {
		sock := in.Getenv("SSH_AUTH_SOCK")
		resolved, err := paths.Resolve(sock)
		if st, statErr := os.Stat(sock); sock != "" && statErr == nil && st.Mode()&fs.ModeSocket != 0 && err == nil {
			p.RO(resolved, resolved)
			r.SSHAuthSock = resolved
		} else {
			in.Warn("--ssh-agent was requested but SSH_AUTH_SOCK is not a socket")
		}
	}
	for _, c := range []struct {
		on   bool
		file string
		flag string
	}{
		{s.GitCredentials, ".git-credentials", "--git-credentials"},
		{s.Netrc, ".netrc", "--netrc"},
		{s.Npmrc, ".npmrc", "--npmrc"},
	} {
		if !c.on {
			continue
		}
		if f := filepath.Join(home, c.file); isFile(f) {
			p.RO(f, f)
		} else {
			in.Warn(fmt.Sprintf("%s was requested but %s does not exist", c.flag, f))
		}
	}

	// Credential and CA files named by forwarded environment variables.
	for _, name := range credentialFileVars {
		v := in.Getenv(name)
		if v == "" {
			continue
		}
		if resolved, err := paths.Resolve(v); err == nil {
			p.RO(resolved, resolved)
		} else {
			in.Warn(fmt.Sprintf("%s points to a path that does not exist: %s", name, v))
		}
	}
	if d := in.Getenv("SSL_CERT_DIR"); d != "" && isDir(d) {
		if resolved, err := paths.Resolve(d); err == nil {
			p.RO(resolved, resolved)
		}
	}

	// Explicit extra mounts, in layer order so a later one wins.
	for _, m := range s.Mounts {
		// A configured read-only mount of the project itself would lock the
		// agent out; it is ignored unless the project file or the command
		// line asked for it, and unless the path is empty (Resolve would
		// turn "" into the working directory).  The project is already
		// mounted read-write above.
		if !m.Writable && !m.Explicit && m.Path != "" {
			if resolved, err := paths.Resolve(m.Path); err == nil && resolved == project {
				continue
			}
		}
		if err := extraMount(p, h, m, in.Warn); err != nil {
			return Result{}, err
		}
	}

	// Last, so no mount above can uncover them.
	for _, m := range in.AgentMasks {
		if err := mask(p, m, in.fx()); err != nil {
			return Result{}, err
		}
	}
	return r, nil
}

// mountWorktree creates the project's directory under the configured
// worktree base and mounts it read-write at the same path.  It does nothing
// unless the base is set and the project itself has a .git directory: a
// worktree or submodule has a .git file, and a subdirectory of a repository
// has none.
func mountWorktree(p *Plan, in Input) error {
	base, project := in.Settings.WorktreeBase, in.Settings.ProjectDir
	if base == "" {
		return nil
	}
	if st, err := os.Stat(filepath.Join(project, ".git")); err != nil || !st.IsDir() {
		return nil
	}
	if in.Host.IsBroad(base) {
		return fmt.Errorf("refusing worktree base '%s'; choose a subdirectory instead", base)
	}
	dir := filepath.Join(base, filepath.Base(project))
	if st, err := os.Lstat(dir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("worktree directory %s is a symlink; use a real directory", dir)
		}
		if !st.IsDir() {
			return fmt.Errorf("worktree directory %s exists but is not a directory", dir)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot inspect worktree directory %s: %v", dir, err)
	}
	if in.fx().Planning() && !isDir(dir) {
		in.Warn(fmt.Sprintf("dry run: %s does not exist yet; a real run creates it", dir))
	}
	if err := in.fx().MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create worktree directory %s: %v", dir, err)
	}
	p.RW(dir, dir)
	return nil
}

// mask covers m.Dest with m.Src wherever the planned mounts make it visible:
// at its own path and at its resolved path, which is where extra mounts put
// a symlinked directory.  Planning effects skip the placeholder write.
func mask(p *Plan, m agent.Mask, fx effects.Effects) error {
	dests := []string{m.Dest}
	if dir, err := paths.Resolve(filepath.Dir(m.Dest)); err == nil {
		if resolved := filepath.Join(dir, filepath.Base(m.Dest)); resolved != m.Dest {
			dests = append(dests, resolved)
		}
	}
	for _, dest := range dests {
		visible, writable := p.Visible(dest)
		if !visible {
			continue
		}
		if _, err := os.Lstat(dest); err != nil {
			if !writable || fx.Planning() {
				continue
			}
			if err := fx.CreateExclusive(dest, []byte(m.Placeholder), 0o600); err != nil {
				return fmt.Errorf("cannot create %s to keep the sandbox from writing it: %v", dest, err)
			}
		}
		p.Bind(m.Src, dest, true)
	}
	return nil
}

// mountBinaryDir mounts the directory holding the agent or shell binary.
// Mounting a hidden directory, HOME (or an ancestor) or a parent of the
// project would undo the isolation above; other top-level directories such as
// /bin are already visible through the read-only root.
func mountBinaryDir(p *Plan, in Input, homeParent string) error {
	dir := filepath.Dir(in.Binary)
	// The project is already mounted read-write, so a binary directly in
	// it is already visible; mounting its directory again would be a no-op.
	if dir == in.Settings.ProjectDir {
		return nil
	}
	refuse := fmt.Errorf("refusing to mount the binary's directory '%s'; move the binary into its own directory (or point KANDOR_BIN at one)", dir)
	switch dir {
	case "/tmp", "/var/tmp", "/run", "/mnt", "/media", "/srv", "/root", homeParent:
		return refuse
	}
	if in.Host.IsBroad(dir) || paths.Contains(dir, in.Settings.ProjectDir) {
		if isTopLevel(dir) && dir != in.Host.Home {
			return nil
		}
		return refuse
	}
	p.RO(dir, dir)
	return nil
}

func extraMount(p *Plan, h paths.Host, m config.MountSpec, warn func(string)) error {
	kind := "ro"
	if m.Writable {
		kind = "rw"
	}
	if m.Path == "" {
		return fmt.Errorf("%s mount path is empty", kind)
	}
	if !exists(m.Path) {
		return fmt.Errorf("%s path does not exist: %s", kind, m.Path)
	}
	resolved, err := paths.Resolve(m.Path)
	if err != nil {
		return fmt.Errorf("%s path cannot be resolved: %s", kind, m.Path)
	}
	// Refuse the obvious ways to recreate the host inside the sandbox.
	// Deliberate subdirectory and file mounts are still possible.
	if isTopLevel(resolved) && resolved != h.Home {
		return fmt.Errorf("refusing to mount top-level directory '%s'; mount a subdirectory or file instead", resolved)
	}
	if h.IsBroad(resolved) {
		return fmt.Errorf("refusing to mount '%s'; mount a subdirectory or file instead", resolved)
	}
	if st, err := os.Stat(resolved); err == nil && st.Mode()&fs.ModeDevice != 0 {
		// A plain bind of a device node is nodev: visible, but it cannot
		// be opened. --dev-bind is the mount that allows device access.
		if !p.features.DevBind {
			warn(fmt.Sprintf("%s is a device but this bwrap has no --dev-bind; it will be visible but not openable", resolved))
		} else {
			if stat, ok := st.Sys().(*syscall.Stat_t); ok && !deviceAccessible(stat, uint32(h.UID), uint32(os.Getegid()), m.Writable) {
				warn(fmt.Sprintf("%s (mode %04o) does not grant your uid/gid access inside the sandbox; grant it with a udev uaccess rule or an ACL for your user, then replug the device", resolved, st.Mode().Perm()))
			}
			p.Device(resolved, resolved)
			return nil
		}
	}
	p.Bind(resolved, resolved, m.Writable)
	return nil
}

// deviceAccessible reports whether the mode bits of st grant uid/gid the
// access a mounted device needs (read-write for a writable mount, read
// otherwise). Only the primary uid/gid are mapped into the sandbox, so
// supplementary groups such as dialout do not count. ACLs are not
// considered: an ACL can allow access this reports as denied, so the
// caller warns rather than refusing.
func deviceAccessible(st *syscall.Stat_t, uid, gid uint32, writable bool) bool {
	var granted uint32
	switch {
	case st.Uid == uid:
		granted = uint32(st.Mode>>6) & 7
	case st.Gid == gid:
		granted = uint32(st.Mode>>3) & 7
	default:
		granted = uint32(st.Mode) & 7
	}
	need := uint32(4)
	if writable {
		need = 6
	}
	return granted&need == need
}

// roSymlinkTargets mounts the resolved targets of symlinks inside dir at their
// own paths, so the links resolve inside the sandbox.  Targets that are broad
// host paths or parents of the project are skipped with a warning.
func roSymlinkTargets(p *Plan, in Input, dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := paths.Resolve(path)
		if err != nil {
			return nil
		}
		switch {
		case in.Host.IsBroad(target):
			in.Warn(fmt.Sprintf("not following symlink to broad host path: %s -> %s", path, target))
		case paths.Contains(target, in.Settings.ProjectDir):
			in.Warn(fmt.Sprintf("not following symlink to a parent of the project: %s -> %s", path, target))
		default:
			p.RO(target, target)
		}
		return nil
	})
}

func isTopLevel(p string) bool {
	return len(p) > 1 && p[0] == '/' && !strings.Contains(p[1:], "/")
}

// mountDepth counts the path components of p, so parents sort before children.
func mountDepth(p string) int {
	return strings.Count(filepath.Clean(p), string(filepath.Separator))
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
func isDir(p string) bool  { st, err := os.Stat(p); return err == nil && st.IsDir() }
func isFile(p string) bool { st, err := os.Stat(p); return err == nil && st.Mode().IsRegular() }

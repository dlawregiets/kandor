package sandbox

import (
	"github.com/dlawregiets/kandor/internal/config"
)

// AddNamespaces adds the namespace and security options and the working
// directory.  disableUsernsWorks says whether this kernel
// accepts --disable-userns; newSession whether to detach from the terminal.
func AddNamespaces(p *Plan, s config.Settings, f Features, disableUsernsWorks, newSession bool, project string) {
	userns := "--unshare-user"
	if f.UnshareUserTry {
		userns = "--unshare-user-try"
	}
	if !s.AllowUserns && f.DisableUserns && disableUsernsWorks {
		p.Arg("--unshare-user", "--disable-userns")
	} else {
		p.Arg(userns)
	}
	p.Arg("--unshare-pid", "--unshare-ipc", "--unshare-uts")
	if f.UnshareCgroupTry {
		p.Arg("--unshare-cgroup-try")
	}
	if !s.Network {
		p.Arg("--unshare-net")
	}
	p.Arg("--hostname", Hostname)
	if newSession && f.NewSession {
		p.Arg("--new-session")
	}
	if f.DieWithParent {
		p.Arg("--die-with-parent")
	}
	if f.CapDrop {
		p.Arg("--cap-drop", "ALL")
	}
	p.Arg("--chdir", project)
}

// NewSessionDefault resolves sandbox.new_session.  A kandor instance always
// runs on a private pseudo-terminal owned by its supervisor, so the caller's
// terminal is never the sandbox's terminal and TIOCSTI cannot reach it.
// "auto" therefore no longer needs a new session; explicit true and false
// still decide whether bwrap detaches the sandbox from its private terminal.
func NewSessionDefault(mode config.NewSessionMode) (on, explicit bool) {
	switch mode {
	case config.SessionOn:
		return true, true
	case config.SessionOff:
		return false, true
	}
	return false, false
}

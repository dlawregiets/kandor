// Package paths holds the path helpers shared by the configuration loader and
// the sandbox planner.
package paths

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Expand replaces a leading "~" or "$HOME" with home.  Nothing else is
// expanded: "~user" and variables other than $HOME are left alone.
func Expand(p, home string) string {
	switch {
	case p == "~" || p == "$HOME":
		return home
	case strings.HasPrefix(p, "~/"):
		return home + p[1:]
	case strings.HasPrefix(p, "$HOME/"):
		return home + p[len("$HOME"):]
	}
	return p
}

// ExpandEnv expands a leading "~" and environment variables ("$NAME" and
// "${NAME}") in p.  home replaces ~ and $HOME; getenv supplies the other
// variables.  Unset or empty variables stay in place so the path is reported
// as written rather than silently mounting somewhere else.
func ExpandEnv(p, home string, getenv func(string) string) string {
	tilde := p == "~" || strings.HasPrefix(p, "~/")
	var b strings.Builder
	for i := 0; i < len(p); {
		if p[i] != '$' {
			b.WriteByte(p[i])
			i++
			continue
		}
		start := i
		i++
		var name string
		if i < len(p) && p[i] == '{' {
			if n := strings.IndexByte(p[i+1:], '}'); n >= 0 {
				name = p[i+1 : i+1+n]
				i += n + 2
			}
		} else {
			for i < len(p) && envNameByte(p[i], i == start+1) {
				i++
			}
			name = p[start+1 : i]
		}
		if !validEnvName(name) {
			b.WriteByte('$')
			i = start + 1
			continue
		}
		val := ""
		switch {
		case name == "HOME":
			val = home
		case getenv != nil:
			val = getenv(name)
		}
		if val == "" {
			b.WriteString(p[start:i])
		} else {
			b.WriteString(val)
		}
	}
	out := b.String()
	if tilde {
		return home + out[1:]
	}
	return out
}

func envNameByte(c byte, first bool) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && c >= '0' && c <= '9'
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !envNameByte(name[i], i == 0) {
			return false
		}
	}
	return true
}

// Resolve returns the absolute path of p with every symlink resolved.  The
// path must exist.
func Resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// ResolveMaybe behaves like "realpath -m": relative paths are joined to cwd,
// the longest existing prefix has its symlinks resolved, and the missing
// remainder is appended unchanged.
func ResolveMaybe(p, cwd string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	rest := ""
	for prefix := p; ; prefix = filepath.Dir(prefix) {
		if resolved, err := filepath.EvalSymlinks(prefix); err == nil {
			return filepath.Join(resolved, rest)
		}
		if prefix == "/" {
			return p
		}
		rest = filepath.Join(filepath.Base(prefix), rest)
	}
}

// Host describes the host paths that must never be mounted wholesale.
type Host struct {
	Home       string
	RuntimeDir string
	UID        int
}

// IsBroad reports whether mounting p would expose too much of the host: /,
// HOME and its ancestors, the user runtime directory and top-level
// directories.
func (h Host) IsBroad(p string) bool {
	switch p {
	case "/", h.Home, h.RuntimeDir, "/run/user", fmt.Sprintf("/run/user/%d", h.UID):
		return true
	}
	if strings.HasPrefix(h.Home, p+"/") {
		return true
	}
	return isTopLevel(p)
}

func isTopLevel(p string) bool {
	return len(p) > 1 && p[0] == '/' && !strings.Contains(p[1:], "/")
}

// Contains reports whether p is parent or lies below it.
func Contains(parent, p string) bool {
	if parent == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == parent || strings.HasPrefix(p, parent+"/")
}

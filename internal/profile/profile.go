// Package profile sets up the directories that hold the agent's state for one
// run: a persistent isolated profile, or a temporary copy in shared mode.
package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dlawregiets/kandor/internal/agent"
	"github.com/dlawregiets/kandor/internal/config"
	"github.com/dlawregiets/kandor/internal/effects"
)

// XDG holds the host's XDG base directories.
type XDG struct {
	Config, Data, State, Cache string
}

// Setup creates the sandbox's XDG directories and returns their layout and a
// cleanup function (safe to call more than once).
func Setup(s config.Settings, host XDG, kandorHome, tmpdir string, uid int, scope string, fx effects.Effects) (agent.Layout, func(), error) {
	l, cleanup, _, err := SetupWithWait(s, host, kandorHome, tmpdir, uid, scope, fx)
	return l, cleanup, err
}

// SetupWithWait is Setup plus a wait function for the background stale-directory
// sweep.  A caller that transfers the shared profile to a supervisor must still
// call wait before exiting; cleanup also removes the new shared profile and
// therefore must not be used there.
//
// An isolated profile lives in kandorHome/<profile> (kandorHome defaults to
// host.Data/kandor), or in kandorHome/<scope>/<profile> when scope names a
// non-default agent, and persists.  Shared mode uses a temporary directory
// in tmpdir for config, state and cache, and the host's data directory for
// the session database; the temporary directory is removed by cleanup.
//
// With Plan effects, nothing is created or removed: the paths are computed
// so a plan can be printed, but the profile and the host are left untouched.
// A nil effects means Real.
func SetupWithWait(s config.Settings, host XDG, kandorHome, tmpdir string, uid int, scope string, fx effects.Effects) (agent.Layout, func(), func(), error) {
	if fx == nil {
		fx = effects.Real{}
	}
	l := agent.Layout{
		HostConfig: host.Config, HostData: host.Data, HostState: host.State, HostCache: host.Cache,
		Isolated: s.Isolated, Seed: s.Seed, Effects: fx,
	}
	if s.Isolated {
		if kandorHome == "" {
			kandorHome = filepath.Join(host.Data, "kandor")
		}
		root := kandorHome
		if scope != "" {
			root = filepath.Join(root, scope)
		}
		l.ProfileRoot = filepath.Join(root, s.Profile)
		l.Config, l.Data = filepath.Join(l.ProfileRoot, "config"), filepath.Join(l.ProfileRoot, "data")
		l.State, l.Cache = filepath.Join(l.ProfileRoot, "state"), filepath.Join(l.ProfileRoot, "cache")
		if fx.Planning() {
			return l, func() {}, func() {}, nil
		}
		for _, d := range []string{l.Config, l.Data, l.State, l.Cache} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return agent.Layout{}, nil, nil, fmt.Errorf("cannot create the isolated profile at %s", l.ProfileRoot)
			}
		}
		_ = os.Chmod(l.ProfileRoot, 0o700)
		return l, func() {}, func() {}, nil
	}

	prefix := fmt.Sprintf("kandor-shared-%d.", uid)
	if fx.Planning() {
		// Plan a path without creating it: a dry run writes nothing.
		shared := filepath.Join(tmpdir, prefix+"dry-run")
		l.Config, l.State, l.Cache = filepath.Join(shared, "config"), filepath.Join(shared, "state"), filepath.Join(shared, "cache")
		l.Data = host.Data
		return l, func() {}, func() {}, nil
	}
	waitStale := removeStaleAsync(tmpdir, prefix, fx)
	shared, err := os.MkdirTemp(tmpdir, prefix)
	if err != nil {
		waitStale()
		return agent.Layout{}, nil, nil, fmt.Errorf("cannot create a temporary shared profile")
	}
	cleanup := func() {
		_ = os.RemoveAll(shared)
		waitStale()
	}
	if err := os.WriteFile(filepath.Join(shared, "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		cleanup()
		return agent.Layout{}, nil, nil, fmt.Errorf("cannot create a temporary shared profile")
	}
	l.Config, l.State, l.Cache = filepath.Join(shared, "config"), filepath.Join(shared, "state"), filepath.Join(shared, "cache")
	// OpenCode needs the real data directory for the shared session database.
	l.Data = host.Data
	for _, d := range []string{l.Config, l.State, l.Cache, l.Data} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			cleanup()
			return agent.Layout{}, nil, nil, fmt.Errorf("cannot create the temporary shared profile")
		}
	}
	return l, cleanup, waitStale, nil
}

// removeStaleAsync removes shared directories left by runs that were killed
// before they could clean up, keeping any whose owning process is alive.
// The removals run in the background and the returned wait function blocks
// until they finish, so startup is not delayed by deleting large leftovers.
func removeStaleAsync(tmpdir, prefix string, fx effects.Effects) func() {
	var stale []string
	entries, err := os.ReadDir(tmpdir)
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			dir := filepath.Join(tmpdir, e.Name())
			info, err := e.Info()
			if err != nil || time.Since(info.ModTime()) < time.Hour {
				continue
			}
			data, _ := os.ReadFile(filepath.Join(dir, "pid"))
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 &&
				syscall.Kill(pid, 0) == nil {
				continue
			}
			stale = append(stale, dir)
		}
	}
	if len(stale) == 0 {
		return func() {}
	}
	var wg sync.WaitGroup
	for _, dir := range stale {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = fx.RemoveAll(dir)
		}()
	}
	return wg.Wait
}

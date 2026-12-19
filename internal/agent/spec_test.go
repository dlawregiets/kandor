package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dlawregiets/kandor/internal/config"
	"github.com/dlawregiets/kandor/internal/effects"
	"github.com/dlawregiets/kandor/internal/paths"
)

func ptr[T any](v T) *T { return &v }

func TestResolveBuiltinDefaults(t *testing.T) {
	s := Resolve("opencode", config.AgentSection{})
	if s.Name != "opencode" || s.Binary != "opencode" {
		t.Errorf("identity = %+v", s)
	}
	if !slices.Contains(s.Subcommands, "run") || !slices.Contains(s.EnvExclude, "OPENCODE_SESSION_ID") {
		t.Errorf("builtin lists missing: %+v", s)
	}
}

func TestResolveMergesUserSection(t *testing.T) {
	cfg := config.AgentSection{
		Binary:      ptr("/x/claude"),
		Subcommands: []string{"extra", "mcp"},
		Paths: config.AgentPaths{
			Share: []string{"~/share"},
			Copy:  []string{"~/copy"},
		},
		Env: config.AgentEnv{Exclude: []string{"CLAUDECODE", "PI_"}},
	}
	s := Resolve("pi", cfg)
	if s.Binary != "/x/claude" {
		t.Errorf("Binary = %q", s.Binary)
	}
	// Built-in subcommands stay, new ones append, duplicates drop.
	want := append([]string{"install", "remove", "uninstall", "update", "list", "config", "auth", "mcp"}, "extra")
	if !slices.Equal(s.Subcommands, want) {
		t.Errorf("Subcommands = %q, want %q", s.Subcommands, want)
	}
	// Built-in copies stay, user paths append.
	if !slices.Equal(s.Share, []string{"~/.pi/agent/sessions", "~/.pi/agent/npm", "~/.pi/agent/install", "~/share"}) ||
		!slices.Equal(s.Copy, []string{"~/.pi", "~/copy"}) ||
		!slices.Equal(s.Cache, []string{"~/.pi/agent/bin"}) {
		t.Errorf("paths = %+v", s)
	}
	if !slices.Equal(s.EnvExclude, []string{"PI_", "CLAUDECODE"}) {
		t.Errorf("EnvExclude = %q", s.EnvExclude)
	}
}

func testHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".claude", ".config/ghostty", "work/.pi"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestMaterializeEmpty(t *testing.T) {
	var warnings []string
	if binds := materialize(Spec{}, t.TempDir(), t.TempDir(), paths.Host{Home: t.TempDir()}, effects.Real{}, false, func(w string) { warnings = append(warnings, w) }); len(binds) != 0 {
		t.Errorf("empty spec produced %d binds", len(binds))
	}
	if len(warnings) != 0 {
		t.Errorf("empty spec warned: %v", warnings)
	}
}

func TestMaterializeModes(t *testing.T) {
	home := testHome(t)
	store := t.TempDir()
	var warnings []string
	warn := func(w string) { warnings = append(warnings, w) }
	spec := Spec{
		Share:    []string{"~/.config/ghostty", "~/missing", "relative/path"},
		ReadOnly: []string{"~/work/.pi", "~/missing-ro"},
		Copy:     []string{"~/.claude", "~/.claude.json"},
		Private:  []string{"~/.pi", "/nowhere/private-dir"},
	}
	binds := materialize(spec, store, t.TempDir(), paths.Host{Home: home}, effects.Real{}, false, warn)
	byDest := map[string]Bind{}
	for _, b := range binds {
		byDest[b.Dest] = b
	}
	mustBind := func(dest, src string, writable bool) {
		t.Helper()
		b, ok := byDest[dest]
		if !ok {
			t.Errorf("no bind for %s (binds: %+v)", dest, binds)
			return
		}
		if b.Src != src || b.Writable != writable {
			t.Errorf("bind for %s = %+v, want src %s writable %v", dest, b, src, writable)
		}
	}
	mustBind(filepath.Join(home, ".config/ghostty"), filepath.Join(home, ".config/ghostty"), true)
	mustBind(filepath.Join(home, "work/.pi"), filepath.Join(home, "work/.pi"), false)
	mustBind(filepath.Join(home, ".claude"), filepath.Join(store, ".claude"), true)
	mustBind(filepath.Join(home, ".claude.json"), filepath.Join(store, ".claude.json"), true)
	mustBind(filepath.Join(home, ".pi"), filepath.Join(store, ".pi"), true)
	mustBind("/nowhere/private-dir", filepath.Join(store, "abs%2Fnowhere%2Fprivate-dir"), true)
	if len(warnings) != 5 {
		t.Errorf("warnings = %v, want two share notices, two relative skips and one missing ro", warnings)
	}
	// The copies actually landed in the store.
	for _, p := range []string{".claude", ".claude.json"} {
		if _, err := os.Lstat(filepath.Join(store, p)); err != nil {
			t.Errorf("store is missing %s: %v", p, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(store, ".pi")); len(entries) != 0 {
		t.Errorf("private store is not empty: %v", entries)
	}
}

func TestStoreDirMigratesLegacyName(t *testing.T) {
	storeRoot := t.TempDir()
	legacy := filepath.Join(storeRoot, "abs_nowhere_private-dir")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "state"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := storeDir(storeRoot, "/nowhere/private-dir", "/h", effects.Real{})
	want := filepath.Join(storeRoot, "abs%2Fnowhere%2Fprivate-dir")
	if got != want {
		t.Fatalf("storeDir = %q, want %q", got, want)
	}
	if data, err := os.ReadFile(filepath.Join(want, "state")); err != nil || string(data) != "kept" {
		t.Errorf("legacy state was not moved: %q, %v", data, err)
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Errorf("legacy store left behind: %v", err)
	}
	// A store already under the new name is left alone, and a dry run moves
	// nothing.
	legacy2 := filepath.Join(storeRoot, "abs_opt_x")
	if err := os.MkdirAll(legacy2, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := storeDir(storeRoot, "/opt/x", "/h", effects.Plan{}); got != filepath.Join(storeRoot, "abs%2Fopt%2Fx") {
		t.Errorf("dry-run storeDir = %q", got)
	}
	if _, err := os.Lstat(legacy2); err != nil {
		t.Errorf("dry run moved the legacy store: %v", err)
	}
}

func TestStoreRel(t *testing.T) {
	if got := storeRel("/h/.claude", "/h"); got != ".claude" {
		t.Errorf("storeRel = %q", got)
	}
	if got := storeRel("/opt/x", "/h"); got != "abs%2Fopt%2Fx" {
		t.Errorf("storeRel = %q", got)
	}
	if storeRel("/etc/foo", "/h") == storeRel("/etc_foo", "/h") {
		t.Errorf("storeRel collides for /etc/foo and /etc_foo")
	}
	if got := storeRel("/h", "/h"); got != "." {
		t.Errorf("storeRel = %q", got)
	}
}

func TestBuiltinClaude(t *testing.T) {
	s := Resolve("claude", config.AgentSection{})
	if s.Name != "claude" || s.Binary != "claude" {
		t.Errorf("identity = %+v", s)
	}
	if !slices.Contains(s.Subcommands, "mcp") || !slices.Contains(s.Subcommands, "doctor") {
		t.Errorf("Subcommands = %v", s.Subcommands)
	}
	if !slices.Equal(s.Copy, []string{"~/.claude", "~/.claude.json"}) {
		t.Errorf("Copy = %v", s.Copy)
	}
	if !slices.Equal(s.EnvExclude, []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"}) {
		t.Errorf("EnvExclude = %v", s.EnvExclude)
	}
	// User configuration wins over the built-in defaults.
	s = Resolve("claude", config.AgentSection{Binary: ptr("/opt/claude")})
	if s.Binary != "/opt/claude" || len(s.Copy) != 2 {
		t.Errorf("override = %+v", s)
	}
}

func TestBuiltinPiAndCopilot(t *testing.T) {
	pi := Resolve("pi", config.AgentSection{})
	if pi.Binary != "pi" || !slices.Equal(pi.Copy, []string{"~/.pi"}) ||
		!slices.Equal(pi.EnvExclude, []string{"PI_"}) || !slices.Contains(pi.Subcommands, "auth") {
		t.Errorf("pi = %+v", pi)
	}
	// The derived trees stay out of the copy: copying them (over 1 GB of
	// installed extensions and releases) dominated every start.
	for _, tree := range []string{"~/.pi/agent/npm", "~/.pi/agent/install"} {
		if !slices.Contains(pi.Share, tree) {
			t.Errorf("pi shares %q only as a copy, want a shared mount: %+v", tree, pi.Share)
		}
	}
	copilot := Resolve("copilot", config.AgentSection{})
	if copilot.Binary != "copilot" || !slices.Equal(copilot.Copy, []string{"~/.copilot"}) ||
		!slices.Equal(copilot.EnvExclude, []string{"COPILOT_"}) || !slices.Contains(copilot.Subcommands, "login") {
		t.Errorf("copilot = %+v", copilot)
	}
	// User configuration still overrides a built-in.
	copilot = Resolve("copilot", config.AgentSection{Binary: ptr("/opt/copilot")})
	if copilot.Binary != "/opt/copilot" || len(copilot.Copy) != 1 {
		t.Errorf("override = %+v", copilot)
	}
}

func TestBuiltinExcludePrefixes(t *testing.T) {
	ag := For("pi", config.AgentSection{})
	for _, name := range []string{"PI_OFFLINE", "PI_", "PI"} {
		want := name != "PI"
		if got := ag.ExcludeEnv(name); got != want {
			t.Errorf("pi.ExcludeEnv(%q) = %v, want %v", name, got, want)
		}
	}
	if ag.ExcludeEnv("ANTHROPIC_API_KEY") {
		t.Error("pi blocked a provider key")
	}
}

func TestMaterializeDryRunCopiesNothing(t *testing.T) {
	home := testHome(t)
	store := filepath.Join(t.TempDir(), "store")
	binds := materialize(Spec{
		Copy:    []string{"~/.claude"},
		Private: []string{"~/.pi"},
	}, store, t.TempDir(), paths.Host{Home: home}, effects.Plan{}, false, func(string) {})
	if len(binds) != 2 {
		t.Errorf("binds = %+v", binds)
	}
	if _, err := os.Stat(store); err == nil {
		t.Error("dry-run created the store")
	}
}

func TestMaterializeEnvExpansion(t *testing.T) {
	home := testHome(t)
	configHome := filepath.Join(home, "xdg")
	if err := os.MkdirAll(filepath.Join(configHome, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", configHome)
	var warnings []string
	binds := materialize(Spec{ReadOnly: []string{"$XDG_CONFIG_HOME/git"}}, t.TempDir(), t.TempDir(),
		paths.Host{Home: home}, effects.Real{}, false, func(w string) { warnings = append(warnings, w) })
	want := filepath.Join(configHome, "git")
	if len(binds) != 1 || binds[0].Src != want || binds[0].Dest != want || binds[0].Writable {
		t.Errorf("binds = %+v, want read-only bind %s", binds, want)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestMaterializeParentBeforeChild(t *testing.T) {
	home := testHome(t)
	store := t.TempDir()
	spec := Spec{
		Copy:  []string{"~/.pi"},
		Share: []string{"~/.pi/agent/sessions", "~/.pi/agent/bin"},
	}
	binds := materialize(spec, store, t.TempDir(), paths.Host{Home: home}, effects.Real{}, false, func(string) {})
	if len(binds) != 3 {
		t.Fatalf("binds = %+v", binds)
	}
	if binds[0].Dest != filepath.Join(home, ".pi") {
		t.Errorf("first bind = %s, want the parent ~/.pi", binds[0].Dest)
	}
	for _, b := range binds[1:] {
		if !strings.HasPrefix(b.Dest, filepath.Join(home, ".pi")+"/") {
			t.Errorf("child bind %s does not sort after the parent", b.Dest)
		}
		if b.Src != b.Dest {
			t.Errorf("shared child %s is not the host path (src %s)", b.Dest, b.Src)
		}
	}
}

func TestMaterializeShareCreatesMissingDir(t *testing.T) {
	home := testHome(t)
	store := t.TempDir()
	missing := filepath.Join(home, ".pi/agent/bin")
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("fixture already has bin")
	}
	binds := materialize(Spec{Share: []string{"~/.pi/agent/bin"}}, store, t.TempDir(), paths.Host{Home: home}, effects.Real{}, false, func(string) {})
	if len(binds) != 1 {
		t.Fatalf("binds = %+v", binds)
	}
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Errorf("share directory was not created: %v", err)
	}
	// A dry run plans without creating it.
	other := filepath.Join(home, ".pi/agent/other")
	binds = materialize(Spec{Share: []string{"~/.pi/agent/other"}}, store, t.TempDir(), paths.Host{Home: home}, effects.Plan{}, false, func(string) {})
	if _, err := os.Stat(other); err == nil {
		t.Error("dry-run created a share directory")
	}
	if len(binds) != 1 {
		t.Errorf("dry-run did not plan the bind: %+v", binds)
	}
}

func TestMaterializeIsolatedSharesAreCopied(t *testing.T) {
	home := testHome(t)
	share := filepath.Join(home, ".pi/agent/sessions")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(share, "s.jsonl"), []byte("x"), 0o644)
	store := t.TempDir()
	binds := materialize(Spec{Share: []string{"~/.pi/agent/sessions"}}, store, t.TempDir(), paths.Host{Home: home}, effects.Real{}, true, func(string) {})
	if len(binds) != 1 {
		t.Fatalf("binds = %+v", binds)
	}
	if binds[0].Src == share {
		t.Error("isolated run still shares the host path")
	}
	if !strings.HasPrefix(binds[0].Src, store) || binds[0].Dest != share {
		t.Errorf("isolated bind = %+v", binds[0])
	}
	if data, err := os.ReadFile(filepath.Join(binds[0].Src, "s.jsonl")); err != nil || string(data) != "x" {
		t.Errorf("share path was not copied into the profile: %v", err)
	}
}

func TestMaterializeCache(t *testing.T) {
	home := testHome(t)
	store, cacheRoot := t.TempDir(), t.TempDir()
	binds := materialize(Spec{Cache: []string{"~/.pi/agent/bin"}}, store, cacheRoot, paths.Host{Home: home}, effects.Real{}, false, func(string) {})
	if len(binds) != 1 {
		t.Fatalf("binds = %+v", binds)
	}
	want := filepath.Join(cacheRoot, ".pi/agent/bin")
	if binds[0].Src != want || binds[0].Dest != filepath.Join(home, ".pi/agent/bin") || !binds[0].Writable {
		t.Errorf("bind = %+v, want src %s", binds[0], want)
	}
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Errorf("cache directory was not created: %v", err)
	}
}

func TestMaterializeCopySkipsOverriddenChildren(t *testing.T) {
	home := testHome(t)
	store := t.TempDir()
	// Populate ~/.pi with a session and a tool binary that must not be copied.
	sessions := filepath.Join(home, ".pi/agent/sessions")
	bin := filepath.Join(home, ".pi/agent/bin")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sessions, "s.jsonl"), []byte("big history"), 0o644)
	_ = os.WriteFile(filepath.Join(bin, "fd"), []byte("binary"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".pi/agent/settings.json"), []byte("{}"), 0o644)
	spec := Spec{
		Copy:  []string{"~/.pi"},
		Share: []string{"~/.pi/agent/sessions"},
		Cache: []string{"~/.pi/agent/bin"},
	}
	materialize(spec, store, t.TempDir(), paths.Host{Home: home}, effects.Real{}, false, func(string) {})
	copied := filepath.Join(store, ".pi/agent")
	if _, err := os.Stat(filepath.Join(copied, "sessions")); err == nil {
		t.Error("session history was copied before being overridden")
	}
	if _, err := os.Stat(filepath.Join(copied, "bin")); err == nil {
		t.Error("tool binaries were copied before being overridden")
	}
	if data, err := os.ReadFile(filepath.Join(copied, "settings.json")); err != nil || string(data) != "{}" {
		t.Errorf("settings were not copied: %v", err)
	}
}

func TestMaterializeRejectsBroadPaths(t *testing.T) {
	home := testHome(t)
	if err := os.Symlink("/", filepath.Join(home, "rootlink")); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	warn := func(w string) { warnings = append(warnings, w) }
	spec := Spec{
		Share:    []string{"~", "~/.pi/../../.."},
		Copy:     []string{"~"},
		ReadOnly: []string{"/", "/etc"},
		Private:  []string{"~"},
		Cache:    []string{"~"},
	}
	binds := materialize(spec, t.TempDir(), t.TempDir(), paths.Host{Home: home}, effects.Real{}, false, warn)
	if len(binds) != 0 {
		t.Errorf("broad paths were materialized: %+v", binds)
	}
	// A path that only resolves to a broad location through a symlink is
	// rejected after resolution.
	binds = materialize(Spec{ReadOnly: []string{"~/rootlink"}}, t.TempDir(), t.TempDir(),
		paths.Host{Home: home}, effects.Real{}, false, warn)
	if len(binds) != 0 {
		t.Errorf("a symlink to / was materialized: %+v", binds)
	}
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "expose too much") }) {
		t.Errorf("warnings = %q", warnings)
	}
}

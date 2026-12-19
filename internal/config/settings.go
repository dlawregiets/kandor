package config

// MountSpec is one extra mount requested by the configuration file or the
// command line.
type MountSpec struct {
	Path     string
	Writable bool
	// Explicit marks a mount from the project file or the command line.  A
	// read-only mount of the project itself is honored only when explicit.
	Explicit bool
}

// EnvSpec is one environment variable to pass into the sandbox.  HasValue
// false means "copy the host value", like --env NAME.
type EnvSpec struct {
	Name     string
	Value    string
	HasValue bool
}

// Overrides is the command-line layer.  Nil pointers and empty strings mean
// "not given on the command line".
type Overrides struct {
	ProjectDir string
	Mounts     []MountSpec
	Env        []EnvSpec

	Network, AllowUserns                        *bool
	SSH, SSHAgent, GitCredentials, Netrc, Npmrc *bool
	MountGitConfig, ProtectGit                  *bool
	Isolated, Seed                              *bool
	NewSession                                  *NewSessionMode
	DetachKey                                   string
	Profile                                     string
}

// Settings is the fully merged configuration for one run.
type Settings struct {
	ProjectDir string
	// Mounts are in layer order; a later mount of the same path wins.
	Mounts []MountSpec
	// Env is in layer order; a later variable of the same name wins.
	Env []EnvSpec

	Network     bool
	AllowUserns bool
	NewSession  NewSessionMode
	DetachKey   string

	SSH, SSHAgent, GitCredentials, Netrc, Npmrc bool

	MountGitConfig bool
	ProtectGit     bool

	// WorktreeBase is the absolute host directory under which the project's
	// worktree directory is created and mounted read-write; "" disables it.
	WorktreeBase string

	Isolated bool
	Profile  string
	Seed     bool

	// Unsandboxed runs the agent on the host without the sandbox.  Only a
	// project file can set it.
	Unsandboxed bool

	AgentBinary string
	// Agent is the merged [agents.<name>] section across all file layers
	// for the agent being run: Binary is last-wins, lists concatenate.
	Agent AgentSection
}

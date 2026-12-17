package cli

// Usage returns the --help text.
func Usage() string { return usage }

const usage = `Run a coding agent inside a bubblewrap sandbox.

Usage:
  kandor [options] [--] [agent arguments...]
  kandor [options] exec [--] CMD...
  kandor list | attach [ID] | kill ID | brain

The current directory (or --dir) is the only project directory mounted
read-write.  Your home directory is hidden.  --agent picks the coding agent:
opencode (default), claude, pi, copilot, or any [agents.<name>] section from
the configuration.  By default the agent shares host state as its built-in
descriptor declares it; --isolated (or --profile) gives it a sandbox-only
profile under ~/.local/share/kandor/<profile>, seeded once from the host
config, without host sessions or stored credentials.  'kandor exec' runs a
command instead of an agent.

Each run is a kandor instance on its own pseudo-terminal, kept alive by a
detached supervisor: closing the terminal or pressing Ctrl-b d detaches
and leaves it running. Ctrl-z suspends this command (fg resumes it) without
pausing the sandbox, unless the detach key is 'none' (then Ctrl-z is
forwarded to the sandbox). 'kandor list' shows the running instances, 'kandor
attach [ID]' reattaches (the newest instance when ID is omitted), and
'kandor kill ID' stops it. 'kandor brain' opens a host-side TUI to list,
create (picking the directory and agent) and attach to instances; detaching
from an instance attached there returns to the brain.

Options:
  -C, --dir DIR           Project directory (default: current directory)
      --agent NAME        Coding agent to run: opencode (default), claude,
                          pi, copilot, or a configured [agents.<name>];
                          KANDOR_AGENT and default_agent also select it
      exec [--] CMD...      Run CMD in the sandbox instead of an agent;
                           kandor options come before exec
      --ro PATH           Mount PATH read-only (repeatable)
      --rw PATH           Mount PATH read-write (repeatable)
      --env NAME[=VALUE]  Pass an environment variable into the sandbox
                          (repeatable).  Without =VALUE, the host value is used.
      --isolated          Use a sandbox-only profile instead of host state
      --shared            Share the agent's host state (default)
      --profile NAME      Isolated profile name (implies --isolated;
                          default: "default")
      --no-seed           Do not copy the host config into a new isolated
                          profile
      --net               Share the host network (default; needed for LLM APIs)
      --no-net            Run without network access (--unshare-net)
      --ssh               Mount ~/.ssh read-only
      --ssh-agent         Forward $SSH_AUTH_SOCK into the sandbox
      --git-credentials   Mount ~/.git-credentials read-only
      --netrc             Mount ~/.netrc read-only
      --npmrc             Mount ~/.npmrc read-only
      --no-gitconfig      Do not mount ~/.gitconfig or ~/.config/git
      --no-protect-git    Leave the repository's hooks and config writable
                          (needed for 'git config', 'push -u', 'remote add')
      --allow-userns      Allow nested user namespaces (needed by browsers;
                          weakens the sandbox)
      --new-session       Detach the sandbox from its own pseudo-terminal
                          (TIOCSTI protection; may prevent TUI resize).
                          Default: off, since the caller's terminal is already
                          separate from the sandbox.
      --no-new-session    Keep the sandbox's pseudo-terminal as its controlling
                          terminal (enables TUI resize)
           --detach, -d        Start the instance and exit instead of attaching;
                          prints the instance id
      --detach-key KEY    Attach detach key: ctrl-a..ctrl-z (except
                          ctrl-h/i/j/m) or none (default ctrl-b; also
                          [instances] detach_key in the config)
      --shell             Run a shell inside the sandbox instead of an agent
      --init-config       Create a commented config file at the standard path
                          (or $KANDOR_CONFIG) and exit; --agent sets
                          default_agent; never overwrites
      --init-project      Create .kandor.toml in the project directory and
                          exit; prompts for user-config sections to include,
                          adds .kandor.toml to .gitignore and --agent as
                          default_agent; never overwrites
      --dry-run           Print the planned bwrap command and exit; creates
                          nothing and does not probe user namespaces
                          (environment secrets are redacted)
      --verbose           Print sandbox details
  -h, --help              Show this help
  -V, --version           Show the wrapper version

Instance commands (list/ls, attach/at, kill) are recognised only as the first
argument; use "--" before one to pass it to the agent instead.

Everything after "--" is passed to the agent verbatim.  Unknown options are
also passed to the agent, so these are equivalent:
  kandor --continue
  kandor -- --continue

A positional directory is used as the project directory (like -C).

Examples:
  kandor
  kandor --agent pi
  kandor -C ~/code/my-project
  kandor run "fix the failing tests"
  kandor -C ~/code/proj --isolated --profile work
  kandor auth login            # stored in the host data directory
  kandor --isolated auth login # stored in the isolated profile
  kandor --no-net --shell
  kandor --ro ~/.config/gcloud --rw ~/go -- run "build it"
  kandor exec -- pytest -q
  kandor --init-config
  kandor --init-project
  kandor --dry-run
  kandor --detach
  kandor list
  kandor attach a1b2c3
  kandor kill a1b2c3
  kandor brain

Configuration files:
  $KANDOR_CONFIG, or $XDG_CONFIG_HOME/kandor/config.toml
  (default ~/.config/kandor/config.toml), plus .kandor.toml in the project
  directory.  TOML with the sections [mounts], [env], [sandbox],
  [credentials], [git], [profile] and [agents.<name>]; the user file may
  also define reusable [sections.NAME] stacks that a project file opts into
  with include = [...] ([sections.default] always applies).
  Run 'kandor --init-config' for a commented example.  Layers apply in order,
  later wins: user file, its default and included sections, the project
  file, [agents.<name>], the command line.  Project keys that widen the
  sandbox print a warning.
`

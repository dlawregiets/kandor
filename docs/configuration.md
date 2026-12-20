# Configuration

## Options

Run `kandor --help` for the full list. Common options:

| Option | Meaning |
| --- | --- |
| `--init-config` | Create a commented config file and exit; `--agent` sets `default_agent` |
| `--init-project` | Create `.kandor.toml` in the project, prompting for sections; `--agent` sets `default_agent` and the file is added to `.gitignore` |
| `-C, --dir DIR` | Project directory (default: `$PWD`) |
| `--ro PATH` | Extra read-only mount (repeatable) |
| `--rw PATH` | Extra read-write mount (repeatable) |
| `--env NAME[=VALUE]` | Pass an environment variable (repeatable) |
| `--isolated` | Use a sandbox-only profile (opt-in) |
| `--shared` | Share the agent's host state (default) |
| `--profile NAME` | Isolated profile name (implies `--isolated`) |
| `--no-seed` | Do not copy host config into a new profile |
| `--no-net` | No network (`--unshare-net`) |
| `--ssh` | Mount `~/.ssh` read-only |
| `--ssh-agent` | Forward `$SSH_AUTH_SOCK` read-only |
| `--git-credentials` | Mount `~/.git-credentials` read-only |
| `--netrc`, `--npmrc` | Mount the corresponding credential file read-only |
| `--no-gitconfig` | Do not mount git config |
| `--no-protect-git` | Leave the repository's hooks and config writable |
| `--allow-userns` | Allow nested user namespaces |
| `--new-session` / `--no-new-session` | Detach from the instance's private pseudo-terminal vs. keep it as the controlling terminal (resizing) |
| `--detach`, `-d` | Start the instance and exit without attaching; prints the instance id |
| `--detach-key KEY` | Attach detach prefix: `ctrl-a`..`ctrl-z` (except ctrl-h/i/j/m), or `none` to disable (default `ctrl-b`) |
| `--shell` | Run a shell inside the sandbox |
| `--dry-run` | Print the planned bwrap command; creates nothing (redacts secrets) |

The detach key is the prefix followed by `d` while attached. It is fixed
when the instance starts from the resolved configuration (`[instances]
detach_key`, a section or include, the project file, or `--detach-key`), and
`kandor attach` uses the key recorded with that instance, so changing the
configuration later does not affect running instances. When a detach key is
set and the prefix is not `ctrl-z`, pressing **Ctrl-z** suspends the attaching
client (`fg` resumes it) instead of stopping the sandboxed agent; with
`none`, Ctrl-z is forwarded to the sandboxed process.

For safety, `--ro` and `--rw` refuse `/`, `$HOME`, ancestors of `$HOME`,
`/run/user/$UID`, and top-level host directories such as `/tmp`, `/etc` or
`/usr`. Mount a subdirectory or file instead (for example `--rw ~/go`).

A device node mounted this way (for example `--rw /dev/ttyACM0` for a USB
serial device) is passed through with `--dev-bind`, the only bind that lets
the sandbox open it. Host permissions still apply inside: only your
primary uid/gid are mapped in, so supplementary groups (such as `dialout`)
do not grant access there — adding yourself to `dialout` fixes the host
shell only.

Give your primary group access with a udev rule. Below, `ds` is an example
primary group; `id -gn` prints yours:

```sh
printf 'SUBSYSTEM=="tty", KERNEL=="ttyACM*", GROUP="ds", MODE="0660"\n' \
  | sudo tee /etc/udev/rules.d/99-kandor-ttyACM.rules
sudo udevadm control --reload-rules
```

Then replug the device (or run
`sudo udevadm trigger --action=change --subsystem-match=tty`) and restart
the sandbox: the bind is fixed when the sandbox starts, and a replugged
device may also renumber (`ttyACM0` to `ttyACM1`). Check that it worked
with `ls -l /dev/ttyACM0` (the group should be yours) and
`test -w /dev/ttyACM0`. `udevadm verify` may warn that your group is not a
system group; the rule still applies.

Do not rely on `TAG+="uaccess"` alone: logind only adds an ACL for a user
with an active session on a local seat, so over SSH (no seat session) it
silently grants nothing — `getfacl /dev/ttyACM0` then shows no entry for
your user. That flavour works from a desktop login. An ACL rule such as
`RUN+="/usr/bin/setfacl -m u:<user>:rw- /dev/%n"` also works over SSH, but
Kandor's permission warning is based on mode bits and may still fire even
though access works.

A `read_only` entry for the project directory itself in the user
configuration is ignored: the project is always mounted read-write. Only the
project file or the command line can make it read-only; then `kandor` warns
and asks for confirmation before starting the sandbox. An explicit `--ro` of
the project directory skips the prompt.

### Configuration file

`kandor` reads `$KANDOR_CONFIG`, or `$XDG_CONFIG_HOME/kandor/config.toml`
(default `~/.config/kandor/config.toml`). It is a TOML file with one section
per topic; every key is optional:

```toml
[mounts]
read_only  = ["~/.config/gcloud"]
read_write = ["~/go", "~/.cache/go-build"]

[env]
pass = ["GITHUB_TOKEN"]          # copied from your shell

[env.set]
GOPROXY = "https://proxy.golang.org,direct"

[sandbox]
network      = true              # false = no network
allow_userns = false
new_session  = "auto"            # "auto", true or false; auto is off now that each instance owns a private terminal

[instances]
detach_key = "ctrl-b"            # attach prefix: ctrl-a..ctrl-z (not ctrl-h/i/j/m), or "none"

[credentials]                    # all off unless you turn them on
ssh             = false
ssh_agent       = false
git_credentials = false
netrc           = false
npmrc           = false

[git]
mount_config = true              # your ~/.gitconfig
protect      = true              # read-only hooks and .git/config

[worktree]
base = "~/worktrees"              # per-project worktree directory parent

[profile]
isolated = false
name     = "default"             # setting it implies isolated = true
seed     = true

[agents.opencode]                # per-agent overrides; OpenCode is the default
binary = "/opt/opencode/bin/opencode"   # KANDOR_BIN overrides it

[agents.opencode.mounts]
read_only = []
```

Mount paths, agent state paths and `env.set` values expand a leading `~` and
environment variables (`$NAME` and `${NAME}`). An unset or empty variable stays in
place as written. Unknown sections, keys and agent names, and values of the
wrong type, are errors, so a typo cannot silently change the sandbox.

### Worktree base directory

When `worktree.base` is set in the user configuration, a sandboxed run from a
project whose directory itself contains a `.git` directory creates
`<base>/<project>` on the host (where `<project>` is the project directory's
name) and mounts it read-write at the same path. The agent can then create
git worktrees in `<base>/<project>/<feature>`, and they persist on the host.
Other project directories under the base are not mounted read-write; they
follow normal host visibility. A `.git` file (a worktree or submodule), a
subdirectory of a repository, and a non-repository get nothing created.

The directory name is only the project's basename, so two projects with the
same directory name (for example `~/code/app` and `~/work/app`) share one
worktree directory and can read and write each other's worktrees. Use
distinct project directory names or a separate `worktree.base` for each.

The base must not be `$HOME`, an ancestor of home, or a top-level directory
such as `/tmp`; an unset environment variable in it is an error. Only the
user configuration file may set `worktree.base`; a project `.kandor.toml`
that sets it is an error. `--dry-run` prints the
planned bind and creates nothing, and unsandboxed runs do nothing.

### Per-project configuration

A `.kandor.toml` file in the project directory adds project-specific settings
on top of the user file. It accepts the same keys, plus an `include` list
that opts into reusable stacks defined in the user file:

```toml
# ~/code/my-go-project/.kandor.toml
include = ["go"]

[env.set]
GOTOOLCHAIN = "local"

# Try a different harness in this project only.
default_agent = "aider"

[agents.aider]
binary = "aider"

[agents.aider.paths]
copy = ["~/.aider"]
```

A project `default_agent` overrides the user file's choice for that project
only; other projects keep the user default (or `opencode`). The project can
also define a new `[agents.<name>]` section, so experimenting with a harness
does not require changing the user configuration. *kandor* prints
`kandor: using agent "..." from ...` when the project selects the agent.

Only a project file may set `unsandboxed = true`. *kandor* then skips
bubblewrap and launches the agent directly with your host environment, so
the sandbox does not block work such as running kandor's own test suite.
*kandor* prints a warning naming the file on every such run. The user
configuration file rejects the key.

The user file may define any number of named stacks under `[sections.*]`,
with the same settings as the top level. The `[sections.default]` stack, when
defined, always applies:

```toml
# ~/.config/kandor/config.toml
[sections.default.mounts]
read_write = ["~/.cache/go-build"]

[sections.go.mounts]
read_write = ["~/go"]

[sections.go.env.set]
GOCACHE = "/home/you/.cache/go-build"

[sections.python.mounts]
read_write = ["~/.cache/uv"]
```

Layers apply in order and the later layer wins: the user file's top-level
keys, its `default` section, its own `include` list, the project file's
`include` list, the project file's own keys, the selected agent's
`[agents.<name>]` section, then the command line. (A `sections` table in a
project file is an error: stacks live in the user file.) Because a borrowed
repository should not silently widen
its own sandbox, project keys that widen it (extra mounts, environment,
credentials, ...) print a `kandor: warning:` naming the file and the keys.

Create a commented starter file with `kandor --init-config` (it uses
`$KANDOR_CONFIG` when that is set and never overwrites an existing file).
`--agent NAME` uncomments `default_agent` and sets it, and an unknown agent
is refused before anything is written.
`kandor --init-project` (optionally with `-C`) writes a `.kandor.toml`
starter into the project directory instead, prompting for each stack in the
user file to include; `--agent` sets the project's `default_agent` there and
`.kandor.toml` is added to the project's `.gitignore` (created if missing,
left alone when the entry is already listed). It also never overwrites.

Command-line options override the files. Lists such as mounts and
environment variables add to the files' lists. When the same path is mounted
more than once, the later layer wins, in the order: the user file, its
`default` and included sections, the project file, the agent's
`[agents.<name>]` section, the command line. So `--ro PATH`
makes a configured `read_write` path read-only for one run, and `--rw PATH`
makes a `read_only` path writable. Listing the same path as both
`read_only` and `read_write` in one layer is an error.


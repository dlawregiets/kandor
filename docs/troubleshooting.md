# Troubleshooting


### `bubblewrap cannot create a user namespace`

Check:

```sh
sysctl kernel.unprivileged_userns_clone
bwrap --ro-bind / / --unshare-user-try -- /bin/true
```

- Debian/Ubuntu: `sudo sysctl -w kernel.unprivileged_userns_clone=1`
- Ubuntu 23.10+: AppArmor may restrict unprivileged user namespaces. Install
  a `bubblewrap` package that uses setuid, or adjust the AppArmor profile.
- Some distributions ship `bwrap` setuid root; `kandor` falls back to
  `--unshare-user-try` automatically.
- Inside a container, namespace creation may be blocked by the container's
  seccomp/AppArmor policy. Run the container with the needed permissions.

### `unshare: unshare failed: No space left on device`

This is the expected result of `--disable-userns` (nested user namespaces are
disabled). If a tool such as a browser needs them, use `--allow-userns`.

### `git config` or `git push -u` fails with "Device or resource busy"

The repository's `.git/config` is mounted read-only (see
[Security model](security.md)). Run the command on the host, or start
`kandor` with `--no-protect-git` for a trusted project.

### Plugin install fails

The Bun install cache is mounted read-only (`~/.bun`), so the sandbox cannot
poison the host's package cache. If a plugin needs to write to it, opt in:

```sh
kandor --rw ~/.bun/install/cache
```

The isolated profile's own cache (`.../cache/opencode`) is writable.

### The agent cannot find a session

You are using `--isolated` (or `--profile`). Host sessions are not part of
that profile. Either drop it to use the default shared state:

```sh
kandor
```

or export/import sessions with the agent's own commands (for `opencode`:
`opencode session export` / `session import`).
Isolated-profile OAuth logins also need to be repeated per profile:
`kandor --isolated auth login`.

### Terminal resizing / TIOCSTI

Each instance runs on its own pseudo-terminal owned by its detached
supervisor, so the sandbox never has the caller's terminal as its
controlling terminal and `TIOCSTI` inside the sandbox cannot reach the host
shell. `sandbox.new_session = "auto"` therefore resolves to off, and the
sandbox keeps its private terminal so `SIGWINCH` and resizes reach the agent.

`--new-session` still asks bwrap to detach the sandbox from that private
terminal; a TUI may then miss `SIGWINCH`, so resizing does not repaint.

```sh
kandor --no-new-session   # resizing (default behaviour)
kandor --new-session      # extra detach from the private terminal
```

### A USB serial device is visible but permission-denied

The device node shows up inside the sandbox but cannot be opened, and
`kandor` warns that its mode does not grant your uid/gid access. Only your
primary uid/gid are mapped into the sandbox, so a device owned by a
supplementary group (such as `dialout`) stays closed — and a `uaccess`
udev rule silently grants nothing without a local seat session (for
example over SSH). Grant your primary group access with a udev rule
instead; see [Configuration](configuration.md).

### Shared mode changed my host state

Shared mode (the default) is deliberately read-write for host state.
Config, state and cache are temporary copies unless you mount them
read-write, so config/plugin changes are discarded, but sessions and stored logins in the host data directory can be
modified. Use `--isolated` for untrusted work.


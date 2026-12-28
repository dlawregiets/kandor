# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Sections that `make changelog` added come from commit subjects.

## [Unreleased]

## [0.4.0] - 2026-12-27


### Added

- Pass explicitly mounted device nodes (e.g. `/dev/ttyACM0`) through with
  `--dev-bind` so tools in the sandbox can open them, with a warning when
  the device mode bits do not grant the sandbox uid/gid access
- Expand `~` and environment variables in `env.set` values from the
  configuration files (command-line `--env` values are kept literal)
- tmux-style instances: detached supervisors with `kandor list`, `kandor
  attach`, `kandor kill`, scrollback replay and a configurable detach key
- `kandor brain`: a host-side terminal UI to list, create and attach to
  instances; it refuses to run inside a sandbox

### Changed

- `--detach` instances always get a pseudo-terminal, so they can be attached
  later; a detached command that read stdin no longer sees EOF at launch

### Fixed

- Name the terminal pane after the project when `kandor brain` attaches to an
  instance, instead of the directory the brain was started in
- Fail fast when inherited file descriptors cannot be protected or configuration
  directory permissions cannot be set, and warn when the OpenCode seed marker
  cannot be written
- Write `instances.log` for unsandboxed instances too, and keep starting
  instances when the log directory cannot be written
- Keep attached clients, concurrent instance starts and key input after the
  detach prefix from stalling or corrupting instance sessions

## [0.3.0] - 2026-12-04

### Changed

- Name the process after the current directory
- doc: adding some doc about why I created kandor
- Give the dry-run test an agent binary
- Describe the docs in agent-neutral terms
- Let the init commands record the chosen agent
- Review fixes: persistent scratch, flag values and mount handling
- Review fixes: harden agent paths, dry-run and no-agent modes
- Make the agent surface harness-neutral
- Warn and confirm when a mount makes the project read-only
- fix dependabot config
- more ignore
- Set package ecosystem to 'go' in dependabot config

## [0.2.0] - 2026-11-14

### Changed

- Document installing with go install
- Align tests and docs with the current CLI
- Let a project choose the coding agent
- Fix why pi runs slower inside the sandbox
- Make dry-run side-effect free and cut startup work
- Promote pi and copilot to built-in agents
- Remove --migrate-config and the legacy config format
- Document multi-agent support and add an exec smoke test
- Add the built-in claude descriptor
- Add kandor exec mode for arbitrary commands
- Select the agent with --agent, KANDOR_AGENT or default_agent
- Add the agent path engine and wire it for the current agent
- Add agent state-path schema to the config
- Ignore local .kandor.toml project configs
- Add --init-project to scaffold a project config
- Split README into a slim overview plus docs/ pages
- Add per-project config and reusable sections
- Stamp builds from the release tag or git revision
- Add caution about this being a vibe coded sandboxing tool.
- Add GitFlow CI and tag-driven release workflows
- Use read-write mounted OpenCode directories directly, and hide host service files
- Pass sandbox variables in bwrap's environment, not its arguments
- Make the signal and descriptor smoke checks prove their claims
- Keep directive order when migrating profile after shared
- Handle signals from startup until cleanup, and respect nohup
- Build kandor as a static binary
- Remove the Bash implementation and document the TOML config
- Wire up the Go binary and run smoke tests against it
- Add namespace options, preflight and child process handling
- Port environment filtering and dry-run output
- Port git discovery, protection and audit
- Port the bwrap mount planner
- Set up shared and isolated profile directories
- Add agent interface with the OpenCode implementation
- Add config template and migration from the old format
- Add command-line parser and help text
- Label every setting as narrowing or widening
- Merge configuration layers into resolved settings
- Add TOML configuration schema with strict loading
- Add Go module scaffold and path helpers
- Add implementation plan for the Go port
- Add design for the Go port and TOML configuration
- Support only OpenCode for now
- Harden the sandbox and fix argument and config bugs
- Add multi-agent support and configurable defaults
- Adding a .gitignore
- Initial commit

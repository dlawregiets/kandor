## Agent skills

### Issue tracker

Issues live in GitHub Issues (`dlawregiets/kandor`) via the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Default vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: one root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.

## Verify

`make check` is the full gate (build, lint, vet, tests, static-link check, smoke), but smoke cases exec nested `bwrap`: inside a nested sandbox they fail `ENOSPC` regardless of the change. Run `make test` there, `make check` on a host. `make test` mirrors CI's test flags (`-race -shuffle=on -count=1`); CI additionally runs smoke when its bwrap and opencode probes pass (`.github/workflows/ci.yml`). Stock `ubuntu-latest` runners ship no opencode, so there the step is skipped by design — installing a third-party agent binary in CI is a supply-chain risk the gate does not take.

## Review

Before committing a non-trivial diff, spawn the `review` agent (where configured) on it; address or explicitly decline its findings.

## Docs

`docs/agents.md` is product documentation about sandboxed coding agents; `docs/agents/` is this repo's agent-workflow config.

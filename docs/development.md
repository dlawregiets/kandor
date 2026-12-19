# Development

## Tests

`make test` runs `go vet` and the Go tests. `make check` also runs
golangci-lint, builds a static binary and runs the smoke tests:

```sh
make test
make check
# or: go test ./... && make build && ./tests/smoke.sh
```

The Go tests cover the command-line parser, configuration loading and
migration, the mount planner, git protection, environment filtering and the
agent command builders without starting a sandbox. `tests/smoke.sh` runs
real sandboxes with the built `bin/kandor` and checks the sandbox boundary,
private `/tmp`, hidden home, read-only `/etc`, isolated profiles, extra
mounts, network isolation, host service-password isolation, git protection
and signal handling. Neither calls an LLM; the smoke tests need `bwrap` and a
real `opencode` binary.

## Continuous integration and releases

`.github/workflows/ci.yml` runs on every push and pull request. It checks
formatting, runs golangci-lint, runs `go vet` and the Go tests with the race
detector, and builds
static `linux/amd64` and `linux/arm64` binaries as artifacts. Feature and fix
branches can therefore be tested before they merge into `develop`, and release
or hotfix branches before they merge into `main`. The smoke tests are not run
there because they need a real `opencode` binary; run `make check` locally.

## Versioning

`VERSION` holds the current version, for example `0.3.0`, on one line. A
release updates it; nobody edits it by hand. The release workflow builds with
that number, so a release build is reproducible. Local `make build` runs are
stamped with `git describe` instead, which shows whether the tree is dirty or
ahead of the last tag.

## Releases

Releases follow GitFlow and Conventional Commits. Add the user-visible changes
to the `## [Unreleased]` section of `CHANGELOG.md` as you work, then merge the
release or hotfix branch into `main` and prepare the release there:

```sh
make release DRY_RUN=1   # show the next version, the changelog diff and the commit
make release             # create the release commit on main
```

`make release` derives the next version from the commits since the last tag:
`feat` raises the minor version, `feat!` or a `BREAKING CHANGE:` footer raises
the major version, and every other commit raises the patch version. It moves
the Unreleased entries under the new version heading, writes `VERSION` and
creates one commit with the subject `release: v<version>`. It never tags and
never pushes.

Push the release commit with `git push`. `.github/workflows/release.yml` runs
on a push to `main` and acts only when the head commit is a `release:` commit.
It checks that the commit, `VERSION` and `CHANGELOG.md` agree, creates the
`v<version>` tag on that commit, builds from the tag and publishes static
tarballs for both architectures plus `SHA256SUMS`. Never create or push a
tag by hand; a tag pushed by hand starts nothing.

If the workflow fails after the release commit landed, re-run the workflow for
that commit. Do not edit `VERSION` to match a tag and do not tag by hand.

`make changelog` adds a `## [<version>] - <date>` section for every `v*` tag
that has none, dated from the tagged commit, with one bullet per commit since
the previous tag. It never rewrites a section that already exists, and the
added sections come from commit subjects.



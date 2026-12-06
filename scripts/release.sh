#!/usr/bin/env bash
#
# Release helpers.  `make release` is the only way to prepare a release: it
# derives the next version from the commits since the last tag, updates
# VERSION and CHANGELOG.md and creates the `release: vX.Y.Z` commit on main.
# It never tags, never pushes and never asks git for the version it writes.
set -euo pipefail

version_file=VERSION
changelog=CHANGELOG.md
skip_re='^(docs|test|chore)(\([^)]*\))?!?:'
feat_re='^feat(\([^)]*\))?!?:'
fix_re='^fix(\([^)]*\))?!?:'
tmpdir=
added_versions=()

cleanup() { [ -z "$tmpdir" ] || rm -rf -- "$tmpdir"; }
trap cleanup EXIT

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
usage: scripts/release.sh <command>

Commands:
  changelog   Add a CHANGELOG.md section for every vX.Y.Z tag that has none
  release     Prepare a release commit on main (--dry-run prints only)
EOF
}

root=$(git rev-parse --show-toplevel 2>/dev/null) || die 'run this from a git checkout'
cd "$root"

trim() {
  awk 'BEGIN{n=0} {line[n++]=$0} END{last=n-1; while(last>=0 && line[last] ~ /^[[:space:]]*$/) last--; for(i=0;i<=last;i++) print line[i]}'
}

join() {
  local block first=1
  for block in "$@"; do
    [ -n "$block" ] || continue
    [ "$first" -eq 1 ] || printf '\n'
    printf '%s\n' "$block"
    first=0
  done
}

read_version() {
  local value
  [ -f "$version_file" ] || die "no version file: expected $version_file"
  value=$(tr -d '[:space:]' <"$version_file")
  [[ $value =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
    die "$version_file must hold MAJOR.MINOR.PATCH, found '${value:-nothing}'"
  printf '%s\n' "$value"
}

# The nearest reachable release tag, or nothing before the first release.
last_tag() {
  git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null || true
}

is_newer() {
  [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n 1)" = "$1" ]
}

next_version() {
  local major minor patch
  IFS=. read -r major minor patch <<<"$1"
  case $2 in
  major)
    major=$((major + 1))
    minor=0
    patch=0
    ;;
  minor)
    minor=$((minor + 1))
    patch=0
    ;;
  patch) patch=$((patch + 1)) ;;
  esac
  printf '%s.%s.%s\n' "$major" "$minor" "$patch"
}

release_bump() {
  local range=${1:+$1..HEAD} subjects
  [ -n "$range" ] || range=HEAD
  subjects=$(git log --format=%s "$range")
  [ -n "$subjects" ] || die "nothing to release: no commits since ${1:-the first commit}"
  if git log --format=%b "$range" | grep -q '^BREAKING CHANGE: ' ||
    grep -Eq '^[a-zA-Z]+(\([^)]*\))?!:' <<<"$subjects"; then
    printf 'major\n'
  elif grep -Eq '^feat(\([^)]*\))?:' <<<"$subjects"; then
    printf 'minor\n'
  else
    printf 'patch\n'
  fi
}

section_versions() {
  sed -nE 's/^## \[([0-9]+\.[0-9]+\.[0-9]+)\].*/\1/p' "$1"
}

extract_section() { # file heading
  awk -v heading="$2" '
    $0 ~ "^## \\[" heading "\\]( |$)" { inside=1 }
    inside && /^## \[/ && $0 !~ "^## \\[" heading "\\]( |$)" { exit }
    inside { print }
  ' "$1" | trim
}

generate_section() { # tag version previous-tag
  local tag=$1 version=$2 previous=$3 date subject section range
  local -a added=() fixed=() changed=()
  date=$(git log -1 --format=%cs "$tag^{commit}")
  if [ -n "$previous" ]; then range=$previous..$tag; else range=$tag; fi
  while IFS= read -r subject; do
    [ -n "$subject" ] || continue
    if [[ $subject =~ $skip_re ]]; then
      continue
    elif [[ $subject =~ $feat_re ]]; then
      added+=("- $subject")
    elif [[ $subject =~ $fix_re ]]; then
      fixed+=("- $subject")
    else
      changed+=("- $subject")
    fi
  done < <(git log --format=%s "$range")

  section=$(printf '## [%s] - %s' "$version" "$date")
  if [ ${#added[@]} -eq 0 ] && [ ${#fixed[@]} -eq 0 ] && [ ${#changed[@]} -eq 0 ]; then
    section+=$'\n\n- No user-visible changes.'
  else
    [ ${#added[@]} -eq 0 ] || section+=$'\n\n### Added\n\n'"$(printf '%s\n' "${added[@]}")"
    [ ${#fixed[@]} -eq 0 ] || section+=$'\n\n### Fixed\n\n'"$(printf '%s\n' "${fixed[@]}")"
    [ ${#changed[@]} -eq 0 ] || section+=$'\n\n### Changed\n\n'"$(printf '%s\n' "${changed[@]}")"
  fi
  printf '%s\n' "$section"
}

# Write a copy of CHANGELOG.md with a section for every tag that has none.
backfill_to() {
  local destination=$1 source=$changelog existing header previous=
  local -a tags=() versions=() blocks=()
  local -A generated=()
  local i tag version note unreleased

  [ -f "$source" ] || die "no $source; create a Keep a Changelog file first"
  added_versions=()

  header=$(awk '/^## \[/{exit} {print}' "$source" | trim)
  existing=$(section_versions "$source")
  mapfile -t tags < <(git tag --list 'v[0-9]*' --sort=v:refname)
  for i in "${!tags[@]}"; do
    tag=${tags[$i]}
    version=${tag#v}
    [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || continue
    if ! grep -qxF "$version" <<<"$existing"; then
      generated[$version]=$(generate_section "$tag" "$version" "$previous")
      added_versions+=("$version")
    fi
    previous=$tag
  done

  while IFS= read -r version; do
    [ -n "$version" ] || continue
    versions+=("$version")
  done < <({ section_versions "$source"; printf '%s\n' "${!generated[@]}"; } | sort -rVu)

  unreleased=$(extract_section "$source" Unreleased)
  [ -n "$unreleased" ] || die "$source has no '## [Unreleased]' section"

  blocks=("$header")
  if [ ${#generated[@]} -gt 0 ]; then
    # The backticks are Markdown, not a command substitution.
    # shellcheck disable=SC2016
    note='Sections that `make changelog` added come from commit subjects.'
    grep -qF "$note" <<<"$header" || blocks+=("$note")
  fi
  blocks+=("$unreleased")
  for version in "${versions[@]}"; do
    if [ -n "${generated[$version]:-}" ]; then
      blocks+=("${generated[$version]}")
    else
      blocks+=("$(extract_section "$source" "$version")")
    fi
  done

  join "${blocks[@]}" >"$destination"
}

# Move the Unreleased entries under a new version heading, dated today.
move_unreleased() { # file version
  local file=$1 version=$2 date start end head body tail
  date=$(date +%F)
  start=$(grep -n '^## \[Unreleased\]' "$file" | head -1 | cut -d: -f1)
  [ -n "$start" ] || die "$file has no '## [Unreleased]' section"
  end=$(awk -v start="$start" 'NR > start && /^## \[/ { print NR; exit }' "$file")
  [ -n "$end" ] || end=$(($(wc -l <"$file") + 1))

  head=$(sed -n "1,$((start - 1))p" "$file" | trim)
  body=$(sed -n "$((start + 1)),$((end - 1))p" "$file" | trim)
  tail=$(sed -n "${end},\$p" "$file" | trim)
  [ -n "$body" ] || body='- No user-visible changes.'

  join "$head" "## [Unreleased]" \
    "$(printf '## [%s] - %s\n\n%s' "$version" "$date" "$body")" \
    "$tail" >"$file.new"
  mv -- "$file.new" "$file"
}

cmd_changelog() {
  local destination
  tmpdir=$(mktemp -d)
  destination=$tmpdir/CHANGELOG.md
  backfill_to "$destination"
  if [ ${#added_versions[@]} -eq 0 ]; then
    printf '%s is up to date\n' "$changelog"
    return
  fi
  mv -- "$destination" "$changelog"
  local version
  for version in "${added_versions[@]}"; do
    printf 'added %s section for %s\n' "$changelog" "$version"
  done
}

cmd_release() {
  local dry=$1 current tag tagged bump next destination answer
  [ "$(git branch --show-current)" = main ] ||
    die "make release runs on main only (current branch: $(git branch --show-current))"
  [ -z "$(git status --porcelain)" ] ||
    die 'the working tree has uncommitted changes; commit or stash them first'
  current=$(read_version)
  if [ ! -t 0 ]; then
    die 'make release needs a terminal; run it interactively'
  fi

  tag=$(last_tag)
  if [ -n "$tag" ]; then
    tagged=${tag#v}
    if [ "$current" != "$tagged" ]; then
      if is_newer "$current" "$tagged"; then
        die "$version_file is $current but the last tag is $tag: a release commit landed and its workflow failed or never ran. Re-run that workflow. Do not edit $version_file or create a tag by hand."
      fi
      die "$version_file is $current but the last tag is $tag: a released version must never go back."
    fi
  fi

  bump=$(release_bump "$tag")
  next=$(next_version "$current" "$bump")

  tmpdir=$(mktemp -d)
  destination=$tmpdir/CHANGELOG.md
  backfill_to "$destination"
  move_unreleased "$destination" "$next"

  if [ "$dry" -eq 1 ]; then
    printf 'next version: %s (%s bump from %s)\n\n' "$next" "$bump" "$current"
    diff -u --label "$changelog (current)" --label "$changelog (next)" \
      "$changelog" "$destination" || true
    printf '\nwould commit:\n  subject: release: v%s\n  files: %s, %s\n' \
      "$next" "$version_file" "$changelog"
    return
  fi

  if [ "$bump" = major ]; then
    printf 'This is a major release: %s -> %s. Type yes to continue: ' "$current" "$next"
    read -r answer || answer=
    [ "$answer" = yes ] || die 'major release declined'
  fi

  mv -- "$destination" "$changelog"
  printf '%s\n' "$next" >"$version_file"
  git add -- "$version_file" "$changelog"
  git commit --quiet -m "release: v$next"
  printf 'created the release commit for v%s; push it with: git push\n' "$next"
}

case ${1:-} in
changelog)
  [ $# -eq 1 ] || die 'changelog takes no arguments'
  cmd_changelog
  ;;
release)
  shift
  dry=0
  for arg in "$@"; do
    case $arg in
    --dry-run) dry=1 ;;
    *) die "unknown option: $arg" ;;
    esac
  done
  cmd_release "$dry"
  ;;
*)
  usage
  exit 2
  ;;
esac

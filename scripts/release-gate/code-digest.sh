#!/usr/bin/env bash
# code-digest.sh — "are these still the same bytes?", as 64 hex characters.
#
# Why this exists
# ---------------
# A gate report is evidence about *one* tree: `git.rev` names the commit, and every row's
# verdict was about the bytes at that commit. The moment the tree moves, the report describes
# something that no longer exists — which is why `tag-push.sh` and the `pre-push` hook both
# refuse a report whose `git.rev` is not the commit being tagged, and why a full `--tier all`
# run has to be paid for again after a one-line edit.
#
# 2026-12-13: v0.7.4 was gated twice (31 min each) because the second commit only wrote the
# release notes. The 62 minutes bought no confidence about the code — the code had not moved.
# This script is what makes that claim checkable instead of arguable: one digest over the
# tracked tree, recorded in the report, so a later run can say "same bytes" or "not".
#
# What is in it — and what is deliberately *not*
# ---------------------------------------------
# Every tracked blob: `mode path blob-sha`, one line per file, sorted, hashed with sha256.
# Nothing is excluded, and the exclusion list is empty on purpose. The tempting version of
# this script skips the documents (`CHANGELOG.md`, `.github/release-notes/`, `doc/user/`) so
# that a docs-only commit can borrow the code rows' verdicts. That version is wrong here,
# and measurably so: those documents are *inputs* to code rows —
#   * `CHANGELOG.md` is read by `internal/db/user_doc_version_test.go` (s07) and by the
#     OpenAPI stamp (s25), so a changelog edit can turn a code row red;
#   * `.github/release-notes/<v>.md` is rendered by `scripts/release-drill.sh` (b02);
#   * `doc/user/**` is compared against the code by `permission_matrix_doc_test.go` and by
#     the alert-runbook guard (both s07).
# Excluding them would let a stale PASS outlive the document it was about — a hole, not a
# saving. ("Over-excluding is a hole; under-excluding only refuses a reuse.")
#
# So the digest answers exactly one question — *is this the same tree?* — and the question
# "which rows does a docs-only edit touch?" is answered where it belongs, by a declared
# table: `scripts/release-gate/row-deps.tsv`, read by `report-reuse.sh`.
#
# Untracked files are not in the digest: they are not in a commit either, and every row whose
# input may live in the working tree (the engineering docs under `doc/`) is declared `always`
# — never reused — rather than described by a digest that cannot see it.
#
# Usage
# -----
#   scripts/release-gate/code-digest.sh                 # key/value: code_digest + code_files
#   scripts/release-gate/code-digest.sh --digest        # the 64 hex characters only
#   scripts/release-gate/code-digest.sh --rev v0.7.4    # the digest of another commit
#   scripts/release-gate/code-digest.sh --selftest      # does it change when a document changes?
#
# Exit codes: 0 = printed a digest, 2 = there is no such revision (or no git).
set -uo pipefail

ROOT=$(cd -- "$(dirname -- "$0")/../.." 2>/dev/null && pwd)
cd "$ROOT" || exit 2

usage() {
  sed -n '3,60p' "$0" | sed 's/^# \{0,1\}//'
  exit "${1:-0}"
}
die() { echo "code-digest: $*" >&2; exit 2; }

REV="HEAD"
FMT="kv"
while [ $# -gt 0 ]; do
  case "$1" in
    --rev) REV="${2:-}"; shift 2 ;;
    --rev=*) REV="${1#*=}"; shift ;;
    --digest) FMT="digest"; shift ;;
    --selftest) FMT="selftest"; shift ;;
    -h|--help) usage 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
done

# digest_of <rev> prints two tab-separated fields: the 64-hex digest and the file count.
# The lines are built from `ls-tree -z`, so a path with a space, a quote or a CJK character
# reaches the hash byte for byte — no quoting rule to get wrong between here and sha256sum.
digest_lines() { # <rev>
  git ls-tree -r -z "$1" | while IFS= read -r -d '' rec; do
    meta="${rec%%$'\t'*}"
    path="${rec#*$'\t'}"
    mode="${meta%% *}"
    rest="${meta#* }"
    type="${rest%% *}"
    blob="${rest##* }"
    # A submodule (`type commit`) has no blob to hash; the gitlink's own sha is the bytes.
    [ "$type" = "commit" ] && blob="gitlink:$blob"
    printf '%s %s %s\n' "$mode" "$path" "$blob"
  done | LC_ALL=C sort
}

digest_of() { # <rev> -> "<64hex>\t<files>" on stdout, exit 2 if the revision is missing
  local rev="$1" hex n
  git rev-parse --verify --quiet "$rev^{tree}" >/dev/null 2>&1 \
    || die "no such revision: $rev"
  # shellcheck disable=SC2034  # n is read below, hex too — the shellcheck hook is not set up here
  hex=$(digest_lines "$rev" | sha256sum | cut -d' ' -f1)
  n=$(digest_lines "$rev" | wc -l | tr -d ' ')
  [ "${#hex}" = "64" ] || die "sha256sum did not produce a digest (got '$hex')"
  printf '%s\t%s\n' "$hex" "$n"
}

# ── selftest ─────────────────────────────────────────────────────────────
# What it defends: that the digest moves when *anything* tracked moves, including the
# documents someone would most like to exclude. A digest that ignored `CHANGELOG.md` would
# still look healthy in every other respect, so the cases below put one mutation on each
# tempting exclusion.
if [ "$FMT" = "selftest" ]; then
  say() { printf '  %s\n' "$*"; }
  echo "code-digest selftest: does the digest move when a document moves?"
  tmp="$(mktemp -d)" || die "mktemp failed"
  trap 'rm -rf "$tmp"' EXIT
  repo="$tmp/repo"
  mkdir -p "$repo/doc/user" "$repo/doc/develop" "$repo/.github/release-notes"
  git init -q "$repo" || die "git init failed"
  gitc() { git -C "$repo" -c user.name=gate -c user.email=gate@example.invalid -c commit.gpgsign=false "$@"; }
  # The fixtures are written with LF; without this the checkout-level `autocrlf` rewrites them
  # and every commit talks about line endings instead of the file that changed.
  gitc config core.autocrlf false
  gitc config core.safecrlf false
  # Hash the throwaway repository, not this one: `digest_of` reads the tree of `.`.
  cd "$repo" || die "cannot enter $repo"
  mk() { printf '%s\n' "$2" > "$repo/$1"; }
  mk main.go "package main"
  mk doc/user/manual.md "manual v1"
  mk doc/develop/313-plan.md "plan v1"
  mk CHANGELOG.md "## [0.1.0]"
  mk .github/release-notes/v0.1.0.md "notes v1"
  gitc add -A >/dev/null && gitc commit -qm first || die "commit failed"

  fails=0
  cases=0
  want() { # <what> <got> <expected>
    cases=$((cases + 1))
    if [ "$2" = "$3" ]; then say "ok   $1"; else say "FAIL $1: got '$2', expected '$3'"; fails=$((fails + 1)); fi
  }
  differs() { # <what> <before> <after>
    cases=$((cases + 1))
    if [ "$2" != "$3" ]; then say "ok   $1"; else say "FAIL $1: the digest did not move"; fails=$((fails + 1)); fi
  }

  base=$(digest_of HEAD)
  base_hex=${base%%$'\t'*}
  base_n=${base#*$'\t'}
  want "the digest is a sha256" "${#base_hex}" "64"
  want "every tracked blob is counted" "$base_n" "5"
  want "the same revision hashes the same" "$(digest_of HEAD)" "$base"

  # The control for the exclusions: one case per document someone would exclude.
  for f in CHANGELOG.md .github/release-notes/v0.1.0.md doc/user/manual.md doc/develop/313-plan.md main.go; do
    mk "$f" "changed on $(date +%s%N)"
    gitc add -A >/dev/null && gitc commit -qm "change $f" || die "commit failed"
    differs "a change to $f moves the digest" "$base_hex" "$(digest_of HEAD | cut -f1)"
    base=$(digest_of HEAD); base_hex=${base%%$'\t'*}
  done

  # An untracked file is not part of a commit and must not claim to be.
  printf 'stray\n' > "$repo/stray.txt"
  want "an untracked file changes nothing" "$(digest_of HEAD | cut -f1)" "$base_hex"

  # A missing revision is a usage error, not an empty digest ("no files changed" is what an
  # empty digest would be read as).
  if out=$(digest_of does-not-exist 2>&1); then
    say "FAIL a missing revision was accepted"; fails=$((fails + 1))
  else
    case "$out" in
      *"no such revision"*) say "ok   a missing revision is refused" ;;
      *) say "FAIL a missing revision was refused with '$out'"; fails=$((fails + 1)) ;;
    esac
  fi
  cases=$((cases + 1))

  echo
  if [ "$fails" = "0" ]; then
    echo "code-digest selftest: $cases expectations, all as expected"
    trap - EXIT; rm -rf "$tmp"
    exit 0
  fi
  echo "code-digest selftest: $fails of $cases FAILED"
  exit 1
fi

out=$(digest_of "$REV") || exit 2
hex="${out%%$'\t'*}"
n="${out#*$'\t'}"
if [ "$FMT" = "digest" ]; then
  printf '%s\n' "$hex"
else
  printf 'code_digest\t%s\n' "$hex"
  printf 'code_files\t%s\n' "$n"
fi

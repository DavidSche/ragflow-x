#!/usr/bin/env bash
# tag-provenance.sh — a release tag has to say what let it out.
#
# doc/403 §6, second half. `pre-push` is the only place a tag is stopped on this
# machine, and `git push --no-verify` walks around it: git has no switch to disable
# that flag, so "close the --no-verify road" cannot mean "make the flag fail". What
# can be done is make the road *visible afterwards*, and make the publishing side
# refuse to walk it:
#
#   * a tag created by `scripts/release/tag-push.sh` is **annotated** and carries the
#     report it was let out by:
#         Release-Gate: PASS
#         Release-Gate-Commit: <the commit the tag points at>
#   * this audit fails on any v* tag that is not in the baseline and does not carry
#     that block matching its own commit — so a `--no-verify` tag turns the next
#     `--tier static` run red, by name;
#   * `.github/workflows/release.yml` refuses to publish a tag without the block, so
#     the bypass does not reach a registry even when nobody runs the gate locally.
#
# The block cannot make a bad release good (a liar can type it). It makes the *honest*
# path the cheap one and leaves a durable, greppable trace of every tag that skipped
# it — which is more than `--no-verify` gave us before (nothing at all).
#
# Usage
#   bash scripts/release-gate/tag-provenance.sh            audit this repository's v* tags
#   bash scripts/release-gate/tag-provenance.sh --selftest audit, then prove the audit reds
#   --baseline FILE   which tags are exempt (default scripts/release-gate/tag-provenance.baseline)
set -uo pipefail

REPO=$(cd -- "$(dirname -- "$0")/../.." && pwd)
BASELINE="$REPO/scripts/release-gate/tag-provenance.baseline"
SELFTEST=0

while [ $# -gt 0 ]; do
  case "$1" in
    --selftest) SELFTEST=1; shift ;;
    --baseline) BASELINE=${2:?--baseline needs a file}; shift 2 ;;
    -h|--help) sed -n '2,30p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "tag-provenance: unknown argument: $1" >&2; exit 2 ;;
  esac
done

say() { printf '%s\n' "$*" >&2; }

# audit <repo> <baseline>: prints one line per tag and returns 1 if any non-baselined
# tag is lightweight or carries no matching provenance block.
audit() { # audit <git-dir-repo> <baseline-file>
  local repo=$1 baseline=$2 failed=0 audited=0 exempt=0 tag type body commit
  while read -r tag; do
    [ -n "$tag" ] || continue
    if [ -f "$baseline" ] && awk '{print $1}' "$baseline" | grep -qx -- "$tag"; then
      exempt=$((exempt + 1))
      continue
    fi
    audited=$((audited + 1))
    type=$(git -C "$repo" cat-file -t "refs/tags/$tag" 2>/dev/null || echo missing)
    if [ "$type" != "tag" ]; then
      say "FAIL  $tag: $type, not an annotated tag — a lightweight tag cannot carry its report"
      failed=$((failed + 1))
      continue
    fi
    commit=$(git -C "$repo" rev-parse -q --verify "refs/tags/$tag^{commit}" 2>/dev/null || echo "")
    body=$(git -C "$repo" cat-file -p "refs/tags/$tag" 2>/dev/null || echo "")
    if ! printf '%s\n' "$body" | grep -qx 'Release-Gate: PASS'; then
      say "FAIL  $tag: message does not say 'Release-Gate: PASS' — tag-push.sh writes this block; a --no-verify tag does not"
      failed=$((failed + 1))
      continue
    fi
    if [ -z "$commit" ] || ! printf '%s\n' "$body" | grep -qx "Release-Gate-Commit: $commit"; then
      say "FAIL  $tag: provenance names $(printf '%s\n' "$body" | sed -n 's/^Release-Gate-Commit: //p' | head -1)${commit:+ but the tag points at $commit}"
      failed=$((failed + 1))
      continue
    fi
    say "ok    $tag: annotated, Release-Gate: PASS, commit ${commit:0:12}"
  done < <(git -C "$repo" for-each-ref --format='%(refname:short)' 'refs/tags/v*' | sort -V)
  say "audited $audited tag(s), baselined $exempt"
  return "$failed"
}

say "-- audit $REPO (baseline: ${BASELINE#$REPO/})"
audit "$REPO" "$BASELINE"
RC=$?

if [ "$SELFTEST" = "1" ]; then
  say ""
  say "-- selftest: the audit must red on a lightweight tag, a tag without the block,"
  say "   and a block that names a different commit — and pass the control"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  git -C "$tmp" init -q .
  git -C "$tmp" -c user.email=t@example.com -c user.name=t commit -q --allow-empty -m "one"
  head=$(git -C "$tmp" rev-parse HEAD)
  git -C "$tmp" -c user.email=t@example.com -c user.name=t tag -a v9.0.0 -m "no block here"
  git -C "$tmp" tag v9.0.1
  git -C "$tmp" -c user.email=t@example.com -c user.name=t tag -a v9.0.2 \
    -m "Release-Gate: PASS" -m "Release-Gate-Commit: 0000000000000000000000000000000000000000"
  git -C "$tmp" -c user.email=t@example.com -c user.name=t tag -a v9.0.3 \
    -m "Release-Gate: PASS" -m "Release-Gate-Commit: $head"
  : > "$tmp/baseline"
  st=0
  # the red run is the control, so its exit status is expected to be non-zero
  out=$(audit "$tmp" "$tmp/baseline" 2>&1) || true
  for want in "v9.0.0: message does not say" "v9.0.1: commit, not an annotated tag" "v9.0.2: provenance names 0000"; do
    if printf '%s' "$out" | grep -qF "$want"; then say "ok    refused $want"; else say "BAD   did not refuse: $want"; st=1; fi
  done
  if printf '%s' "$out" | grep -q "ok    v9.0.3: annotated"; then say "ok    control tag accepted"; else say "BAD   control tag v9.0.3 was refused"; st=1; fi
  # the exemption is by name, not by content: baselining the three bad ones and leaving
  # the good one audited has to end green, or the baseline would be able to hide a failure
  printf 'v9.0.0  planted\nv9.0.1  planted\nv9.0.2  planted\n' > "$tmp/baseline"
  out2=$(audit "$tmp" "$tmp/baseline" 2>&1) || st=1
  if printf '%s' "$out2" | grep -q "audited 1 tag(s), baselined 3"; then say "ok    baseline exempts by name (audited 1, baselined 3)"; else say "BAD   baseline accounting: $out2"; st=1; fi
  if printf '%s' "$out2" | grep -q "ok    v9.0.3"; then say "ok    audited tag still checked after exempting others"; else say "BAD   exempting others skipped the audited tag"; st=1; fi
  RC=$st
fi

if [ "$RC" != "0" ]; then
  say "TAG PROVENANCE: FAIL"
  exit 1
fi
say "TAG PROVENANCE: PASS"

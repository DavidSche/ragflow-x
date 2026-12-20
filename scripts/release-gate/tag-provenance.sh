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
#   --baseline FILE   which tags are exempt from the *block* rule (default
#                     scripts/release-gate/tag-provenance.baseline)
#   --evidence-baseline FILE
#                     which tags are exempt from the *report* rule (default
#                     scripts/release-gate/tag-evidence.baseline)
set -uo pipefail

HERE=$(cd -- "$(dirname -- "$0")" && pwd)
REPO=$(cd -- "$HERE/../.." && pwd)
BASELINE="$REPO/scripts/release-gate/tag-provenance.baseline"
EVIDENCE_BASELINE="$REPO/scripts/release-gate/tag-evidence.baseline"
SELFTEST=0

while [ $# -gt 0 ]; do
  case "$1" in
    --selftest) SELFTEST=1; shift ;;
    --baseline) BASELINE=${2:?--baseline needs a file}; shift 2 ;;
    --evidence-baseline) EVIDENCE_BASELINE=${2:?--evidence-baseline needs a file}; shift 2 ;;
    -h|--help) sed -n '2,30p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "tag-provenance: unknown argument: $1" >&2; exit 2 ;;
  esac
done

say() { printf '%s\n' "$*" >&2; }

# listed_in <baseline-file> <tag>: is this tag exempt by name (the reason is the file's own)?
listed_in() {
  [ -f "$1" ] && awk '{print $1}' "$1" 2>/dev/null | grep -qx -- "$2"
}

# audit <repo> <provenance-baseline> <evidence-baseline>: prints one line per tag and
# returns 1 if any non-baselined tag fails.
#
# Two questions, one walk. The block is what the tag *says*; the note is the report it was
# let out by (`scripts/release/tag-push.sh` writes it, `tag-evidence.sh` judges it). The
# report half runs only when a `refs/notes/release-gate` exists here — a fresh clone, a CI
# runner and any machine that never fetched notes cannot answer it, and a local audit that
# went red on that fact would be reporting about its own environment rather than about a
# tag. Release's preflight is the hard gate for the report; this audit is the sweep that
# notices a tag somebody made by hand.
audit() { # audit <git-dir-repo> <provenance-baseline> <evidence-baseline>
  local repo=$1 baseline=$2 ebaseline=$3 failed=0 audited=0 exempt_prov=0 exempt_ev=0
  local tag type body commit evidence=0 suffix why
  if git -C "$repo" rev-parse -q --verify "refs/notes/release-gate" >/dev/null 2>&1; then
    evidence=1
  fi
  while read -r tag; do
    [ -n "$tag" ] || continue
    if listed_in "$baseline" "$tag"; then
      exempt_prov=$((exempt_prov + 1))
      continue
    fi
    if listed_in "$ebaseline" "$tag"; then
      exempt_ev=$((exempt_ev + 1))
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
    suffix=""
    if [ "$evidence" = "1" ]; then
      # No baseline is passed to the per-tag check: a tag that reached this line is not
      # exempt, so it has to answer on its own report. Freshness (72h) is a publication-
      # time rule enforced by tag-push.sh/pre-push/preflight on the tag being pushed;
      # re-auditing an already-published tag must not turn it red just because the
      # calendar moved. Everything else (tier, releasable, clean tree, commit, version,
      # required rows) is still checked by report-verify.sh.
      if ! why=$(bash "$HERE/tag-evidence.sh" "$tag" --repo "$repo" --baseline /nonexistent --max-age-hours 999999 2>&1); then
        say "FAIL  $tag: carries the block, but its report does not verify — ${why#NO: }"
        failed=$((failed + 1))
        continue
      fi
      suffix=", report verified"
    fi
    say "ok    $tag: annotated, Release-Gate: PASS, commit ${commit:0:12}${suffix}"
  done < <(git -C "$repo" for-each-ref --format='%(refname:short)' 'refs/tags/v*' | sort -V)
  say "audited $audited tag(s), baselined $exempt_prov (provenance) + $exempt_ev (evidence)"
  if [ "$evidence" = "0" ]; then
    say "note  no refs/notes/release-gate in $repo: the report half did not run here (Release's preflight judges that)"
  fi
  return "$failed"
}

say "-- audit $REPO (baselines: ${BASELINE#$REPO/}, ${EVIDENCE_BASELINE#$REPO/})"
audit "$REPO" "$BASELINE" "$EVIDENCE_BASELINE"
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
  : > "$tmp/ebaseline"
  py=""
  for cand in python3 python py; do
    p=$(command -v "$cand" 2>/dev/null) || continue
    if "$p" -c 'import sys' >/dev/null 2>&1; then py="$p"; break; fi
  done
  [ -n "$py" ] || { say "SELFTEST FAIL: python is required"; exit 1; }
  st=0
  # the red run is the control, so its exit status is expected to be non-zero
  out=$(audit "$tmp" "$tmp/baseline" "$tmp/ebaseline" 2>&1) || true
  for want in "v9.0.0: message does not say" "v9.0.1: commit, not an annotated tag" "v9.0.2: provenance names 0000"; do
    if printf '%s' "$out" | grep -qF "$want"; then say "ok    refused $want"; else say "BAD   did not refuse: $want"; st=1; fi
  done
  if printf '%s' "$out" | grep -q "ok    v9.0.3: annotated"; then say "ok    control tag accepted"; else say "BAD   control tag v9.0.3 was refused"; st=1; fi
  if printf '%s' "$out" | grep -q "audited 4 tag(s), baselined 0 (provenance) + 0 (evidence)"; then say "ok    audit accounting without baselines"; else say "BAD   accounting: $out"; st=1; fi
  # no notes ref here, so the report half must stand down rather than red the audit: a
  # machine that never fetched notes cannot judge a tag by a report it does not have.
  if printf '%s' "$out" | grep -q "no refs/notes/release-gate in"; then say "ok    report half stood down without a notes ref"; else say "BAD   the missing notes ref was not reported"; st=1; fi
  # the exemption is by name, not by content: baselining the three bad ones and leaving
  # the good one audited has to end green, or the baseline would be able to hide a failure
  printf 'v9.0.0  planted\nv9.0.1  planted\nv9.0.2  planted\n' > "$tmp/baseline"
  out2=$(audit "$tmp" "$tmp/baseline" "$tmp/ebaseline" 2>&1) || st=1
  if printf '%s' "$out2" | grep -q "audited 1 tag(s), baselined 3 (provenance) + 0 (evidence)"; then say "ok    baseline exempts by name (audited 1, baselined 3)"; else say "BAD   baseline accounting: $out2"; st=1; fi
  if printf '%s' "$out2" | grep -q "ok    v9.0.3"; then say "ok    audited tag still checked after exempting others"; else say "BAD   exempting others skipped the audited tag"; st=1; fi

  # ── the report half: a notes ref is present, so the block is no longer enough ──
  bundle="$tmp/bundle.json"
  : > "$bundle"
  "$py" "$HERE/evidence_fixture.py" --out "$tmp/exempt.json" --version v9.0.2 --rev "$head" >/dev/null
  "$py" "$HERE/evidence_bundle.py" put --file "$bundle" --tag v9.0.2 --report "$tmp/exempt.json" >/dev/null \
    || { say "SELFTEST FAIL: could not write the bundle"; exit 1; }
  # A note is a commit on the notes ref, so it needs a committer identity: on the runner
  # there is none, `git notes add` answers `empty ident name (for <runner@…>) not allowed`,
  # and the two cases below would judge a repository that never got its notes ref
  # (2026-12-14: both went BAD on CI while every workstation was green).
  git -C "$tmp" -c user.email=t@example.com -c user.name=t notes --ref=release-gate add -f -F "$bundle" "$head" >/dev/null 2>&1
  out3=$(audit "$tmp" "$tmp/baseline" "$tmp/ebaseline" 2>&1) || true
  if printf '%s' "$out3" | grep -qF "v9.0.3: carries the block, but its report does not verify"; then
    say "ok    refused a block with no report behind it"
  else
    say "BAD   a block with no report behind it was accepted: $out3"; st=1
  fi
  # ...and with its own report the same tag passes, so the refusal above is about the
  # report and not about the tag being in some other wrong state.
  "$py" "$HERE/evidence_fixture.py" --out "$tmp/good.json" --version v9.0.3 --rev "$head" >/dev/null
  "$py" "$HERE/evidence_bundle.py" put --file "$bundle" --tag v9.0.3 --report "$tmp/good.json" >/dev/null \
    || { say "SELFTEST FAIL: could not write the bundle"; exit 1; }
  # A note is a commit on the notes ref, so it needs a committer identity: on the runner
  # there is none, `git notes add` answers `empty ident name (for <runner@…>) not allowed`,
  # and the two cases below would judge a repository that never got its notes ref
  # (2026-12-14: both went BAD on CI while every workstation was green).
  git -C "$tmp" -c user.email=t@example.com -c user.name=t notes --ref=release-gate add -f -F "$bundle" "$head" >/dev/null 2>&1
  out4=$(audit "$tmp" "$tmp/baseline" "$tmp/ebaseline" 2>&1) && st=$st || st=1
  if printf '%s' "$out4" | grep -q "ok    v9.0.3: annotated, Release-Gate: PASS, commit .*, report verified"; then
    say "ok    accepted a block with a verifying report"
  else
    say "BAD   a verifying report was not recognised: $out4"; st=1
  fi
  [ "$st" = "0" ] || RC=$st
fi

if [ "$RC" != "0" ]; then
  say "TAG PROVENANCE: FAIL"
  exit 1
fi
say "TAG PROVENANCE: PASS"

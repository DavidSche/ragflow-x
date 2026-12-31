#!/usr/bin/env bash
# tag-evidence.sh — "this tag may be published", as an exit code, on any machine.
#
# doc/403 §6/§7.4 and doc/operations/release-operation-manual.md §2.2. The only hard
# requirement for a release is one PASS report from `--tier all --version <tag>` with
# `releasable: true`. Until this script existed, only the workstation that ran the gate
# could check that requirement: the tag carried two lines of *claim*
#        Release-Gate: PASS
#        Release-Gate-Commit: <commit>
# and a claim is typed by hand. Release's `preflight` read exactly those two lines, so a
# hand-typed tag — or a `workflow_dispatch` run, which skipped the check entirely — could
# publish a build on the strength of a static-tier report that was never releasable.
#
# The evidence is the report itself: `scripts/release/tag-push.sh` writes it to
# `refs/notes/release-gate`, keyed by the commit the tag points at, and pushes that ref in
# the same `git push` as the tag. This script reads it back and hands it to
# `report-verify.sh`, which already refuses the shapes that only look like a certificate
# (wrong tier, not releasable, dirty tree, another commit, stale, trimmed run).
#
# Usage
#   bash scripts/release-gate/tag-evidence.sh <tag> [--baseline FILE]... [--notes-ref REF] [--repo DIR]
#                                              [--max-age-hours N] [--min-checks N]
#   bash scripts/release-gate/tag-evidence.sh --selftest
#
# Exit: 0 the tag carries evidence that may publish (one `ok:` line, which is what
#       Release's run summary quotes); 1 refused (one `NO:` line); 2 usage.
set -uo pipefail

HERE=$(cd -- "$(dirname -- "$0")" && pwd)
REPO=$(cd -- "$HERE/../.." && pwd)
NOTES=release-gate
PY=""
for cand in python3 python py; do
  p=$(command -v "$cand" 2>/dev/null) || continue
  if "$p" -c 'import sys' >/dev/null 2>&1; then PY="$p"; break; fi
done
MAX_AGE=72
# The row floor used to be the literal 60. On 2026-12-15 the ten doc-reading rows moved
# into the opt-in `docs` tier, `--tier all` became 56 rows, and from then on every single
# tag died here -- at the very last step, after the gate had passed, with "fewer than the
# 60 this release needs -- a trimmed run". A number that describes the gate belongs to the
# gate: it is read from `--list` at check time, so adding or retiring a row cannot leave a
# stale certificate rule behind. `l00.deploy` is subtracted because that row exists only
# when RGX_GATE_DEPLOY_CMD is set, which a deploy-then-verify wrapper sets and a plain
# verify run does not.
MIN_CHECKS=""
BASELINES=()
SELFTEST=0
TARGET=""
TAG=""

usage() { sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }

# gate_floor: how many rows `--tier all` declares, minus the conditional deploy row.
gate_floor() {
  local script="$REPO/scripts/release-gate.sh" n
  [ -f "$script" ] || { echo 0; return; }
  n=$(bash "$script" --list=tsv 2>/dev/null         | awk -F'	' '$1=="static"||$1=="build"||$1=="live"{c++} END{print c+0}')
  case "$n" in ''|*[!0-9]*) echo 0; return ;; esac
  [ "$n" -gt 1 ] && n=$((n - 1))
  echo "$n"
}

while [ $# -gt 0 ]; do
  case "$1" in
    --selftest) SELFTEST=1; shift ;;
    --baseline) [ $# -ge 2 ] || usage; BASELINES+=("$2"); shift 2 ;;
    --repo) [ $# -ge 2 ] || usage; TARGET=$2; shift 2 ;;
    --notes-ref) [ $# -ge 2 ] || usage; NOTES=$2; shift 2 ;;
    --max-age-hours) [ $# -ge 2 ] || usage; MAX_AGE=$2; shift 2 ;;
    --min-checks) [ $# -ge 2 ] || usage; MIN_CHECKS=$2; shift 2 ;;
    -h|--help) usage ;;
    -*) echo "tag-evidence: unknown option $1" >&2; exit 2 ;;
    *) TAG=$1; shift ;;
  esac
done

[ -n "$MIN_CHECKS" ] || MIN_CHECKS=$(gate_floor)

# ── the verdict, shared by the real run and the selftest ─────────────────
# evidence <repo> <tag> [baseline-file...] → 0 publishes, 1 refuses; one line, always.
evidence() {
  local repo=$1 tag=$2
  shift 2
  local base type commit body note out rc
  # A baselined tag is a *written* decision about a tag that predates the rule, not a gap:
  # every line in those files says why it is there.
  for base in "$@"; do
    if [ -n "$base" ] && [ -f "$base" ] && awk -v want="$tag" '$1 == want { found = 1 } END { exit !found }' "$base" 2>/dev/null; then
      printf 'ok: %s is named in %s — exempt from the evidence rule\n' "$tag" "$(basename "$base")"
      return 0
    fi
  done

  case "$tag" in
    v[0-9]*) ;;
    *) printf 'NO: %r is not a release tag (v<version>)\n' "$tag"; return 1 ;;
  esac

  type=$(git -C "$repo" cat-file -t "refs/tags/$tag" 2>/dev/null || echo missing)
  case "$type" in
    missing)
      printf 'NO: there is no refs/tags/%s in %s — a release names the tag it rebuilds, and the evidence lives on that tag\n' \
        "$tag" "$repo"; return 1 ;;
    tag) ;;
    *)
      printf 'NO: refs/tags/%s is a %s tag; a lightweight tag cannot carry the provenance block, let alone the report\n' \
        "$tag" "$type"; return 1 ;;
  esac

  commit=$(git -C "$repo" rev-parse -q --verify "refs/tags/$tag^{commit}" 2>/dev/null || echo "")
  [ -n "$commit" ] || { printf 'NO: refs/tags/%s does not peel to a commit\n' "$tag"; return 1; }

  body=$(git -C "$repo" cat-file -p "refs/tags/$tag" 2>/dev/null || echo "")
  if ! grep -qx 'Release-Gate: PASS' <<< "$body"; then
    printf 'NO: %s does not say "Release-Gate: PASS" — tag-push.sh writes that block; a hand-typed tag does not\n' "$tag"
    return 1
  fi
  if ! grep -qx "Release-Gate-Commit: $commit" <<< "$body"; then
    printf 'NO: %s names %s but points at %s — the block has to describe its own commit\n' \
      "$tag" "$(printf '%s\n' "$body" | sed -n 's/^Release-Gate-Commit: //p' | sed -n '1p')" "${commit:0:12}"
    return 1
  fi

  if ! git -C "$repo" rev-parse -q --verify "refs/notes/$NOTES" >/dev/null 2>&1; then
    printf 'NO: refs/notes/%s is not here, so the report this tag claims cannot be read — push it with `git push origin refs/notes/%s` (tag-push.sh does that in the same push as the tag)\n' \
      "$NOTES" "$NOTES"
    return 1
  fi

  note=$(mktemp "${TMPDIR:-/tmp}/tag-evidence-XXXXXX.note")
  report=$(mktemp "${TMPDIR:-/tmp}/tag-evidence-XXXXXX.json")
  if ! git -C "$repo" notes --ref="$NOTES" show "$commit" >"$note" 2>/dev/null; then
    rm -f "$note" "$report"
    printf 'NO: refs/notes/%s carries nothing for %s — the block claims a gate run this repository has no report for
'       "$NOTES" "${commit:0:12}"
    return 1
  fi
  # The note is a bundle keyed by tag (evidence_bundle.py): two tags can sit on one commit
  # and a note holds one blob, so "the report" would be overwritten by the second tag.
  if ! out=$("$PY" "$HERE/evidence_bundle.py" get --file "$note" --tag "$tag" --out "$report"); then
    rm -f "$note" "$report"
    printf '%s
' "$out"
    return 1
  fi
  out=$(bash "$HERE/report-verify.sh" "$report" --expect-rev "$commit" --expect-tier all           --expect-version "$tag" --require-releasable --require-clean           --min-checks "$MIN_CHECKS" --max-age-hours "$MAX_AGE")
  rc=$?
  rm -f "$note" "$report"
  if [ "$rc" -ne 0 ]; then
    printf 'NO: %s carries a note, but it is not a release certificate: %s\n' "$tag" "${out#NO: }"
    return 1
  fi
  printf 'ok: %s → %s (note at %s)\n' "$tag" "${out#ok: }" "${commit:0:12}"
  return 0
}

# ── selftest: can this check refuse? ─────────────────────────────────────
if [ "$SELFTEST" = "1" ]; then
  PASS=0
  FAIL=0
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/tag-evidence-selftest-XXXXXX")
  trap 'rm -rf "$tmp"' EXIT

  py=""
  for cand in python3 python py; do
    p=$(command -v "$cand" 2>/dev/null) || continue
    if "$p" -c 'import sys' >/dev/null 2>&1; then py="$p"; break; fi
  done
  [ -n "$py" ] || { echo "SELFTEST FAIL: python is required"; exit 1; }

  # mkreport <path> <tier> <releasable> <rev> <version> [rows] — the shared fixture
  # generator, so this selftest cannot drift away from the report the gate really writes.
  # The fixture only has to clear the floor above it; deriving its size from the same
  # place means a gate that grows cannot turn this selftest red for the wrong reason.
  ROWS_DEFAULT=$((MIN_CHECKS + 5))
  mkreport() {
    "$PY" "$HERE/evidence_fixture.py" --out "$1" --tier "$2" --releasable "$3"       --rev "$4" --version "$5" --rows "${6:-$ROWS_DEFAULT}"
  }

  gitc() { git -C "$1" -c user.email=t@example.com -c user.name=t "${@:2}"; }

  note_put() { # note_put <repo> <commit> <tag> <report.json> — the writer tag-push.sh uses
    local repo=$1 commit=$2 tag=$3 report=$4 bundle
    bundle="$tmp/bundle-$commit.json"
    : >>"$bundle"
    "$PY" "$HERE/evidence_bundle.py" put --file "$bundle" --tag "$tag" --report "$report" >/dev/null       || { echo "SELFTEST FAIL: the bundle writer refused $tag"; exit 1; }
    # Through `gitc`, because a note is a *commit* on the notes ref: without an identity the
    # runner answers `empty ident name (for <runner@…>) not allowed`, the ref is never
    # created, and seven refusals below get "no notes ref here" instead of the sentence they
    # are testing (2026-12-14: 7 of 13 cases failed on CI while every workstation was green).
    gitc "$repo" notes --ref=release-gate add -f -F "$bundle" "$commit" >/dev/null 2>&1
  }

  tags() { # tags <repo> <tag> <commit> [<block-commit>|none]
    local repo=$1 tag=$2 commit=$3 block=${4:-$3}
    if [ "$block" = "none" ]; then
      gitc "$repo" tag -a "$tag" "$commit" -m "no block here"
    else
      gitc "$repo" tag -a "$tag" "$commit" -m "Release $tag" -m "Release-Gate: PASS"         -m "Release-Gate-Commit: $block"
    fi
  }

  # repo one holds one note per commit, because a note is keyed by the commit: the three
  # wrong-note cases therefore need three commits, and the tag is the thing under test.
  one="$tmp/one"
  mkdir -p "$one"
  gitc "$one" init -q .
  gitc "$one" commit -q --allow-empty -m "A"
  a=$(git -C "$one" rev-parse HEAD)
  other=0123456789abcdef0123456789abcdef01234567
  mkreport "$tmp/good.json" all true "$a" v9.0.9
  note_put "$one" "$a" v9.0.9 "$tmp/good.json"

  tags "$one" v9.0.9 "$a"              # the control: block + the report that let it out
  gitc "$one" tag v9.0.0 "$a"         # lightweight
  tags "$one" v9.0.1 "$a" none         # no block
  tags "$one" v9.0.2 "$a" "$other"     # block names another commit
  gitc "$one" commit -q --allow-empty -m "D"
  tags "$one" v9.0.3 "$(git -C "$one" rev-parse HEAD)"  # block ok, no note for this commit

  gitc "$one" commit -q --allow-empty -m "B"
  b=$(git -C "$one" rev-parse HEAD)
  mkreport "$tmp/static.json" static false "$b" v9.0.4
  note_put "$one" "$b" v9.0.4 "$tmp/static.json"
  tags "$one" v9.0.4 "$b"              # the note is a static-tier, not-releasable report

  gitc "$one" commit -q --allow-empty -m "C"
  c=$(git -C "$one" rev-parse HEAD)
  mkreport "$tmp/other.json" all true "$other" v9.0.5
  note_put "$one" "$c" v9.0.5 "$tmp/other.json"
  tags "$one" v9.0.5 "$c"              # the note is about a different tree

  # Two tags on one commit (doc/304 E188): the bundle holds both, and the second `put`
  # must not evict the first — that is the whole reason the note is keyed by tag.
  gitc "$one" commit -q --allow-empty -m "E"
  e=$(git -C "$one" rev-parse HEAD)
  mkreport "$tmp/six.json" all true "$e" v9.0.6
  mkreport "$tmp/seven.json" all true "$e" v9.0.7
  note_put "$one" "$e" v9.0.6 "$tmp/six.json"
  note_put "$one" "$e" v9.0.7 "$tmp/seven.json"
  tags "$one" v9.0.6 "$e"
  tags "$one" v9.0.7 "$e"
  tags "$one" v9.0.8 "$a"              # A's note speaks for v9.0.9 and nothing else

  # repo two: a block that is entirely honest, and no notes ref at all — the shape a
  # hand-typed tag, or a `git push --no-verify`, leaves behind.
  two="$tmp/two"
  mkdir -p "$two"
  gitc "$two" init -q .
  gitc "$two" commit -q --allow-empty -m "one"
  tags "$two" v9.1.0 "$(git -C "$two" rev-parse HEAD)"

  expect() { # expect <0|1> <sentence fragment> <repo> <tag> [baseline...]
    local want=$1 needle=$2 repo=$3 tag=$4 out rc got=0
    shift 4
    out=$(evidence "$repo" "$tag" "$@" 2>&1)
    rc=$?
    [ "$rc" -ne 0 ] && got=1
    case "$out" in
      *"$needle"*) ;;
      *) FAIL=$((FAIL + 1)); printf 'FAIL  %-42s (exit %s but no "%s")\n' "$tag" "$rc" "$needle"
         printf '%s\n' "$out" | sed 's/^/      /'; return ;;
    esac
    if [ "$got" = "$want" ]; then
      PASS=$((PASS + 1)); printf 'PASS  %-42s (exit %s)\n' "$tag" "$rc"
    else
      FAIL=$((FAIL + 1)); printf 'FAIL  %-42s (exit %s, wanted %s)\n' "$tag" "$rc" "$want"
      printf '%s\n' "$out" | sed 's/^/      /'
    fi
  }

  absent="$tmp/absent.baseline"
  expect 0 "PASS all" "$one" v9.0.9 "$absent"
  expect 1 "lightweight tag" "$one" v9.0.0 "$absent"
  expect 1 "does not say \"Release-Gate: PASS\"" "$one" v9.0.1 "$absent"
  expect 1 "has to describe its own commit" "$one" v9.0.2 "$absent"
  expect 1 "carries nothing for" "$one" v9.0.3 "$absent"
  expect 1 "not a release certificate" "$one" v9.0.4 "$absent"
  expect 1 "not a release certificate" "$one" v9.0.5 "$absent"
  expect 0 "ok: v9.0.6 →" "$one" v9.0.6 "$absent"
  expect 0 "ok: v9.0.7 →" "$one" v9.0.7 "$absent"
  expect 1 "carries no evidence for v9.0.8" "$one" v9.0.8 "$absent"
  expect 1 "refs/notes/release-gate is not here" "$two" v9.1.0 "$absent"
  expect 1 "there is no refs/tags/v9.2.0" "$one" v9.2.0 "$absent"
  # A trimmed run: an honest-looking block on an honest-looking note that carries 3 rows
  # where the tier declares 50-odd. This is the case that would have caught the stale
  # literal 60 (2026-12-16): the rule has to be *a number read from the gate*, and a report
  # short of it must be refused, not re-measured against a constant someone forgot.
  mkreport "$tmp/trimmed.json" all true "$a" v9.3.0 3
  note_put "$one" "$a" v9.3.0 "$tmp/trimmed.json"
  tags "$one" v9.3.0 "$a"
  # The exemption is by name and is printed as such: a baselined tag needs no evidence,
  # and it never reads as "the evidence was fine".
  printf 'v9.0.0  planted: released before the rule\n' > "$tmp/planted.baseline"
  expect 0 "exempt from the evidence rule" "$one" v9.0.0 "$tmp/planted.baseline"
  expect 1 "fewer than" "$one" v9.3.0 "$absent"

  printf '\n'
  if [ "$FAIL" -eq 0 ]; then
    echo "SELFTEST OK: 4 controls + $((PASS - 4)) refusals ($PASS case(s) as expected)"
    exit 0
  fi
  echo "SELFTEST FAIL: $FAIL of $((PASS + FAIL)) case(s)"
  exit 1
fi

if [ -z "$TAG" ]; then
  usage
fi
if [ "${#BASELINES[@]}" -eq 0 ]; then
  BASELINES=("$HERE/tag-provenance.baseline" "$HERE/tag-evidence.baseline")
fi
evidence "${TARGET:-$REPO}" "$TAG" ${BASELINES[@]+"${BASELINES[@]}"}

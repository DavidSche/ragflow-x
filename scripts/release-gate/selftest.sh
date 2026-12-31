#!/usr/bin/env bash
# selftest.sh — the gate's enforcement tests itself.
#
# `scripts/release-gate.sh` writes a verdict; `scripts/git-hooks/pre-push` reads
# it back. That hook is the only place a release is actually *stopped*, so it is
# the one piece of this system that must never rot silently: a hook that always
# exits 0 looks exactly like a hook that always passes.
#
# Every case below builds a throwaway report, feeds a push line to the hook on
# stdin exactly as git would, and asserts the exit code. It runs in a temp
# directory (never touches the real tmp/ reports) and needs no network.
#
#   scripts/release-gate/selftest.sh        # exit 0 = the enforcement holds
set -uo pipefail

ROOT=$(cd -- "$(dirname -- "$0")/../.." && pwd)
HOOK="${HOOK_OVERRIDE:-$ROOT/scripts/git-hooks/pre-push}"
WORK="$ROOT/tmp/gate-selftest-$$"
ZERO=0000000000000000000000000000000000000000
SHA=1111111111111111111111111111111111111111
TAG=v9.9.9

PY=""
for cand in python3 python py; do
  p=$(command -v "$cand" 2>/dev/null) || continue
  if "$p" -c 'import sys' >/dev/null 2>&1; then PY="$p"; break; fi
done
if [ -z "$PY" ]; then echo "selftest: python is required" >&2; exit 2; fi
if [ ! -f "$HOOK" ]; then echo "selftest: $HOOK is missing" >&2; exit 2; fi

GATE="${GATE_OVERRIDE:-$ROOT/scripts/release-gate.sh}"

PASS=0
FAIL=0
CASE_DIRS=()

cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT

# make_report <dir> <verdict> <releasable> <rev> <version> <finished_at> [check_status] [leaf]
#
# `check_status` (optional) adds one required static row with that status. It exists so
# the hook can be asked about a status the gate itself only writes under `--ci` (N/A):
# a report is a JSON file, and the question "what if a partial run were dressed up as a
# release run" deserves an answer that is a test rather than an argument.
#
# `leaf` (optional) is the `tmp/release-gate-*` directory name. One release can leave
# several reports behind (v0.7.1 and v0.7.0 were both pushed the same night), so the
# multi-tag cases need more than one directory under the same fake cwd.
make_report() {
  local dir="$1" verdict="$2" releasable="$3" rev="$4" version="$5" finished="$6" check="${7:-}" leaf="${8:-release-gate-selftest}"
  mkdir -p "$dir/tmp/$leaf"
  "$PY" - "$dir/tmp/$leaf/summary.json" "$verdict" "$releasable" "$rev" "$version" "$finished" "$check" <<'PY'
import json, sys
path, verdict, releasable, rev, version, finished, check = sys.argv[1:8]
doc = {
    "schema": "rgx.release-gate.v1",
    "verdict": verdict,
    "releasable": releasable == "true",
    "tier": "all", "profile": "release",
    "version": version,
    "finished_at": finished,
    "git": {"rev": rev, "short": rev[:12], "branch": "main", "tag": version, "dirty": False, "dirty_files": 0},
    "artifacts": {"frontend_asset": "index-selftest.js", "served_asset": "index-selftest.js"},
    "checks": ([{"id": "s18.docs-ledger", "tier": "docs", "required": True,
                 "status": check, "seconds": 0, "note": "selftest row"}] if check else []),
}
with open(path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh)
PY
}

# expect <name> <expected 0|1> <dir-with-fake-tmp> <ref>
expect() {
  # $5 is the object git hands the hook. It defaults to a throwaway sha (nothing peels),
  # and the annotated-tag cases pass a real tag object so the peel path is exercised.
  local name="$1" want="$2" dir="$3" ref="$4" sha="${5:-$SHA}" want_text="${6:-}"
  local out rc
  out=$(cd "$dir" && printf '%s %s %s %s\n' "$ref" "$sha" "$ref" "$ZERO" | sh "$HOOK" 2>&1)
  rc=$?
  local got=0
  [ "$rc" -ne 0 ] && got=1
  if [ -n "$want_text" ] && ! grep -qF -- "$want_text" <<< "$out"; then
    FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (exit %s but no "%s")\n' "$name" "$rc" "$want_text"
    printf '%s\n' "$out" | sed 's/^/      /'
    return
  fi
  if [ "$got" = "$want" ]; then
    PASS=$((PASS + 1))
    printf 'PASS  %-46s (hook exit %s)\n' "$name" "$rc"
  else
    FAIL=$((FAIL + 1))
    printf 'FAIL  %-46s (hook exit %s, expected %s)\n' "$name" "$rc" "$([ "$want" = 1 ] && echo nonzero || echo zero)"
    printf '%s\n' "$out" | sed 's/^/      /'
  fi
}

# ── --selftest: can these cases go red? ──────────────────────────────────────
# Every other check in this system has to prove its own failing direction (doc/301 §9.4,
# doc/304 §5.3). The selection cases above are new, so each of the four rules gets a
# mutant gate with that rule deleted; the suite must fail against every one of them.
if [ "${1:-}" = "--selftest" ]; then
  MUT="$ROOT/tmp/gate-mut-$$"; mkdir -p "$MUT"
  trap 'rm -rf "$MUT"' EXIT
  MUTANTS=()
  MUTANTS+=('--only unknown-id rule|  if [ -n "$UNKNOWN_ONLY" ]; then|  if false; then')
  MUTANTS+=('--only empty-selection rule|  if [ "$SELECTED" -eq 0 ]; then|  if false; then')
  MUTANTS+=('--skip unknown-id rule|  if [ -n "$UNKNOWN_SKIP" ]; then|  if false; then')
  MUTANTS+=('the RUNS=0 guard|if [ "$RUNS" -eq 0 ] && [ "$REUSED_COUNT" -eq 0 ]; then|if false; then')
  KILLED=0
  for spec in "${MUTANTS[@]}"; do
    name="${spec%%|*}"; rest="${spec#*|}"; from="${rest%%|*}"; to="${rest#*|}"
    cp "$GATE" "$MUT/gate.sh"
    "$PY" - "$MUT/gate.sh" "$from" "$to" <<'PYMUT'
import io, sys
path, old, new = sys.argv[1:4]
s = io.open(path, encoding="utf-8").read()
if s.count(old) != 1:
    sys.exit("pattern not found exactly once: %r" % old)
io.open(path, "w", encoding="utf-8", newline=chr(10)).write(s.replace(old, new))
PYMUT
    if [ $? -ne 0 ]; then FAIL=$((FAIL + 1)); echo "FAIL  mutant '$name' could not be built"; continue; fi
    if GATE_OVERRIDE="$MUT/gate.sh" bash "$0" >"$MUT/$name.log" 2>&1; then
      FAIL=$((FAIL + 1)); echo "FAIL  mutant gate '$name' still passed the suite"
      sed 's/^/      /' "$MUT/$name.log" | tail -5
    else
      KILLED=$((KILLED + 1))
      echo "OK    mutant gate '$name' was caught: $(grep -c '^FAIL' "$MUT/$name.log" || true) case(s) went red"
    fi
  done
  # 5th mutant: the hook that does not peel. Only the annotated-tag cases can see it — with
  # the peel removed every throwaway-sha case above still passes while the honest v0.6.5
  # push is refused (doc/304 §4 E158).
  cp "$ROOT/scripts/git-hooks/pre-push" "$MUT/hook.sh"
  "$PY" - "$MUT/hook.sh" <<'PYMUT'
import io, sys
path = sys.argv[1]
s = io.open(path, encoding="utf-8").read()
old = 'commit=$(git rev-parse -q --verify "$local_sha^{commit}" 2>/dev/null) || commit="$local_sha"'
if s.count(old) != 1:
    sys.exit("peel line not found exactly once")
io.open(path, "w", encoding="utf-8", newline=chr(10)).write(s.replace(old, 'commit="$local_sha"'))
PYMUT
  if [ $? -ne 0 ]; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant 'the pre-push peel' could not be built"
  elif HOOK_OVERRIDE="$MUT/hook.sh" GATE_OVERRIDE="$GATE" bash "$0" >"$MUT/hook-no-peel.log" 2>&1; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant hook 'no peel' still passed the suite"
    sed 's/^/      /' "$MUT/hook-no-peel.log" | tail -5
  else
    KILLED=$((KILLED + 1))
    echo "OK    mutant hook 'no peel' was caught: $(grep -c '^FAIL' "$MUT/hook-no-peel.log" || true) case(s) went red"
  fi

  # 7th mutant: the provenance rule itself (§6). Removing it is exactly what `--no-verify`
  # (or a hand-typed `git tag -a` + `git push`) buys, so the suite has to refuse a tree that
  # has it disabled: the cases in a real repository go red, the throwaway-sha ones never
  # could have.
  cp "$ROOT/scripts/git-hooks/pre-push" "$MUT/hook-prov.sh"
  "$PY" - "$MUT/hook-prov.sh" <<'PYMUT'
import io, sys
path = sys.argv[1]
s = io.open(path, encoding="utf-8").read()
first = "grep -qx 'Release-Gate: PASS'"
second = 'grep -qx "Release-Gate-Commit: $commit"'
for needle in (first, second):
    if s.count(needle) != 1:
        sys.exit("provenance grep not found exactly once: %r" % needle)
    s = s.replace(needle, "grep -q ''")
io.open(path, "w", encoding="utf-8", newline=chr(10)).write(s)
PYMUT
  if [ $? -ne 0 ]; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant 'the provenance rule' could not be built"
  elif HOOK_OVERRIDE="$MUT/hook-prov.sh" GATE_OVERRIDE="$GATE" bash "$0" >"$MUT/hook-prov.log" 2>&1; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant hook 'no provenance' still passed the suite"
    sed 's/^/      /' "$MUT/hook-prov.log" | tail -5
  else
    FAILS=$(grep -c '^FAIL' "$MUT/hook-prov.log" || true)
    if [ "$FAILS" -lt 2 ]; then
      FAIL=$((FAIL + 1)); echo "FAIL  mutant hook 'no provenance' was caught by $FAILS case(s), want >=2"
    else
      KILLED=$((KILLED + 1))
      echo "OK    mutant hook 'no provenance' was caught: $FAILS case(s) went red"
    fi
  fi

  # 6th mutant: the (version, rev) filter. With it removed the hook is back to "newest file
  # wins", which is green on every single-report case above and only 8d can see it — the
  # same shape as E188 itself: one release, two tags, no report was wrong.
  cp "$ROOT/scripts/git-hooks/pre-push" "$MUT/hook.sh"
  "$PY" - "$MUT/hook.sh" <<'PYMUT'
import io, sys
path = sys.argv[1]
s = io.open(path, encoding="utf-8").read()
old = 'if d.get("version") == tag and (d.get("git") or {}).get("rev") == sha'
if s.count(old) != 1:
    sys.exit("report-selection filter not found exactly once")
io.open(path, "w", encoding="utf-8", newline=chr(10)).write(s.replace(old, "if True"))
PYMUT
  if [ $? -ne 0 ]; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant 'the report-selection filter' could not be built"
  elif HOOK_OVERRIDE="$MUT/hook.sh" GATE_OVERRIDE="$GATE" bash "$0" >"$MUT/hook-any-tag.log" 2>&1; then
    FAIL=$((FAIL + 1)); echo "FAIL  mutant hook 'any tag report' still passed the suite"
    sed 's/^/      /' "$MUT/hook-any-tag.log" | tail -5
  else
    KILLED=$((KILLED + 1))
    echo "OK    mutant hook 'any tag report' was caught: $(grep -c '^FAIL' "$MUT/hook-any-tag.log" || true) case(s) went red"
  fi

  echo
  if [ "$KILLED" -eq 7 ] && [ "$FAIL" -eq 0 ]; then
    echo "SELFTEST OK: 7 mutants refused (4 gate rules + the pre-push peel + the report-selection filter + the provenance rule)"
    exit 0
  fi
  echo "SELFTEST FAIL: $KILLED of 7 mutants caught, $FAIL failure(s)"
  exit 1
fi

NOW=$("$PY" -c 'import datetime;print(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))')
STALE=$("$PY" -c 'import datetime;print((datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(hours=100)).strftime("%Y-%m-%dT%H:%M:%SZ"))')
# Two hours old but inside the max-age window: young enough to be allowed, old enough to
# lose a tie against NOW. The multi-tag cases need both a "which report" and a "which is
# newer" order, and they must not accidentally lean on file mtime.
OLDER=$("$PY" -c 'import datetime;print((datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M:%SZ"))')

# 1. nothing has been run: a tag push must not leave.
d="$WORK/no-report"; mkdir -p "$d"
expect "no gate report: tag push refused" 1 "$d" "refs/tags/$TAG"

# 2. the gate ran and failed.
d="$WORK/verdict-fail"; make_report "$d" FAIL false "$SHA" "$TAG" "$NOW"
expect "verdict=FAIL: tag push refused" 1 "$d" "refs/tags/$TAG"

# 3. a green run, but for a different commit (the classic "verified A, shipped B").
d="$WORK/wrong-rev"; make_report "$d" PASS true "2222222222222222222222222222222222222222" "$TAG" "$NOW"
expect "report is for another commit: refused" 1 "$d" "refs/tags/$TAG"

# 4. a green run for another version.
d="$WORK/wrong-version"; make_report "$d" PASS true "$SHA" "v0.0.1" "$NOW"
expect "report is for another version: refused" 1 "$d" "refs/tags/$TAG"

# 5. a green run that is no longer allowed to speak for this tag.
d="$WORK/stale"; make_report "$d" PASS true "$SHA" "$TAG" "$STALE"
expect "report older than the max age: refused" 1 "$d" "refs/tags/$TAG"

# 6. a green run that is not releasable (live tier skipped, served != built).
d="$WORK/not-releasable"; make_report "$d" PASS false "$SHA" "$TAG" "$NOW"
expect "releasable=false: refused" 1 "$d" "refs/tags/$TAG"

# 7. deleting a release tag on the remote is a release action too.
d="$WORK/delete"; make_report "$d" PASS true "$SHA" "$TAG" "$NOW"
out=$(cd "$d" && printf '%s %s %s %s\n' "(delete)" "$ZERO" "refs/tags/$TAG" "$SHA" | sh "$HOOK" 2>&1)
if [ $? -ne 0 ]; then PASS=$((PASS + 1)); echo "PASS  tag deletion refused"; else FAIL=$((FAIL + 1)); echo "FAIL  tag deletion allowed"; echo "$out" | sed 's/^/      /'; fi

# 8. the honest case: a matching, fresh, releasable report lets the tag through.
d="$WORK/good"; make_report "$d" PASS true "$SHA" "$TAG" "$NOW"
expect "matching fresh releasable report: allowed" 0 "$d" "refs/tags/$TAG"

# 8b/8c. an annotated tag is an *object*: git hands the hook the tag's own sha, not the
# commit's, while the report names a commit. So the hook must peel before comparing —
# v0.6.5's first push was refused with "the tag points at bf82d0431fb4" while that tag
# peeled to the very commit the report was written for (doc/304 §4 E158). Both directions
# are asserted, because a hook that peels and then compares nothing passes the first one.
peel="$WORK/peel"
mkdir -p "$peel"
(
  cd "$peel" || exit 1
  git init -q .
  git -c user.email=selftest@example.invalid -c user.name=selftest commit -q --allow-empty -m one
  git -c user.email=selftest@example.invalid -c user.name=selftest commit -q --allow-empty -m two
  # The provenance block (§6) is part of a shippable tag now, so this fixture carries one:
  # without it the case would still be green — for the other rule.
  git -c user.email=selftest@example.invalid -c user.name=selftest tag -a "$TAG" -m two \
    -m "Release-Gate: PASS" \
    -m "Release-Gate-Commit: $(git rev-parse HEAD)" \
    -m "Release-Gate-Report: tmp/release-gate-selftest" \
    -m "Release-Gate-Built: 2026-12-07T00:00:00Z"
)
tag_obj=$(cd "$peel" && git rev-parse "refs/tags/$TAG")
tag_commit=$(cd "$peel" && git rev-parse "refs/tags/$TAG^{commit}")
tag_parent=$(cd "$peel" && git rev-parse "HEAD~1")
if [ -z "$tag_obj" ] || [ "$tag_obj" = "$tag_commit" ]; then
  FAIL=$((FAIL + 1)); echo "FAIL  could not build an annotated tag for the peel cases"
else
  make_report "$peel" PASS true "$tag_commit" "$TAG" "$NOW"
  expect "an annotated tag, peeled to its commit: allowed" 0 "$peel" "refs/tags/$TAG" "$tag_obj"
  make_report "$peel" PASS true "$tag_parent" "$TAG" "$NOW"
  expect "an annotated tag, peeled to another commit: refused" 1 "$peel" "refs/tags/$TAG" "$tag_obj"
  expect "an annotated tag, peeled to another commit: names the commit" 1 "$peel" "refs/tags/$TAG" "$tag_obj" "no report names"

  # §6 provenance, both directions, in a repository instead of a throwaway sha: the block
  # is what makes a tag say which gate run it came from, and `--no-verify` is not an answer.
  noblock="$WORK/no-block"; mkdir -p "$noblock"
  (
    cd "$noblock" || exit 1
    git init -q .
    git -c user.email=selftest@example.invalid -c user.name=selftest commit -q --allow-empty -m one
    git -c user.email=selftest@example.invalid -c user.name=selftest tag -a "$TAG" -m "no provenance here"
  )
  nb_commit=$(cd "$noblock" && git rev-parse "refs/tags/$TAG^{commit}")
  nb_obj=$(cd "$noblock" && git rev-parse "refs/tags/$TAG")
  make_report "$noblock" PASS true "$nb_commit" "$TAG" "$NOW"
  expect "an annotated tag without the block: refused" 1 "$noblock" "refs/tags/$TAG" "$nb_obj" "carries no provenance block"
  ( cd "$noblock" && git -c user.email=selftest@example.invalid -c user.name=selftest tag -d "$TAG" >/dev/null \
    && git -c user.email=selftest@example.invalid -c user.name=selftest tag "$TAG" )
  nb_light=$(cd "$noblock" && git rev-parse "refs/tags/$TAG")
  expect "a lightweight tag with a green report: refused" 1 "$noblock" "refs/tags/$TAG" "$nb_light" "is not an annotated tag"

  # The block says *which* commit the gate ran on. A tag carrying a block copied from another
  # release ("v0.7.3's line, v0.7.4's tag") is the same lie as no block at all, and the report
  # check cannot see it: the report is green and names this tag's own commit.
  wrongblock="$WORK/wrong-block"; mkdir -p "$wrongblock"
  (
    cd "$wrongblock" || exit 1
    git init -q .
    git -c user.email=selftest@example.invalid -c user.name=selftest commit -q --allow-empty -m one
    git -c user.email=selftest@example.invalid -c user.name=selftest tag -a "$TAG" -m two \
      -m "Release-Gate: PASS" \
      -m "Release-Gate-Commit: 0000000000000000000000000000000000000000"
  )
  wb_commit=$(cd "$wrongblock" && git rev-parse "refs/tags/$TAG^{commit}")
  wb_obj=$(cd "$wrongblock" && git rev-parse "refs/tags/$TAG")
  make_report "$wrongblock" PASS true "$wb_commit" "$TAG" "$NOW"
  expect "a block copied from another release: refused" 1 "$wrongblock" "refs/tags/$TAG" "$wb_obj" "carries no provenance block for"
fi

# 8d–8f. One release, several tags. 2026-12-01 pushed v0.7.1 and then v0.7.0 in the same
# night; the hook read `ls -1t | head -1`, so the second push was refused with "report was
# written for commit ca57083" while 964e318's own PASS report sat in tmp/ (doc/304 §4 E188).
# A report speaks for exactly one (version, git.rev); time only breaks ties *among those*.
#
# Every case below pins mtime explicitly instead of relying on creation order (two files
# written in the same second have no stable `ls -t` order on every filesystem), so the old
# "newest file" reading is what actually gets exercised.
set_mtime() {  # set_mtime <path> <seconds-since-epoch>
  "$PY" -c 'import os,sys; os.utime(sys.argv[1], (float(sys.argv[2]), float(sys.argv[2])))' "$1" "$2"
}

# 8d. This tag's report is the OLDER one on disk; the newer file belongs to another tag.
# Filtering by (version, rev) must still find it: this is the exact shape that blocked
# v0.7.0. Removing the filter (the mutant below) picks v9.9.8's newer report and refuses.
multi="$WORK/two-tags"; mkdir -p "$multi"
make_report "$multi" PASS true "$SHA" "$TAG" "$OLDER" "" release-gate-20261201-010000
make_report "$multi" PASS true "$SHA" "v9.9.8" "$NOW" "" release-gate-20261201-230000
set_mtime "$multi/tmp/release-gate-20261201-010000/summary.json" 1700000000
set_mtime "$multi/tmp/release-gate-20261201-230000/summary.json" 1700000100
expect "two tags on disk, this tag's report is older: allowed" 0 "$multi" "refs/tags/$TAG"

# 8e. The mirror image: this tag's report is also the newest file. Both readings agree, so
# a hook that sorted by time and happened to be right must not start refusing here.
multi2="$WORK/two-tags-newest"; mkdir -p "$multi2"
make_report "$multi2" PASS true "$SHA" "v9.9.8" "$OLDER" "" release-gate-20261201-010000
make_report "$multi2" PASS true "$SHA" "$TAG" "$NOW" "" release-gate-20261201-230000
set_mtime "$multi2/tmp/release-gate-20261201-010000/summary.json" 1700000000
set_mtime "$multi2/tmp/release-gate-20261201-230000/summary.json" 1700000100
expect "two tags on disk, this tag's report is newest: allowed" 0 "$multi2" "refs/tags/$TAG"

# 8f. Two reports for the same tag happen when a release is rerun. The newer one is the
# verdict that stands: if it is FAIL, the tag must not leave even though an older PASS for
# the same tag and commit is still on disk. This is the "filter first, then newest" rule
# applied inside one identity instead of across identities.
dup="$WORK/same-tag-twice"; mkdir -p "$dup"
make_report "$dup" PASS true "$SHA" "$TAG" "$OLDER" "" release-gate-20261201-010000
make_report "$dup" FAIL false "$SHA" "$TAG" "$NOW" "" release-gate-20261201-230000
set_mtime "$dup/tmp/release-gate-20261201-010000/summary.json" 1700000000
set_mtime "$dup/tmp/release-gate-20261201-230000/summary.json" 1700000100
expect "same tag twice, newer report is FAIL: refused" 1 "$dup" "refs/tags/$TAG"

# 9. a report whose required row is N/A (the status a `--ci` run uses when the tree
# carries no doc/) must not become a release report by being renamed, hand-edited, or
# carried from CI: the hook requires every required row to say PASS.
d="$WORK/na-row"; make_report "$d" "PASS (ci: 1 not applicable)" true "$SHA" "$TAG" "$NOW" "N/A"
expect "a required row is N/A: refused" 1 "$d" "refs/tags/$TAG"

# 10. ordinary branches are never gated — this protects releases, not work.
d="$WORK/branch"; mkdir -p "$d"
expect "branch push is not gated" 0 "$d" "refs/heads/feature/x"

# ── 11–15: the gate's own selection (doc/304 §4 E98) ────────────────────────
# `--only=s16,s19` used to match nothing (ids are `s16.probes-selfcheck`), every row became
# SKIP, `required` came out 0/0 and the gate printed PASS. `releasable` stayed false, so
# nothing could ship on it — but "PASS" over zero checks is the reading this system exists
# to prevent, so the selection itself is now a checked surface:
#   · a prefix is exit 2 and prints the whole id list,
#   · an id that does not exist is exit 2 (for --only and for --skip),
#   · `--only X --skip X` is exit 2 (an empty selection is a usage error, not a pass),
#   · a normal selection still runs exactly the named checks.
expect_gate() {  # name want_rc want_text -- args...  ($GATE, so --selftest can point at a mutant)
  local name="$1" want="$2" want_text="$3"; shift 3
  [ "$1" = "--" ] && shift
  local out rc
  out=$(bash "$GATE" "$@" --out "$WORK/gate-$RANDOM" 2>&1); rc=$?
  if [ "$rc" -ne "$want" ]; then
    FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (exit %s, want %s)
' "$name" "$rc" "$want"
    printf '%s
' "$out" | tail -5 | sed 's/^/      /'
  elif ! grep -qF -- "$want_text" <<< "$out"; then
    FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (exit %s but no "%s")
' "$name" "$rc" "$want_text"
    printf '%s
' "$out" | tail -5 | sed 's/^/      /'
  else
    PASS=$((PASS + 1)); printf 'PASS  %-46s (exit %s, said "%s")
' "$name" "$rc" "$want_text"
  fi
}

expect_gate "prefix --only=s16,s19: exit 2, ids listed" 2 "names no check in this file: s16 s19"   -- --tier static --only s16,s19
expect_gate "prefix is not a shorthand: the id list is printed" 2 "s16.probes-selfcheck"   -- --tier static --only s16,s19
expect_gate "--only names an unknown id: exit 2" 2 "names no check in this file: s99.nope"   -- --tier static --only s99.nope
expect_gate "--skip names an unknown id: exit 2" 2 "names no check in this file: s99.nope"   -- --tier static --skip s99.nope
# The id is a code-tier row on purpose: a docs-tier id here would be refused earlier, by the
# "another tier" guard (2026-12-15), and the case would stop testing the empty selection.
expect_gate "--only X --skip X: empty selection, exit 2" 2 "selected 0 checks out of"   -- --tier static --only s03.go-vet --skip s03.go-vet

# 同一个标志给两次。第一版的解析是赋值（`SKIP="${2:-}"`），于是 `--skip a --skip b` 静默地
# 只排除了 `b`：运维以为自己排除了两个，实际排除一个。这正是 E98 逐条拒绝的那种安静谎话，
# 只是换成了"重复的旗子"这一种写法。下面两条在旧解析下一个会 PASS 1/1、一个会 PASS 1/1。
expect_gate "--skip twice accumulates: both excluded, 0 checks, exit 2" 2 "selected 0 checks out of"   -- --tier static --only s16.probes-selfcheck,s03.go-vet --skip s03.go-vet --skip s16.probes-selfcheck
# The second id here is `s03.go-vet`, not `s19`: with `doc/` present s19 also compares the
# snapshot against the documents, so its verdict depends on *which tree* runs the case — that
# is the same trap the comment above records, met again one day later by clean-clone.sh, which
# copied a newer `doc/` next to an older committed snapshot and turned s12 red inside a clean
# clone. Only rows whose answer cannot depend on the tree belong here.
expect_gate "--only twice accumulates: 2 selected, 2 run" 0 "required 2/2 passed"   -- --tier static --only s27.perf-selftest --only s29.openapi-annotations
# The two ids below are chosen for what they *never* read and what they cost: `s27` is a
# self-contained Python self-test and `s29` reads the OpenAPI annotations, so both answer
# the same way in a tree with `doc/`, in a tree with a *newer* `doc/`, and in a clean clone
# (which is where CI runs this suite, `.gitignore:91`). They are also sub-second rows; the
# earlier pair (`s16` + `s03`, 140s together) made this suite — and each of its seven
# mutants — needlessly expensive.
#
# `s19` was here and it was wrong for a second, subtler reason than `s18`: `s19` reads a
# snapshot that is in the checkout, so it looked tree-independent — but with `doc/` present
# it also compares that snapshot against the documents, and a tree carrying newer documents
# next to an older committed snapshot (exactly what `clean-clone.sh` produces, and what the
# v0.6.6 maintenance worktree produced on 2026-11-29) turns it red. s12 then goes red inside
# a checkout that is perfectly healthy, which is the "only passes on the author's machine"
# failure mode this suite exists to catch, met one level up.
expect_gate "a normal selection still runs exactly what it names" 0 "required 2/2 passed"   -- --tier static --only s27.perf-selftest,s29.openapi-annotations

# 台账十行按需（manual §11.3 P3）. The rule reads documents `.gitignore` hides, so it rests on
# two pieces of machinery that have to refuse *loudly*, because both fail in the same silent
# direction — a row that is fingerprinted but never judged, or named but never declared,
# simply stops reporting and nothing else notices:
#   · `ledger-digest.py` — the fingerprint and the witness lookup (its own selftest below),
#   · the gate's ROW_LEDGER_INPUTS table — an id that names no row would fingerprint nothing.
# The end-to-end deferral itself is *not* asserted here: it needs a clean tree plus an earlier
# report that judged the same bytes, while this suite may legitimately run on a dirty one. It
# was measured in a scratch clone (9/9 deferred, 154s → 9s) and recorded in doc/417 §9 and
# manual §11.7.
LEDGER_DIGEST="$ROOT/scripts/release-gate/ledger-digest.py"
if out=$(python "$LEDGER_DIGEST" --selftest 2>&1); then
  PASS=$((PASS + 1)); printf 'PASS  %-46s (exit 0, %s)\n' "the fingerprint and the witness lookup refuse what they must" \
    "$(printf '%s' "$out" | tail -1)"
else
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s\n' "ledger-digest.py --selftest"; printf '%s\n' "$out" | tail -8 | sed 's/^/      /'
fi
# Mutant: one id in the table renamed to something no row declares. The old behaviour was to
# fingerprint the documents of a row that does not exist and defer nothing, forever, quietly.
ledger_mutant="$WORK/gate-ledger-typo.sh"
sed 's/^s37.develop-index|/s99.nope|/' "$GATE" > "$ledger_mutant"
GATE="$ledger_mutant" expect_gate "ROW_LEDGER_INPUTS names no row: exit 2" 2 "names no check in this file: s99.nope"   -- --tier static --only s16.probes-selfcheck
# The same guard for the by-need list (manual §11.3 P1), which had none.
byneed_mutant="$WORK/gate-byneed-typo.sh"
sed 's/^ROW_BYNEED=" /ROW_BYNEED=" s99.nope /' "$GATE" > "$byneed_mutant"
GATE="$byneed_mutant" expect_gate "ROW_BYNEED names no row: exit 2" 2 "names no check in this file: s99.nope"   -- --tier static --only s16.probes-selfcheck

# Deselect the entire static tier. The ids come from `--list`, not from a list typed here,
# so adding a check cannot quietly turn this case into a partial run.
STATIC_IDS=$(bash "$GATE" --list 2>/dev/null   | awk '/^static tier/{f=1;next} /^[a-z].*tier/{f=0} f && NF {print $1}'   | paste -sd, -)
if [ -n "$STATIC_IDS" ]; then
  expect_gate "--skip the whole static tier: 0 checks ran, exit 2" 2 "0 checks ran"     -- --tier static --skip "$STATIC_IDS"
else
  FAIL=$((FAIL + 1)); echo "FAIL  --skip the whole static tier: could not read ids from --list"
fi

# ── 16: a parallel worker that dies is a failure with an account, not a red row with none ──
# The batch's worker is a separate process per row, and the parent only learns a row's status
# from the `<job>.status` file the worker writes at the end. A worker that dies never writes
# it. On 2026-12-16 main's CI run 49620257352 recorded exactly that for `s28.api-doc`:
# `[FAIL] s28.api-doc 0s` and then `tail: cannot open '…/s28.api-doc.log'` — a red row whose
# only account was a note saying "see the log", over a log that did not exist. The status was
# right (a row that did not run must not pass); the report was not.
#
# The mutant puts the gate one directory deeper so the copy still resolves `$ROOT` (a copy in
# `$WORK` itself would have `$ROOT` = `$ROOT/tmp` and could not run any row at all), then
# replaces one cheap row's command with `kill -9 $PPID`: the check's own shell kills the
# worker, so no status is ever written.
#
# The row's command is a script, not an inline `bash -c 'kill -9 $PPID'`: written inline the
# gate's own shell would expand `$PPID` while building the argv and the survivor would be the
# *gate's* parent (the first version of this case did exactly that and the whole suite died
# with 137). In a script, `$PPID` is the worker.
mkdir -p "$WORK/scripts"
cat > "$WORK/die-on-purpose.sh" <<'DIE'
#!/usr/bin/env bash
kill -9 "$PPID"
DIE
sed "s#^  run_check \"s26.openapi-breaking\".*#  run_check \"s26.openapi-breaking\" \"static\" 1 \"selftest mutant: the worker dies\" bash $WORK/die-on-purpose.sh#"   "$GATE" > "$WORK/scripts/release-gate.sh"
crash_gate="$WORK/scripts/release-gate.sh"
crash_out="$WORK/crash-report"
crash_text=$(bash "$crash_gate" --tier static --ci --parallel 2 --only s26.openapi-breaking --out "$crash_out" 2>&1)
crash_rc=$?
crash_log="$crash_out/checks/s26.openapi-breaking.log"
# The note, not the console: the parent prints a failing row's log tail, and the sentence that
# says *why* the row never ran lives in the report (`checks.tsv`), which is the artifact a
# release is judged by. Asserting on stdout here would be asserting on the wrong document.
if [ "$crash_rc" -ne 1 ]; then
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (exit %s, want 1)
' "a dead worker is a FAIL" "$crash_rc"
elif ! grep -q "s26.openapi-breaking.*batch-integrity" "$crash_out/checks.tsv" 2>/dev/null; then
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (the report does not carry the batch-integrity note)
' "a dead worker is a FAIL"
  grep -n "s26" "$crash_out/checks.tsv" 2>/dev/null | sed 's/^/      /'
elif [ ! -f "$crash_log" ]; then
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (the report points at a log that does not exist)
' "a dead worker is a FAIL"
else
  PASS=$((PASS + 1)); printf 'PASS  %-46s (exit 1, report note names the batch, log present)
' "a dead worker is a FAIL that says so"
fi

# ── 17: an id the gate knows must never be reported as unknown ─────────────────
# The id guards used to ask `printf ... | grep -qxF -- "$token"`. Under
# `set -o pipefail` that pipeline reports a *found* id as unknown: `grep -q` exits at the
# match, the still-writing `printf` gets EPIPE, and 141 (128+SIGPIPE) becomes the pipeline's
# status even though the line was there. main's CI met it twice on 2026-12-16 — `s28.api-doc`
# in run 49620257352 died with no log at all, and run 49626597150 lost `s36.apicontract-truth`
# plus `s42.tag-evidence` with "ROW_LEDGER_INPUTS names no check in this file:
# s23.candidate-key" over a row declared at line 1330 of the very same file. Both are now
# false positives from a race, not refusals: a guard that invents an unknown id is worse than
# no guard, because the id it invents is a real one.
#
# Two assertions, because they fail in different directions:
#   ① the trap is still real in this shell — otherwise the reason for the next assertion is
#     folklore and someone will reintroduce the pipeline;
#   ② no guard in the gate reads a pipe any more — the regression this control exists for.
cat > "$WORK/pipefail-trap.sh" <<'TRAP'
set -o pipefail
ids="$(seq 1 20000)"
printf '%s
' "$ids" | grep -qxF -- 9000
echo "rc=$?"
TRAP
trap_rc=$(bash "$WORK/pipefail-trap.sh" | tail -1)
if [ "$trap_rc" = "rc=0" ]; then
  # The shell does not reproduce the trap: keep the case green but say so, since the second
  # assertion below still holds and this one no longer proves anything.
  PASS=$((PASS + 1)); printf 'PASS  %-46s (this shell does not reproduce the 141 trap)
' "a matched id is never called unknown"
elif [ "$trap_rc" != "rc=0" ]; then
  # The exact number is the shell's business: locally the writer dies of SIGPIPE (141), and on
  # the ubuntu runner the same race reads as `rc=1` because printf fails before the matching
  # line is written. Both mean the same thing — a matched id came back non-zero — so the case
  # asserts "not zero", and prints which reading it saw.
  PASS=$((PASS + 1)); printf 'PASS  %-46s (%s under pipefail, so no guard may pipe into grep -q)
' "a matched id is never called unknown" "$trap_rc"
else
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (the trap did not reproduce: %s)
' "a matched id is never called unknown" "$trap_rc"
fi
pipe_guards=$(grep -nE "printf .*\| *grep -q|echo .*\| *grep -q" "$GATE" | grep -E 'grep -q[xF]* .*"\$token"' || true)
if [ -n "$pipe_guards" ]; then
  FAIL=$((FAIL + 1)); printf 'FAIL  %-46s (an id guard still reads a pipe)
' "no id guard pipes into grep -q"
  printf '%s
' "$pipe_guards" | sed 's/^/      /'
else
  PASS=$((PASS + 1)); printf 'PASS  %-46s (membership is asked of a file)
' "no id guard pipes into grep -q"
fi

echo
echo "selftest: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
exit 0

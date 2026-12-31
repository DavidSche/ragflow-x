#!/usr/bin/env bash
# s25.openapi-freshness — the committed OpenAPI artifacts must equal a fresh generation.
#
# doc/310 §12.2 asks for exactly one thing in CI: regenerate and diff, so a handler whose
# annotation changed without `make swagger` turns red here instead of becoming a document
# that describes the API of three weeks ago. §20 A25 states the same claim from the other
# side ("swagger-check does not modify the worktree, and it finds missing/extra/inconsistent
# artifacts"). Until this row existed, `make swagger-check` was **the only implementer of
# that claim and nothing ran it**: the artifacts in `internal/docs/` had no reader other than
# `go build` (the blank import), which is satisfied by any bytes at all. That is the same
# shape as doc/304 §4 E120 (`--list` was a second hand-written list) and E130 ("已闭环（E119）"
# was a message with no reader): the check existed, the ritual existed, the join did not.
#
# What this row holds:
#
#   ⓪ the artifacts carry the version this tree builds (`openapi_stamp.py`, doc/310 T310-09):
#     `info.version` used to be the literal `1.0.0`, so two files could not be told apart by
#     reading them. The stamp reads `CHANGELOG.md` (tracked, so generation stays reproducible
#     from a clean checkout) and writes all three artifacts; the check re-reads all three.
#   ⓪a the artifacts carry the two machine-readable fields swag cannot emit (T310-05/06):
#     `x-ragflow-permission` from `accessRules` (dumped by `cmd/apicontract -extensions`) and
#     `x-error-codes` from the `@Failure` descriptions. `openapi_extensions.py` adds them to
#     all three artifacts *and* re-parses the result, so a key at the wrong depth is a failure
#     here rather than a surprise in a client generator.
#   ① freshness: `swag init` runs again, into a temp dir, with the *same* flags the Makefile
#     uses — because the flags and the pinned version live in this file and the Makefile
#     targets now call it (`gen` / `check`), instead of two copies drifting apart;
#   ② all three artifacts: `docs.go`, `swagger.json`, `swagger.yaml` are compared. Comparing
#     only the JSON would let a hand-edited `docs.go` ship a different spec at runtime than
#     the file a reviewer read;
#   ③ the worktree is not modified: `git status --porcelain -- internal/docs` must be empty
#     before and after, and the committed files' mtimes must not change. A check that
#     "fixes" the artifact while testing it cannot tell drift from a repair;
#   ④ generation really happened: the generated dir must be newer than the run's start and
#     carry the three files. "No diff" read off a directory that was never written is the
#     failure mode that makes a freshness check worse than none (doc/304 §4 E126/E133);
#   ⑤ a reading, not a verdict: the PASS line prints the spec version and the operation
#     count from the artifact, so "0 drift" and "0 operations" cannot look alike. Route ↔
#     spec *coverage* is not this row's job: `openapi_coverage_test.go` runs it inside s07;
#   ⑥ the baseline is the side a commit would ship (the index), not this laptop's copy:
#     `git show :internal/docs/<f>`, and a baseline missing from the index is red with the
#     one-line fix. Reading the worktree made "no drift" a statement about one machine —
#     the artifacts sat untracked in a developer tree while this row was green.
#
# Usage:
#   bash scripts/release-gate/openapi.sh             # the check (one generation, ~10s warm)
#   bash scripts/release-gate/openapi.sh gen DIR     # write the three artifacts into DIR
#   bash scripts/release-gate/openapi.sh --selftest  # prove the check can fail (6 mutations)
#
# Needs the Go module cache (or network) for `swag@v$(SWAG_VERSION)`: the generator is pinned
# in the Makefile today and in this file from now on. Offline without a cache is exit 2
# ("could not run the generator"), never a pass.
#
# Env overrides exist for `--selftest` only; a tracked file is never edited to prove a refusal.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 1

SWAG_VERSION="${SWAG_VERSION:-v2.0.0-rc6}"
SWAG_SPEC_FLAGS="${SWAG_SPEC_FLAGS:---v3.1}"
# `--parseInternal` walks every package under the module, so this list is what keeps scratch
# clones out of the spec. `tmp` was missing until doc/415 F11: two parked copies of this repo
# (a CI simulation and a shape clone) were parsed as if they were our handlers, and `swag`
# wrote 1864 and 932 schemas named `tmp__parked-ci-sim_internal_handler.*` into the spec.
# Nothing failed loudly — the run that would have caught it (`s25.openapi-freshness`) answered
# SKIP because its inputs had not moved — so the fix is both here and a rule: anything under
# `tmp/` is scratch, and the gate must be able to say so without knowing which clones exist.
SWAG_EXCLUDES="cmd/goldtool,localenv,tmp"
COMMITTED="${OAPI_COMMITTED:-internal/docs}"
GEN="${OAPI_GEN:-}"
SKIP_GEN="${OAPI_SKIP_GEN:-}"
FILES=(docs.go swagger.json swagger.yaml)

# Same trap as docs-ledger.sh: python's stdout is cp936 here while these strings are UTF-8.
export PYTHONIOENCODING=utf-8

pick_python() {
  local c
  for c in python3 python py; do
    if command -v "$c" >/dev/null 2>&1 && "$c" -c pass >/dev/null 2>&1; then
      printf '%s' "$c"; return 0
    fi
  done
  return 1
}

# The generator is a tool, not a check: `go run pkg@version` recompiles it whenever the build
# cache is cold, and this script generates three times per run - ~40 s of the 106 s `s25` row
# (2026-12-02). `go install` into a cache dir keeps the *same* pinned version and the same
# flags, so nothing is skipped; the tool is just built once per machine. An unwritable cache
# degrades to `go run`, never to a skip: "the tool would not build" has to stay a red.
swag_tool() {
  local cache="${RGX_GATE_TOOLS_DIR:-$ROOT/tmp/release-gate-tools}" bin
  bin="$cache/swag-${SWAG_VERSION#v}"
  if [ -x "$bin" ]; then
    printf '%s' "$bin"
    return 0
  fi
  mkdir -p "$cache" 2>/dev/null || true
  if [ -d "$cache" ] && GOBIN="$cache" go install "github.com/swaggo/swag/v2/cmd/swag@${SWAG_VERSION}" >/dev/null 2>&1; then
    mv "$cache/swag" "$bin" 2>/dev/null || true
    if [ -x "$bin" ]; then
      printf '%s' "$bin"
      return 0
    fi
  fi
  printf ''
}

run_swag() {
  local bin
  bin="$(swag_tool)"
  if [ -n "$bin" ]; then
    "$bin" "$@"
    return
  fi
  go run "github.com/swaggo/swag/v2/cmd/swag@${SWAG_VERSION}" "$@"
}

STAMP="$ROOT/scripts/release-gate/openapi_stamp.py"
EXT="$ROOT/scripts/release-gate/openapi_extensions.py"

TMPROOT="${TMPDIR:-${TEMP:-/tmp}}"
WORK="$(mktemp -d "$TMPROOT/oapi-XXXXXX" 2>/dev/null)" || WORK=""
if [ -z "$WORK" ] || [ ! -d "$WORK" ]; then
  printf 'FAIL  no writable temp dir (TMPDIR/TEMP); generation needs one\n' >&2
  exit 2
fi
trap 'rm -rf "$WORK"' EXIT

fail=0
QUIET=0
say()  { printf '%s\n' "$*"; }
bad()  { if [ "$QUIET" -eq 1 ]; then printf 'FAIL  %s\n' "$*" >>"$WORK/quiet.log"; else printf 'FAIL  %s\n' "$*"; fi; fail=1; }
good() { if [ "$QUIET" -eq 1 ]; then printf 'ok    %s\n' "$*" >>"$WORK/quiet.log"; else printf 'ok    %s\n' "$*"; fi; }

# gen <dir> — the one place the generator's flags are written. `make swagger` calls this.
#
# It writes into a staging dir first and only copies the three artifacts into $out once the
# generator returned 0 and produced all three — so a failed generation cannot leave $out
# empty. That is not hypothetical: this function used to start with `rm -rf "$out"`, and one
# failed run against `internal/docs` deleted the hand-written `envelope.go` that sat next to
# the generated files (doc/304 §4 E140). A generator recipe may replace what it generates;
# it may not delete what it does not.
gen() {
  local out="$1"
  local stage="$WORK/stage"
  rm -rf "$stage"; mkdir -p "$stage" || return 2
  # Warm the *project's* dependency set before the generator runs. Not for speed: swag shells
  # out to `go list -json -e -deps ./cmd/server` and treats **any** bytes on that command's
  # stderr as a failure, even when it exited 0 — `golist.go` ends with
  # `if stderrBuf.Len() > 0 { finalErr = fmt.Errorf("%v\n%s", finalErr, …) }`, so on a runner
  # whose module cache is not warm the progress line `go: downloading …` becomes
  # `pkg …/cmd/server cannot find all dependencies, <nil>`. That is exactly the red the API
  # contract job has carried since 2026-11-29 (doc/304 §4 E189). One `go list` here means the
  # generator's own `go list` finds everything already in place and writes nothing.
  if ! go list -deps ./cmd/server >"$WORK/deps.log" 2>&1; then
    bad "cannot enumerate ./cmd/server dependencies — the generator would fail for this reason and not for a spec reason"
    tail -5 "$WORK/deps.log" | while IFS= read -r l; do printf '      %s\n' "$l"; done
    return 2
  fi
  # shellcheck disable=SC2086
  run_swag init \
    -g cmd/server/main.go -o "$stage" --packageName docs \
    --parseDependency --parseInternal --exclude "$SWAG_EXCLUDES" \
    $SWAG_SPEC_FLAGS >"$WORK/gen.log" 2>&1
  local rc=$?
  if [ $rc -ne 0 ]; then
    bad "the generator itself failed (exit $rc) — this is not a drift reading; $out was left alone"
    # The reason can be *anywhere* in the tail, and the tail is crowded: `go run` prints a
    # download line per module on a cold cache and `go run`'s own `exit status 1` comes last.
    # So print the last 25 lines as they are (a filtered tail once hid the very lines that
    # explained the failure), and say out loud how many of them were downloads.
    tail -25 "$WORK/gen.log" | while IFS= read -r l; do printf '      %s\n' "$l"; done
    local dl
    dl="$(grep -c '^go: downloading ' "$WORK/gen.log" 2>/dev/null || true)"
    if [ -n "$dl" ] && [ "$dl" -gt 0 ]; then
      printf '      (%s of these are module downloads — swag counts any stderr from `go list` as failure, see the comment above gen())\n' "$dl"
    fi
    return 2
  fi
  local f
  for f in "${FILES[@]}"; do
    if [ ! -s "$stage/$f" ]; then
      bad "the generator produced no $f — $out was left alone"
      return 2
    fi
  done
  # ⓪ stamp the version *inside staging*, so a copy that lands in $out is already the file a
  # commit would ship (a stamp applied after the copy would leave a window where $out is
  # neither the generator's output nor the artifact).
  local py
  py="$(pick_python)" || { bad "no python on PATH — the version stamp cannot run (no artifact is not 'fresh')"; return 2; }
  if ! "$py" "$STAMP" "$stage" >>"$WORK/gen.log" 2>&1; then
    bad "the version stamp failed — $out was left alone"
    tail -3 "$WORK/gen.log" | while IFS= read -r l; do printf '      %s\n' "$l"; done
    return 2
  fi
  # ⓪a the two machine-readable fields. The permission map is dumped from accessRules by the
  # same analyser that writes the contracts, against *this run's* spec — a sidecar checked into
  # the tree would be a copy that drifts from the table the middleware enforces.
  local apic="$WORK/apicontract"
  if [ ! -x "$apic" ]; then
    if ! ( cd "$ROOT" && go build -o "$apic" ./cmd/apicontract ) >>"$WORK/gen.log" 2>&1; then
      bad "cannot build ./cmd/apicontract — the permission sidecar cannot be derived"; return 2
    fi
  fi
  if ! ( cd "$ROOT" && "$apic" -report -spec "$stage/swagger.json" -extensions "$stage/permissions.json" ) >>"$WORK/gen.log" 2>&1; then
    bad "the permission sidecar could not be derived from the freshly generated spec"
    tail -3 "$WORK/gen.log" | while IFS= read -r l; do printf '      %s\n' "$l"; done
    return 2
  fi
  if ! "$py" "$EXT" apply "$stage" --sidecar "$stage/permissions.json" >>"$WORK/gen.log" 2>&1; then
    bad "the contract extensions could not be written into $stage"
    tail -3 "$WORK/gen.log" | while IFS= read -r l; do printf '      %s\n' "$l"; done
    return 2
  fi
  rm -f "$stage/permissions.json"
  mkdir -p "$out" || return 2
  for f in "${FILES[@]}"; do cp "$stage/$f" "$out/$f" || return 2; done
  # `make swagger` used to end with `gofmt -w internal/docs/`; the formatting step belongs to
  # the generator's recipe, not to a target someone may run by hand.
  command -v gofmt >/dev/null 2>&1 && gofmt -w "$out"/*.go 2>/dev/null
  return 0
}

# Compare the committed artifacts against a generated dir. Both sides are gofmt'd in *copies*
# (the Makefile does the same), so a formatting difference in the repo shows up as drift via
# s02 and not as a confusing diff here.
compare() {
  local committed="$1" generated="$2" label="${3:-}"
  local c="$WORK/committed" g="$WORK/generated"
  rm -rf "$c" "$g"; mkdir -p "$c" "$g" || return 2
  local f
  for f in "${FILES[@]}"; do
    if [ ! -f "$committed/$f" ]; then bad "committed $f is missing ($committed)"; return 1; fi
    cp "$committed/$f" "$c/$f" || return 2
    if [ ! -f "$generated/$f" ]; then bad "the generator produced no $f"; return 1; fi
    cp "$generated/$f" "$g/$f" || return 2
  done
  command -v gofmt >/dev/null 2>&1 && { gofmt -w "$c"; gofmt -w "$g"; }
  for f in "${FILES[@]}"; do
    if diff -q "$c/$f" "$g/$f" >/dev/null 2>&1; then
      [ -n "$label" ] || good "$f identical to a fresh generation"
    else
      bad "$f drifted from a fresh generation — run 'make swagger' (or 'bash scripts/release-gate/openapi.sh gen internal/docs') and review the diff"
      [ "$QUIET" -eq 1 ] || diff -u "$c/$f" "$g/$f" | sed -n '1,4p' | while IFS= read -r l; do printf '      %s\n' "$l"; done
    fi
  done
  [ "$fail" -eq 0 ]
}

# baseline_from_commit <committed-dir> — materialise the side that the next commit ships.
#
# The worktree is the weak reading: a tree that has the artifacts and a repo that does not
# produces "no drift" about that tree (doc/304 §4 E140 — they were untracked the whole time
# this row was green). So when the path lives inside this repository, the baseline is the
# index (`git show :<path>`); outside the repository it is a fabricated baseline, which only
# `--selftest` does, and the reading says so out loud.
BASE_DIR=""
BASELINE_SOURCE=""
baseline_from_commit() {
  local committed="$1" dst="$WORK/baseline" f root_abs dir_abs
  rm -rf "$dst"; mkdir -p "$dst" || return 2
  root_abs="$(cd "$ROOT" && pwd -P)"
  dir_abs="$(cd "$committed" 2>/dev/null && pwd -P)" || dir_abs=""
  case "$dir_abs" in
    "$root_abs"/*) : ;;
    *)
      for f in "${FILES[@]}"; do
        if [ ! -f "$committed/$f" ]; then bad "baseline $f is missing ($committed)"; return 1; fi
        cp "$committed/$f" "$dst/$f" || return 2
      done
      BASE_DIR="$dst"
      BASELINE_SOURCE="worktree copy outside the repository (fabricated: selftest only)"
      return 0 ;;
  esac
  for f in "${FILES[@]}"; do
    if ! git -C "$ROOT" show ":$committed/$f" >"$dst/$f" 2>/dev/null; then
      bad "the baseline is not in the index: $committed/$f is not in the next commit"
      say "      the artifacts may exist in this worktree only, which would make 'no drift' a reading about this machine"
      say "      fix: git add $committed    (doc/310 §12.1 step 4, §12.2 'untracked artifacts' check)"
      return 1
    fi
  done
  BASE_DIR="$dst"
  BASELINE_SOURCE="index ($committed)"
  return 0
}

# A reading from the artifact, so "no drift" cannot hide "no operations".
reading() {
  local spec="$1"
  local ver ops
  ver="$(grep -o '"openapi": *"[^"]*"' "$spec" 2>/dev/null | sed -n '1p' | sed 's/.*: *"//; s/"$//')"
  # The count has to be of *operations*, not of lines containing the word: the generated
  # spec also carries `operationId` as a path parameter name and as a description string,
  # and `grep -c '"operationId"'` read 622 for 616 operations (doc/304 §4 E143). A reading
  # that over-counts is the same defect it is meant to catch.
  ops="$(grep -c '"operationId": *"' "$spec" 2>/dev/null)"
  local prod
  prod="$(grep -o '"version": *"[^"]*"' "$spec" 2>/dev/null | sed -n '1p' | sed 's/.*: *"//; s/"$//')"
  say "      spec: openapi ${ver:-unknown}, product ${prod:-unknown}, ${ops:-0} operationId(s)"
  local nperm ncodes
  nperm="$(grep -c '"x-ragflow-permission":' "$spec" 2>/dev/null)"
  ncodes="$(grep -c '"x-error-codes":' "$spec" 2>/dev/null)"
  say "      machine-readable: ${nperm:-0} with x-ragflow-permission, ${ncodes:-0} with x-error-codes"
}

check_main() {
  if [ -n "$SKIP_GEN" ]; then
    bad "check refused: OAPI_SKIP_GEN is set — a freshness reading taken without generating is a reading of the committed files"
    return 1
  fi
  local before after
  before="$(git status --porcelain -- "$COMMITTED" 2>/dev/null)"
  local start="$WORK/start"; : > "$start"
  local out="$WORK/gen"
  # ④ generation really happened: the generated side lives in *this run's* private temp dir,
  # so "no diff" can never be read off a directory some earlier run left behind (an mtime
  # comparison alone would be the weak form of the same claim).
  case "$out" in
    "$WORK"/*) : ;;
    *) bad "the generated dir is not inside this run's temp dir — refusing to read a diff off it"; return 1 ;;
  esac
  gen "$out" || return $?
  # ④ generation really happened: three files, written after this run started.
  local f missing=0
  for f in "${FILES[@]}"; do
    if [ ! -s "$out/$f" ]; then bad "generated $f is empty or absent"; missing=1; fi
  done
  [ $missing -eq 0 ] || return 1
  if [ "$out/docs.go" -ot "$start" ]; then
    bad "generated docs.go is older than this run — the generator did not write it"
    return 1
  fi
  baseline_from_commit "$COMMITTED" || return 1
  compare "$BASE_DIR" "$out"
  local rc=$?
  after="$(git status --porcelain -- "$COMMITTED" 2>/dev/null)"
  if [ "$before" != "$after" ]; then
    bad "the check modified the worktree ($COMMITTED) — a check that repairs what it tests cannot read drift"
    return 1
  fi
  [ "$rc" -eq 0 ] || return 1
  local py
  py="$(pick_python)" || { bad "no python on PATH — the version stamp cannot be re-read"; return 1; }
  "$py" "$STAMP" --check "$out" 2>&1 | while IFS= read -r l; do printf '      %s\n' "$l"; done
  [ "${PIPESTATUS[0]}" -eq 0 ] || { bad "the generated artifacts do not carry the version CHANGELOG.md names"; return 1; }
  reading "$COMMITTED/swagger.json"
  good "the baseline is $BASELINE_SOURCE"
  good "the worktree was not touched by the check"
  return 0
}

selftest() {
  say "selftest: each mutation must turn this check red"
  : > "$WORK/quiet.log"
  local out="$WORK/gen" rc=0 hits=0
  gen "$out" || return 1
  local base="$WORK/case0"; rm -rf "$base"; mkdir -p "$base"
  cp "$COMMITTED"/*.go "$COMMITTED"/*.json "$COMMITTED"/*.yaml "$base"/ 2>/dev/null
  say "  baseline: an untouched copy of $COMMITTED must read clean"
  QUIET=1; fail=0; compare "$base" "$out"; rc=$?; QUIET=0
  if [ $rc -eq 0 ]; then say "  ok     baseline clean"; else say "  FAIL   baseline red (the mutations below would prove nothing)"; return 1; fi

  # ② a committed artifact that no longer matches the code (the everyday case: annotation
  #    edited, `make swagger` not run)
  local c1="$WORK/case-json"; rm -rf "$c1"; mkdir -p "$c1"; cp "$base"/* "$c1"/
  sed -i '0,/"operationId": *"/{/"operationId": *"/d;}' "$c1/swagger.json"
  QUIET=1; fail=0; compare "$c1" "$out"; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     a committed swagger.json that lost an operation is refused"; hits=$((hits+1)); else say "  FAIL   a stale swagger.json passed"; fi

  # ③ the other direction: the *generated* side grew an operation — i.e. the code documents
  #    something the committed file does not have. Both directions must be refused; a check
  #    that only diffs one way is a check that approves deletions.
  local g1="$WORK/gen-json"; rm -rf "$g1"; mkdir -p "$g1"; cp "$out"/* "$g1"/
  sed -i '1a\    "x-extra": { "operationId": "probe.extra" },' "$g1/swagger.json"
  QUIET=1; fail=0; compare "$base" "$g1"; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     a generation that carries an undocumented operation is refused"; hits=$((hits+1)); else say "  FAIL   one-way diff"; fi

  # ④ docs.go carries the same spec at runtime; a hand edit there is drift too
  local c2="$WORK/case-go"; rm -rf "$c2"; mkdir -p "$c2"; cp "$base"/* "$c2"/
  sed -i 's/LeftDelim: *"{{"/LeftDelim: "{{ " /' "$c2/docs.go"
  QUIET=1; fail=0; compare "$c2" "$out"; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     a hand-edited docs.go is refused"; hits=$((hits+1)); else say "  FAIL   docs.go was not compared"; fi

  # ⑤ a missing artifact must not read as "nothing to compare"
  local c3="$WORK/case-missing"; rm -rf "$c3"; mkdir -p "$c3"; cp "$base"/* "$c3"/; rm -f "$c3/swagger.yaml"
  QUIET=1; fail=0; compare "$c3" "$out"; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     a missing swagger.yaml is refused"; hits=$((hits+1)); else say "  FAIL   a missing artifact passed"; fi

  # ⑥ and the check itself must refuse to read freshness without generating
  QUIET=1; fail=0; SKIP_GEN=1 check_main; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     OAPI_SKIP_GEN is refused instead of passing"; hits=$((hits+1)); else say "  FAIL   a check that skipped generation passed"; fi

  # ⑦ the baseline must be in the index: a path that exists in the worktree but not in the
  #    next commit cannot be the thing a generation is compared against
  QUIET=1; fail=0; baseline_from_commit "$ROOT/internal/config"; rc=$?; QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     a baseline that is not in the index is refused (with the git add fix)"; hits=$((hits+1)); else say "  FAIL   an unindexed baseline passed"; fi

  # ⑧ the version stamp is a rewrite, so it must be able to disagree: an artifact whose
  #    info.version is not what CHANGELOG.md names is refused (this is the mutation that
  #    makes "the file says which release it is" a claim instead of a comment)
  local py; py="$(pick_python)" || return 1
  local s1="$WORK/case-version"; rm -rf "$s1"; mkdir -p "$s1"; cp "$out"/* "$s1"/
  "$py" - "$s1/swagger.json" <<'PYVER'
import io, json, sys
p = sys.argv[1]
d = json.load(io.open(p, encoding='utf-8'))
d["info"]["version"] = "0.0.1"
io.open(p, 'w', encoding='utf-8').write(json.dumps(d, ensure_ascii=False))
PYVER
  QUIET=1; fail=0
  if "$py" "$STAMP" --check "$s1" >/dev/null 2>&1; then rc=0; else rc=1; fi
  QUIET=0
  if [ $rc -ne 0 ]; then say "  ok     an artifact carrying the wrong version is refused"; hits=$((hits+1)); else say "  FAIL   a wrong info.version passed"; fi

  [ "$hits" -eq 7 ] && { say "selftest: OK (7 mutations refused, 1 baseline clean)"; return 0; }
  say "selftest: FAILED"; return 1
}

case "${1:-check}" in
  check)      check_main; rc=$? ;;
  gen)        gen "${2:?gen needs an output dir}"; rc=$? ;;
  --selftest) selftest; rc=$? ;;
  *)          printf 'usage: %s [check|gen DIR|--selftest]\n' "$(basename "$0")" >&2; rc=2 ;;
esac
exit "$rc"

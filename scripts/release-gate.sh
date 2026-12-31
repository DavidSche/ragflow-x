#!/usr/bin/env bash
# release-gate.sh — the one command that answers "may this tree become a release?"
#
# Why this exists
# ---------------
# Every regression that reached a user in this project so far passed every
# check we had at the time: the code compiled, the unit tests were green, and
# the bug lived in the seam nobody connected — a route missing from
# `accessRules` (403 in production), a canvas that saved but could never run,
# a rebuilt binary that was never actually served. Those are not "testing"
# problems, they are *release* problems: the checks that would have caught them
# existed, but nothing forced them to run before a tag.
#
# So the gate has three jobs:
#   1. run the tiers in a fixed order, so a failure is found as cheaply as
#      possible (static -> build -> live);
#   2. write a machine-readable verdict (`summary.json`) that a git hook reads
#      back, so "I ran it, honestly" is not the enforcement;
#   3. refuse to call a run releasable when a required check was skipped,
#      blocked, or run against a different artifact than the one being shipped.
#
# Tiers
# -----
#   static  code-level contracts: secret scan, formatting of touched files,
#           vet/build, the shared-builder guard, RBAC route contracts,
#           append-only migrations, the whole
#           backend test suite, frontend typecheck + unit tests, changelog and
#           release notes for the version. Runs anywhere (CI included).
#   build   the artifact: production frontend build, the packaging rehearsal
#           (`scripts/release-drill.sh`), and the fingerprint of what was built.
#   live    the deployment: readyz, "is the served bundle the one I just built",
#           then the live API/browser suites listed in
#           `scripts/release-gate/suites.tsv` — and, twice around them, the
#           deployment log: a green run is not evidence that the run left nothing
#           behind (l03 before, l04 after; delta must be 0).
#
# Statuses
# --------
#   PASS     the check ran and held
#   FAIL     the check ran and did not hold
#   SKIP     a required check was not run (deselected, or its preconditions
#            are absent) — the run is INCOMPLETE, never silently green
#   MISSING  a live suite script is not on this machine — also INCOMPLETE
#   N/A      the check needs an input this tree does not carry, and this is a
#            `--ci` run. Documents are admitted one at a time (2026-11-28 policy),
#            and only doc/specification/api/api-reference.{md,html} and doc/user/ are
#            admitted, so a clean checkout carries neither 301/304/305 nor
#            specification/12 nor the doc/operations/ labeling manual. Whatever a
#            row needs, it compares code against documents and can only answer "not here"
#            with exit 3, and the gate is the one place that decides what that
#            means: a `--ci` run records `N/A` and keeps the row visible; every
#            other run turns the same exit code into **FAIL**. CI cannot run the
#            live tier and therefore can never be `releasable`, so "CI green"
#            and "may be tagged" stay two different sentences. This is the only
#            status whose meaning depends on the profile, and it is written down
#            here rather than discovered in a log.
#   REUSED   the row did not run in this run: `--reuse-report` borrowed its PASS
#            from an earlier report about the same rows on an earlier commit, and
#            the summary's `reuse` block names that report. Only a row the change
#            set cannot reach may borrow one — a declared table
#            (scripts/release-gate/row-deps.tsv) says which rows a changed path
#            reaches, and a path the table does not know refuses the whole reuse
#            (exit 2, one sentence) instead of guessing.
#
# Exit codes: 0 = PASS (and releasable when a version was given), 1 = FAIL,
# 2 = INCOMPLETE (something required did not run, or the report could not be
# written). These are the only three outcomes; there is no "warn".
#
# Usage
# -----
#   scripts/release-gate.sh --tier all --version v0.6.5     # what a release needs
#   scripts/release-gate.sh --tier static                   # pre-commit-ish loop
#   scripts/release-gate.sh --tier live --profile smoke     # fast live rehearsal
#   scripts/release-gate.sh --tier static --ci              # CI mode (no live)
#   scripts/release-gate.sh --tier docs                     # the doc-reading rows, on a machine that has doc/
#   scripts/release-gate.sh --list                          # show every check (person; marks doc rows)
#   scripts/release-gate.sh --list=tsv                      # same declarations, machine: tier/id/command/doc
#   scripts/release-gate.sh --list=plan                     # machine: id/tier/class (code|doc|always)
#   scripts/release-gate.sh --tier all --version v0.7.5 \
#     --reuse-report tmp/release-gate-20261213-031500/summary.json
#                                                          # rerun only what the change set reaches
#
# Parallel static tier
# --------------------
#   scripts/release-gate.sh --tier static --parallel 6      # the same rows, 6 at a time
#
# The static rows do not read each other: none of them consumes another row's log or
# artifacts, so `--parallel N` runs N of them at once, each in its own process in the same
# worktree. It changes *when* a row runs, never *what* it asks — the report keeps
# declaration order (a row's record is created when it is queued and filled in when the
# batch finishes), a row that fails is still FAIL with its own log and tail, and `--only` /
# `--skip` / exit-3-as-N/A work exactly as before. A row that touches state another row
# reads — a `git worktree`, the worktree's own dirtiness — is declared `serial` (a marker
# argument, like `doc`) and runs alone at declaration time.
#
# Why it exists: on 2026-12-12 a full `--tier all` run took 31 minutes, 20 of them walking
# 42 static rows one at a time, and a row that reds at minute 19 throws away the 19 that
# passed. The same list at six at a time is bounded by its slowest row (s07) rather than by
# their sum. Without the flag nothing changes: one row at a time, in declaration order.
#
# Reusing a report (--reuse-report)
# ---------------------------------
# A release is gated on one commit, and a commit that only writes the release notes pays
# for the whole list again: v0.7.4 was gated twice, 31 minutes each, to learn what the
# first run already knew about the code. `--reuse-report <summary.json>` borrows the rows
# the change set cannot reach. The run still measures its own tree (code_digest), still
# runs every row whose evidence is about *this moment* rather than about bytes — the
# release text, the deployment, the engineering documents in the working tree — and
# records the rest as REUSED, naming the report it borrowed from.
#
# Two declarations decide what may be borrowed, and neither is this file's opinion:
# `scripts/release-gate/row-deps.tsv` says which rows a changed path reaches, and
# `scripts/release-gate/report-reuse.sh` refuses the reuse when the source report is not
# evidence for this tree — another version, another tier or profile, older than 72h, not
# an ancestor of HEAD, a dirty tree, or a changed path the table does not name. A refusal
# is one sentence on stderr and exit 2; it never falls back to a full run, because a run
# that silently starts over hides the only interesting question (why the evidence did not
# travel). The live tier is not trusted, it is re-measured: l01.readyz, l02.served-
# fingerprint and l03/l04 always run, and l02 compares the served bundle against the
# fingerprint the borrowed build recorded — the report's claim about the deployment.
#
# Live tier environment (never committed — this script holds no host or secret):
#   RGX_BASE                 platform base URL of the deployment under test
#   RGX_USER / RGX_PASSWORD  an admin account on that deployment
#   RGX_ENGINE               optional engine base URL (some suites read it)
#   RGX_GATE_DEPLOY_CMD      optional command that (re)deploys the artifact
#   RGX_GATE_LIVE_DIR        where the live suites live (default localenv/probes)
#   RGX_GATE_TMP_DIR         where the ad-hoc probes live (default tmp)
#   RGX_GATE_SUITE_DIR       where the repository's own live suites live
#                            (default scripts/release-gate/live) — scripts tracked here,
#                            unlike the probes above, must run on any deployment
#   RGX_GATE_MAX_AGE_HOURS   how long a report stays valid for a tag (default 72)
#   RGX_GATE_LOG_CMD         command whose stdout is the deployment log, read before and
#                            after the suites (l03/l04). Without it a live run cannot say
#                            whether it left an ERROR behind, so the rows are INCOMPLETE —
#                            never a pass (doc/324 §7.3, doc/325).
#   RGX_GATE_LOG_ERROR_PATTERN  the fixed string counted as an error line
#                            (default `"level":"ERROR"`, this service's JSON logs)
#
# Enforcement lives in `scripts/git-hooks/pre-push`: a `v*` tag will not leave
# this machine without a PASS/A-passing report whose `git.rev` is the tagged
# commit, whose version matches the tag, and whose served fingerprint equals the
# built one. See `doc/environment/verification/46_*.md` for the full rationale.
set -uo pipefail

ROOT=$(cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT" || exit 2

GATE_SCHEMA="rgx.release-gate.v1"
GATE_VERSION="1.0.0"

# Rows whose evidence is about *this moment* rather than about the bytes at a commit:
# they always run, so `--reuse-report` can never borrow one. `doc` rows (a marker where
# the row is declared) are the other half of the rule — a digest cannot see a document in
# the working tree. Everything else is `code`: borrowable when the change set cannot
# reach it. `--list=plan` publishes exactly this classification, and it lives here rather
# than in report-reuse.sh because the labels are facts about *these* rows.
ROW_ALWAYS=" s10.changelog s11.release-notes s24.doc-present s22.clean-clone l01.readyz l02.served-fingerprint l03.errors-baseline l04.no-new-errors live.preflight.model-gateway "
# (A row in this list is never *borrowed*. s24 may still be deferred by the ledger rule
# below — a deferral is this run declining to look and saying so; a borrow is another run's
# evidence standing in for this one, and a document in the working tree is not in any
# digest, which is the whole reason that list exists.)
# Rows whose subject is the gate's own instruments, never the release (manual §11.3 P1): ten
# selftests that answer "does this tool still refuse what it refuses". They run whenever
# scripts/** or the Makefile moved since the release before this tree, and record a
# printed deferral when it did not — the bytes would be re-proven, not proven. The list is
# an id set rather than a `run_check` marker because two of these descriptions wrap across
# lines, and a marker argument cannot be appended to a declaration it cannot see the end of.
# A typo here would silently stop deferring, so the ids are validated against the declared
# rows below.
ROW_BYNEED=" s12.gate-selftest s16a.probes-selftest s16b.log-error-delta-selftest s22.clean-clone s38.ci-signal s39.tag-provenance s40.report-verify s27.perf-selftest s41.reuse-table s42.tag-evidence "
byneed_row() { case "$ROW_BYNEED" in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

# The ledger family (manual §11.3 P3): ten rows whose subject is the evaluation ledgers
# themselves — `doc/develop/301`, `304`, `305`, `321`, `doc/specification/00`, the develop
# index — plus the tools that read them. `.gitignore` keeps almost all of `doc/` out of the
# index (only `doc/specification/api/**` and `doc/user/**` ship), so `git diff <base>..HEAD`
# cannot see the half of their input that changes most often. A by-need rule written on git
# alone would defer them forever, and a row that never runs is not evidence — so the
# document half is fingerprinted by `ledger-digest.py`, and the fingerprint only counts
# when an earlier report says the row passed on exactly that fingerprint.
#
# One row per line: id | tracked inputs | document specs (`f:` file, `d:` dir, `g:` glob).
# The tracked side matters just as much: a change to the closed set of report codes, to
# goldtool, or to the reader script itself can turn the same ledger red, and no fingerprint
# of `doc/` would notice.
ROW_LEDGER_INPUTS='
s13.assurance-gold|internal/service/report_codes.go internal/service/report_release_gate.go scripts/release-gate/assurance.sh|g:doc/develop/301-*.md g:doc/specification/12_*
s14.assurance-quality|internal/service/report_quality_selfcheck.go cmd/assurance scripts/release-gate/assurance-quality.sh|g:doc/develop/301-*.md g:doc/develop/305-*.md
s15.kc2-prereg|cmd/goldtool internal/service/testdata/gold/prereg scripts/release-gate/kc2-prereg.sh|g:doc/develop/301-*.md g:doc/develop/305-*.md
s17.adjudicate|cmd/goldtool scripts/release-gate/adjudicate.sh|g:doc/develop/304-*.md f:doc/operations/gold-labeling-manual.md
s18.docs-ledger|internal/handler/report.go scripts/release-gate/docs-ledger.sh|d:doc/develop g:doc/specification/00_*
s19.docs-ledger-snapshot|scripts/release-gate/docs-ledger-snapshot.sh scripts/release-gate/docs-ledger.json|g:doc/develop/*.md
s21.blind-packet|cmd/goldtool scripts/release-gate/blind-packet.sh|g:doc/develop/301-*.md g:doc/develop/304-*.md f:doc/operations/gold-labeling-manual.md
s23.candidate-key|cmd/goldtool scripts/release-gate/candidate-key.sh|g:doc/develop/301-*.md g:doc/develop/304-*.md f:doc/operations/gold-labeling-manual.md
s24.doc-present|scripts/release-gate/doc-present.sh|d:doc
s37.develop-index|scripts/release-gate/develop-index.sh|d:doc/develop
'
ledger_rows() { printf '%s' "$ROW_LEDGER_INPUTS" | cut -d'|' -f1 | tr '\n' ' '; }
STAMP=$(date +%Y%m%d-%H%M%S)

TIER="all"
PROFILE="release"
VERSION=""
BASE=""
LABEL=""
CI=0
OUT=""
ONLY=""
SKIP=""
LIST=0
LIST_FMT=""
REUSE_REPORT=""
CODE_DIGEST=""
CODE_FILES=""
REUSE_IDS=""
REUSE_SOURCE=""
REUSE_SOURCE_REV=""
REUSE_SOURCE_FINISHED=""
REUSE_ORIGIN_REV=""
REUSE_ORIGIN_FINISHED=""
REUSE_FRONTEND_ASSET=""
REUSE_CHANGED=()
REUSED_COUNT=0
ABORTED=0
PARALLEL="${RGX_GATE_PARALLEL:-1}"
WORKER_JOB=""

usage() {
  sed -n '3,142p' "$0" | sed 's/^# \{0,1\}//'
  exit "${1:-0}"
}

while [ $# -gt 0 ]; do
  case "$1" in
    --tier) TIER="${2:-}"; shift 2 ;;
    --tier=*) TIER="${1#*=}"; shift ;;
    --profile) PROFILE="${2:-}"; shift 2 ;;
    --profile=*) PROFILE="${1#*=}"; shift ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --base) BASE="${2:-}"; shift 2 ;;
    --base=*) BASE="${1#*=}"; shift ;;
    --label) LABEL="${2:-}"; shift 2 ;;
    --label=*) LABEL="${1#*=}"; shift ;;
    --out) OUT="${2:-}"; shift 2 ;;
    --out=*) OUT="${1#*=}"; shift ;;
    --only) ONLY="${ONLY:+$ONLY,}${2:-}"; shift 2 ;;
    --only=*) ONLY="${ONLY:+$ONLY,}${1#*=}"; shift ;;
    --skip) SKIP="${SKIP:+$SKIP,}${2:-}"; shift 2 ;;
    --skip=*) SKIP="${SKIP:+$SKIP,}${1#*=}"; shift ;;
    --ci) CI=1; shift ;;
    --parallel) PARALLEL="${2:-}"; shift 2 ;;
    --parallel=*) PARALLEL="${1#*=}"; shift ;;
    # internal: run one queued row from the parallel batch (see queue_check/flush_parallel_static)
    --worker-job) WORKER_JOB="${2:-}"; shift 2 ;;
    --worker-job=*) WORKER_JOB="${1#*=}"; shift ;;
    --reuse-report) REUSE_REPORT="${2:-}"; shift 2 ;;
    --reuse-report=*) REUSE_REPORT="${1#*=}"; shift ;;
    --list) LIST=1; shift ;;
    --list=tsv) LIST=1; LIST_FMT=tsv; shift ;;
    --list=plan) LIST=1; LIST_FMT=plan; shift ;;
    -h|--help) usage 0 ;;
    *) echo "release-gate: unknown argument: $1" >&2; usage 2 ;;
  esac
done

# `docs` is a tier of its own and is NOT part of `all`: every row in it opens a file under
# `doc/`, and `.gitignore` keeps almost all of `doc/` out of the index (only
# `doc/specification/api/**` and `doc/user/**` ship). A release therefore must never depend on
# that tier — 2026-12-15, on a runner whose checkout carries no `doc/`, these rows answered
# "not applicable" and a release run printed a report about documents it could not open.
# The rows still exist, because the ledgers they check are real work; they are just not a
# gate a release has to pass. Run them by hand: `--tier docs`.
case "$TIER" in static|build|live|docs|all) : ;; *) echo "release-gate: --tier must be static|build|live|docs|all" >&2; exit 2 ;; esac
case "$PROFILE" in release|smoke) : ;; *) echo "release-gate: --profile must be release|smoke" >&2; exit 2 ;; esac
if [ "$CI" = "1" ]; then
  case "$TIER" in live) echo "release-gate: --ci cannot run the live tier (no deployment, no browsers)" >&2; exit 2 ;; esac
fi
if [ -n "$VERSION" ] && [ "${VERSION#v}" = "$VERSION" ]; then
  VERSION="v$VERSION"
fi
case "$PARALLEL" in
  ''|*[!0-9]*) echo "release-gate: --parallel must be a number (got '$PARALLEL')" >&2; exit 2 ;;
esac
[ "$PARALLEL" -ge 1 ] || { echo "release-gate: --parallel must be at least 1" >&2; exit 2; }
if [ -n "$REUSE_REPORT" ]; then
  # A report's rows are about one release: the release-text rows (s10/s11) ask whether
  # *this version's* text is there, so a reuse without a version would compare nothing.
  if [ -z "$VERSION" ]; then
    echo "release-gate: --reuse-report needs --version (the rows a report lends are about one release)" >&2
    exit 2
  fi
  if [ ! -f "$REUSE_REPORT" ]; then
    echo "release-gate: --reuse-report: there is no report at $REUSE_REPORT" >&2
    exit 2
  fi
fi

OUT="${OUT:-tmp/release-gate-$STAMP}"
mkdir -p "$OUT/checks" || { echo "release-gate: cannot create $OUT" >&2; exit 2; }

GATE_LIVE="${RGX_GATE_LIVE_DIR:-localenv/probes}"
GATE_TMP="${RGX_GATE_TMP_DIR:-tmp}"
GATE_SUITE="${RGX_GATE_SUITE_DIR:-scripts/release-gate/live}"
export GATE_LIVE GATE_TMP GATE_SUITE

# Rows run Python (contract auditors, drills, probes). A Windows console hands the
# child a GBK stdout, and any row that prints `✓` or CJK then dies with
# `UnicodeEncodeError` — a red about the terminal, recorded as a red about the code.
# The gate declares UTF-8 for every row instead of asking each one to do it.
export PYTHONIOENCODING=utf-8
export PYTHONUTF8=1

# `command -v python3` on Windows can resolve to the Store alias, which exits
# 49 and prints nothing; probe each candidate instead of trusting the name.
pick_python() {
  local c p
  for c in python3 python py; do
    p=$(command -v "$c" 2>/dev/null) || continue
    if "$p" -c 'import sys' >/dev/null 2>&1; then
      printf '%s\n' "$p"
      return 0
    fi
  done
  return 0
}
PYTHON=$(pick_python)

# ── records ──────────────────────────────────────────────────────────────
R_ID=(); R_TIER=(); R_REQ=(); R_STATUS=(); R_SECS=(); R_LOG=(); R_NOTE=()
RUNS=0

record() { # id tier required status seconds log note
  R_ID+=("$1"); R_TIER+=("$2"); R_REQ+=("$3"); R_STATUS+=("$4")
  R_SECS+=("$5"); R_LOG+=("$6"); R_NOTE+=("${7:-}")
}

note_ok() { printf '      %s\n' "$1"; }

tier_selected() {
  # `all` is the release: static + build + live. `docs` is deliberately excluded — see the
  # `--tier` validation above for why a document must not decide whether a release ships.
  case "$TIER" in
    all) [ "$1" != "docs" ] ;;
    *) [ "$TIER" = "$1" ] ;;
  esac
}

should_run() { # id
  local id="$1"
  if [ -n "$ONLY" ]; then
    case ",$ONLY," in *",$id,"*) : ;; *) return 1 ;; esac
  fi
  if [ -n "$SKIP" ]; then
    case ",$SKIP," in *",$id,"*) return 1 ;; esac
  fi
  return 0
}

# reuse_permitted <id>: may this row's evidence be borrowed? The list is decided by
# report-reuse.sh (see the block before the tiers) and never here — a row declared
# `always` or `doc` is never on it, and an empty list means "run everything".
reuse_permitted() { # id
  [ -n "$REUSE_IDS" ] || return 1
  case ",$REUSE_IDS," in *",$1,"*) return 0 ;; esac
  return 1
}

# ── E98: a selection that selects nothing is a usage error, not a pass ──────
# `--only=s16,s19` used to match nothing (ids are `s16.probes-selfcheck`, not `s16`),
# every check was recorded as SKIP, `required` came out 0/0 and the gate printed PASS.
# `releasable` stayed false, so nothing could ship on it — but a report that says PASS
# without having run a check is exactly the reading this whole file exists to prevent.
#
# Three rules, and they are the *only* place selection is validated:
#   ① the id set is derived from this file (the `run_check`/`run_suite` calls), not typed
#      a second time, so a new check is known the moment it is declared;
#   ② an `--only` token that names no check is exit 2 and prints the whole id list — a
#      prefix is a typo, not a shorthand, and silently ignoring it is how s19 stopped
#      running;
#   ③ a selection that ends up empty (either way, including `--only X --skip X`) is exit 2
#      as well; and if the run somehow still reaches the verdict with RUNS=0, the summary
#      refuses to print PASS (the guard after the verdict closes that hole).
SELF="$(cd -- "$(dirname -- "$0")" 2>/dev/null && pwd)/$(basename -- "$0")"
known_ids() {
  {
    grep -oE '^[[:space:]]*run_(check|suite)[[:space:]]+"[^"]+"' "$SELF" \
      | sed -E 's/.*"([^"]+)"$/\1/' \
      | grep -v '\$'   # `run_suite "$sid"` in the manifest loop is not an id
    # Live suites are declared in a manifest, not in this file. Rule ① says the id set is
    # derived, not typed twice — and the manifest is where those ids are declared. Without
    # this line `--only live.api.report` is exit 2, so the only way to re-run one live row
    # is to run every live row (2026-12-02, while moving E192's probes into the repository).
    awk -F'\t' '$1 ~ /^[a-z]/ && NF >= 5 { print $1 }' \
      "$ROOT/scripts/release-gate/suites.tsv" 2>/dev/null
  } | sort -u
}
split_ids() {
  printf '%s' "$1" | tr ',' '\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//' | sed '/^$/d'
}
# list_tsv prints one line per declared row: tier<TAB>id<TAB>command<TAB>doc=0|1, read out
# of the `run_check`/`run_suite` calls in this file. `--list=tsv` and `--list=plan` are two
# projections of it, so a row that is added or renamed appears in both by construction.
list_tsv() {
  local bs
  bs=$(printf '\134')
  BS="$bs" awk '
    {
      cont = (substr($0, length($0)) == ENVIRON["BS"])
      buf = buf (cont ? substr($0, 1, length($0) - 1) : $0) " "
      if (cont) next
      # A comment can quote the call shape (`run_check "id" ...`) to explain it; the
      # declaration is the only thing that starts the line with the function name.
      if (buf ~ /^[[:space:]]*#/) { buf = ""; next }
      n = split(buf, f, "\"")
      if (n >= 7 && f[1] ~ /run_(check|suite)[[:space:]]+$/ && f[2] !~ /\$/) {
        isdoc = 0
        if (f[7] ~ /^[[:space:]]*doc([[:space:]]|$)/) { isdoc = 1; sub(/^[[:space:]]*doc[[:space:]]+/, "", f[7]) }
        # `serial` is a marker too, not part of the command (see run_check).
        if (f[7] ~ /^[[:space:]]*serial([[:space:]]|$)/) sub(/^[[:space:]]*serial[[:space:]]+/, "", f[7])
        cmd = f[7]
        for (i = 8; i <= n; i++) cmd = cmd "\"" f[i]
        gsub(/[[:space:]]+/, " ", cmd)
        sub(/^ /, "", cmd); sub(/ $/, "", cmd)
        printf "%s\t%s\t%s\t%d\n", f[4], f[2], cmd, isdoc
      }
      buf = ""
    }
  ' "$SELF"
}

# list_plan prints `<id><TAB><tier><TAB><class>`, the plan a `--reuse-report` run hands to
# report-reuse.sh. `class` says what the row's evidence is about, not what the row costs:
#   always — this moment (the release text, the deployment, the checkout itself: a digest
#            cannot speak for any of them, so the row always runs);
#   doc    — a document in the working tree (the `doc` marker; `doc/` is gitignored, so
#            those bytes are not in the commit and not in the digest);
#   code   — the bytes at the commit, borrowable when the change set cannot reach them.
# The live suites from suites.tsv are appended here (they are declarations in a manifest,
# not in this file) so a reused live tier is not "every row except the ones we forgot".
list_plan() {
  # -F'	' on the first awk: the command column carries spaces, so the default
  # whitespace split puts a fragment of it in $4 and reads every doc row as `code`
  # (it did, for one run).
  { awk -F'	' -v always="$ROW_ALWAYS" '
      {
        cls = "code"
        if ($4 == "1") cls = "doc"
        else if (index(always, " " $2 " ") > 0) cls = "always"
        printf "%s\t%s\t%s\n", $2, $1, cls
      }
    ' <<<"$(list_tsv)"
    awk -F'\t' '$1 ~ /^[a-z]/ && NF >= 5 { printf "%s\tlive\t%s\n", $1, ($1 == "live.preflight.model-gateway" ? "always" : "code") }' \
      "$ROOT/scripts/release-gate/suites.tsv" 2>/dev/null
  }
}

# list_decls prints the declarations as `<id> (<tier>) <command>`, one per line, grouped by
# tier. It is the *same* declarations the tiers run — see the --list branch below.
list_decls() {
  # `--list` prints what the tiers run, read out of the declarations themselves, so a row
  # cannot go missing from it (E120). Two formats: the default one is for a person (tier
  # headers, description, and `doc` for the rows that read the engineering docs), and
  # `--list=tsv` for a script: tier<TAB>id<TAB>command<TAB>doc=0|1. The command matters
  # there because a reader that wants "the rows that read doc/" needs to see which script
  # a row calls; the marker matters because a grep for `doc/` cannot tell a reader from
  # `clean-clone.sh`, which creates a worktree (doc/304 §4 E121).
  local bs tier
  bs=$(printf '\134')
  if [ "${LIST_FMT:-}" = "tsv" ]; then
    list_tsv
    return 0
  fi
  if [ "${LIST_FMT:-}" = "plan" ]; then
    list_plan
    return 0
  fi
  for tier in static build live docs; do
    case "$tier" in
      static) echo "static tier (always required)" ;;
      build)  echo "build tier (required when selected)" ;;
      live)   echo "live tier (required for a releasable run)" ;;
      docs)   echo "docs tier (opt-in, never part of all: these rows open doc/, which .gitignore keeps out of the index; run them with --tier docs)" ;;
    esac
    BS="$bs" awk -v want="$tier" '
      # A declaration may be wrapped with a trailing backslash; the backslash is dropped
      # from the joined line so the printed command is the command, not a backslash.
      {
        cont = (substr($0, length($0)) == ENVIRON["BS"])
        buf = buf (cont ? substr($0, 1, length($0) - 1) : $0) " "
        if (cont) next
        # A comment can quote the call shape (`run_check "id" ...`) to explain it; the
        # declaration is the only thing that starts the line with the function name.
        if (buf ~ /^[[:space:]]*#/) { buf = ""; next }
        n = split(buf, f, "\"")
        if (n >= 7 && f[1] ~ /run_(check|suite)[[:space:]]+$/ && f[4] == want) {
          # The description, not the command: a wrapped `bash -c ...` has quotes inside
          # its command, so the command field is a fragment for exactly the rows whose
          # command someone would most want to see. The description is one sentence.
          desc = f[6]
          gsub(/[[:space:]]+/, " ", desc)
          sub(/^ /, "", desc); sub(/ $/, "", desc)
          tag = f[4]
          if (f[7] ~ /^[[:space:]]*doc([[:space:]]|$)/) tag = tag ", doc"
          if (f[2] !~ /\$/) printf "  %-26s %-26s %s\n", f[2], "(" tag ")", desc
        }
        buf = ""
      }
    ' "$SELF"
  done
}

KNOWN_IDS="$(known_ids)"
# Membership is asked of a *file*, not of a pipe. `printf ... | grep -qxF` under `set -o
# pipefail` reports a found id as unknown: `grep -q` exits at the match, the still-writing
# `printf` gets EPIPE, and the pipeline status turns non-zero although the id is there. The
# window is microseconds wide, so it only bites when the reader wins the race — which is what
# main's CI showed on 2026-12-16: run 49620257352 lost `s28.api-doc` to it (0 s, no log at
# all), and run 49626597150 lost `s36.apicontract-truth` and `s42.tag-evidence` with the
# account "ROW_LEDGER_INPUTS names no check in this file: s23.candidate-key" — over a row
# declared further down this very file. Reproduced on demand with a 20 000-line id list by
# selftest control 17, which fails if these guards ever go back to reading a pipe.
KNOWN_IDS_FILE="$OUT/known-ids.txt"
# Written under a private name and renamed into place, because *every* parallel worker
# recomputes this same list: `>` truncates in place, and a reader landing in that window
# sees a partial file and calls a real id unknown — which is what main CI run 49630766548
# recorded ("ROW_BYNEED names no check in this file: s16a.probes-selftest"). A rename is
# atomic, so a reader sees either the whole previous list or the whole new one.
KNOWN_IDS_TMP="$KNOWN_IDS_FILE.$$"
printf '%s\n' "$KNOWN_IDS" > "$KNOWN_IDS_TMP" && mv -f "$KNOWN_IDS_TMP" "$KNOWN_IDS_FILE"
id_is_known() { grep -qxF -- "$1" "$KNOWN_IDS_FILE"; }

if [ -n "$ONLY" ]; then
  UNKNOWN_ONLY=""
  while IFS= read -r token; do
    [ -n "$token" ] || continue
    id_is_known "$token" || UNKNOWN_ONLY="$UNKNOWN_ONLY $token"
  done <<< "$(split_ids "$ONLY")"
  if [ -n "$UNKNOWN_ONLY" ]; then
    {
      echo "release-gate: --only names no check in this file:$UNKNOWN_ONLY"
      echo "  ids are matched exactly and completely (no prefixes, no fuzzy match) — doc/304 §4 E98."
      echo "  known ids:"
      printf '%s
' "$KNOWN_IDS" | sed 's/^/    /'
    } >&2
    exit 2
  fi
  # A docs row named from a code tier would leave no record at all (run_check checks the
  # row's own tier), so `--only s37.develop-index --tier static` would be a run that quietly
  # checked nothing. Refuse it by name, in both directions: `--tier docs --only s07.go-test-all`
  # is the same mistake read the other way.
  MISPLACED=""
  DOC_TIER_IDS="$(list_tsv | awk -F'	' '$1 == "docs" { print $2 }')"
  DOC_TIER_IDS_FILE="$OUT/doc-tier-ids.txt"
  printf '%s\n' "$DOC_TIER_IDS" > "$DOC_TIER_IDS_FILE.$$" &&
    mv -f "$DOC_TIER_IDS_FILE.$$" "$DOC_TIER_IDS_FILE"
  while IFS= read -r token; do
    [ -n "$token" ] || continue
    if grep -qxF -- "$token" "$DOC_TIER_IDS_FILE"; then
      [ "$TIER" = "docs" ] || MISPLACED="$MISPLACED $token(docs)"
    elif [ "$TIER" = "docs" ] && list_tsv | awk -F'	' -v id="$token" '$2 == id { f = 1 } END { exit !f }'; then
      MISPLACED="$MISPLACED $token(code)"
    fi
  done <<< "$(split_ids "$ONLY")"
  if [ -n "$MISPLACED" ]; then
    {
      echo "release-gate: --only names a check outside the selected tier:$MISPLACED"
      echo "  the docs tier is opt-in and the code tiers never run it: every docs row opens a file"
      echo "  under doc/, and .gitignore keeps nearly all of doc/ out of the index, so a release"
      echo "  must not depend on it. Run the document rows by hand: --tier docs --only <id>"
    } >&2
    exit 2
  fi
  SELECTED=0
  while IFS= read -r token; do
    [ -n "$token" ] || continue
    if should_run "$token"; then SELECTED=$((SELECTED + 1)); fi
  done <<< "$(split_ids "$ONLY")"
  if [ "$SELECTED" -eq 0 ]; then
    {
      echo "release-gate: --only/--skip selected 0 checks out of $(printf '%s
' "$KNOWN_IDS" | grep -c .)"
      echo "  every check --only named is also in --skip: that run would check nothing, so it is"
      echo "  a usage error (exit 2) rather than a PASS with required 0/0."
    } >&2
    exit 2
  fi
fi

# `--skip` gets the same treatment for the same reason, in the quieter direction: a skip
# naming a check that does not exist means the operator believed something was excluded
# when it was not. Say so instead of silently running it.
if [ -n "$SKIP" ]; then
  UNKNOWN_SKIP=""
  while IFS= read -r token; do
    [ -n "$token" ] || continue
    id_is_known "$token" || UNKNOWN_SKIP="$UNKNOWN_SKIP $token"
  done <<< "$(split_ids "$SKIP")"
  if [ -n "$UNKNOWN_SKIP" ]; then
    {
      echo "release-gate: --skip names no check in this file:$UNKNOWN_SKIP"
      echo "  (a skip that matches nothing excluded nothing — doc/304 §4 E98)"
      echo "  known ids:"
      printf '%s
' "$KNOWN_IDS" | sed 's/^/    /'
    } >&2
    exit 2
  fi
fi

# The by-need list is a hand-written id set in a file that declares rows in ten places; an
# id that names no row would defer nothing and say nothing (the failure direction is silent).
UNKNOWN_BYNEED=""
for token in $ROW_BYNEED; do
  id_is_known "$token" || UNKNOWN_BYNEED="$UNKNOWN_BYNEED $token"
done
if [ -n "$UNKNOWN_BYNEED" ]; then
  echo "release-gate: ROW_BYNEED names no check in this file:$UNKNOWN_BYNEED" >&2
  echo "  (a by-need id that matches no row defers nothing, and nothing would ever say so)" >&2
  exit 2
fi
# The ledger table is hand-written for the same reason, with the same failure direction: an
# id that names no row would fingerprint documents nobody reads and defer nothing, silently.
UNKNOWN_LEDGER=""
for token in $(ledger_rows); do
  id_is_known "$token" || UNKNOWN_LEDGER="$UNKNOWN_LEDGER $token"
done
if [ -n "$UNKNOWN_LEDGER" ]; then
  echo "release-gate: ROW_LEDGER_INPUTS names no check in this file:$UNKNOWN_LEDGER" >&2
  echo "  (a ledger id that matches no row defers nothing, and nothing would ever say so)" >&2
  exit 2
fi

# check_body <reads_doc> <desc> <log> <deferrable> <command...>
# One row: run it, classify it, write its log. The in-place path and the parallel worker
# both go through here, so "exit 3 in a --ci run is N/A", the rehearsal note and the log
# header can only mean one thing — a row that runs in the batch is the same row that runs
# alone.
CHK_STATUS=""
CHK_NOTE=""
CHK_SECS=0
check_body() {
  local reads_doc="$1" desc="$2" log="$3" deferrable="$4"
  shift 4
  local t0=$SECONDS rc=0
  # Both are reset first, not just assigned on the way out. Until 2026-12-15 `CHK_NOTE`
  # survived a row's turn, so a PASS row that earned no note of its own left carrying the
  # previous row's (the v0.7.6 static report …084040 has one: a PASS row whose note is the
  # row before it saying N/A). A per-row value that is only ever assigned on some paths is
  # a value the next row inherits; `report-verify.sh` now refuses a report with two rows
  # sharing one note, and this reset is the other half of that refusal.
  CHK_STATUS=""
  CHK_NOTE=""
  CHK_SECS=0
  printf '$ %s

' "$*" > "$log"
  if "$@" >> "$log" 2>&1; then
    CHK_STATUS="PASS"
  else
    rc=$?
    # Exit 3 = "this tree cannot answer this question" (a document the check
    # compares against is not in the checkout). Only a `--ci` run is allowed
    # to record that as N/A; anywhere else it is a failure, because a run that
    # could push a tag must not be able to lose a check by losing its input.
    if [ "$rc" = "3" ] && [ "$deferrable" = "1" ]; then
      # The deferrable row could not look. That is neither a pass (the numerator stays
      # honest) nor a refusal (the machine, not the commit, is what is missing). The note
      # carries the machine's own sentence, and it says `deferred:` so that the tally, the
      # report and report-verify.sh can all tell this N/A from the doc-reading ones — a
      # deferral a reader cannot tell apart from a skip is a lost check (doc/415 F7).
      CHK_STATUS="N/A"
      local why
      why=$(sed -n 's/^prereq: //p' "$log" 2>/dev/null | sed -n '1p')
      [ -n "$why" ] || why=$(tail -3 "$log" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
      CHK_NOTE="$desc — deferred: this machine could not look (${why:-see the log}); the same question is asked again in release.yml, on the built image, before anything is pushed"
    elif [ "$rc" = "3" ] && { [ "$CI" = "1" ] || [ "$TIER" = "docs" ]; }; then
      CHK_STATUS="N/A"
      # The marker has a second use here: an N/A on a doc-reading row should say *why*
      # (the document is not tracked) and name the row that proves it runs where it exists
      # exists, or a reader reads "N/A" as "this check does not matter".
      #
      # `--tier docs` is allowed the same answer as `--ci`: that tier only ever runs where
      # someone asked for the document rows, and "I could not open doc/301" on such a run is
      # a statement about the machine, not about the tree (and the tier is never releasable).
      if [ "$reads_doc" = "1" ]; then
        CHK_NOTE="$desc — N/A: this row reads a document the checkout does not carry (documents are admitted one at a time; see .gitignore); s24.doc-present is the row that proves it runs where the document exists"
      else
        CHK_NOTE="$desc — not applicable in this tree (the check needs something this run does not have; see the log for which one)"
      fi
    else
      CHK_STATUS="FAIL"
      CHK_NOTE="$desc"
    fi
  fi
  # A row that admits it did not read something must say so in the *report*, not only in
  # its log. 2026-12-02: the same commit was 55/55 green in 1063 s and 55/55 green in
  # 2179 s — the first run had never exported RGX_TEST_POSTGRES_DSN, so 41 files' worth of
  # contracts silently skipped, and nothing in summary.md could tell the two runs apart.
  # `pg_scope.sh` prints `REHEARSAL` when the DSN is absent; lift that sentence into the
  # note so the difference shows up where a release is decided.
  if [ "$CHK_STATUS" = "PASS" ] && grep -q '^REHEARSAL' "$log" 2>/dev/null; then
    CHK_NOTE="$desc — rehearsal: $(sed -n 's/^  skipped: //p' "$log" | sed -n '1p')"
  fi
  # The third admission of the same kind (2026-12-15, doc/415 F6): a row may be unable to
  # *look* at all — s31's image-spec.sh prints `prereq: 5 asked, 1 missing, … the contract
  # was not examined, so this is not a verdict about it` before it refuses. Lifting that
  # sentence into the note is what separates "this machine could not ask" from "the bytes
  # differ" for someone reading only the report, and it is the same lift as REHEARSAL above.
  if [ "$CHK_STATUS" = "FAIL" ] && grep -q '^prereq: .*missing' "$log" 2>/dev/null; then
    CHK_NOTE="$desc — $(sed -n 's/^prereq: //p' "$log" | sed -n '1p')"
  fi
  [ -n "$CHK_NOTE" ] || CHK_NOTE="$desc"
  CHK_SECS=$((SECONDS - t0))
}

# run_check <id> <tier> <required 1|0> <description> [doc] [serial] <command...>
run_check() {
  local id="$1" t="$2" req="$3" desc="$4"
  shift 4
  # A row that reads doc/ says so, as a marker argument: `run_check "id" "tier" 1 "desc" doc cmd...`.
  # A document can be absent from a checkout (documents are admitted one at a time; today only the
  # API reference and the user manual are), so such a row answers exit 3 rather than "consistent" and its whole point
  # is that it *ran* somewhere; `--list=tsv` publishes this marker as a fourth column and
  # `doc-present.sh` derives its selection from it (doc/304 §4 E121). The alternative —
  # grep the command for `doc/` — cannot tell a reader from `clean-clone.sh`, which creates a
  # worktree (and therefore cannot be selected by a row that runs inside one).
  #
  # `serial` is the second marker: a row that touches state another static row reads (a `git
  # worktree`, the worktree's own dirtiness) runs here, now, before the parallel batch starts
  # — it is never queued, whatever --parallel says.
  #
  # `deferrable` is the third: the row may answer exit 3 ("I could not look") in *any*
  # profile, and the run records that as N/A without calling it a pass and without turning
  # the verdict into the CI form. It exists for exactly one row (s31), whose inability to
  # look is a fact about the machine, not about the commit — and whose question is asked
  # again, on the built artifact, by release.yml before anything is pushed. s31 defers by
  # its own hand (`image_recipe_unchanged_reason`); the ten instrument rows defer through
  # ROW_BYNEED, before they are ever queued.
  local reads_doc=0 serial=0 deferrable=0
  while [ $# -gt 0 ]; do
    case "$1" in
      doc) reads_doc=1; shift ;;
      serial) serial=1; shift ;;
      deferrable) deferrable=1; shift ;;
      *) break ;;
    esac
  done
  # The docs rows are declared in the same block as the static ones (they share the
  # `serial`/parallel machinery and half their prose), so the block is entered for both
  # tiers and this is where a row decides whether *its* tier was asked for: `--tier static`
  # and `--tier all` never run a document reader, and `--tier docs` never runs code.
  # A row outside the selected tier leaves no record at all — a release report must not
  # carry a line about a document it did not read (2026-12-15).
  tier_selected "$t" || return 0
  if ! should_run "$id"; then
    record "$id" "$t" "0" "SKIP" "0" "" "$desc — deselected (--only/--skip)"
    printf '[SKIP] %-30s %s
' "$id" "$desc"
    return
  fi
  # REUSED is decided before anything runs and before the batch: a row that was
  # borrowed must not be queued, and it must not spend the seconds its log would claim.
  if reuse_permitted "$id"; then
    record "$id" "$t" "$req" "REUSED" "0" "" "$desc — reused from $REUSE_SOURCE @ $REUSE_ORIGIN_REV (evidence finished $REUSE_ORIGIN_FINISHED)"
    REUSED_COUNT=$((REUSED_COUNT + 1))
    printf '[REUSED] %-30s %s\n' "$id" "$desc"
    return
  fi
  # The by-need deferral (manual §11.3 P1) sits before the batch, not inside a tier:
  # a row that will not run must not be queued, and its seconds must not be claimed.
  if [ -n "$BYNEED_WHY" ] && byneed_row "$id"; then
    RUNS=$((RUNS + 1))
    record "$id" "$t" "$req" "SKIP" "0" "" "$desc — deferred: $BYNEED_WHY"
    printf '[SKIP] %-30s %s\n      ---- deferred: %s\n' "$id" "$desc" "$BYNEED_WHY"
    return
  fi
  # The ledger family's deferral (§11.3 P3) is the same shape: not queued, not timed, and
  # the note names the report whose judgement it is borrowing.
  if [ -n "${LEDGER_WHY[$id]:-}" ]; then
    RUNS=$((RUNS + 1))
    record "$id" "$t" "$req" "SKIP" "0" "" "$desc — deferred: ${LEDGER_WHY[$id]}"
    printf '[SKIP] %-30s %s\n      ---- deferred: %s\n' "$id" "$desc" "${LEDGER_WHY[$id]}"
    return
  fi
  if [ "$PARALLEL" -gt 1 ] && [ "$t" = "static" ] && [ "$serial" = "0" ]; then
    queue_check "$id" "$t" "$req" "$desc" "$reads_doc" "$@"
    return
  fi
  local log="$OUT/checks/$id.log"
  printf '[run ] %-30s %s
' "$id" "$desc"
  RUNS=$((RUNS + 1))
  check_body "$reads_doc" "$desc" "$log" "$deferrable" "$@"
  record "$id" "$t" "$req" "$CHK_STATUS" "$CHK_SECS" "$log" "$CHK_NOTE"
  printf '[%s] %-30s %3ss
' "$CHK_STATUS" "$id" "$CHK_SECS"
  # N/A gets its tail shown too: "not applicable" without "which document" is a
  # status nobody can check.
  if [ "$CHK_STATUS" = "FAIL" ] || [ "$CHK_STATUS" = "N/A" ]; then
    echo "      ---- tail of $log ----"
    tail -n 25 "$log" | sed 's/^/      /'
  fi
}

# ── the parallel static batch ────────────────────────────────────────────
# queue_check writes the row's argv to a job file and *reserves* its record at that moment,
# so the report keeps declaration order whichever row finishes first: checks.tsv is
# assembled from the R_* arrays at the end, and the batch only fills in status/seconds/note
# by index. Nothing about a row's meaning depends on the batch.
Q_JOBS=()
Q_IDS=()
Q_IDX=()
queue_check() { # <id> <tier> <req> <desc> <reads_doc> <cmd...>
  local id="$1" t="$2" req="$3" desc="$4" reads_doc="$5"
  shift 5
  tier_selected "$t" || return 0   # same rule as run_check: a docs row is never queued
  local idx=${#R_ID[@]} log="$OUT/checks/$id.log" job="$OUT/checks/$id.job"
  {
    printf '%s
' "$id" "$t" "$req" "$desc" "$reads_doc" "$log"
    printf '%q ' "$@"
    printf '
'
  } > "$job"
  record "$id" "$t" "$req" "QUEUED" "0" "$log" "$desc — in the parallel batch"
  RUNS=$((RUNS + 1))
  Q_JOBS+=("$job")
  Q_IDS+=("$id")
  Q_IDX+=("$idx")
  printf '[para ] %-30s %s
' "$id" "$desc"
}

flush_parallel_static() {
  [ "${#Q_JOBS[@]}" -gt 0 ] || return 0
  printf '
[para] %s static row(s), %s at a time; logs under %s/checks/
'     "${#Q_JOBS[@]}" "$PARALLEL" "$OUT"
  # xargs is the portable limiter (a `jobs | wc -l` watchdog reads an empty job table from
  # inside `$( )`, and `wait -n` is bash 4.3+, i.e. missing on macOS's 3.2).
  # The worker classifies its own row, so it has to be told what the parent was told: without
  # --ci an exit-3 row ("this tree cannot answer this question") is recorded as FAIL in the
  # batch while the very same row run alone is N/A. Found by the first real CI run — the 9
  # document-reading rows went red on a runner whose checkout carries no doc/, each of them
  # saying "N/A under --ci" in its own log (doc/304 §7 item 56).
  local -a w_flags=()
  if [ "$CI" = "1" ]; then w_flags+=(--ci); fi
  # The workers' own stderr goes to one file instead of being swallowed by `|| true`: when a
  # worker dies before it writes a status, its last words are the only account of why.
  printf '%s
' "${Q_IDS[@]}" |
    xargs -P "$PARALLEL" -I@ bash "$SELF" --out "$OUT" ${w_flags[@]+"${w_flags[@]}"} --worker-job @ \
      2> "$OUT/checks/batch.err" || true
  local i idx id job log status secs note
  for i in "${!Q_IDS[@]}"; do
    id="${Q_IDS[$i]}"; job="${Q_JOBS[$i]}"; log="$OUT/checks/$id.log"
    # A worker that died before writing its status is a FAIL, not a missing row: "the batch
    # forgot this check" is exactly the reading a report must never print.
    status="FAIL"; secs="0"
    if [ -f "$job.status" ]; then
      IFS=$'	' read -r status secs note < "$job.status"
    else
      # …but a note that says "see the log" over a log that does not exist tells the reader
      # nothing, and that is what main's CI run 49620257352 recorded for s28.api-doc on
      # 2026-12-16: 0 s, no log file, thirty sibling rows fine. Two sentences are owed here.
      # ① the note must carry what is actually known — the worker exited before the check ran,
      #    so this is a failure of the batch, not a verdict about the code; ② the log the
      # report points at must exist and must say the same, or the tail prints `No such file`
      # and the reader is left holding a red row with no account of it.
      local why
      why=$(tail -n 3 "$OUT/checks/batch.err" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
      note="the parallel worker exited before this check ran (${why:-no stderr from the batch}); a batch-integrity failure, not a verdict about the code"
      [ -f "$log" ] || printf '$ (never ran)\n\n%s\n' "$note" > "$log"
    fi
    idx="${Q_IDX[$i]}"
    R_STATUS[$idx]="$status"
    R_SECS[$idx]="$secs"
    R_NOTE[$idx]="$note"
    printf '[%s] %-30s %3ss
' "$status" "$id" "$secs"
    if [ "$status" = "FAIL" ] || [ "$status" = "N/A" ]; then
      echo "      ---- tail of $log ----"
      tail -n 25 "$log" | sed 's/^/      /'
    fi
    rm -f "$job" "$job.status"
  done
  Q_JOBS=(); Q_IDS=(); Q_IDX=()
}

# run_suite <id> <required> <script> <description> <command>
run_suite() {
  local id="$1" req="$2" script="$3" desc="$4" cmd="$5"
  if ! should_run "$id"; then
    record "$id" "live" "0" "SKIP" "0" "" "$desc — deselected (--only/--skip)"
    printf '[SKIP] %-30s %s\n' "$id" "$desc"
    return
  fi
  if reuse_permitted "$id"; then
    record "$id" "live" "$req" "REUSED" "0" "" "$desc — reused from $REUSE_SOURCE @ $REUSE_ORIGIN_REV (evidence finished $REUSE_ORIGIN_FINISHED)"
    REUSED_COUNT=$((REUSED_COUNT + 1))
    printf '[REUSED] %-30s %s\n' "$id" "$desc"
    return
  fi
  if [ ! -f "$script" ]; then
    record "$id" "live" "$req" "MISSING" "0" "" "$desc — suite script not found: $script"
    printf '[MISS] %-30s missing %s\n' "$id" "$script"
    return
  fi
  local ev="$OUT/evidence/$id"
  mkdir -p "$ev"
  local log="$OUT/checks/$id.log" t0=$SECONDS
  printf '$ %s\n\n' "$cmd" > "$log"
  printf '[run ] %-30s %s\n' "$id" "$desc"
  RUNS=$((RUNS + 1))
  local status="PASS"
  EVIDENCE_DIR="$ev" bash -c "$cmd" >> "$log" 2>&1 || status="FAIL"
  local secs=$((SECONDS - t0))
  record "$id" "live" "$req" "$status" "$secs" "$log" "$desc"
  printf '[%s] %-30s %3ss\n' "$status" "$id" "$secs"
  if [ "$status" = "FAIL" ]; then
    echo "      ---- tail of $log ----"
    tail -n 25 "$log" | sed 's/^/      /'
  fi
}

# ── git facts ────────────────────────────────────────────────────────────
GIT_REV=$(git rev-parse HEAD 2>/dev/null || echo "")
GIT_SHORT=$(git rev-parse --short HEAD 2>/dev/null || echo "")
GIT_BRANCH=$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "")
GIT_TAG=$(git describe --tags --exact-match 2>/dev/null || echo "")
DIRTY_FILES=$(git status --porcelain 2>/dev/null | wc -l | tr -d ' ')
GIT_DIRTY=0
[ "$DIRTY_FILES" != "0" ] && GIT_DIRTY=1
if [ -z "$BASE" ]; then
  BASE=$(git describe --tags --abbrev=0 2>/dev/null || echo "")
fi

# ── the baseline every "by need" row measures against ────────────────────
# Two kinds of row ask a *machine* question rather than a content question: s31 ("can this
# box build the image and serve the contract from it") and the ten instrument selftests
# (manual §11.3 P1). What makes their answer change is a set of paths moving, and both
# measure against the same baseline: the release before this tree. A `--version` run happens
# on the commit that already carries the tag, where BASE == HEAD — "unchanged since" would
# compare a tree with itself and every such row would clear itself, so the baseline is
# rebased onto the release the tag was cut from.
GATE_BASE="$BASE"
if [ -n "$GATE_BASE" ] && [ "$GATE_BASE" = "$GIT_TAG" ]; then
  GATE_BASE=$(git describe --tags --abbrev=0 --match 'v[0-9]*' "${GIT_TAG}^" 2>/dev/null || echo "")
fi

# paths_unchanged_since_base <path>...: true when none of those paths moved between
# GATE_BASE and HEAD. Only a clean tree may defer: a dirty tree's edits are invisible to
# `git diff <base>..HEAD`, so what is on disk could be something this repository has never
# built or run (doc/415 F6/F7).
paths_unchanged_since_base() {
  [ -n "$GATE_BASE" ] || return 1
  [ "$GIT_DIRTY" = "0" ] || return 1
  local moved
  moved=$(git diff --name-only --no-renames "$GATE_BASE..HEAD" -- "$@" 2>/dev/null) || return 1
  [ -z "$moved" ] || return 1
  return 0
}

# image_recipe_unchanged_reason: prints why the image row does not need a rebuild, or
# returns 1 (and prints nothing) when it does. The recipe is what makes that machine
# question's answer change — the Dockerfile and its build context, the module graph, and the
# ignore file that decides what reaches the builder. It is deliberately *not* keyed on
# internal/docs/**: a new endpoint changes the bytes in the binary, but not whether the
# image carries and serves the bytes it was compiled with, which is all this row claims.
image_recipe_unchanged_reason() {
  paths_unchanged_since_base docker go.mod go.sum .dockerignore || return 1
  printf 'the image recipe (docker/**, go.mod, go.sum, .dockerignore) is unchanged since %s, so this recipe has already been compiled and served; the content half of the equation runs on every release as s07 (TestDocsServesCommittedBytes)' "$GATE_BASE"
}

# instrument_selftest_unchanged_reason: the same shape for the ten rows whose subject is the
# gate's own tools rather than the release (manual §11.3 P1). They exist to catch an
# instrument that has stopped refusing what it refuses — a question about scripts/**, which
# no release byte can move. ci.yml runs the whole static tier on every push, so when those
# paths are unchanged the bytes this run would re-prove are the bytes the last green main
# already proved; they run again the moment anything under scripts/ (or the Makefile) moves.
instrument_selftest_unchanged_reason() {
  paths_unchanged_since_base scripts Makefile || return 1
  printf 'the gate instruments (scripts/**, Makefile) are unchanged since %s, so this selftest would re-prove code the previous release already ran; ci.yml runs the whole static tier on every push, and a release requires main CI green' "$GATE_BASE"
}

if [ "$LIST" = "1" ]; then
  # Every row below is read out of the `run_check`/`run_suite` declarations themselves, so a
  # check that is added, renamed or dropped appears here by construction. The heredoc this
  # replaced was a second hand-written list, and it went stale the first time a check was
  # added after it (s23) — the only thing that noticed was selftest.sh's "skip the whole
  # static tier" case, which reads this output (doc/304 §4 E120).
  list_decls
  # The suites line is prose, not a declaration: it is printed for the person reading the
  # default list, and left out of the machine format (a consumer that splits on tabs would
  # otherwise get a one-field line and have to special-case it).
  case "${LIST_FMT:-}" in ""|tsv|plan) ;; *) echo "  + suites from scripts/release-gate/suites.tsv" ;; esac
  exit 0
fi

# P1's answer, computed once: it is the same for all ten rows, and computing it here keeps
# their declarations untouched (a ten-times-repeated `git diff` is also ten chances to differ).
BYNEED_WHY="$(instrument_selftest_unchanged_reason || true)"

# P3's answer, also computed once. All three legs must hold, and each one failing leaves the
# row to run — the safe direction, since the wrong answer here is a row that never runs:
#   * the documents are byte-identical to ones an earlier report already judged, and that
#     report says this row passed on exactly that fingerprint (a fingerprint nobody has
#     judged proves that nothing changed, not that anything holds);
#   * the tracked inputs did not move since GATE_BASE;
#   * the tree is clean (paths_unchanged_since_base's own refusal, doc/415 F6/F7).
# Every family row's fingerprint is recorded in ledger.tsv whether it runs or not: that
# record is the witness the *next* run may defer on. `RGX_GATE_LEDGER_WITNESS` pins one
# report instead of scanning — the selftest and a person re-running a folder use it.
declare -A LEDGER_WHY=()
: > "$OUT/ledger.tsv.$$"
if [ -n "$PYTHON" ]; then
  while IFS='|' read -r l_row l_git l_docs; do
    [ -n "$l_row" ] || continue
    l_meta=$("$PYTHON" scripts/release-gate/ledger-digest.py digest $l_docs 2>/dev/null) || continue
    l_items="${l_meta%%$'\t'*}"; l_digest="${l_meta#*$'\t'}"
    [ "$l_digest" != "none" ] || continue
    printf '%s\t%s\t%s\n' "$l_row" "$l_items" "$l_digest" >> "$OUT/ledger.tsv.$$"
    paths_unchanged_since_base $l_git || continue
    l_wdir="${RGX_GATE_LEDGER_WITNESS:-$(dirname "$OUT")}"
    l_wit=$("$PYTHON" scripts/release-gate/ledger-digest.py witness "$l_row" "$l_digest" \
      --dir "$l_wdir" --exclude "$OUT/summary.json" 2>/dev/null) || continue
    LEDGER_WHY[$l_row]="the documents this row reads ($l_docs) are byte-identical to the ones $l_wit judged PASS on this fingerprint, and the tools behind it ($l_git) are unchanged since $GATE_BASE"
  done <<EOF
$ROW_LEDGER_INPUTS
EOF
  # Renamed into place for the same reason as known-ids.txt: four workers write this table,
  # and a reader in the middle of a refill would see half of it.
  mv -f "$OUT/ledger.tsv.$$" "$OUT/ledger.tsv"
fi
# s24 is the row that proves the ledger rows can read `doc/` at all: it re-runs them in a
# checkout that carries the documents. When every one of them would defer, there is nothing
# left for it to witness — its question is answered by their run, not by its own. A row this
# selection does not run at all (another tier, --only, --skip) is not "deferred", so it keeps
# s24 running rather than lending it an answer it did not give: in a run that does not select
# the nine ledger rows (another tier, --only, --skip) s24 cannot borrow their verdict either.
if [ -n "${LEDGER_WHY[s24.doc-present]:-}" ]; then
  for l_row in $(ledger_rows); do
    case "$l_row" in s24.doc-present|'') continue ;; esac
    if ! should_run "$l_row" || [ -z "${LEDGER_WHY[$l_row]:-}" ]; then unset 'LEDGER_WHY[s24.doc-present]'; break; fi
  done
fi

# ── parallel worker: one queued row, in its own process ──────────────────
# `flush_parallel_static` starts one of these per row; the parent never sees a row's output
# on stdout, only the `<job>.status` file this writes (status, seconds, note).
if [ -n "$WORKER_JOB" ]; then
  w_job="$OUT/checks/$WORKER_JOB.job"
  if [ ! -f "$w_job" ]; then
    echo "release-gate: --worker-job $WORKER_JOB: no such job file ($w_job)" >&2
    exit 2
  fi
  { IFS= read -r w_id; IFS= read -r w_tier; IFS= read -r w_req; IFS= read -r w_desc
    IFS= read -r w_doc; IFS= read -r w_log; IFS= read -r w_cmd; } < "$w_job"
  eval "w_argv=($w_cmd)"
  # 0: nothing this batch carries is deferrable — the marker is used by a build-tier row,
  # and a deferrable row that ran here would have had its status decided by a worker that
  # was never told it could defer.
  check_body "$w_doc" "$w_desc" "$w_log" 0 "${w_argv[@]}"
  printf '%s\t%s\t%s\n' "$CHK_STATUS" "$CHK_SECS" "$(printf '%s' "$CHK_NOTE" | tr '\t' ' ')" > "$w_job.status"
  exit 0
fi

# ── this tree's fingerprint, and what this run may borrow ────────────────
# Both happen before the first row, and both are about this run's own claim rather than
# about any row's:
#   ① code_digest — every tracked blob at HEAD, nothing excluded. The documents that look
#      excludable are inputs to the rows that read them (code-digest.sh says which), so
#      the digest answers exactly one question: is this the same tree?
#   ② with --reuse-report, which rows may be borrowed. The decision is report-reuse.sh's,
#      not this file's: it holds the table, the 72h rule and the ancestor rule. A refusal
#      is one sentence and exit 2 — never a silent fallback to a full run, because that
#      hides the only interesting question (why the evidence did not travel).
digest_kv=$(bash "$ROOT/scripts/release-gate/code-digest.sh" 2>"$OUT/code-digest.err") || digest_kv=""
CODE_DIGEST=$(printf '%s\n' "$digest_kv" | sed -n 's/^code_digest	//p' | sed -n '1p')
CODE_FILES=$(printf '%s\n' "$digest_kv" | sed -n 's/^code_files	//p' | sed -n '1p')
if [ -z "$CODE_DIGEST" ]; then
  echo "release-gate: warning: could not compute code_digest ($(head -1 "$OUT/code-digest.err" 2>/dev/null)) — this report cannot lend rows to a later run" >&2
fi

REUSE_RERUN=()
if [ -n "$REUSE_REPORT" ]; then
  list_plan > "$OUT/reuse-plan.tsv"
  reuse_out=$(bash "$ROOT/scripts/release-gate/report-reuse.sh" \
      --report "$REUSE_REPORT" \
      --plan "$OUT/reuse-plan.tsv" \
      --digest "${CODE_DIGEST:-none}" \
      --version "$VERSION" \
      --tier "$TIER" \
      --profile "$PROFILE" \
      --rev "${GIT_REV:-none}" 2>"$OUT/reuse.err")
  reuse_rc=$?
  if [ "$reuse_rc" != "0" ]; then
    sed -n '1,4p' "$OUT/reuse.err" >&2
    [ -s "$OUT/reuse.err" ] || echo "release-gate: report-reuse.sh refused the reuse (exit $reuse_rc)" >&2
    echo "release-gate: no row was borrowed from $REUSE_REPORT (exit 2 — rerun without --reuse-report for a full run)" >&2
    exit 2
  fi
  # `report-reuse.sh` pins its stream to LF, but this reader is the one that has to be
  # right about a foreign byte: a CR here is invisible in the log and turns every borrowed
  # row back into a re-run (P2's first real run did exactly that — 30 of 31 rows re-ran and
  # the run read as "reuse saved nothing"). Drop it before it can be part of a row id.
  reuse_out=${reuse_out//$'\r'/}
  while IFS=$'\t' read -r k v rest; do
    case "$k" in
      source) REUSE_SOURCE="$v" ;;
      source_rev) REUSE_SOURCE_REV="$v" ;;
      source_finished_at) REUSE_SOURCE_FINISHED="$v" ;;
      origin_rev) REUSE_ORIGIN_REV="$v" ;;
      origin_finished_at) REUSE_ORIGIN_FINISHED="$v" ;;
      artifact) [ "$v" = "frontend_asset" ] && REUSE_FRONTEND_ASSET="$rest" ;;
      changed) REUSE_CHANGED+=("$v") ;;
      reuse) REUSE_IDS="${REUSE_IDS:+$REUSE_IDS,}$v" ;;
      rerun) REUSE_RERUN+=("$v") ;;
    esac
  done <<< "$reuse_out"
  # `report-reuse.sh` speaks for the whole row plan; this run only carries the rows of its own
  # tier. Filtering here is what makes the header's count mean "borrowed *here*" — without it
  # a tier-all report lending to a `--tier static` rerun prints a number no part of the run can
  # account for (the first real run of this feature printed 29 for a list of 30: `wc -l` counts
  # newlines, and 30 comma-separated ids have 29 of them).
  REUSE_IDS=$(printf '%s' "$REUSE_IDS" | tr ',' '\n' | awk -F'\t' -v tier="$TIER" '
      NR == FNR { if (tier == "all" || $2 == tier) keep[$1] = 1; next }
      keep[$1] { out = (out == "" ? $1 : out "," $1) }
      END { print out }' "$OUT/reuse-plan.tsv" -)
  if [ -z "$REUSE_IDS" ]; then
    echo "release-gate: report-reuse.sh permitted no row — refusing a run that borrows nothing (exit 2)" >&2
    exit 2
  fi
  : > "$OUT/reuse-changed.txt"
  for p in "${REUSE_CHANGED[@]}"; do printf '%s\n' "$p" >> "$OUT/reuse-changed.txt"; done
  # The borrowed build's fingerprint becomes "the bundle this gate built": l02 then proves
  # the deployment is serving exactly the artifact the source report built. b03 overwrites
  # this file if the build tier runs here (it does whenever b03 was not borrowed).
  if [ -n "$REUSE_FRONTEND_ASSET" ]; then
    printf '%s\n' "$REUSE_FRONTEND_ASSET" > "$OUT/frontend_asset"
  fi
fi

echo "release-gate v$GATE_VERSION"
echo "  tree      ${GIT_SHORT:-<none>} (branch ${GIT_BRANCH:-?}, dirty files: $DIRTY_FILES)"
echo "  digest    ${CODE_DIGEST:-<none>}${CODE_FILES:+ ($CODE_FILES tracked file(s))}"
if [ -n "$REUSE_IDS" ]; then
  printf '  reuse     %s row(s) borrowed from %s @ %s (evidence %s); %s row(s) re-run here (always/doc rows, and whatever the change set reaches)\n' \
    "$(( $(printf '%s' "$REUSE_IDS" | tr -cd ',' | wc -c) + 1 ))" \
    "$REUSE_SOURCE" "${REUSE_ORIGIN_REV:0:12}" "$REUSE_ORIGIN_FINISHED" "${#REUSE_RERUN[@]}"
  printf '  changed   %s path(s) since %s: %s\n' \
    "${#REUSE_CHANGED[@]}" "${REUSE_ORIGIN_REV:0:12}" \
    "$(printf '%s ' "${REUSE_CHANGED[@]}" | sed 's/ $//')"
fi
echo "  tier      $TIER   profile: $PROFILE${VERSION:+   version: $VERSION}"
if [ "$PARALLEL" -gt 1 ]; then
  echo "  parallel  $PARALLEL static row(s) at a time (serial rows run alone, in order)"
fi
echo "  base      ${BASE:-<no tag>}"
echo "  output    $OUT"
echo

# ── s00: a release run must start from a committed tree ──────────────────
if [ -n "$VERSION" ]; then
  if [ "$GIT_DIRTY" = "1" ]; then
    record "s00.clean-tree" "static" "1" "FAIL" "0" "" "release runs must start from a clean tree ($DIRTY_FILES files changed)"
    cat <<EOF
[s00] FAIL a release run ($VERSION) must start from a committed tree.
      $DIRTY_FILES path(s) differ from HEAD. Commit or stash, then rerun:
        git status --short
      (Dirty-tree runs are allowed without --version: they answer "does this
       tree work", not "may this commit be tagged".)
EOF
    ABORTED=1
  else
    record "s00.clean-tree" "static" "1" "PASS" "0" "" "clean tree"
    echo "[PASS] s00.clean-tree"
  fi
fi

if [ "$ABORTED" = "1" ]; then
  echo
  echo "release gate FAILED before running any check (clean-tree precondition)."
  exit 1
fi

# ── static tier ──────────────────────────────────────────────────────────
# The docs rows live in this block too (their declarations are interleaved with the static
# ones), so the block opens for either tier and every row checks its own tier in run_check.
if tier_selected static || tier_selected docs; then
  # s01a proves the scanner still sees what it claims to see. It exists because it did not:
  # every Chinese-named file was C-quoted by git and skipped by `[ -f ]` in silence, so a tree
  # of 305 Chinese-named documents scanned 7 and printed "clean". A scanner that can be blind
  # is worse than no scanner, because it is trusted (doc/321 §4).
  run_check "s01a.secret-scan-selftest" "static" 1 "the secret scanner still blocks a credential behind a non-ASCII filename through both readers, refuses an empty input set, refuses --all outside the repository root, and refuses a baselined warning that grew (9 cases)" \
    bash scripts/secret-scan.sh --selftest

  # The baseline (doc/403 §9) is what turns "WARNINGS=52, reviewed before push" into a
  # reading: 52 were read once, each with a reason, and the 53rd reds. Before this, the
  # number was the same on every run and nobody was comparing it to anything.
  run_check "s01.secret-scan" "static" 1 "no credential material, and no local-env fingerprint beyond the 58 classified in scripts/release-gate/secret-scan.baseline" \
    bash scripts/secret-scan.sh --all --baseline scripts/release-gate/secret-scan.baseline

  run_check "s02.gofmt-touched" "static" 1 "touched Go files are gofmt-clean (base: ${BASE:-none})" serial \
    bash -c '
      root=$(pwd)
      if [ -z "$1" ]; then echo "no base ref: cannot scope the formatting check"; exit 3; fi
      files=$(git diff --name-only "$1" -- "*.go" | while IFS= read -r f; do [ -f "$root/$f" ] && printf "%s\n" "$f"; done)
      [ -z "$files" ] && { echo "no Go files touched since $1"; exit 0; }
      out=$(printf "%s\n" "$files" | tr "\n" "\0" | xargs -0 gofmt -l 2>/dev/null)
      if [ -n "$out" ]; then echo "gofmt -l:"; echo "$out"; exit 1; fi
      echo "clean: $(printf "%s\n" "$files" | wc -l | tr -d " ") file(s)"
    ' _ "$BASE"

  run_check "s03.go-vet" "static" 1 "go vet (product packages)" go vet ./cmd/... ./internal/...
  run_check "s04.go-build" "static" 1 "go build (product packages)" go build ./cmd/... ./internal/...

  # s07 runs the PostgreSQL contract tests, which catch this shape against a real
  # database — but only when RGX_TEST_POSTGRES_DSN is set, and only after the code
  # compiles. This is the same rule as a static check: the knowledge-ops 500 was a
  # paging read that inherited its count's GROUP BY, which SQLite accepts and
  # PostgreSQL rejects (42803). See cmd/gormguard.
  run_check "s20.gorm-builders" "static" 1 "no count/read builder shared with Group/Select/Distinct/Having/Unscoped" \
    go run ./cmd/gormguard ./internal

  # The invariants that were historically broken by *forgetting a line*, not by
  # writing bad code: a protected route with no RBAC rule, a new permission the
  # matrix never granted, a viewer that grew a write action.
  run_check "s05.route-contracts" "static" 1 "route <-> RBAC registry contracts, role lattice, permission matrix" \
    bash -c 'go test ./internal/router/ -run "Route|Registry|Permission|Access" -count=1 &&
             go test ./internal/db/ -run "PermissionMatrix|RoleLattice|BusinessUserReadIntent|Viewer|RegistryDeclares" -count=1'

  run_check "s06.migrations-append-only" "static" 1 "no destructive DDL added since ${BASE:-none}" \
    bash -c '
      if [ -z "$1" ]; then echo "no base ref: cannot scope the migration check"; exit 3; fi
      diff_out=$(git diff -U0 "$1" -- internal/db/migrate.go internal/db/migrations 2>/dev/null || true)
      bad=$(printf "%s\n" "$diff_out" | grep -E "^\+" | grep -vE "^\+\+\+" \
            | grep -E "DropTable|DropColumn|RenameColumn|DROP TABLE|DROP COLUMN|RENAME COLUMN" || true)
      if [ -n "$bad" ]; then
        echo "destructive DDL added (needs an explicit migration decision, not a silent release):"
        echo "$bad"
        exit 1
      fi
      echo "no destructive DDL added"
    ' _ "$BASE"

  # Full suite. Local `go test ./...` picks up stray non-tracked directories
  # (test-results/... has shipped Go files in extracted toolchains); the product
  # surface is spelled out so the gate means the same thing everywhere.
  # Package-level parallelism is pinned (doc/406 §2.4). On 2026-12-07 the default `-p`
  # (= NumCPU, 32 here) ran the suite into `fatal error: out of memory` in six packages,
  # twice in a row, while the same tree at `-p 2` was green in 370 s; the machine had
  # 11 GB free of 32 GB. A gate that reds because *how many* test binaries link at once
  # does not fit the workstation is red for a reason unrelated to the commit it is
  # judging — and "rerun it until it passes" is exactly the habit this file exists to
  # break. 4 is the default here; RGX_GO_TEST_P exists so a bigger machine can say so.
  run_check "s07.go-test-all" "static" 1 "backend test suite (cmd + internal; ${RGX_GO_TEST_P:-4} packages at a time)" \
    go test ./cmd/... ./internal/... -count=1 -timeout 30m -p "${RGX_GO_TEST_P:-4}"

  # s07 has two halves, and only one of them needs a server. On 2026-12-02 the same commit
  # ran it in 1063 s and in 2179 s, both green: the fast run had never exported
  # RGX_TEST_POSTGRES_DSN, so 42 contract tests in 19 files skipped, and the report looked
  # identical. This row does not re-run those contracts — it reads *one canary* that is
  # SKIP without the DSN and PASS with it (0.14 s), so the report can say which half ran.
  # Four combinations, two of them red: DSN set + skipped (the 1063 s shape) and no DSN +
  # connected (a suite that dialled something else) are both failures; a coherent rehearsal
  # is green and labels itself `REHEARSAL` in the summary note (doc/develop/352 §11).
  # It runs its own selftest first, in the same row, for the same reason `s16a` exists next
  # to `s16`: a reading nobody proved can go red is a reading with a fixed opinion.
  run_check "s07a.pg-contract-scope" "static" 1 "the Postgres half of s07 either ran, or says it was a rehearsal" \
    bash -c 'bash scripts/release-gate/pg_scope.sh --selftest && bash scripts/release-gate/pg_scope.sh'

  # The guard itself is a piece of software: prove it still refuses, and still
  # allows, before trusting a green report from it.
  run_check "s12.gate-selftest" "static" 1 "the tag-push hook still blocks what it should"     bash scripts/release-gate/selftest.sh

  # doc/301 §11.1: the assurance gate has to be a check that can go red, not a promise in
  # a document. G-A2/G-A3/G-A5/G-A6/G-A7 are Go tests and are already inside s07; what
  # s07 cannot see is (a) whether the G-A1 table prints its `n` and Clopper-Pearson bound
  # in a human-readable log, and (b) whether 44117-44123 is registered in all five places,
  # one of which is documentation. Both live here.
  run_check "s13.assurance-gold" "docs" 1 "assurance gate G-A1..A8 (12 rows with n/CP, error-code closed set)" doc bash scripts/release-gate/assurance.sh

  # doc/301 §9.4 says its five self-checks run 「在 CI 里，不靠人」. s07 already runs their Go
  # tests; what s07 cannot see is whether the table reaches a log with `n` on every row,
  # whether each of the five has an observed failing direction, and whether the five
  # sentences are still §9.4's sentences rather than a paraphrase that asks for less.
  run_check "s14.assurance-quality" "docs" 1 "doc/301 §9.4 self-checks (5 rows, fail+unverified probes, sentences verbatim)" doc bash scripts/release-gate/assurance-quality.sh

  run_check "s15.kc2-prereg" "docs" 1 "doc/301 §5.7 KC-2 pre-registration (3 thresholds frozen, bidirectional check, quotes verbatim)" doc bash scripts/release-gate/kc2-prereg.sh

  # doc/304 §7 item 12: the two probes that produced T02's pool and T16's drill were in
  # `localenv/`, which .gitignore excludes — reproducible evidence, un-runnable instrument.
  # They are tracked now, and the price of tracking them is that no file may hold a
  # credential. That refusal, the `--offline` contract and the decoupling are all here.
  run_check "s16.probes-selfcheck" "static" 1 "live probes tracked + credential-free (doc/304 §7 item 12)"     bash scripts/release-gate/probes.sh

  # s16 checks the probes' *shape*; it never edits one. The `--selftest` is the other half:
  # 20 mutations planted in a copy of the tree, each of which must be refused. It ran only
  # when a person remembered to run it, which is the same hole s01a was created to close —
  # a check whose failing direction is never exercised is a check that can only say ok
  # (doc/321 §4). Nightly runs it too: the strings it mutates live in files that drift.
  run_check "s16a.probes-selftest" "static" 1 "the probe contract still refuses 20 planted violations (mutation selftest)"     bash scripts/release-gate/probes.sh --selftest

  # l03/l04 read the deployment log around the live suites. On the workstation the log lives
  # on the host, inside a container, or in a store — so their subject is a *command*, and a
  # command that counts the wrong thing (or counts nothing at all) would quietly make every
  # live run green. Seven hermetic cases pin its failing directions: a delta, a shrunken log,
  # a failing command, a missing command, a compare without a baseline, the shipped default
  # pattern (doc/325).
  run_check "s16b.log-error-delta-selftest" "static" 1 "the live log-delta row can fail (7 hermetic cases)"     bash scripts/release-gate/log-error-delta.sh --selftest

  # doc/304 §7 item 25: T02's chain had one file left that a human transcribed by hand, and the
  # manual said so in as many words (`--adjudication` 是这块里唯一必须人手写的文件). The tool
  # derives it now; this row holds the two halves a `go test` cannot: that the 13 named tests are
  # still there, and that the page people actually read documents the step it used to skip.
  run_check "s17.adjudicate" "docs" 1 "adjudication skeleton derived from the label files (doc/304 §7 item 25)" doc bash scripts/release-gate/adjudicate.sh

  # doc/304 §7 items 2 and 3 are two *rituals* — «top up the evidence column at every
  # milestone», «check §4 once per review» — with no reader. This is the reader. It checks
  # shapes only (a cell is not empty, a status word is one of five, a number runs 1..N, a
  # version descends), never whether the evidence still supports the sentence beside it:
  # that is the review, and a gate that claimed it would be the exact lie §7 item 3 warns of.
  run_check "s18.docs-ledger" "docs" 1 "tracking doc + plan appendix shapes (doc/304 §7 items 2/3, selftest refuses 12 mutations incl. a dangling E citation, a changelog row that lost its date cell in each document, and a governed 305 §5 row out of order or renumbered onto a taken number)" doc bash scripts/release-gate/docs-ledger.sh

  # s18 reads the documents themselves, so a clean checkout (no `doc/`, .gitignore:91) can only
  # answer "N/A". 304 §7 item 26 chose route ① on 2026-11-23: freeze the ledger facts into a
  # tracked snapshot and judge *that* in CI, with a sha256 freshness check against the
  # documents wherever they exist. Without this line, "CI is green" would keep meaning "the
  # ledger was not there to check", which is the gap item 26 named.
  run_check "s19.docs-ledger-snapshot" "docs" 1 "tracked ledger snapshot: schema/closed sets/order + sha256 freshness (doc/304 §7 item 26)" doc bash scripts/release-gate/docs-ledger-snapshot.sh

  # doc/304 §4 E112 named its own gap: the packet rule was held by `go test` alone, and the
  # gate's only goldtool row (`s17.adjudicate`) runs `-run TestAdjudicate`, so eleven blind
  # tests could be deleted without turning anything red. This row is the reader. It holds the
  # tests, the two flags on `--help`, the two refusals in the code, and the manual sentence
  # that says what to read instead of what to ignore — and its selftest proves each of the
  # four can fail, including "the packet silently stops stripping".
  run_check "s21.blind-packet" "docs" 1 "annotation packet: no prior_*/gold_* key, the stub verifies it before writing (doc/304 §4 E112, §7 item 36)" doc bash scripts/release-gate/blind-packet.sh

  # doc/301 §9.1.3 一 says E2's unit is the candidate *row*; the manual has told the annotator
  # to align on (item_id, candidate_index) since v1.2, and until v1.14 the tools keyed on
  # item_id alone — 36 rows read as 30 claims, every gate green (doc/304 §7 item 40). The fix
  # is a Go test set, which is the same gap E112 named: tests can be deleted one at a time and
  # the suite still says ok. So this row holds the named tests (regex derived from the list),
  # the two manual sections a person copies from, and `assemble`'s refusal by name — and, when
  # the real worksheet is on disk, re-derives 36/30 from the file instead of the document.
  run_check "s23.candidate-key" "docs" 1 "candidate row = (item_id, candidate_index): stub writes it, check/kappa refuse to guess it, assemble refuses that side (doc/304 §7 item 40)" doc bash scripts/release-gate/candidate-key.sh

  # doc/310 §12.2 — 生成物新鲜度
  #
  # §12.2 asks CI to regenerate the OpenAPI artifacts and diff. That claim had exactly one
  # implementer (`make swagger-check`) and **no reader**: nothing in this script ran it, so the
  # three files in `internal/docs/` were only ever read by a blank import, which any bytes
  # satisfy. The same shape as E120 (`--list` was a second hand-written list) and E130 ("已闭环
  # （E119）" had no reader): the check existed, the ritual existed, the join did not. §20 A25
  # states the other half ("不修改工作区，能发现缺失/多余/不一致") and is now the row's own
  # `--selftest`, five mutations including the two directions of drift (committed lost an
  # operation / generation carries one the committed file lacks) and a missing artifact.
  #
  # The flags and the pinned version moved into that script, and the Makefile targets call it;
  # two copies of a generator invocation is how the artifacts and the recipe drift apart.
  run_check "s25.openapi-freshness" "static" 1 "the indexed OpenAPI artifacts == a fresh generation, three files, worktree untouched (doc/310 §12.2, §20 A25)" bash scripts/release-gate/openapi.sh

  # doc/310 Phase 3 lists 「检查 API 破坏性变更」 and §20 A21 records it as「具备后续差异检查基础」.
  # The basis arrived with E138/E140 — the spec is generated, committed and freshness-checked —
  # so two comparable documents exist for the first time: the one this commit would ship (the
  # index) and the one a release already shipped (the newest tag carrying the file). A21 stays
  # a hope until something reads both and refuses the losses; that is this row.
  #
  # Seven rules, each a loss a client feels (removed path / operation / operationId / response
  # code, newly required parameter, narrowed enum, changed schema type). Adding a path, an
  # optional parameter, a response code or an enum value is *not* breaking — a gate that reds
  # on a healthy release gets switched off, and then it protects nothing.
  run_check "s26.openapi-breaking" "static" 1 "API compatibility: the indexed spec against the newest released spec, seven rules + written exemptions (doc/310 Phase 3, §20 A21)" bash scripts/release-gate/openapi-breaking.sh

  # doc/301 §5.10 GW-2 (T14) has shipped a harness since E92 — `--selftest` with 28 assertions that
  # prove the numbers can go red — and **no reader**: nothing in this script ran it, so the only
  # thing standing between a narrowed assertion and a green perf report was habit. That is the same
  # shape as E120 (`--list` was a second hand-written list) and E130 (a "closed" row nothing read).
  #
  # E151 adds the reading T14 needed and this row is its reader: a cell short of samples now says
  # *why* (`blocked_by` = skipped_live / sample_plan / upstream_quota) instead of printing one
  # sentence for three different facts. The run that produced the six unmeasured c2/c4 cells was
  # quota-blocked, and the report could not say so — `samples 5 < 20` reads like our own plan.
  # The assertion that matters here is the negative one: those two shortfalls must not print the
  # same string, because the day they do, "upstream would not let us measure" is sold as "we chose
  # not to measure" (doc/304 §4 E146's three kinds of empty, applied to a latency table).
  run_check "s27.perf-selftest" "static" 1 "perf baseline harness still refuses to pass an unmeasured cell, and names which kind of unmeasured it is (doc/301 GW-2, doc/304 §4 E151)" "$PYTHON" scripts/gateway-perf-baseline.py --selftest

  # doc/304 §4 E161: "需要接口开发文档的时候，可以直接取，发给客户". The deliverable existed in
  # three places it could not be taken from — a 674 KB `swagger.json` full of `$ref`s, a running
  # 151 whose docs surface is admin-gated, and a hand-written PDF that would be stale by the next
  # route. This row makes the fourth place real: `doc/specification/api/api-reference.{md,html}`,
  # rendered from the same bytes the binary serves and tracked so a clone carries it.
  #
  # The row's second job matters more than its first. The rendering can only say what the
  # annotations say, and today 616/616 operations still carry the generator's placeholder summary
  # with 0 request bodies — so the document opens with those counts (computed on every run) and
  # calls itself a route contract, not a business interface manual. A gate that only checked
  # "file exists and is fresh" would let that stub ship as "the customer interface doc"; the
  # freshness check plus the printed annotation coverage is what keeps the claim honest, and the
  # day someone annotates a handler the numbers move and this row demands a regeneration.
  run_check "s28.api-doc" "static" 1 "the shipped API reference == a fresh render of the served spec, tracked (not gitignored), with annotation coverage printed (doc/304 §4 E161)" bash scripts/release-gate/api-doc.sh

  # doc/310 §22, doc/304 §4 E162: AGENTS.md 「API 契约（强制）」 says every new or changed
  # endpoint must carry OpenAPI annotations. A sentence in a document is not a check (E129),
  # and 616/616 endpoints today have none — so nothing would have refused the 617th.
  #
  # This row is the ratchet, not a wish: a frozen baseline lists the endpoints still allowed to
  # have no annotation, a **new** endpoint cannot inherit that exemption, and the baseline may
  # only shrink (`--write-baseline` refuses to add a line, so it cannot be used as a silencer).
  # Two rules keep the file from rotting the other way: a baseline entry whose route is gone,
  # or which has meanwhile been annotated, also fails — progress is a diff, not a memory.
  #
  # The PASS line prints `annotated/total` every run. Today it reads `0/616`, which is the
  # honest distance to a real interface manual (doc/304 §7 item 47 is the burn-down plan).
  run_check "s29.openapi-annotations" "static" 1 "no new endpoint ships without a contract: every operation is annotated or in a baseline that may only shrink (doc/310 §22, doc/304 §4 E162)" "$PYTHON" scripts/release-gate/openapi_annotations.py --check

  # doc/310 §18 Phase 3, §22.4 T310-04, doc/304 §4 E163: “发布时附带版本化 OpenAPI 文件”.
  #
  # The sentence is easy to satisfy with any file named right (E126: a path is not a reading).
  # The claim worth checking is three-way byte equality: index (`git show :internal/docs/…`) ==
  # the packaged `api/openapi-<version>.{json,yaml}` == the bytes that occur verbatim inside the
  # shipped binary (Go `//go:embed` stores the file raw). Two consequences matter:
  #   ① a dirty tree cannot ship an uncommitted contract (worktree vs index is asserted);
  #   ② docs.Enabled=false does not mean “the binary knows nothing” — the spec is compiled in,
  #      only the HTTP surface is gated (doc/310 §13.1a).
  # The row builds one native ./cmd/server (no webfs_embed) so the assertion runs on every push
  # rather than only when someone cuts a tag, and then runs 4 mutations + 1 control.
  run_check "s30.release-spec-artifact" "static" 1 "the release package carries the contract its binary compiled in: index bytes == packaged bytes == bytes embedded in the binary (doc/310 §18 Phase 3, T310-04; doc/304 §4 E163)" bash scripts/release/spec-artifact.sh gate

  # doc/develop/313 §7 C8 approved v0.7.0 on condition that upgrade *and* rollback are
  # verified. s06 covers the half where a table or column disappears. The half it cannot
  # see is a column that appears and the previous release cannot fill: AutoMigrate adds
  # `not null` verbatim, and every old insert then fails — on the rollback target, after
  # the fact. Cheap to check statically (a tag-to-worktree struct diff), impossible to
  # notice in review.
  run_check "s32.release-upgrade-rollback" "static" 1 "the previous release can still write: every column added to an existing table since the last release tag is nullable or defaulted (doc/develop/313 §7 C8; the half s06 cannot see) and every written exemption is used" \
    bash scripts/release-gate/migration-window.sh "$BASE"


  # doc/310 §22.5 T310-05 / T310-06, doc/304 §4 E173: the spec told a client *that* an
  # endpoint needs a bearer token, never *which* permission, and never which business codes a
  # failure carries. A client generator can only see machine-readable fields, and prose
  # (`@Description` "需要权限 read:agent") is not one.
  #
  # swag v2 cannot emit an operation-level `@x-` (it files it under `responses`,
  # operationv3.go:163), so the fields are added after generation by
  # `openapi_extensions.py` from two sources that already exist: `accessRules` (the table the
  # middleware enforces) and the `@Failure` descriptions the generator derives from the
  # `httperr` return points.
  #
  # What is checked is *equality with the source*, not presence:
  #   · every operation's `x-ragflow-permission` equals what `accessRules` says for its route,
  #     and an operation with no rule must not carry the key (default-deny is a reading too);
  #   · every operation's `x-error-codes` equals the codes its own failure descriptions name;
  #   · and all three artifacts agree — the JSON is parsed, the `docs.go` template is rendered
  #     and parsed, the YAML is scanned — because "the key is in swagger.json" says nothing
  #     about what `/docs/openapi.json` serves (`docs.go` is the runtime copy, E164's lesson).
  # The check reads `access.go` itself (`--rules`) rather than the writer's dump: comparing an
  # artifact with the tool that produced it is a tautology.
  #
  # The mutations run in the same row (1.6 s) rather than in a ritual: a reader that has never
  # been seen to fail is a reader whose exponent nobody has measured.
  run_check "s33.openapi-contract-extensions" "static" 1 "each operation carries the permission accessRules enforces and the business codes its failures name, in all three artifacts, and 7 mutations of that claim are refused (doc/310 §22.5 T310-05/T310-06; doc/304 §4 E173)" \
    bash -c "\"$PYTHON\" scripts/release-gate/openapi_extensions.py check internal/docs --rules internal/router/access.go && \"$PYTHON\" scripts/release-gate/openapi_extensions.py --selftest"

  # doc/310 §22.5 P-310-13 recorded a defect that "only a human could catch": `deleteRole`
  # advertised three 409xx codes its handler never returns. The fix was a manual grep — a
  # ritual, not a check — and the same drift came back in v1.4 when role reads moved to
  # 404/403 and the annotations did not. `cmd/apicontract -audit-hand` is that check, and it
  # existed for four rounds while every round remembered to run it by hand: the same shape as
  # E120 (`--list` was a second hand-written list) and E130 (a sentence with no reader).
  #
  # Making it a row exposes the blindness it shared with every other scanner: it printed
  # `lies == 0` both when 30 code sets were compared and when none were readable, because the
  # number it reported was the operation count. The audit now floors the *non-vacuous
  # comparison* count — 23 of 32 hand-written operations today: the two OIDC callbacks have no
  # success call for the derivation to follow, and seven name no code and can return none, so
  # their empty-versus-empty result proves nothing — and refuses to call a zero-operation run
  # clean. The four counts must also add up to the operation count, so a counter maintained in
  # two places cannot quietly become the evidence.
  #
  # The row asks both questions the tool can answer, in one process: the committed contract file
  # must equal a fresh derivation from the handlers (`-check`), and each hand-written block must
  # name only codes its handler can reach (`-audit-hand`). The expensive half is the source
  # type-checking (83 s here, paid once), not either verdict — and on the Go side of the chain a
  # stale contract file is the same defect class as the 474-line stale `openapi.d.ts` that s35
  # was added for.
  run_check "s36.apicontract-truth" "static" 1 "the committed contract == a fresh derivation from the handlers, and every hand-written block names only codes its handler can reach; a run with fewer than 23 non-vacuous code sets is not clean (doc/310 §22.5 P-310-13; the ritual that was never a gate)" \
    bash -c 'go run ./cmd/apicontract -check -audit-hand'

  # T310-10 / doc/304 §7 item 48: "how do I turn the docs surface on" was answerable on exactly
  # one machine, because the recipe lived in `localenv/151-test/deploy.sh` — a path `.gitignore`
  # excludes. A prose runbook rots silently, so the recipe is now a script whose selftest reads
  # the variable names out of `internal/config/config.go`: if the product renames
  # `RGX_DOCS_ENABLED`, this row goes red instead of exporting a name nobody reads (E159 shape,
  # which is exactly how the docs surface was dark on 151 for two releases).
  run_check "s34.docs-surface-recipe" "static" 1 "the recipe that enables the /docs surface names only variables the product actually reads, is idempotent, and refuses a stale recipe or a missing env file (doc/304 §4 E174, §7 item 48)" \
    bash -c "bash scripts/enable-docs-surface.sh --selftest"

  run_check "s08.fe-typecheck" "static" 1 "frontend typecheck" bash -c 'cd web && npx tsc -b'
  run_check "s09.fe-test" "static" 1 "frontend unit tests" bash -c 'cd web && npx vitest run --maxWorkers=2'

  # S-6-b (doc/specification/16 §5, doc/322 R-04) says a baseline that can only be
  # refreshed, never compared, is not a controlled baseline. The compare verb existed —
  # `web/package.json` has carried `check:types` — and **no gate called it**, so on
  # 2026-11-29 the committed `openapi.d.ts` was 474 lines behind the spec (an earlier round
  # regenerated swagger but never re-ran `gen:types`) while this suite reported 33/33 PASS.
  # A compare nobody runs is decoration; the caller is what makes the verb a check.
  #
  # Two shapes are deliberately wrong here and both are refused by the Go half
  # (`internal/engdocs/api_type_chain_test.go`, SC-DOC-004): a gate that runs `gen:types`
  # would repair the drift it is supposed to report, and a tree with no row mentioning
  # `check:types` is the regression this row exists to prevent. `npm run` rather than
  # `node scripts/api-types.mjs --check` so the row consumes the pinned wiring, not a copy.
  run_check "s35.fe-types-fresh" "static" 1 "the committed OpenAPI TypeScript baseline still equals a fresh generation from the spec (doc/specification/16 §5 S-6-b; the 474-line stale baseline that 33/33 could not see)"     bash -c 'cd web && npm run --silent check:types'

  # doc/390 §8 records the defect this row answers: README §5 of doc/develop was once
  # overwritten with a copy of doc/341 while rows 355–390 lived in the workspace only, so "the
  # index of the current work" was false for 36 documents and nothing read the table. Writing
  # the rows by hand again (doc/393) does not fix that. This row reads the table: every doc with
  # a number ≥300 has exactly one row, each link resolves, a link-less row must say 占用, and the
  # rows ascend. It never reads the summary cell — that is prose, and a checker that compared it
  # would be comparing it with itself (its selftest refuses four broken indexes plus an absent one).
  run_check "s37.develop-index" "docs" 1 "doc/develop/README.md §5 indexes the band it claims: one ascending row per document ≥300, every link resolves, a reserved number says so (doc/390 §8; the 36 rows that only existed in a workspace)" doc bash scripts/release-gate/develop-index.sh

  # doc/403 §7.3: `ci.yml` was red on every push from 2026-12-05 and it never stopped a
  # release, because preflight only runs this file's static tier and nothing read CI. The
  # new preflight step asks `ci-signal.sh` for one GitHub fact (the newest `ci.yml` run for
  # the commit being released). A step nobody checks is what got us here, so this row asks
  # the script to refuse: green, red, half-finished, absent, unreadable — seven refusals and
  # one control, offline, with `--json` fixtures. The 2026-12-08 addition is the shape that
  # cost the v0.7.4 tag an hour: `ci.yml` also runs on `v*` tags, so the tag's own duplicate
  # run (macOS leg cancelled) was "the newest run" and vetoed a commit whose branch run was
  # green. Two cases now pin it: a red tag run next to a green branch run must pass, and a
  # commit whose only runs are tag runs must be refused with a sentence that says so.
  run_check "s38.ci-signal" "static" 1 "ci-signal.sh refuses a red / half-finished / absent / unreadable CI signal, reads the branch run rather than the tag push's duplicate, and still passes the green control (doc/403 §7.3: a pipeline that cannot make anything more expensive)" \
    bash scripts/release-gate/ci-signal.sh --selftest

  # doc/403 §6, second half: `git push --no-verify` cannot be disabled, so the tag it
  # produces has to be visible afterwards. Every v* tag not named in the baseline must
  # be annotated and carry `Release-Gate: PASS` + `Release-Gate-Commit: <its commit>`;
  # the selftest plants a lightweight tag, a tag without the block and a block naming
  # another commit and requires all three to red — otherwise this row would only be a
  # statement that today's tags happen to look right.
  run_check "s39.tag-provenance" "static" 1 "every v* tag after the baseline says which report let it out (doc/403 §6: the --no-verify road stays open, so the trace has to close it)" \
    bash scripts/release-gate/tag-provenance.sh --selftest

  # doc/403 §7.4: release.yml's preflight no longer re-runs the static tier — it reuses the
  # report of the ci.yml run it just certified. That makes "a report" a certificate, so the
  # checker that lets one speak for a commit has to be able to refuse. This row is its
  # refusal suite: 4 controls and 34 mutations of a good report, each one a different
  # sentence (schema, verdict against its own rows, the required rows that matter, the N/A
  # count, required_total/required_passed, commit, tier, version, ci, dirty tree, 72h
  # freshness, a deferral with no fingerprint behind it). Present-but-invalid answers NO,
  # never "then rerun": a report that cannot be read as evidence must not become a missing
  # one at the first inconvenience.
  run_check "s40.report-verify" "static" 1 "report-verify.sh refuses 34 mutated gate reports with 34 distinct sentences, including the three ways to fake a borrowed row (a reused report is evidence, not a courtesy), two rows sharing one note, the four ways to abuse a deferred row, and a ledger deferral with no fingerprint to point at" \
    bash scripts/release-gate/report-verify.sh --selftest

  # doc/403 §6/§7.4, the hole this closes: release.yml used to trust two lines typed into
  # the tag annotation (`Release-Gate: PASS` + `Release-Gate-Commit:`) and reuse a *static*
  # report without `--require-releasable` — so the one hard requirement for a release (a
  # `--tier all` PASS with `releasable: true`, 手册 §2.2) was verified only on the machine
  # that made the tag, and `workflow_dispatch` skipped provenance entirely. `tag-push.sh` now
  # writes the report into `refs/notes/release-gate` and pushes it with the tag; this row is
  # the reader's refusal suite — a lightweight tag, no block, a block naming another commit,
  # a missing notes ref, a note that is not a release certificate, a report about another
  # tree, and two tags sharing one commit without evicting each other.
  run_check "s42.tag-evidence" "static" 1 "a tag is judged by the report pushed with it, not by the block typed into it (tag-evidence.sh: 4 controls + 9 refusals, including two tags on one commit)"     bash scripts/release-gate/tag-evidence.sh --selftest

  # doc/403 §7.6: a reused row is a row the change set cannot reach, which is a claim about
  # a *table* (row-deps.tsv) rather than about a script — so the table needs a reader that
  # can refuse, and one mechanical audit that keeps it honest. This row is both halves: the
  # selftest puts one mutation on each refusal of report-reuse.sh (a changed path the table
  # does not know, a wrong version, a tier that never ran the rows, a stale or dirty tree, a
  # chain that runs backwards, a report that is not one), and the audit refuses any
  # committed file that mentions a governed document without an entry saying which rows must
  # re-run for it. Without the audit the table is a memory, and a memory is what the next
  # reader silently breaks by quoting `doc/user/` in a new test.
  run_check "s41.reuse-table" "static" 1 "the dependency table behind --reuse-report refuses 21 mutated reuse situations and its audit catches a file that reads a governed document without declaring it" \
    bash -c 'bash scripts/release-gate/report-reuse.sh --selftest && bash scripts/release-gate/report-reuse.sh --audit'

  # doc/304 §7 item 38: "it also passes in a fresh clone" had no entry point — three stumbles
  # in one round, two of them about the method rather than the code. This row runs the entry
  # point that now exists: a worktree of HEAD, one cheap row inside it, `--ci` so the doc
  # half does not run at all (which is what release.yml preflight sees). That is deliberately a *shape*
  # claim — the tool still works — not "this tree is clean": the commit claim belongs to
  # release.yml preflight (fresh checkout, every tag) and to `clean-clone.sh --selftest`
  # (three mutations, including deleting the copied doc/ so a silent N/A turns red).
  # The row it runs inside the worktree is `s16.probes-selfcheck`: cheap, and it reads a
  # tracked directory (`scripts/probes/`), so it proves the inner run judged the *clone*.
  # It used to be s19, a document row — those left the static tier on 2026-12-15.
  run_check "s22.clean-clone" "static" 1 "clean-clone.sh still builds a worktree and runs a row in it (doc/304 §7 item 38)" serial     bash scripts/release-gate/clean-clone.sh --ci -- --only s16.probes-selfcheck

  if [ -n "$VERSION" ]; then
    run_check "s10.changelog" "static" 1 "CHANGELOG.md carries the $VERSION section" \
      bash -c 'grep -qF "## [$1]" <<< "$(git show HEAD:CHANGELOG.md)" || { echo "CHANGELOG.md has no \"## [$1]\" section"; exit 1; }; echo ok' _ "${VERSION#v}"
    run_check "s11.release-notes" "static" 0 "curated release notes for $VERSION (optional)" \
      bash -c '[ -f "$1" ] && { echo "notes: $1"; exit 0; }; echo "no $1: the workflow renders notes from git history"; exit 0' _ ".github/release-notes/$VERSION.md"

  fi
fi

# ── build tier ───────────────────────────────────────────────────────────
# The static batch has to be collected before anything reads the tree again (the build tier
# writes web/dist and the drill's artifacts).
flush_parallel_static

# s24.doc-present moved to the docs tier (2026-12-15) but is still declared here, next to the
# build rows whose shape it watches, so the block opens for either tier.
if tier_selected build || tier_selected docs; then
  run_check "b01.fe-build" "build" 1 "frontend production build" bash -c 'cd web && npm run build'

  DRILL_VERSION="${VERSION:-v0.0.0-drill}"
  run_check "b02.packaging-drill" "build" 1 "packaging rehearsal (scripts/release-drill.sh $DRILL_VERSION)" \
    bash scripts/release-drill.sh "$DRILL_VERSION"
  # The drill is a rehearsal: its artifacts are throwaway and must not linger in
  # the tree a later tier inspects.
  rm -rf dist-drill

  run_check "b03.build-fingerprint" "build" 1 "record the bundle the build produced" \
    bash -c '
      asset=$(sed -n "s/.*src=\"\/assets\/\(index-[^\"]*\.js\)\".*/\1/p" web/dist/index.html | sed -n '1p')
      if [ -z "$asset" ]; then echo "web/dist/index.html names no /assets/index-*.js"; exit 1; fi
      printf "%s\n" "$asset" > "$1/frontend_asset"
      echo "built bundle: $asset"
    ' _ "$OUT"

  run_check "b04.webfs-not-committed" "build" 1 "embedded asset staging stays out of git" \
    bash -c '
      n=$(git ls-files internal/webfs/dist | wc -l | tr -d " ")
      if [ "$n" != "0" ]; then echo "internal/webfs/dist has $n tracked file(s)"; exit 1; fi
      echo "internal/webfs/dist: untracked (gitignored)"
    '

  # The other half of "it also passes in a clean clone" (doc/304 §7 item 39): a checkout that
  # carries doc/ and nothing untracked, where the doc rows must print PASS. It is in the build
  # tier, not static, because of what the item itself says about the trigger — it answers a
  # question that is asked before a release, and it costs ~2.5 minutes (a worktree, an 850KB
  # doc copy, and s13 recompiling cold in it). A loop that runs before every commit should not
  # pay that; `--tier all` does, and that is what a release run is.
  run_check "s24.doc-present" "docs" 1 "the doc rows really run in a checkout that carries doc/ and nothing untracked (doc/304 §7 item 39, needs the docs)" \
    bash scripts/release-gate/doc-present.sh

  # The fourth equation (doc/304 §4 E164, doc/310 §22.4 T310-12): the tarballs carry the
  # committed contract, and so must the *image*, which `docker/Dockerfile` compiles a second
  # time with no earlier check looking at the result. This row builds the image from this tree
  # and asks it over HTTP; `release.yml` asks the *published* per-platform digests the same
  # way, because a local build proves the recipe, not the artifact that was pushed.
  #
  # Scoped by doc/415 F7 to the two things only an image can answer — "this recipe still
  # builds" and "the built image serves the bytes its own binary carries" — because the
  # content question ("is the committed spec the one being served?") is asked every release,
  # in a second, by s07's TestDocsServesCommittedBytes. Two ways to arrive at the same
  # honest non-answer, and both are `deferred:` (never a pass, never a refusal):
  #   * the recipe has not moved since the last release — nothing new to learn here;
  #   * this machine cannot look (no docker / no daemon / no probe image / no build start)
  #     — image-spec.sh answers exit 3 for that, and the row carries `deferrable`.
  # A build that *starts* and fails, or bytes that differ, is still a FAIL: those are facts
  # about the commit, not about the laptop.
  S31_DESC="the image built from this tree serves the contract it carries: /docs/openapi.json == the bytes its binary embedded (doc/310 §22.4 T310-12; doc/304 §4 E164)"
  if s31_why=$(image_recipe_unchanged_reason); then
    # RUNS counts a row the gate considered, not only one it measured: the report has to
    # carry this row (a deferred row is a line a reader must see), and a run whose whole
    # selection deferred is not the usage error "nothing was selected" — it is a run that
    # measured nothing and says why. The row stays out of `required X/Y passed` anyway.
    RUNS=$((RUNS + 1))
    record "s31.release-image-spec" "build" "1" "SKIP" "0" "" "$S31_DESC — deferred: $s31_why"
    printf '[SKIP] %-30s %s\n      ---- deferred: %s\n' "s31.release-image-spec" "$S31_DESC" "$s31_why"
  else
    run_check "s31.release-image-spec" "build" 1 "$S31_DESC" deferrable \
      bash scripts/release/image-spec.sh gate "${VERSION:-v0.0.0-image}"
  fi
fi


# ── live tier ────────────────────────────────────────────────────────────
if tier_selected live; then
  # Only export what was actually provided: an empty RGX_ENGINE (or empty
  # credentials) would clobber the suite's own default instead of leaving it.
  [ -n "${RGX_BASE:-}" ] && export RGX_VERIFY_BASE="$RGX_BASE"
  [ -n "${RGX_USER:-}" ] && export RGX_VERIFY_USER="$RGX_USER"
  [ -n "${RGX_PASSWORD:-}" ] && export RGX_VERIFY_PASSWORD="$RGX_PASSWORD"
  [ -n "${RGX_ENGINE:-}" ] && export RGX_ENGINE

  if [ -z "${RGX_BASE:-}" ]; then
    record "l01.readyz" "live" "1" "SKIP" "0" "" "RGX_BASE is not set: no deployment to verify"
    record "l02.served-fingerprint" "live" "1" "SKIP" "0" "" "RGX_BASE is not set: no deployment to verify"
    printf '[SKIP] %-30s RGX_BASE not set\n' "l01.readyz / l02.served-fingerprint"
  else
    # A row only exists when there is a command to run. Until 2026-12-15 this branch recorded
    # `l00.deploy` as SKIP on every run that had a deployment — 28 times in 28 recorded runs,
    # `required=0`, never once executed. A row that never runs is not evidence about the
    # deployment (the evidence is l02's served fingerprint), and counting it inside judgment ⑤
    # made the live tier look one row wider than it is (manual §11.6, doc/develop/417 §5 P1-2).
    # The capability is kept, not deleted: set RGX_GATE_DEPLOY_CMD and this is the first live
    # row again, deploy-then-verify in one pass.
    if [ -n "${RGX_GATE_DEPLOY_CMD:-}" ]; then
      run_check "l00.deploy" "live" 0 "deploy the artifact under test (RGX_GATE_DEPLOY_CMD; this row exists only when it is set)" \
        bash -c "$RGX_GATE_DEPLOY_CMD"
    else
      echo "release-gate: RGX_GATE_DEPLOY_CMD not set — verifying the deployment as it stands (no l00.deploy row)"
    fi

    run_check "l01.readyz" "live" 1 "GET /api/v1/readyz answers ready" \
      bash -c '
        body=$(curl -sf -m 15 "$RGX_BASE/api/v1/readyz") || { echo "readyz did not answer at $RGX_BASE"; exit 1; }
        case "$body" in
          *'"status"'*ready*) echo "readyz: $body"; exit 0 ;;
          *) echo "unexpected readyz body: $body"; exit 1 ;;
        esac
      '

    # The single most valuable live assertion: the browser gets the bundle this
    # gate just built. A rebuild that was never redeployed looks identical in
    # every other check.
    run_check "l02.served-fingerprint" "live" 1 "served bundle == the bundle this gate built" \
      bash -c '
        built_file="$1/frontend_asset"
        built=""
        [ -f "$built_file" ] && built=$(cat "$built_file")
        if [ -z "$built" ]; then
          built=$(sed -n "s/.*src=\"\/assets\/\(index-[^\"]*\.js\)\".*/\1/p" web/dist/index.html | sed -n '1p')
        fi
        served=$(curl -s -m 20 "$RGX_BASE/" | sed -n "s/.*src=\"\/assets\/\(index-[^\"]*\.js\)\".*/\1/p" | sed -n '1p')
        printf "%s\n" "$served" > "$1/served_asset"
        if [ -z "$built" ]; then echo "no built bundle to compare against"; exit 1; fi
        if [ "$built" != "$served" ]; then
          echo "served=${served:-<none>} built=$built"
          echo "the deployment is not running the bundle this gate built; redeploy before tagging"
          exit 1
        fi
        echo "served = built = $served"
      ' _ "$OUT"

    # A green live run is not evidence that it left nothing behind: on 2026-11-28 a 9/9
    # run had logged one `level=ERROR`, a refusal filed as a delivery failure (doc/324).
    # Every other live row is HTTP-shaped, so a recovered panic, a swallowed bookkeeping
    # failure or a refusal logs and passes. These two rows read the deployment's own log
    # and assert the *delta* around the suites — a deployment that has been up for weeks
    # carries old errors, and "this run added none" is the claim worth making.
    if [ -z "${RGX_GATE_LOG_CMD:-}" ]; then
      # Reported as SKIP, not as PASS: the rows are required, so the run comes out
      # INCOMPLETE and cannot be `releasable`. Zero measurement is not a pass.
      record "l03.errors-baseline" "live" "1" "SKIP" "0" "" "RGX_GATE_LOG_CMD not set: the deployment log was never read"
      record "l04.no-new-errors" "live" "1" "SKIP" "0" "" "RGX_GATE_LOG_CMD not set: no delta could be measured"
      printf '[SKIP] %-30s no RGX_GATE_LOG_CMD (the log is not reachable from here)
' "l03.errors-baseline / l04.no-new-errors"
    else
      run_check "l03.errors-baseline" "live" 1 "count the deployment's error lines before the suites run"         bash "$ROOT/scripts/release-gate/log-error-delta.sh" baseline "$OUT"
    fi

    MANIFEST="$ROOT/scripts/release-gate/suites.tsv"
    if [ ! -f "$MANIFEST" ]; then
      record "l03.suites" "live" "1" "MISSING" "0" "" "suite manifest missing: scripts/release-gate/suites.tsv"
    else
      while IFS=$'\t' read -r sid sprofile sscript sdesc scmd; do
        case "$sid" in ''|\#*) continue ;; esac
        case "$sprofile" in
          always|release) req=1 ;;
          *) req=0 ;;
        esac
        if [ "$PROFILE" != "release" ] && [ "$sprofile" = "release" ]; then continue; fi
        run_suite "$sid" "$req" "$sscript" "$sdesc" "$scmd"
      done < "$MANIFEST"
    fi

    if [ -n "${RGX_GATE_LOG_CMD:-}" ]; then
      run_check "l04.no-new-errors" "live" 1 "the suites added no error line to the deployment log"         bash "$ROOT/scripts/release-gate/log-error-delta.sh" compare "$OUT"
    fi
  fi
fi

# ── verdict ──────────────────────────────────────────────────────────────
FAILED=0
INCOMPLETE=0
REQ_TOTAL=0
REQ_PASS=0
NA_COUNT=0
NA_LIST=()
# Rows that did not look, by a rule the report prints (doc/415 F7). Never a pass, never a
# refusal: `deferred_note` is the single predicate three scripts share, and it is a suffix
# on the note rather than a status so that the row still shows the word the machine gave it
# (SKIP when the recipe did not move, N/A when the box could not look).
DEFER_COUNT=0
DEFER_LIST=()
deferred_note() { case "$1" in *" — deferred: "*) return 0 ;; *) return 1 ;; esac; }
REASONS=()
for i in "${!R_ID[@]}"; do
  [ "${R_REQ[$i]}" = "1" ] || continue
  REQ_TOTAL=$((REQ_TOTAL + 1))
  case "${R_STATUS[$i]}" in
    PASS) REQ_PASS=$((REQ_PASS + 1)) ;;
    # A borrowed row counts as a required row that held: the report it came from said so,
    # about the same bytes, and report-reuse.sh refused every case where that is not
    # evidence for this tree. It is never *silent* — the row says REUSED and `reuse` in
    # the summary names the report.
    REUSED) REQ_PASS=$((REQ_PASS + 1)) ;;
    FAIL) FAILED=$((FAILED + 1)); REASONS+=("${R_ID[$i]}: FAIL") ;;
    # N/A is counted apart from both: it is not a pass (the numerator stays
    # honest), and it is not a blocking reason *in a CI run*, which is the only
    # profile that can produce it.
    #
    # Except the deferrable one (doc/415 F7): a row that says `deferred:` did not look
    # because this machine could not, and that is decided by a rule the report prints —
    # "the recipe is unchanged since the last release" or "the machine lacks docker / a
    # daemon / a probe image". It is counted apart from N/A so it neither turns the
    # verdict into the CI form nor counts as a pass, and it is listed by name below.
    N/A)
       if deferred_note "${R_NOTE[$i]}"; then
         DEFER_COUNT=$((DEFER_COUNT + 1)); DEFER_LIST+=("${R_ID[$i]}: ${R_NOTE[$i]#* — deferred: }")
       else
         NA_COUNT=$((NA_COUNT + 1)); NA_LIST+=("${R_ID[$i]}")
       fi ;;
    # A required row recorded SKIP is normally a lost check (`*` below), and it stays one
    # here: the only SKIP that is not is the one the gate itself decided before running —
    # the suffix the row is skipped for is the whole point, so a SKIP without it is still
    # INCOMPLETE.
    SKIP)
       if deferred_note "${R_NOTE[$i]}"; then
         DEFER_COUNT=$((DEFER_COUNT + 1))
         DEFER_LIST+=("${R_ID[$i]}: ${R_NOTE[$i]#* — deferred: }")
       else
         INCOMPLETE=$((INCOMPLETE + 1)); REASONS+=("${R_ID[$i]}: ${R_STATUS[$i]} (nothing says why)")
       fi ;;
    *) INCOMPLETE=$((INCOMPLETE + 1)); REASONS+=("${R_ID[$i]}: ${R_STATUS[$i]}") ;;
  esac
done

# The last line of defence for E98: a run that recorded no check at all is not a PASS,
# whatever route got it here (an empty `--skip` set, a tier with nothing under it).
if [ "$RUNS" -eq 0 ] && [ "$REUSED_COUNT" -eq 0 ]; then
  echo "release-gate: 0 checks ran (tier=$TIER profile=$PROFILE only='$ONLY' skip='$SKIP')" >&2
  echo "  a report with no checks is a usage error (exit 2), not a PASS — nothing was verified" >&2
  exit 2
fi

VERDICT="PASS"
EXIT_CODE=0
if [ "$FAILED" -gt 0 ]; then
  VERDICT="FAIL"; EXIT_CODE=1
elif [ "$INCOMPLETE" -gt 0 ]; then
  VERDICT="INCOMPLETE"; EXIT_CODE=2
elif [ "$NA_COUNT" -gt 0 ]; then
  # The word itself carries the caveat: a report that says `PASS` must be one
  # where every required check had an input and held. `PASS (ci: ...)` cannot be
  # grepped as PASS, cannot satisfy `releasable`, and prints its own shortfall in
  # the verdict line rather than in a footnote below it.
  VERDICT="PASS (ci: $NA_COUNT not applicable)"
  EXIT_CODE=0
fi

FRONTEND_ASSET=""
[ -f "$OUT/frontend_asset" ] && FRONTEND_ASSET=$(cat "$OUT/frontend_asset")
SERVED_ASSET=""
[ -f "$OUT/served_asset" ] && SERVED_ASSET=$(cat "$OUT/served_asset")

RELEASABLE="false"
# A trimmed run (--only/--skip) is a debugging tool: it can be PASS, it can never
# speak for a release, because it did not run the list a release is gated on.
if [ "$VERDICT" = "PASS" ] && [ "$TIER" = "all" ] && [ -n "$VERSION" ] && [ "$GIT_DIRTY" = "0" ] \
   && [ -z "$ONLY" ] && [ -z "$SKIP" ] \
   && [ -n "$FRONTEND_ASSET" ] && [ "$FRONTEND_ASSET" = "$SERVED_ASSET" ]; then
  RELEASABLE="true"
fi

FINISHED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# meta.tsv + checks.tsv are the only interface to the report writer (tabs, no
# quoting rules to get wrong); python turns them into summary.json / summary.md.
{
  printf 'schema\t%s\n' "$GATE_SCHEMA"
  printf 'gate_version\t%s\n' "$GATE_VERSION"
  printf 'finished_at\t%s\n' "$FINISHED_AT"
  printf 'tier\t%s\n' "$TIER"
  printf 'profile\t%s\n' "$PROFILE"
  printf 'label\t%s\n' "${LABEL//$'\t'/ }"
  printf 'version\t%s\n' "$VERSION"
  printf 'base\t%s\n' "$BASE"
  printf 'ci\t%s\n' "$CI"
  printf 'parallel\t%s\n' "$PARALLEL"
  printf 'git_rev\t%s\n' "$GIT_REV"
  printf 'git_short\t%s\n' "$GIT_SHORT"
  printf 'git_branch\t%s\n' "$GIT_BRANCH"
  printf 'git_tag\t%s\n' "$GIT_TAG"
  printf 'git_dirty\t%s\n' "$GIT_DIRTY"
  printf 'git_dirty_files\t%s\n' "$DIRTY_FILES"
  printf 'frontend_asset\t%s\n' "$FRONTEND_ASSET"
  printf 'served_asset\t%s\n' "$SERVED_ASSET"
  printf 'live_base\t%s\n' "${RGX_BASE:-}"
  printf 'code_digest\t%s\n' "$CODE_DIGEST"
  printf 'code_digest_files\t%s\n' "$CODE_FILES"
  printf 'reused\t%s\n' "$REUSED_COUNT"
  printf 'deferred\t%s\n' "$DEFER_COUNT"
  printf 'reuse_report\t%s\n' "$REUSE_REPORT"
  printf 'reuse_source_rev\t%s\n' "$REUSE_SOURCE_REV"
  printf 'reuse_source_finished\t%s\n' "$REUSE_SOURCE_FINISHED"
  printf 'reuse_origin_rev\t%s\n' "$REUSE_ORIGIN_REV"
  printf 'reuse_origin_finished\t%s\n' "$REUSE_ORIGIN_FINISHED"
  printf 'runs\t%s\n' "$RUNS"
  printf 'required_total\t%s\n' "$REQ_TOTAL"
  printf 'required_passed\t%s\n' "$REQ_PASS"
  printf 'verdict\t%s\n' "$VERDICT"
  printf 'releasable\t%s\n' "$RELEASABLE"
  printf 'exit_code\t%s\n' "$EXIT_CODE"
} > "$OUT/meta.tsv"
: > "$OUT/checks.tsv"
for i in "${!R_ID[@]}"; do
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    "${R_ID[$i]}" "${R_TIER[$i]}" "${R_REQ[$i]}" "${R_STATUS[$i]}" "${R_SECS[$i]}" \
    "${R_LOG[$i]}" "$(printf '%s' "${R_NOTE[$i]}" | tr '\t' ' ')" >> "$OUT/checks.tsv"
done

if [ -n "${PYTHON:-}" ]; then
  "$PYTHON" - "$OUT" <<'PY'
import json, os, sys
out = sys.argv[1]
meta = {}
with open(os.path.join(out, "meta.tsv"), encoding="utf-8") as fh:
    for line in fh:
        line = line.rstrip("\n")
        if not line:
            continue
        k, _, v = line.partition("\t")
        meta[k] = v
checks = []
DEFER_MARK = " — deferred: "
def _why(note):
    return note.split(DEFER_MARK, 1)[1] if DEFER_MARK in note else ""
with open(os.path.join(out, "checks.tsv"), encoding="utf-8") as fh:
    for line in fh:
        line = line.rstrip("\n")
        if not line:
            continue
        cid, tier, req, status, secs, log, note = (line.split("\t") + [""] * 7)[:7]
        checks.append({
            "id": cid, "tier": tier, "required": req == "1", "status": status,
            "seconds": int(secs or 0), "log": log, "note": note,
        })
deferred = [{"id": c["id"], "status": c["status"], "why": _why(c["note"])}
            for c in checks if c["required"] and _why(c["note"])]
# The fingerprint every ledger row was judged on (manual §11.3 P3), recorded whether the row
# ran or deferred: `ledger-digest.py witness` reads this field back out of the newest report
# that has it, and only defers a later run on a fingerprint this one already passed.
ledger_inputs = {}
if os.path.exists(os.path.join(out, "ledger.tsv")):
    with open(os.path.join(out, "ledger.tsv"), encoding="utf-8") as fh:
        for line in fh:
            cid, items, digest = (line.rstrip("\n").split("\t") + ["", "", ""])[:3]
            if cid:
                ledger_inputs[cid] = {"items": int(items or 0), "digest": digest}
doc = {
    "schema": meta.get("schema"),
    "gate_version": meta.get("gate_version"),
    "finished_at": meta.get("finished_at"),
    "tier": meta.get("tier"),
    "profile": meta.get("profile"),
    "label": meta.get("label"),
    "version": meta.get("version"),
    "base": meta.get("base"),
    "ci": meta.get("ci") == "1",
    "parallel": int(meta.get("parallel") or 1),
    "git": {
        "rev": meta.get("git_rev"), "short": meta.get("git_short"),
        "branch": meta.get("git_branch"), "tag": meta.get("git_tag"),
        "dirty": meta.get("git_dirty") == "1",
        "dirty_files": int(meta.get("git_dirty_files") or 0),
    },
    "artifacts": {
        "frontend_asset": meta.get("frontend_asset") or None,
        "served_asset": meta.get("served_asset") or None,
    },
    "live_base": meta.get("live_base") or None,
    # What this report is *about*, and what it borrowed. `code_digest` is the tracked tree
    # at `git.rev` (nothing excluded: the documents that look excludable are inputs to the
    # rows that read them); `code_origin` is the earlier tree the borrowed rows were
    # measured on, and is None when nothing was borrowed. report-reuse.sh reads both, and
    # only ever walks `code_origin` backwards — a diff against an older tree is a superset
    # of what the source report had already cleared, which is the safe direction.
    "code_digest": meta.get("code_digest") or None,
    "code_digest_files": int(meta.get("code_digest_files") or 0) or None,
    "code_origin": None,
    "reuse": None,
    "required_total": int(meta.get("required_total") or 0),
    "required_passed": int(meta.get("required_passed") or 0),
    # Rows that did not look, by a rule this report prints. They are not in
    # `required_passed` (the numerator stays honest) and they do not change the verdict.
    "deferred": deferred,
    "ledger_inputs": ledger_inputs,
    "checks": checks,
    "verdict": meta.get("verdict"),
    "releasable": meta.get("releasable") == "true",
    "exit_code": int(meta.get("exit_code") or 0),
}
if meta.get("reuse_report"):
    changed = []
    changed_path = os.path.join(out, "reuse-changed.txt")
    if os.path.exists(changed_path):
        with open(changed_path, encoding="utf-8") as fh:
            changed = [line.rstrip(chr(10)) for line in fh if line.strip()]
    doc["code_origin"] = {
        "rev": meta.get("reuse_origin_rev") or None,
        "finished_at": meta.get("reuse_origin_finished") or None,
    }
    doc["reuse"] = {
        "report": meta.get("reuse_report"),
        "rev": meta.get("reuse_origin_rev") or None,
        "finished_at": meta.get("reuse_origin_finished") or None,
        "source_rev": meta.get("reuse_source_rev") or None,
        "source_finished_at": meta.get("reuse_source_finished") or None,
        "changed": changed,
        "rows": [c["id"] for c in checks if c["status"] == "REUSED"],
    }

with open(os.path.join(out, "summary.json"), "w", encoding="utf-8") as fh:
    json.dump(doc, fh, ensure_ascii=False, indent=2)
    fh.write("\n")

def esc(v):
    return str(v).replace("|", "\\|")

lines = []
lines.append("# 发版门禁报告 — %s" % doc["verdict"])
lines.append("")
lines.append("- 结论：**%s**（releasable=%s，exit=%s）" % (doc["verdict"], str(doc["releasable"]).lower(), doc["exit_code"]))
lines.append("- 层级：%s；画像：%s；版本：%s" % (doc["tier"], doc["profile"], doc["version"] or "—"))
lines.append("- 提交：%s（分支 %s，tag %s，脏文件 %s）" % (
    doc["git"]["short"] or "—", doc["git"]["branch"] or "—", doc["git"]["tag"] or "—", doc["git"]["dirty_files"]))
lines.append("- 对比基线：%s" % (doc["base"] or "—"))
lines.append("- 构建产物：%s；线上产物：%s" % (
    doc["artifacts"]["frontend_asset"] or "—", doc["artifacts"]["served_asset"] or "—"))
_ran = [c for c in doc["checks"] if c["status"] in ("PASS", "FAIL", "REUSED")]
_deferred = [c for c in doc["checks"] if " — deferred: " in (c.get("note") or "")]
lines.append("- 用时/必过项：%s/%s 必过项通过；%s 行里 %s 行跑过（%s 行 deselected，%s 行 deferred）" % (
    doc["required_passed"], doc["required_total"], len(doc["checks"]), len(_ran),
    len(doc["checks"]) - len(_ran) - len(_deferred), len(_deferred)))
if doc["code_digest"]:
    lines.append("- 代码摘要：`%s`（%s 个受管文件，零排除）" % (
        doc["code_digest"], doc["code_digest_files"] or "?"))
else:
    lines.append("- 代码摘要：—（没算出来，这份报告不能借行给下一次运行）")
if doc["reuse"]:
    lines.append("- 复用：%s 行借自 `%s` @ `%s`（证据时间 %s）；变更 %s 条路径：%s" % (
        len(doc["reuse"]["rows"]), doc["reuse"]["report"],
        (doc["reuse"]["rev"] or "?")[:12], doc["reuse"]["finished_at"] or "?",
        len(doc["reuse"]["changed"]),
        ", ".join("`%s`" % p for p in doc["reuse"]["changed"][:8]) or "—"))
lines.append("- 结束时间（UTC）：%s" % doc["finished_at"])
if doc["label"]:
    lines.append("- 备注：%s" % doc["label"])
lines.append("")
lines.append("| 检查 | 层 | 必过 | 结果 | 秒 | 说明 |")
lines.append("| --- | --- | --- | --- | --- | --- |")
for c in doc["checks"]:
    lines.append("| `%s` | %s | %s | **%s** | %d | %s |" % (
        esc(c["id"]), esc(c["tier"]), "是" if c["required"] else "否",
        esc(c["status"]), c["seconds"], esc(c["note"])))
lines.append("")
if doc["deferred"]:
    # Printed after the table, not folded into it: a row that did not look must be readable
    # as such by someone scanning for the verdict, not only by someone who knows what the
    # status word means.
    lines.append("## 这里没测（deferred，%d 项）" % len(doc["deferred"]))
    lines.append("")
    for d in doc["deferred"]:
        lines.append("- `%s`：%s" % (d["id"], d["why"]))
    lines.append("")
    lines.append("这些行不是通过，也不是拒绝：本机没有可看的东西（或配方自上一版未变）。")
    lines.append("同一个问题由 `release.yml` 在推送前对构建出来的镜像再问一次。")
    lines.append("")
lines.append("日志：`%s/checks/`；证据：`%s/evidence/`。" % (out, out))
with open(os.path.join(out, "summary.md"), "w", encoding="utf-8") as fh:
    fh.write("\n".join(lines) + "\n")
print("report: %s/summary.md" % out)
PY
  REPORT_RC=$?
  if [ "$REPORT_RC" != "0" ]; then
    echo "release-gate: report writer failed (exit $REPORT_RC)" >&2
  fi
else
  echo "release-gate: no python on PATH — summary.json not written (a tag push will refuse this run)" >&2
fi

echo
echo "──────────────────────────────────────────────────────────────"
printf 'RELEASE GATE: %s   required %s/%s passed   (tier=%s profile=%s)\n' \
  "$VERDICT" "$REQ_PASS" "$REQ_TOTAL" "$TIER" "$PROFILE"
if [ "${#REASONS[@]}" -gt 0 ]; then
  echo "blocking:"
  for r in "${REASONS[@]}"; do echo "  - $r"; done
fi
if [ "$DEFER_COUNT" -gt 0 ]; then
  printf 'deferred: %s  (not measured here — the rule is printed below, and it is not a pass)\n' "$DEFER_COUNT"
  for r in "${DEFER_LIST[@]}"; do echo "  - $r"; done
  echo "  no deferral is a pass: each row names the rule that let it out, and that rule stops holding as soon as its subject moves"
fi
if [ "$NA_COUNT" -gt 0 ]; then
  printf 'not applicable: %s (this tree carries no doc/ — .gitignore:91 — so these compared code against a document they could not open)\n' "$NA_COUNT"
  for r in "${NA_LIST[@]}"; do echo "  - $r"; done
  echo "  CI may report them as N/A; a release-intent run may not, and would have called them FAIL."
fi
if [ "$RELEASABLE" = "true" ]; then
  echo "releasable: yes  (tag $VERSION on $GIT_SHORT may be pushed)"
else
  echo "releasable: no   ($(
    if [ "$VERDICT" != "PASS" ]; then echo "verdict is $VERDICT";
    elif [ "$TIER" != "all" ]; then echo "tier is $TIER, a release needs --tier all";
    elif [ -z "$VERSION" ]; then echo "no --version given";
    elif [ "$GIT_DIRTY" = "1" ]; then echo "tree is dirty";
    elif [ -n "$ONLY" ] || [ -n "$SKIP" ]; then echo "run was trimmed with --only/--skip";
    elif [ -z "$FRONTEND_ASSET" ] || [ "$FRONTEND_ASSET" != "$SERVED_ASSET" ]; then echo "served bundle != built bundle";
    else echo "unknown"; fi) )"
fi
echo "report: $OUT/summary.md"
exit "$EXIT_CODE"

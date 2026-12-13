#!/usr/bin/env bash
# report-verify.sh — "this gate report is evidence for *this* release", as an exit code.
#
# Why this exists (doc/403 §7.4). Release's `preflight` used to answer one question by
# running the whole static tier again: 16.1 min of a 26.6 min workflow, on a commit whose
# static tier CI had already run. The reuse is only legitimate if the thing being reused
# is checked *as evidence*, not trusted because a file exists — so the report travels from
# the CI run for the exact commit being tagged, and this script decides whether it may
# speak for that commit.
#
# What it refuses, in the order a reader would ask:
#   * is this the gate's own report at all (schema, exit code)?
#   * does it say PASS — and is the PASS honest (required rows actually ran, the counts
#     agree with the rows, an `N/A` count that the verdict line also names)?
#   * is it about this commit (git.rev), this tier, this version, and not a dirty tree?
#   * did it come from CI (a laptop report proves nothing about the tagged bytes)?
#   * is it fresh, and did the rows a release leans on actually run?
#
# A present-but-invalid report is `NO`, never a quiet fallback: "the certificate is wrong"
# and "there is no certificate" have to read differently, or the second one becomes the
# first one whenever it is convenient.
#
# Usage:
#   report-verify.sh <summary.json> [--expect-rev SHA] [--expect-tier static|all]
#                    [--expect-version vX.Y.Z] [--require-ci] [--require-clean]
#                    [--require-releasable] [--max-age-hours N] [--min-checks N]
#                    [--require-row ID]...
#   report-verify.sh --selftest
#
# Exit: 0 the report may speak for this release (one `ok:` line); 1 refused (one `NO:` line);
#       2 usage.
set -uo pipefail

export PYTHONIOENCODING=utf-8
export PYTHONUTF8=1

say() { printf '%s\n' "$*"; }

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

# ── the verdict, shared by the real run and the selftest ─────────────────
# One implementation, so the selftest exercises the code that actually decides.
verify() {
  local py
  py="$(pick_python)"
  if [ -z "$py" ]; then
    say "NO: no python on PATH — a report that cannot be read is not a pass"
    return 1
  fi
  "$py" - "$@" <<'PY'
import json
import re
import sys
from datetime import datetime, timezone

CI_VERDICT = re.compile(r"^PASS \(ci: (\d+) not applicable\)$")
SCHEMA = "rgx.release-gate.v1"


def no(reason):
    print("NO: " + reason)
    sys.exit(1)


argv = sys.argv[1:]
path = None
expect_rev = None
expect_version = None
expect_tier = None
require_ci = False
require_clean = False
require_releasable = False
max_age_hours = 72.0
min_checks = 0
require_rows = []

while argv:
    arg = argv.pop(0)
    if arg in ("-h", "--help"):
        print("usage: report-verify.sh <summary.json> [options]   (see the header of the script)")
        sys.exit(0)
    elif arg == "--expect-rev":
        if not argv:
            no("--expect-rev needs a commit")
        expect_rev = argv.pop(0)
    elif arg == "--expect-version":
        if not argv:
            no("--expect-version needs a version")
        expect_version = argv.pop(0)
    elif arg == "--expect-tier":
        if not argv:
            no("--expect-tier needs a tier")
        expect_tier = argv.pop(0)
    elif arg == "--require-ci":
        require_ci = True
    elif arg == "--require-clean":
        require_clean = True
    elif arg == "--require-releasable":
        require_releasable = True
    elif arg == "--max-age-hours":
        if not argv:
            no("--max-age-hours needs a number")
        try:
            max_age_hours = float(argv.pop(0))
        except ValueError:
            no("--max-age-hours is not a number")
    elif arg == "--min-checks":
        if not argv:
            no("--min-checks needs a number")
        try:
            min_checks = int(argv.pop(0))
        except ValueError:
            no("--min-checks is not an integer")
    elif arg == "--require-row":
        if not argv:
            no("--require-row needs an id")
        require_rows.append(argv.pop(0))
    elif arg.startswith("-"):
        no("unknown option %s" % arg)
    elif path is None:
        path = arg
    else:
        no("unexpected extra argument %s" % arg)

if path is None:
    no("no report given (usage: report-verify.sh <summary.json> [options])")

try:
    with open(path, encoding="utf-8") as handle:
        doc = json.load(handle)
except Exception as exc:
    no("cannot read %s as JSON (%s)" % (path, exc))

if not isinstance(doc, dict):
    no("the report is not a JSON object")

if doc.get("schema") != SCHEMA:
    no("schema is %r, not %r — this is not the gate's report" % (doc.get("schema"), SCHEMA))

# 1. What it says.
verdict = doc.get("verdict") or ""
ci_form = CI_VERDICT.match(verdict)
if verdict != "PASS" and not ci_form:
    no("verdict is %r; only PASS (or the CI form of it) may speak for a release" % verdict)
if doc.get("exit_code") != 0:
    no("exit_code is %r while the verdict says %r" % (doc.get("exit_code"), verdict))
if require_releasable and not (verdict == "PASS" and doc.get("releasable") is True):
    no("releasable is %r and the verdict is %r; this run cannot carry a release"
       % (doc.get("releasable"), verdict))

# 2. Is the PASS honest: do the rows agree with the counts and with the verdict line?
checks = doc.get("checks")
if not isinstance(checks, list) or not checks:
    no("the report carries no rows")
required = [c for c in checks if c.get("required")]
not_applicable = [c for c in required if c.get("status") == "N/A"]

# 2b. REUSED is the one status that stands for a row this run did not run, so it may only
#     appear with a `reuse` block naming it. Both directions are refused: a REUSED row
#     nobody can trace (a borrow that cannot be checked) and a block that names rows the
#     report does not carry as REUSED (a claim wider than the evidence). This is the only
#     place a *borrowed* row is allowed to count as a pass; report-reuse.sh is what decided
#     it could be borrowed, and `gate` wrote both halves from the same list.
reuse = doc.get("reuse")
reused = [c for c in checks if c.get("status") == "REUSED"]
if reused and not isinstance(reuse, dict):
    no("%d row(s) say REUSED but the report carries no reuse block — a borrowed row has to "
       "name the report it borrowed from" % len(reused))
if isinstance(reuse, dict):
    named = reuse.get("rows")
    if not isinstance(named, list) or not named:
        no("the reuse block names no rows — a reuse that borrowed nothing is not a reuse")
    if not reuse.get("report") or not reuse.get("rev"):
        no("the reuse block does not say which report, at which commit, lent these rows")
    row_ids = set(c.get("id") for c in checks)
    for wanted in named:
        if wanted not in row_ids:
            no("the reuse block names row %s, which the report does not carry" % wanted)
    untraced = [c.get("id") for c in reused if c.get("id") not in named]
    if untraced:
        no("row(s) %s say REUSED but the reuse block does not name them"
           % ", ".join(untraced[:6]))
    not_reused = [r for r in named if r not in set(c.get("id") for c in reused)]
    if not_reused:
        no("the reuse block names %s, which the report does not carry as REUSED"
           % ", ".join(not_reused[:6]))
    if not reused:
        no("the reuse block names %d row(s) but no row is REUSED" % len(named))

failed = [c for c in required if c.get("status") not in ("PASS", "N/A", "REUSED")]
if failed:
    no("required rows did not pass: %s"
       % ", ".join("%s=%s" % (c.get("id"), c.get("status")) for c in failed[:6]))
if not_applicable and not ci_form:
    no("%d required row(s) are N/A but the verdict is %r — an N/A run has to say so"
       % (len(not_applicable), verdict))
if ci_form and int(ci_form.group(1)) != len(not_applicable):
    no("the verdict names %s not-applicable row(s), the rows carry %d"
       % (ci_form.group(1), len(not_applicable)))
if doc.get("required_total") != len(required):
    no("required_total is %r but the rows carry %d required row(s)"
       % (doc.get("required_total"), len(required)))
if doc.get("required_passed") != len(required) - len(not_applicable):
    no("required_passed is %r but %d of %d required row(s) are PASS"
       % (doc.get("required_passed"), len(required) - len(not_applicable), len(required)))
if len(checks) < min_checks:
    no("the report carries %d row(s), fewer than the %d this release needs — a trimmed run"
       % (len(checks), min_checks))

# 3. The rows a release leans on, named explicitly: an `--only` run can be PASS and still
#    be exactly the wrong evidence, and its row count alone would not say which row is gone.
by_id = {c.get("id"): c for c in checks}
for wanted in require_rows:
    row = by_id.get(wanted)
    if row is None:
        no("row %s is missing from the report" % wanted)
    if row.get("status") not in ("PASS", "REUSED"):
        no("row %s is %r, not PASS" % (wanted, row.get("status")))

# 4. About which tree.
git = doc.get("git") or {}
rev = (git.get("rev") or "").lower()
if expect_rev is not None:
    if not re.match(r"^[0-9a-f]{40}$", expect_rev.lower()):
        no("--expect-rev is not a full 40-hex commit: %r" % expect_rev)
    if rev != expect_rev.lower():
        no("the report names commit %s, the tree is %s" % (rev[:12] or "?", expect_rev[:12]))
if expect_tier is not None and doc.get("tier") != expect_tier:
    no("tier is %r, expected %r" % (doc.get("tier"), expect_tier))
if expect_version is not None and (doc.get("version") or "") != expect_version:
    no("version is %r, expected %r" % (doc.get("version"), expect_version))

# 5. From where. A report written on someone's laptop says nothing about the bytes a tag
#    points at; the artifact's whole value is that CI ran it on the pushed commit.
if require_ci and doc.get("ci") is not True:
    no("the report was not written by a CI run (ci=%r)" % (doc.get("ci"),))
# The same rule split in two, because one caller has to ask only half of it: the live tier
# is never runnable on a runner (doc/403 §7.4), so the `--tier all` report a release leans
# on is written on a workstation and `ci` is legitimately false — but a report from a dirty
# tree describes bytes that are not in the commit, whoever wrote it (tag-evidence.sh).
if require_ci and git.get("dirty") is not False:
    no("the report was written from a dirty tree (dirty=%r)" % (git.get("dirty"),))
if require_clean and git.get("dirty") is not False:
    no("the report was written from a dirty tree (dirty=%r)" % (git.get("dirty"),))

# 6. How long ago. Staleness is a real failure here: a report from before the last commit
#    is a report about a different tree (the same 72h rule tag-push.sh and pre-push use).
finished = doc.get("finished_at") or ""
try:
    when = datetime.strptime(finished, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
except Exception:
    no("finished_at %r is not a UTC timestamp this script can age" % finished)
age = (datetime.now(timezone.utc) - when).total_seconds() / 3600.0
if age < -1.0:
    no("finished_at is %.1fh in the future — the clock that wrote it is not this clock" % -age)
if age > max_age_hours:
    no("the report is %.1fh old (limit %.0fh) — rerun the gate" % (age, max_age_hours))

print("ok: %s %s %s %s (%.1fh old, %d row(s), %d/%d required%s%s)"
      % (verdict, doc.get("tier"), rev[:12], finished, age, len(checks),
         doc.get("required_passed"), doc.get("required_total"),
         ", %d N/A" % len(not_applicable) if not_applicable else "",
         ", %d reused from %s" % (len(reused), (reuse.get("rev") or "?")[:12])
         if reused else ""))
sys.exit(0)
PY
}

# ── selftest ─────────────────────────────────────────────────────────────
if [ "${1:-}" = "--selftest" ]; then
  say "selftest: can this check refuse? (controls + a mutation per sentence)"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  py="$(pick_python)"
  [ -n "$py" ] || { say "SELFTEST FAIL: no python on PATH"; exit 1; }

  # One good report; every case below mutates a copy of it, so a refusal is always about
  # the single thing that case changed.
  sha=0123456789abcdef0123456789abcdef01234567
  "$py" - "$tmp" "$sha" <<'PY'
import json
import sys
from datetime import datetime, timezone

out, sha = sys.argv[1], sys.argv[2]
now = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
rows = []
for i, (cid, status, required) in enumerate([
        ("s01.secret-scan", "PASS", True),
        ("s07.go-test-all", "PASS", True),
        ("s13.assurance-gold", "N/A", True),
        ("s11.release-notes", "PASS", False)], start=1):
    rows.append({"id": cid, "tier": "static", "required": required, "status": status,
                 "seconds": i, "log": "checks/%s.log" % cid, "note": cid})
required = [r for r in rows if r["required"]]
na = [r for r in required if r["status"] == "N/A"]
doc = {
    "schema": "rgx.release-gate.v1",
    "gate_version": "1.0.0",
    "finished_at": now,
    "tier": "static",
    "profile": "release",
    "label": "",
    "version": None,
    "base": "v0.7.4",
    "ci": True,
    "parallel": 4,
    "git": {"rev": sha, "short": sha[:12], "branch": "main", "tag": None,
            "dirty": False, "dirty_files": 0},
    "artifacts": {"frontend_asset": None, "served_asset": None},
    "live_base": None,
    "required_total": len(required),
    "required_passed": len(required) - len(na),
    "checks": rows,
    "verdict": "PASS (ci: %d not applicable)" % len(na) if na else "PASS",
    "releasable": False,
    "exit_code": 0,
}
with open("%s/good.json" % out, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
PY

  control="--expect-rev $sha --expect-tier static --require-ci --min-checks 4 --require-row s07.go-test-all"
  if out=$(verify "$tmp/good.json" $control); then
    say "ok      the control passes: $out"
  else
    say "SELFTEST FAIL: the control report does not pass"; printf '%s\n' "$out"; exit 1
  fi

  mutate() { # mutate <name> <python assignment on `doc`> → prints the mutated path
    "$py" - "$tmp/good.json" "$tmp/$1.json" "$2" <<'PY'
import json
import sys

src, dst, code = sys.argv[1], sys.argv[2], sys.argv[3]
with open(src, encoding="utf-8") as fh:
    doc = json.load(fh)
exec(code, {"doc": doc, "json": json})
with open(dst, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
PY
    printf '%s' "$tmp/$1.json"
  }

  expect_no() { # expect_no <wanted exit> <sentence fragment> <report path> [extra args...]
    local want="$1" needle="$2" file="$3"
    shift 3
    local got out
    out=$(verify "$file" "$@"); got=$?
    if [ "$got" != "$want" ]; then
      say "SELFTEST FAIL: wanted exit $want, got $got"; printf '%s\n' "$out"; exit 1
    fi
    case "$out" in
      *"$needle"*) say "ok      exit $got: $needle" ;;
      *) say "SELFTEST FAIL: exit $got but the sentence does not mention '$needle'"; printf '%s\n' "$out"; exit 1 ;;
    esac
  }

  expect_no 1 "verdict is 'FAIL'" \
    "$(mutate red 'doc["verdict"]="FAIL"; doc["exit_code"]=1')" $control
  expect_no 1 "exit_code is 1" \
    "$(mutate exitcode 'doc["exit_code"]=1')" $control
  expect_no 1 "did not pass" \
    "$(mutate rowfail 'doc["checks"][1]["status"]="FAIL"')" $control
  expect_no 1 "required_passed" \
    "$(mutate counts 'doc["required_passed"]=3')" $control
  expect_no 1 "required_total" \
    "$(mutate totals 'doc["required_total"]=4')" $control
  expect_no 1 "names commit 111111111111" \
    "$(mutate otherrev 'doc["git"]["rev"]="1"*40')" $control
  expect_no 1 "dirty tree" \
    "$(mutate dirty 'doc["git"]["dirty"]=True')" $control
  expect_no 1 "not written by a CI run" \
    "$(mutate laptop 'doc["ci"]=False')" $control
  expect_no 1 "in the future" \
    "$(mutate future 'doc["finished_at"]="2999-01-01T00:00:00Z"')" $control
  expect_no 1 "is not a UTC timestamp" \
    "$(mutate noage 'doc["finished_at"]="yesterday"')" $control
  expect_no 1 "fewer than the 99" \
    "$(mutate few 'pass')" --min-checks 99
  expect_no 1 "row s09.missing is missing" \
    "$(mutate pass 'pass')" --require-row s09.missing
  expect_no 1 "row s13.assurance-gold is 'N/A'" \
    "$(mutate na 'pass')" --require-row s13.assurance-gold
  expect_no 1 "tier is 'static', expected 'all'" \
    "$(mutate pass 'pass')" --expect-tier all
  expect_no 1 "version is None" \
    "$(mutate pass 'pass')" --expect-version v9.9.9
  expect_no 1 "not the gate's report" \
    "$(mutate schema 'doc["schema"]="rgx.something-else.v1"')" $control
  expect_no 1 "are N/A but the verdict is 'PASS'" \
    "$(mutate plainpass 'doc["verdict"]="PASS"')" $control
  expect_no 1 "the verdict names 3 not-applicable" \
    "$(mutate navcount 'doc["verdict"]="PASS (ci: 3 not applicable)"')" $control
  expect_no 1 "releasable is False" \
    "$(mutate pass 'pass')" --require-releasable
  expect_no 1 "cannot read" "$tmp/absent.json" $control
  printf '%s' 'not json' > "$tmp/garbage.json"
  expect_no 1 "cannot read" "$tmp/garbage.json" $control
  out=$(verify --min-checks 1); got=$?
  if [ "$got" = "1" ] && [ "${out#*no report given}" != "$out" ]; then
    say "ok      exit 1: no report given"
  else
    say "SELFTEST FAIL: a run with no report did not say so (exit $got)"; printf '%s\n' "$out"; exit 1
  fi
  expect_no 1 "h old (limit 72h)" \
    "$(mutate old 'doc["finished_at"]="2000-01-01T00:00:00Z"')" --max-age-hours 72

  # A borrowed row (doc/403 §7.6): REUSED counts as a pass, so the three ways to fake one
  # are refusals, not footnotes. Each case mutates the good report into one shape.
  expect_no 1 "carries no reuse block" \
    "$(mutate reuse-orphan 'doc["checks"][1]["status"]="REUSED"')" $control
  expect_no 1 "does not name them" \
    "$(mutate reuse-unnamed 'doc["checks"][1]["status"]="REUSED"; doc["reuse"]={"report":"x/summary.json","rev":"2"*40,"rows":["s01.secret-scan"]}')" $control
  expect_no 1 "does not carry as REUSED" \
    "$(mutate reuse-ghost 'doc["reuse"]={"report":"x/summary.json","rev":"2"*40,"rows":["s07.go-test-all"]}')" $control
  # The control for the other direction: a well-formed borrow passes, and the ok line says
  # how many rows were borrowed and from which commit.
  if out=$(verify "$(mutate reuse-good 'doc["checks"][1]["status"]="REUSED"; doc["reuse"]={"report":"x/summary.json","rev":"2"*40,"rows":["s07.go-test-all"]}')" $control); then
    case "$out" in
      *"1 reused from 222222222222"*) say "ok      exit 0: a named borrow passes and is counted" ;;
      *) say "SELFTEST FAIL: a named borrow passed but the line does not count it"; printf '%s\n' "$out"; exit 1 ;;
    esac
  else
    say "SELFTEST FAIL: a named borrow was refused"; printf '%s\n' "$out"; exit 1
  fi

  # The same report read as *what it is* rather than as release evidence: a static tier
  # report is legitimately not releasable, so requiring that is opt-in, not a default.
  if out=$(verify "$tmp/good.json" --expect-rev "$sha" --expect-tier static); then
    say "ok      exit 0: a static report passes without --require-releasable"
  else
    say "SELFTEST FAIL: a static-tier report was refused without --require-releasable"; printf '%s\n' "$out"; exit 1
  fi

  # `--require-clean` asks the half of §5 that a workstation report can still be held to:
  # no CI behind it, but the tree it describes has to be the commit it names.
  if out=$(verify "$tmp/good.json" --expect-rev "$sha" --require-clean); then
    say "ok      exit 0: a clean report passes --require-clean without --require-ci"
  else
    say "SELFTEST FAIL: a clean report was refused by --require-clean"; printf '%s\n' "$out"; exit 1
  fi
  expect_no 1 "dirty tree" \
    "$(mutate dirty-clean 'doc["git"]["dirty"]=True')" --expect-rev "$sha" --require-clean

  say "selftest: 3 controls + 26 refusals, all as expected"
  exit 0
fi

if [ "$#" -eq 0 ]; then
  say "usage: report-verify.sh <summary.json> [--expect-rev SHA] [--expect-tier T] [--expect-version V] [--require-ci] [--require-clean] [--require-releasable] [--max-age-hours N] [--min-checks N] [--require-row ID]..."
  exit 2
fi

verify "$@"

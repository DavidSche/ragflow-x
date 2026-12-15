#!/usr/bin/env bash
# report-reuse.sh — "which of this run's rows may borrow a row from that report?", as a list.
#
# Why this exists (doc/403 §7.6)
# ------------------------------
# `release-gate.sh --reuse-report <summary.json>` exists because a full `--tier all` run costs
# ~20 minutes and the tree usually moves between the run and the tag: the release notes get
# finished, a changelog line gets fixed. Re-running 40 rows to learn that `CHANGELOG.md` says
# what it already said is time spent buying no confidence.
#
# What it refuses to do is guess. A report is evidence about *one* tree — `code-digest.sh`
# says which — and this script answers the only other question: when the tree moved, *which
# rows does the difference reach?* That answer cannot come from a digest that excludes
# documents, because the documents are inputs to code rows: `CHANGELOG.md` is read by
# `s07` (a Go test) and `s25` (the OpenAPI stamp), the release notes are rendered by `b02`.
# Excluding them from a prefix hash would let a stale PASS outlive the document it was about.
#
# So the answer comes from a declared table — `scripts/release-gate/row-deps.tsv` — and the
# rule is: **a reused row is a row the change set cannot reach.**
#   * a changed path that no table entry governs refuses the reuse, naming that path; there is
#     no "probably fine" default;
#   * the rows of every matched entry re-run, whatever they are;
#   * `always` rows (release text, the deployment as it stands, the doc tree) re-run whatever
#     the change set says, and `doc` rows re-run because the engineering documents live in the
#     working tree, where no digest can see them;
#   * a report lends only what it ran: a trimmed `--only` run, a tier it stopped early, or a
#     tree it was dirty on cannot speak for a row it never measured. `releasable` is
#     `report-verify.sh`'s question ("could this run have shipped" — tier all plus a deployment
#     already serving the bundle it built) and is deliberately *not* asked here: preflight can
#     fail for reasons that have nothing to do with the rows being lent.
#
# A report that cannot carry this run is `NO` with one sentence, exit 2 — never a silent
# fallback to a full run. (`report-verify.sh` makes the same distinction for a report's own
# honesty; this one is about *transfer*, and the two refuse differently on purpose.)
#
# Usage:
#   report-reuse.sh --report PATH --plan FILE --digest HEX --version V --tier T --profile P
#                   [--rev REV] [--max-age-hours N] [--root DIR] [--table FILE]
#   report-reuse.sh --audit        # does the table name every file that reads a governed doc?
#   report-reuse.sh --selftest     # the control + one mutation per refusal
#
# `--plan` is this run's rows as `id<TAB>tier<TAB>class`, class in `always|doc|code` (the gate
# writes it from its own declarations). On success it prints TSV to stdout:
#   source/source_rev/source_finished_at, origin_rev/origin_finished_at,
#   artifact<TAB>frontend_asset<TAB>VALUE, changed<TAB>PATH, rerun<TAB>ID<TAB>WHY, reuse<TAB>ID
#
# Exit: 0 the printed set may be reused; 2 refused (one `NO:` line on stderr) or usage.
set -uo pipefail

export PYTHONIOENCODING=utf-8
export PYTHONUTF8=1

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

DEFAULT_ROOT=$(cd -- "$(dirname -- "$0")/../.." 2>/dev/null && pwd)

# One implementation for the real run, the audit and the selftest: the selftest that exercises
# a second copy of the rules proves nothing about the rules that run.
run_reuse() {
  local py
  py=$(pick_python)
  if [ -z "$py" ]; then
    echo "NO: no python on PATH — a report this script cannot read is not evidence" >&2
    exit 2
  fi
  "$py" - "$DEFAULT_ROOT" "$@" <<'PY'
import fnmatch
import json
import os
import re
import subprocess
import sys
from datetime import datetime, timezone

# Windows python opens stdout/stderr as text streams and turns every "\n" into "\r\n".
# This script's stdout is a TAB-separated protocol read by release-gate.sh with
# `IFS=$'\t' read -r k v rest`; a CR glued to the last field made `reuse<TAB><id>` stop
# matching the row it names, so 30 of 31 borrowed rows were silently re-run ("--reuse-report
# changed nothing" is exactly the reading this must never print). Pin the bytes here.
for _stream in (sys.stdout, sys.stderr):
    try:
        _stream.reconfigure(newline="\n")
    except Exception:
        pass

DEFAULT_ROOT = sys.argv[1]
argv = sys.argv[2:]

SCHEMA = "rgx.release-gate.v1"
TS_FMT = "%Y-%m-%dT%H:%M:%SZ"
HEX40 = re.compile(r"^[0-9a-f]{40}$")
HEX64 = re.compile(r"^[0-9a-f]{64}$")

# Which source tiers may lend to which target tier. A report cannot lend rows it never ran.
# `docs` is opt-in and never part of `all` (2026-12-15: a document must not decide whether a
# release ships), so it covers only itself and no other tier covers it.
COVERS = {"static": {"static", "all"}, "build": {"build", "all"},
          "live": {"live", "all"}, "docs": {"docs"}, "all": {"all"}}

# The tiers a report labelled T must have carried *whole* before it may lend: a report that ran
# tier static can speak for static rows and nothing else, whatever its label says.
TIER_PARTS = {"static": {"static"}, "build": {"build"}, "live": {"live"},
              "docs": {"docs"}, "all": {"static", "build", "live"}}

# The files a code row reads are `.go/.sh/.py/.ts/.yml` sources; a mention in a workflow is a
# mention too (it decides what CI does with the file), so it is in the audit's net as well.
AUDIT_GLOBS = ["*.go", "*.sh", "*.py", "*.ts", "*.tsx", "*.mjs", "*.yml", "*.yaml"]


def usage(msg=None):
    if msg:
        sys.stderr.write("report-reuse: %s\n" % msg)
    sys.stderr.write("usage: report-reuse.sh --report PATH --plan FILE --digest HEX --version V "
                     "--tier T --profile P [--rev REV] [--max-age-hours N]\n"
                     "       report-reuse.sh --audit | --selftest\n")
    sys.exit(2)


def no(msg):
    """A refusal. One sentence, and it says which of the four questions failed."""
    sys.stderr.write("NO: %s\n" % msg)
    sys.exit(2)


def git(root, *args):
    return subprocess.run(["git", "-C", root] + list(args), capture_output=True, text=True,
                          encoding="utf-8", errors="replace")


def load_plan(path):
    """This run's rows: (id, tier, class). One parser for both jobs below — the refusal that
    says a report did not run the list, and the borrow set read off that same list."""
    if not os.path.isfile(path):
        no("the row plan is missing (%s) — without it there is no list to compare" % path)
    rows = []
    for lineno, line in enumerate(open(path, encoding="utf-8"), start=1):
        line = line.rstrip("\n")
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) < 3:
            no("%s:%d is not `id<TAB>tier<TAB>class`" % (path, lineno))
        rows.append((parts[0], parts[1], parts[2]))
    if not rows:
        no("the row plan is empty (%s) — a run with no rows has nothing to reuse" % path)
    return rows


# ── arguments ────────────────────────────────────────────────────────────────────────────
opts = {"--rev": "HEAD", "--max-age-hours": "72", "--root": DEFAULT_ROOT,
        "--table": os.path.join(DEFAULT_ROOT, "scripts", "release-gate", "row-deps.tsv")}
needed = {}
mode = "decide"
rest = list(argv)
while rest:
    a = rest.pop(0)
    if a == "--audit":
        mode = "audit"
    elif a == "--selftest":
        mode = "selftest"
    elif a.startswith("--"):
        if "=" in a:
            key, _, val = a.partition("=")
            if key in opts:
                opts[key] = val
            elif key in ("--report", "--plan", "--digest", "--version", "--tier", "--profile"):
                needed[key] = val
            else:
                usage("unknown option %s" % key)
        else:
            if not rest:
                usage("%s needs a value" % a)
            val = rest.pop(0)
            if a in opts:
                opts[a] = val
            elif a in ("--report", "--plan", "--digest", "--version", "--tier", "--profile"):
                needed[a] = val
            else:
                usage("unknown option %s" % a)
    else:
        usage("unexpected argument %s" % a)

ROOT = opts["--root"]
TABLE = opts["--table"]


def load_table(path):
    """pattern -> [(reader, [rows...], why)]. The table is the boundary; it must not be blank."""
    if not os.path.isfile(path):
        no("the reuse table is missing (%s) — without it nothing can be cleared for reuse" % path)
    patterns = {}
    for lineno, line in enumerate(open(path, encoding="utf-8"), start=1):
        line = line.rstrip("\n")
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) < 4:
            no("%s:%d is not `pattern<TAB>reader<TAB>rows<TAB>why`" % (path, lineno))
        pattern, reader, rows = parts[0], parts[1], parts[2]
        why = "\t".join(parts[3:])
        ids = [r for r in rows.split(",") if r.strip() and r.strip() != "-"]
        patterns.setdefault(pattern, []).append((reader, ids, why))
    if not patterns:
        no("the reuse table carries no entries — a table that governs nothing cannot clear a row")
    return patterns


def rows_for(pattern_entries):
    out = []
    for _reader, ids, _why in pattern_entries:
        for i in ids:
            if i not in out:
                out.append(i)
    return out


# ── audit ────────────────────────────────────────────────────────────────────────────────
def run_audit():
    patterns = load_table(TABLE)
    governed = list(patterns)
    problems = []
    stale = []
    print("audit: %d governed pattern(s) in %s" % (len(patterns), TABLE))
    for pattern in sorted(patterns):
        entries = patterns[pattern]
        anchor = pattern[:-2] if pattern.endswith("/*") else pattern
        found = []
        # `git grep <pattern> -- <globs>`: the pattern is positional, the globs are pathspecs.
        res = subprocess.run(["git", "-C", ROOT, "grep", "-l", "-F", anchor, "--"] + AUDIT_GLOBS,
                             capture_output=True, text=True, encoding="utf-8", errors="replace")
        if res.returncode not in (0, 1):
            no("git grep failed while auditing %s (%s)" % (pattern, res.stderr.strip()[:120]))
        for path in res.stdout.splitlines():
            path = path.strip()
            if not path:
                continue
            if path.endswith(".md"):
                continue
            if path == os.path.relpath(TABLE, ROOT).replace("\\", "/"):
                continue
            if any(fnmatch.fnmatchcase(path, p) for p in governed):
                continue
            found.append(path)
        declared = [reader for reader, _ids, _why in entries]
        for path in found:
            if path not in declared:
                problems.append("%s mentions %r but %s declares no entry for it"
                                % (path, anchor, "the table"))
        for reader in declared:
            if found and reader not in found:
                stale.append("%s is declared for %s but no longer mentions it" % (reader, pattern))
        print("  %-26s %d file(s) mention %r: %s"
              % (pattern, len(found), anchor,
                 ", ".join(rows_for(entries)) or "no rows (nothing runs it)"))
    for s in stale:
        print("  warn %s" % s)
    if problems:
        for p in problems:
            sys.stderr.write("NO: %s — declare it in row-deps.tsv (with the rows that must "
                             "re-run) or stop governing that path\n" % p)
        sys.exit(2)
    print("audit: every file that reads a governed document is declared")


# ── the decision ─────────────────────────────────────────────────────────────────────────
def run_decide():
    for key in ("--report", "--plan", "--digest", "--version", "--tier", "--profile"):
        if key not in needed:
            usage("%s is required" % key)
    report_path = needed["--report"]
    plan_path = needed["--plan"]
    digest = needed["--digest"].strip().lower()
    version = needed["--version"]
    tier = needed["--tier"]
    profile = needed["--profile"]
    rev = opts["--rev"]
    try:
        max_age = float(opts["--max-age-hours"])
    except ValueError:
        usage("--max-age-hours is not a number (%r)" % opts["--max-age-hours"])
    if not HEX64.match(digest):
        usage("--digest is not a 64-hex sha256 (%r)" % digest)
    if tier not in COVERS:
        usage("--tier must be static|build|live|docs|all (%r)" % tier)

    patterns = load_table(TABLE)

    # 1. Is there a report, and is it the gate's?
    if not os.path.isfile(report_path):
        no("there is no report at %s — nothing to reuse from" % report_path)
    try:
        with open(report_path, encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        no("%s is not a report this script can read (%s)" % (report_path, exc))
    if not isinstance(doc, dict):
        no("%s is not a JSON object" % report_path)
    if doc.get("schema") != SCHEMA:
        no("%s is not a release gate report (schema %r)" % (report_path, doc.get("schema")))

    # 2. Did it run the list it is lending from, on a tree somebody can check out again? Not
    # "could this run have shipped" — that is the gate's `releasable` (tier all, plus a
    # deployment already serving the bundle it built) and it fails for reasons that say nothing
    # about these rows. What transfer needs is narrower: the rows were measured, and the tree
    # they were measured on can be named.
    verdict = doc.get("verdict") or ""
    if verdict != "PASS":
        no("%s says verdict %r; only a PASS report is evidence" % (report_path, verdict))
    g = doc.get("git") or {}
    if g.get("dirty") is not False:
        no("%s was run on a dirty tree (dirty=%s) — its rows were measured on a tree nobody can "
           "check out again" % (report_path, g.get("dirty")))
    plan = load_plan(plan_path)
    src_rows = {}
    for row in doc.get("checks") or []:
        if isinstance(row, dict) and row.get("id"):
            src_rows[row["id"]] = row
    lent = TIER_PARTS.get(doc.get("tier") or "", set())
    declared = [cid for cid, ctier, _cls in plan if ctier in lent]
    missing = [cid for cid in declared if cid not in src_rows]
    if missing:
        no("%s ran %d of the %d row(s) tier %s declares (no %s) — a partial run cannot lend the "
           "rows it did not run"
           % (report_path, len(declared) - len(missing), len(declared), doc.get("tier"),
              ", ".join(missing[:3])))

    # 3. Is it about the same release and the same list of rows?
    if (doc.get("version") or "") != version:
        no("%s is about version %r, this run is %r — the release-text rows are not "
           "interchangeable between versions" % (report_path, doc.get("version"), version))
    if (doc.get("profile") or "") != profile:
        no("%s was run with profile %r, this run uses %r — its row list is not this run's "
           "row list" % (report_path, doc.get("profile"), profile))
    if doc.get("tier") not in COVERS[tier]:
        no("%s is tier %r, this run is tier %r — a report cannot lend rows it never ran"
           % (report_path, doc.get("tier"), tier))

    # 4. Is it about these bytes, or about bytes a named earlier run certified?
    if not HEX64.match(str(doc.get("code_digest") or "")):
        no("%s carries no code_digest — it cannot say which bytes it is about" % report_path)
    # `code_digest` is the tree *this report ran on*; `code_origin` is the earlier tree its
    # borrowed rows speak about (absent when nothing was borrowed). The origin only ever moves
    # backwards, so the change set below is a superset of what the source had already judged:
    # over-running a reader is the safe direction, under-running one is the hole.
    brev = str((doc.get("git") or {}).get("rev") or "").lower()
    if not HEX40.match(brev):
        no("%s names no commit of its own" % report_path)
    origin = doc.get("code_origin") or {}
    orev = str(origin.get("rev") or brev).lower()
    ofin = str(origin.get("finished_at") or doc.get("finished_at") or "")
    if not HEX40.match(orev):
        no("%s does not name the commit its code evidence came from" % report_path)
    if origin and git(ROOT, "merge-base", "--is-ancestor", orev, brev).returncode != 0:
        no("%s says its code evidence is from %s, which is not an ancestor of its own commit %s — "
           "the chain runs backwards" % (report_path, orev[:12], brev[:12]))

    # 5. Is that evidence recent enough to be about the tree in front of you?
    try:
        when = datetime.strptime(ofin, TS_FMT).replace(tzinfo=timezone.utc)
    except Exception:
        no("the code evidence in %s is dated %r, which is not a past UTC timestamp this script "
           "can age" % (report_path, ofin))
    age = (datetime.now(timezone.utc) - when).total_seconds() / 3600.0
    if age < -1.0:
        no("the code evidence in %s is %.1fh in the future — the clock that wrote it is not this "
           "clock" % (report_path, -age))
    if age > max_age:
        no("the code evidence in %s is %.1fh old (limit %.0fh) — reusing it would certify a "
           "stale tree" % (report_path, age, max_age))

    # 6. Are the two trees on one line of history, so that a diff means something?
    head = git(ROOT, "rev-parse", "--verify", "--quiet", rev)
    if head.returncode != 0:
        no("%s does not resolve to a commit in %s" % (rev, ROOT))
    head = head.stdout.strip().lower()
    anc = git(ROOT, "merge-base", "--is-ancestor", orev, head)
    if anc.returncode != 0:
        no("%s is about %s, which is not an ancestor of %s — the two trees are not on one line "
           "of history" % (report_path, orev[:12], head[:12]))

    # 7. Is the tree in front of us the committed one? A reused row is about committed bytes.
    dirty = git(ROOT, "status", "--porcelain")
    if dirty.returncode != 0:
        no("cannot read the working tree of %s" % ROOT)
    dirty_paths = [p for p in dirty.stdout.splitlines() if p.strip()]
    if dirty_paths:
        no("the working tree is dirty (%d path(s), e.g. %s) — a reused row would be about the "
           "committed bytes, not these"
           % (len(dirty_paths), dirty_paths[0][3:].strip()))

    # 8. What moved since the evidence was produced, and does the table reach all of it?
    changed = []
    diff = git(ROOT, "diff", "--name-only", "--no-renames", "%s..%s" % (orev, head))
    if diff.returncode != 0:
        no("cannot diff %s..%s (%s)" % (orev[:12], head[:12], diff.stderr.strip()[:120]))
    changed = [p.strip().replace("\\", "/") for p in diff.stdout.splitlines() if p.strip()]

    forced = {}          # row id -> why it must re-run
    same_tree = digest == str(doc.get("code_digest")).lower()
    if not same_tree:
        for path in changed:
            matched = [p for p in patterns if fnmatch.fnmatchcase(path, p)]
            if not matched:
                no("%s changed since %s and no row-deps entry says who reads it, so no row can "
                   "be cleared for reuse" % (path, orev[:12]))
            for pattern in matched:
                for row in rows_for(patterns[pattern]):
                    forced.setdefault(row, "reads %s, which moved since %s" % (path, orev[:12]))

    # 9. Which of this run's rows may borrow, and which must run here? (`plan` and `src_rows`
    # come from step 2 — one parser, so the set that was judged and the set that is borrowed
    # cannot drift apart.)
    reuse, rerun = [], []
    for cid, _ctier, cls in plan:
        if cls == "always":
            rerun.append((cid, "re-runs whatever moved: its evidence is about the tree as it "
                               "stands, not about the bytes"))
        elif cls == "doc":
            rerun.append((cid, "reads the engineering documents, which live in the working tree "
                               "where no digest can see them"))
        elif cid in forced:
            rerun.append((cid, forced[cid]))
        else:
            row = src_rows.get(cid)
            if row is None:
                rerun.append((cid, "the report does not carry this row"))
            elif str(row.get("status")) not in ("PASS", "REUSED"):
                # This is also where a `deferred` row lands (doc/415 F7): its status is SKIP or
                # N/A with a written reason, and a row that did not look cannot be lent to a run
                # that will then count it as passed. Borrowing is for rows that ran and passed.
                rerun.append((cid, "the report recorded %s for it" % row.get("status")))
            else:
                reuse.append(cid)
    if not reuse:
        no("nothing in %s can be reused: every row this run would take is in its re-run set "
           "(%d row(s) checked)" % (report_path, len(plan)))

    # 10. Everything this run may borrow, and where it came from.
    out = []
    out.append("source\t%s" % report_path)
    out.append("source_rev\t%s" % str((doc.get("git") or {}).get("rev") or ""))
    out.append("source_finished_at\t%s" % (doc.get("finished_at") or ""))
    out.append("origin_rev\t%s" % orev)
    out.append("origin_finished_at\t%s" % ofin)
    artifact = (doc.get("artifacts") or {}).get("frontend_asset")
    if artifact:
        out.append("artifact\tfrontend_asset\t%s" % artifact)
    for path in changed:
        out.append("changed\t%s" % path)
    for cid, why in rerun:
        out.append("rerun\t%s\t%s" % (cid, why))
    for cid in reuse:
        out.append("reuse\t%s" % cid)
    sys.stdout.write("\n".join(out) + "\n")
    sys.stderr.write("reuse: %d row(s) from %s (%s), %d re-run here%s\n"
                     % (len(reuse), report_path, orev[:12], len(rerun),
                        ", %d path(s) cleared by row-deps.tsv" % len(changed) if changed else
                        " (same tree)"))


if mode == "audit":
    run_audit()
elif mode == "selftest":
    usage("--selftest is run by the shell wrapper")
else:
    run_decide()
PY
}

# ── selftest ─────────────────────────────────────────────────────────────
# One control (a report that may speak) and one mutation per refusal sentence: the point is
# that a refused reuse reads differently every time, so nobody has to guess which rule fired.
if [ "${1:-}" = "--selftest" ]; then
  echo "report-reuse selftest: can it refuse, and can it tell the refusals apart?"
  tmp="$(mktemp -d)" || { echo "selftest FAIL: mktemp"; exit 1; }
  trap 'rm -rf "$tmp"' EXIT
  repo="$tmp/repo"
  mkdir -p "$repo/internal" "$repo/doc/user" "$repo/.github/release-notes"
  git init -q "$repo" || { echo "selftest FAIL: git init"; exit 1; }
  gitc() { git -C "$repo" -c user.name=gate -c user.email=gate@example.invalid -c commit.gpgsign=false -c core.autocrlf=false "$@"; }
  gitc add -A >/dev/null 2>&1
  mk() { printf '%s\n' "$2" > "$repo/$1"; }
  mk internal/x.go "package internal"
  mk CHANGELOG.md "## [0.1.0]"
  mk doc/user/manual.md "manual v1"
  mk .github/release-notes/v0.1.0.md "notes v1"
  gitc add -A >/dev/null && gitc commit -qm origin || { echo "selftest FAIL: commit"; exit 1; }
  origin=$(gitc rev-parse HEAD)
  # A docs-only commit: the shape a reuse is for.
  mk CHANGELOG.md "## [0.1.0] (fixed)"
  mk .github/release-notes/v0.1.0.md "notes v1 (final)"
  gitc add -A >/dev/null && gitc commit -qm docs || { echo "selftest FAIL: commit"; exit 1; }
  docsrev=$(gitc rev-parse HEAD)
  # A code commit: the shape a reuse must refuse.
  mk internal/x.go "package internal // moved"
  gitc add -A >/dev/null && gitc commit -qm code || { echo "selftest FAIL: commit"; exit 1; }
  coderev=$(gitc rev-parse HEAD)
  # A commit that is not an ancestor of anything (an amended/rewritten line of history).
  lone=$(printf 'lone\n' | gitc commit-tree "$(gitc rev-parse HEAD^{tree})") || { echo "selftest FAIL: commit-tree"; exit 1; }

  cat > "$tmp/plan.tsv" <<'PLAN'
s01.secret-scan	static	code
s07.go-test-all	static	code
s10.changelog	static	always
s13.assurance-gold	static	doc
s25.openapi-freshness	static	code
b02.packaging-drill	build	code
l01.readyz	live	always
s24.doc-present	build	always
PLAN
  cat > "$tmp/plan-always.tsv" <<'PLAN'
s10.changelog	static	always
s13.assurance-gold	static	doc
l01.readyz	live	always
PLAN
  # The report shape the gate writes, told what to say about its tree; every case below
  # mutates one field, so a refusal is always about the single thing that case changed.
  write_report() { # <outfile> <rev it ran on> <its digest> <python assignments...>
    "$py_ok" - "$1" "$2" "$3" "${@:4}" <<'PY'
import json, sys
from datetime import datetime, timezone, timedelta
path, rev, digest = sys.argv[1:4]
extra = sys.argv[4:]
now = datetime.now(timezone.utc)
doc = {
    "schema": "rgx.release-gate.v1",
    "gate_version": "1.0.0",
    "finished_at": (now - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "tier": "all",
    "profile": "release",
    "label": "",
    "version": "v0.1.0",
    "base": "v0.0.9",
    "ci": False,
    "parallel": 6,
    "git": {"rev": rev, "short": rev[:12], "branch": "main", "tag": None,
            "dirty": False, "dirty_files": 0},
    "artifacts": {"frontend_asset": "index-abc.js", "served_asset": "index-abc.js"},
    "live_base": None,
    "code_digest": digest,
    "code_digest_files": 4,
    "code_origin": {},
    "required_total": 8,
    "required_passed": 8,
    "checks": [
        {"id": "s01.secret-scan", "tier": "static", "required": True, "status": "PASS"},
        {"id": "s07.go-test-all", "tier": "static", "required": True, "status": "PASS"},
        {"id": "s10.changelog", "tier": "static", "required": True, "status": "PASS"},
        {"id": "s13.assurance-gold", "tier": "static", "required": True, "status": "PASS"},
        {"id": "s25.openapi-freshness", "tier": "static", "required": True, "status": "PASS"},
        {"id": "b02.packaging-drill", "tier": "build", "required": True, "status": "PASS"},
        {"id": "l01.readyz", "tier": "live", "required": True, "status": "PASS"},
        {"id": "s24.doc-present", "tier": "build", "required": True, "status": "PASS"},
        {"id": "s11.release-notes", "tier": "static", "required": False, "status": "PASS"},
    ],
    "verdict": "PASS",
    "releasable": True,
    "exit_code": 0,
}
for item in extra:
    key, _, val = item.partition("=")
    if key == "drop":
        gone = set(x for x in val.split(",") if x)
        doc["checks"] = [c for c in doc["checks"] if c["id"] not in gone]
        continue
    cur = doc
    parts = key.split(".")
    while len(parts) > 1:
        cur = cur[parts.pop(0)]
    cur[parts[0]] = val if val not in ("true", "false", "None") else {"true": True, "false": False, "None": None}[val]
if not doc["code_origin"]:
    doc["code_origin"] = None
else:
    doc["code_origin"].setdefault("rev", doc["git"]["rev"])
    doc["code_origin"].setdefault(
        "finished_at", (now - timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ"))
with open(path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
PY
  }
  # Probe, don't trust the name: on Windows `python3` is the Store redirector, which exits 49
  # and silently writes nothing — a selftest that "passes" against it proves nothing.
  py_ok=$(pick_python)
  [ -n "$py_ok" ] || { echo "selftest FAIL: no python"; exit 1; }

  DIG_A=$(printf 'a%.0s' $(seq 1 64))
  DIG_B=$(printf 'b%.0s' $(seq 1 64))
  fails=0
  cases=0
  base="--root $repo --table $DEFAULT_ROOT/scripts/release-gate/row-deps.tsv --version v0.1.0 --tier all --profile release"
  no_case() { # <what> <expected-sentence> <command...>
    local what="$1" expected="$2"
    shift 2
    cases=$((cases + 1))
    if out=$(run_reuse "$@" 2>"$tmp/err"); then
      echo "  FAIL $what: accepted a report it should have refused"; fails=$((fails + 1))
      return
    fi
    line=$(head -1 "$tmp/err")
    case "$line" in
      *"$expected"*) echo "  ok   $what — $line" ;;
      *) echo "  FAIL $what: said '$line', wanted '$expected'"; fails=$((fails + 1)) ;;
    esac
  }
  write_report "$tmp/good.json" "$origin" "$DIG_A"
  if out=$(run_reuse --report "$tmp/good.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" \
                       --rev "$origin" $base 2>"$tmp/err"); then
    cases=$((cases + 1))
    if printf '%s' "$out" | grep -q $'\r'; then
      echo "  FAIL control: the TSV carries a CR — a caller that splits on TAB gets a stray byte"; fails=$((fails + 3))
    else
      echo "  ok   control: the TSV is LF on this platform (a CR would break every borrowed row)"
    fi
    n=$(printf '%s\n' "$out" | grep -c '^reuse	')
    if [ "$n" = "4" ]; then
      echo "  ok   control: same tree → 4 of 8 rows reusable, 4 re-run here"
    else
      echo "  FAIL control: reused $n rows, wanted 4"; fails=$((fails + 1))
    fi
    cases=$((cases + 1))
    case "$out" in
      *"$DIG_A"*|*artifact*) echo "  ok   control: the report's provenance is carried (artifact + origin)" ;;
      *) echo "  FAIL control: provenance missing"; fails=$((fails + 1)) ;;
    esac
  else
    echo "  FAIL control: refused a good report ($(head -1 "$tmp/err"))"; fails=$((fails + 2))
    cases=$((cases + 2))
  fi

  # The shape a reuse is for: the documents moved, and only the rows that read them re-run.
  write_report "$tmp/docs.json" "$origin" "$DIG_A"
  cases=$((cases + 1))
  if out=$(run_reuse --report "$tmp/docs.json" --plan "$tmp/plan.tsv" --digest "$DIG_B" \
                     --rev "$docsrev" $base 2>"$tmp/err"); then
    need_rerun="s07.go-test-all s10.changelog s25.openapi-freshness b02.packaging-drill"
    missing=""
    for id in $need_rerun; do
      printf '%s\n' "$out" | grep -q "^rerun	$id	" || missing="$missing $id"
    done
    if [ -z "$missing" ] && [ "$(printf '%s\n' "$out" | grep -c '^reuse	')" = "1" ]; then
      echo "  ok   a docs-only commit → 1 code row reused, s07/s25/s10/b02 re-run because they read it"
    else
      echo "  FAIL docs-only: missing re-run:$missing"; fails=$((fails + 1))
    fi
  else
    echo "  FAIL docs-only: refused ($(head -1 "$tmp/err"))"; fails=$((fails + 1))
  fi

  # … and every refusal, one mutation each.
  write_report "$tmp/code.json" "$origin" "$DIG_A"
  no_case "a changed source file is not cleared by the table" "changed since" \
    --report "$tmp/code.json" --plan "$tmp/plan.tsv" --digest "$DIG_B" --rev "$coderev" $base
  write_report "$tmp/v.json" "$origin" "$DIG_A" "version=v9.9.9"
  no_case "a report about another version" "not interchangeable between versions" \
    --report "$tmp/v.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/tier.json" "$origin" "$DIG_A" "tier=static"
  no_case "a report that never ran this tier" "cannot lend rows it never ran" \
    --report "$tmp/tier.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/prof.json" "$origin" "$DIG_A" "profile=smoke"
  no_case "a report from another profile" "row list is not this run's" \
    --report "$tmp/prof.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  # `releasable=false` is the gate saying "this run could not have shipped" (tier all, plus a
  # deployment already serving the bundle it built). Lending a row asks something narrower, so
  # such a report is *not* refused for that reason — this control pins that, and the two cases
  # after it pin what is refused instead.
  write_report "$tmp/rel.json" "$origin" "$DIG_A" "releasable=false"
  cases=$((cases + 1))
  if out=$(run_reuse --report "$tmp/rel.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" \
                     --rev "$origin" $base 2>"$tmp/err"); then
    echo "  ok   control: not-releasable-but-whole still lends — the rows are what gets judged"
  else
    echo "  FAIL control: refused a whole report for not being releasable ($(head -1 "$tmp/err"))"
    fails=$((fails + 1))
  fi
  write_report "$tmp/trim.json" "$origin" "$DIG_A" "drop=s10.changelog,b02.packaging-drill"
  no_case "a report that ran only part of the list" "cannot lend the rows it did not run" \
    --report "$tmp/trim.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/dirtysrc.json" "$origin" "$DIG_A" "git.dirty=true"
  no_case "a report measured on a dirty tree" "run on a dirty tree" \
    --report "$tmp/dirtysrc.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/fail.json" "$origin" "$DIG_A" "verdict=INCOMPLETE"
  no_case "a report that does not say PASS" "only a PASS report is evidence" \
    --report "$tmp/fail.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/schema.json" "$origin" "$DIG_A" "schema=other.v1"
  no_case "a file that is not a gate report" "is not a release gate report" \
    --report "$tmp/schema.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/nodig.json" "$origin" "$DIG_A" "code_digest=None"
  no_case "a report written before digesting" "carries no code_digest" \
    --report "$tmp/nodig.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/chain.json" "$origin" "$DIG_A" "code_origin.rev=$docsrev"
  no_case "a chain that runs forwards" "the chain runs backwards" \
    --report "$tmp/chain.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/old.json" "$origin" "$DIG_A" "code_origin.finished_at=2026-01-01T00:00:00Z"
  no_case "evidence older than the limit" "would certify a stale tree" \
    --report "$tmp/old.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  write_report "$tmp/lone.json" "$lone" "$DIG_A"
  no_case "a rewritten history" "not on one line of history" \
    --report "$tmp/lone.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  no_case "a report that is not there" "there is no report at" \
    --report "$tmp/nope.json" --plan "$tmp/plan.tsv" --digest "$DIG_A" --rev "$origin" $base
  no_case "a run with nothing to lend" "every row this run would take is in its re-run set" \
    --report "$tmp/good.json" --plan "$tmp/plan-always.tsv" --digest "$DIG_A" --rev "$origin" $base
  : > "$tmp/empty.tsv"
  no_case "an empty row plan" "the row plan is empty" \
    --report "$tmp/good.json" --plan "$tmp/empty.tsv" --digest "$DIG_A" --rev "$origin" $base
  printf 'x\n' > "$repo/stray.txt"
  no_case "a dirty working tree" "the working tree is dirty" \
    --report "$tmp/good.json" --plan "$tmp/plan.tsv" --digest "$DIG_B" --rev "$origin" $base
  rm -f "$repo/stray.txt"

  # The table's own audit: a document nothing declares.
  cp "$DEFAULT_ROOT/scripts/release-gate/row-deps.tsv" "$tmp/deps.tsv"
  printf 'package internal // reads doc/user/manual.md\n' > "$repo/internal/rogue.go"
  gitc add -A >/dev/null && gitc commit -qm rogue || true
  cases=$((cases + 1))
  if out=$(run_reuse --audit --root "$repo" --table "$tmp/deps.tsv" 2>"$tmp/err"); then
    echo "  FAIL audit: accepted a reader the table does not declare"; fails=$((fails + 1))
  else
    case "$(head -1 "$tmp/err")" in
      *"declares no entry"*) echo "  ok   audit: an undeclared reader of a governed document is refused" ;;
      *) echo "  FAIL audit: said '$(head -1 "$tmp/err")'"; fails=$((fails + 1)) ;;
    esac
  fi

  echo
  if [ "$fails" = "0" ]; then
    echo "report-reuse selftest: $cases cases, all as expected"
    trap - EXIT; rm -rf "$tmp"
    exit 0
  fi
  echo "report-reuse selftest: $fails of $cases FAILED"
  exit 1
fi

run_reuse "$@"

#!/usr/bin/env bash
# tag-push.sh — the one path a release tag takes out of this machine.
#
# doc/403 §6: `--no-verify` stays open (git has no switch for it), so the goal is not
# "make the bypass impossible" but "make the honest path the cheap one, and leave a
# trace when someone skips it". This script does three things in order, and refuses to
# do the third unless the first two held:
#
#   1. run the gate for this version (`--tier all`), because a report that predates the
#      last commit is a report about a different tree;
#   2. read that report back and require: verdict PASS, releasable true, git.rev == HEAD,
#      version == the tag, fresh (same 72h rule as pre-push);
#   3. create an **annotated** tag whose message carries the provenance block the audit
#      (`scripts/release-gate/tag-provenance.sh`) looks for, write the report itself into
#      `refs/notes/release-gate` (keyed by the commit, bundled by tag), and push the tag
#      and the notes ref in one `--atomic` push — so either Release can read the evidence
#      or nothing was published.
#
# Step 3 is what makes the release checkable off this machine. The tag's block is a
# claim anyone can type; the note is the report, and `.github/workflows/release.yml` hands
# it to `scripts/release-gate/tag-evidence.sh` before it builds anything (doc/403 §6/§7.4).
#
# Usage
#   bash scripts/release/tag-push.sh v0.7.4            # gate, tag, push
#   bash scripts/release/tag-push.sh v0.7.4 --no-push  # gate, tag (dry-ish: leaves the tag)
#   bash scripts/release/tag-push.sh --skip-gate v0.7.4  # only for re-tagging after a
#                                                        # green run you already have
#   bash scripts/release/tag-push.sh v0.7.5 --reuse-report tmp/release-gate-.../summary.json
#                                                      # borrow the rows a recent report
#                                                      # already cleared (doc/403 §7.6);
#                                                      # a refused reuse exits 2, it
#                                                      # never falls back to a full run
set -uo pipefail

REPO=$(cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$REPO" || exit 2

TAG=""
NO_PUSH=0
SKIP_GATE=0
REUSE=""
GATE_ARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --no-push) NO_PUSH=1; shift ;;
    --skip-gate) SKIP_GATE=1; shift ;;
    --reuse-report) [ $# -ge 2 ] || { echo "tag-push: --reuse-report needs a path" >&2; exit 2; }
                    REUSE=$2; shift 2 ;;
    --reuse-report=*) REUSE=${1#*=}; shift ;;
    -h|--help) sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    -*) echo "tag-push: unknown option $1" >&2; exit 2 ;;
    *) TAG=$1; shift ;;
  esac
done

case "$TAG" in
  v[0-9]*) ;;
  *) echo "tag-push: the tag has to look like v<version>, got '${TAG:-<empty>}'" >&2; exit 2 ;;
esac
if git rev-parse -q --verify "refs/tags/$TAG" >/dev/null; then
  echo "tag-push: $TAG already exists — a release tag is never moved, so this stops here" >&2
  exit 2
fi
if [ -n "$(git status --porcelain)" ]; then
  echo "tag-push: the tree is dirty; a tag has to describe committed bytes" >&2
  git status --short >&2
  exit 2
fi

HEAD_SHA=$(git rev-parse HEAD)

if [ "$SKIP_GATE" = "0" ]; then
  echo "tag-push: running the gate for $TAG (--tier all)…"
  # --parallel: the static rows are independent; 6 at a time keeps the run bounded by its
  # slowest row (s07) instead of by their sum. RGX_GATE_PARALLEL=1 gives the old walk back.
  # --reuse-report is passed through as given: the gate decides whether that report may
  # lend anything, and its refusal (exit 2) is the answer, not a reason to run everything.
  [ -n "$REUSE" ] && GATE_ARGS+=(--reuse-report "$REUSE")
  bash scripts/release-gate.sh --tier all --version "$TAG" --parallel "${RGX_GATE_PARALLEL:-6}"       ${GATE_ARGS[@]+"${GATE_ARGS[@]}"} || {
    echo "tag-push: the gate did not pass; nothing is being tagged" >&2
    exit 1
  }
fi

py=""
for cand in python3 python py; do
  p=$(command -v "$cand" 2>/dev/null) || continue
  if "$p" -c 'import sys' >/dev/null 2>&1; then py="$p"; break; fi
done
[ -n "$py" ] || { echo "tag-push: python is required to read the gate report" >&2; exit 2; }

slurp() { # slurp <tag> <sha> <summary.json>... → prints "<verdict>\t<releasable>\t<age-hours>"
  "$py" - "$@" <<'PY'
import json, sys
from datetime import datetime, timezone
tag, sha = sys.argv[1], sys.argv[2]
best = None
for path in sys.argv[3:]:
    try:
        with open(path, encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception:
        continue
    if doc.get("version") != tag or (doc.get("git") or {}).get("rev") != sha:
        continue
    if best is None or (doc.get("finished_at") or "") > (best[1].get("finished_at") or ""):
        best = (path, doc)
if best is None:
    print("no report names %s at %s" % (tag, sha[:12]), file=sys.stderr)
    sys.exit(1)
path, doc = best
when = datetime.strptime(doc["finished_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
age = (datetime.now(timezone.utc) - when).total_seconds() / 3600.0
print("%s\t%s\t%.2f\t%s\t%s" % (
    doc.get("verdict"), str(bool(doc.get("releasable"))).lower(), age, path,
    (doc.get("artifacts") or {}).get("frontend_asset") or "-"))
PY
}

# shellcheck disable=SC2086 # generated report paths contain no spaces
line=$(slurp "$TAG" "$HEAD_SHA" tmp/release-gate-*/summary.json) || {
  echo "tag-push: no PASS report for $TAG at $HEAD_SHA — refusing to tag" >&2
  exit 1
}
IFS=$'\t' read -r verdict releasable age report asset <<<"$line"
echo "tag-push: report $report → verdict=$verdict releasable=$releasable age=${age}h built=$asset"
[ "$verdict" = "PASS" ] || { echo "tag-push: verdict is $verdict" >&2; exit 1; }
[ "$releasable" = "true" ] || { echo "tag-push: releasable is $releasable — a trimmed or non-release run cannot tag" >&2; exit 1; }
[ "${age%%.*}" -le 72 ] || { echo "tag-push: the report is ${age}h old (limit 72h) — rerun the gate" >&2; exit 1; }

git tag -a "$TAG" -m "Release $TAG" -m "Release-Gate: PASS" -m "Release-Gate-Commit: $HEAD_SHA" \
  -m "Release-Gate-Report: ${report#$REPO/}" -m "Release-Gate-Built: $asset" || exit 1
echo "tag-push: created annotated tag $TAG on ${HEAD_SHA:0:12}"

# The evidence: the report goes into the notes ref, keyed by the commit it describes and
# bundled by tag, because a note holds one blob and two tags can sit on one commit.
bundle=$(mktemp "${TMPDIR:-/tmp}/tag-push-note-XXXXXX.json")
git notes --ref=release-gate show "$HEAD_SHA" >"$bundle" 2>/dev/null || : >"$bundle"
if ! "$py" scripts/release-gate/evidence_bundle.py put --file "$bundle" --tag "$TAG" --report "$report"; then
  rm -f "$bundle"
  echo "tag-push: could not write the report into the note bundle — refusing to keep a tag nothing can explain" >&2
  git tag -d "$TAG" >/dev/null
  exit 1
fi
git notes --ref=release-gate add -f -F "$bundle" "$HEAD_SHA" || {
  rm -f "$bundle"
  echo "tag-push: could not commit the note — refusing to keep a tag nothing can explain" >&2
  git tag -d "$TAG" >/dev/null
  exit 1
}
rm -f "$bundle"
echo "tag-push: the report is on refs/notes/release-gate at ${HEAD_SHA:0:12}"

# Read the evidence back the way Release will, before it leaves this machine. No baseline
# is passed: a tag created a second ago cannot be exempt from the rule it was made under.
bash scripts/release-gate/tag-evidence.sh "$TAG" --baseline /nonexistent || {
  echo "tag-push: the evidence this script just wrote does not pass tag-evidence.sh — the tag stays local" >&2
  exit 1
}

if [ "$NO_PUSH" = "1" ]; then
  echo "tag-push: --no-push, so the tag and its note are local only. Push both, in one atomic push:"
  echo "          git push --atomic origin refs/notes/release-gate refs/tags/$TAG"
  exit 0
fi

bash scripts/release-gate/tag-provenance.sh >/dev/null || {
  echo "tag-push: the new tag does not pass the provenance audit — not pushing" >&2
  exit 1
}
echo "tag-push: pushing $TAG and its evidence…"
# One push, two refs, --atomic: a tag without its note is a tag Release would refuse, so
# the two either land together or not at all.
if ! git push --atomic origin "refs/notes/release-gate:refs/notes/release-gate" "refs/tags/$TAG:refs/tags/$TAG"; then
  echo "tag-push: the push failed, so nothing was published. Both refs exist locally;" >&2
  echo "          retry with the same command:" >&2
  echo "          git push --atomic origin refs/notes/release-gate refs/tags/$TAG" >&2
  echo "          (HTTPS needs the proxy: HTTPS_PROXY=http://127.0.0.1:7892 …)" >&2
  exit 1
fi

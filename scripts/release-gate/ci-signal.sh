#!/usr/bin/env bash
# ci-signal.sh — "the commit I am about to release was green" as a check, not as a hope.
#
# Why this exists (doc/403 §7.3): `ci.yml` was red on every push from 2026-12-05 and it
# never stopped a release, because Release's `preflight` only runs the gate's static tier
# and nothing read CI. A pipeline that cannot make anything more expensive is decoration.
# This script turns one GitHub fact into an exit code:
#
#   exit 0  the newest `ci.yml` run for that commit finished with `success`
#   exit 1  there is no such run / it is still running / it failed
#   exit 3  the fact cannot be read (no token, no repository, network refused)
#
# 3 is not 0 on purpose: "unreadable" and "green" must not print the same line, which is
# the shape doc/385 and doc/401 spent two rounds on. A commit nobody tested is `exit 1`,
# not `exit 0`: "no run" is a missing certificate, not a passing one.
#
# Usage:
#   ci-signal.sh <sha> [--workflow ci.yml] [--json FILE]
#   ci-signal.sh --selftest
#
# Environment: GITHUB_TOKEN (a token that can read Actions), GITHUB_REPOSITORY (owner/repo).
# `--json FILE` reads a saved API response instead of the network; the selftest uses it, and
# so does anyone who wants to argue with a past verdict.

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

SHA=""
WORKFLOW="ci.yml"
JSON_FILE=""

while [ $# -gt 0 ]; do
  case "$1" in
    --selftest) SELFTEST=1 ;;
    --workflow) WORKFLOW="${2:-}"; shift ;;
    --json) JSON_FILE="${2:-}"; shift ;;
    -h|--help) sed -n '2,30p' "$0"; exit 0 ;;
    -*) say "ci-signal: unknown option $1"; exit 1 ;;
    *) SHA="$1" ;;
  esac
  shift
done

# ── the verdict, shared by the real run and the selftest ─────────────────
# Reads a `workflow_runs` list and prints a verdict. One implementation means the
# selftest tests the code that actually runs, not a copy of it.
read_verdict() { # read_verdict <json file> <sha>
  local py
  py="$(pick_python)" || { say "ci-signal: FAIL — no python on PATH (unreadable is not green)"; return 3; }
  [ -n "$py" ] || { say "ci-signal: FAIL — no python on PATH (unreadable is not green)"; return 3; }

  "$py" - "$1" "$2" <<'PY'
import json
import sys

path, sha = sys.argv[1], sys.argv[2]
try:
    with open(path, encoding="utf-8") as handle:
        payload = json.load(handle)
except Exception as exc:  # unreadable is not green
    print(f"ci-signal: FAIL - cannot read {path}: {exc}")
    sys.exit(3)

if isinstance(payload, dict) and payload.get("message") and not payload.get("workflow_runs"):
    print(f"ci-signal: FAIL - the API answered with an error: {payload['message']}")
    sys.exit(3)

runs = payload.get("workflow_runs") or []
if not runs:
    print(f"ci-signal: FAIL - no ci run exists for {sha}; a commit nobody tested has no certificate")
    sys.exit(1)

# Newest first: the API returns them in reverse chronological order, and `run_attempt`
# repeats a re-run of the same run, so take the first entry.
run = runs[0]
run_sha = (run.get("head_sha") or "")[:12]
status = run.get("status") or "unknown"
conclusion = run.get("conclusion")

if (run.get("head_sha") or "") != sha:
    print(f"ci-signal: FAIL - asked about {sha[:12]}, the API answered about {run_sha}")
    sys.exit(1)

if status != "completed":
    print(f"ci-signal: FAIL - run {run.get('id')} for {run_sha} is still {status};")
    print("           a run that has not finished is not a certificate")
    if run.get("html_url"):
        print(f"           {run['html_url']}")
    sys.exit(1)

if conclusion != "success":
    print(f"ci-signal: FAIL - run {run.get('id')} for {run_sha} concluded {conclusion}")
    if run.get("html_url"):
        print(f"           {run['html_url']}")
    sys.exit(1)

print(f"ci-signal: ok - run {run.get('id')} for {run_sha} concluded success")
if run.get("html_url"):
    print(f"           {run['html_url']}")
sys.exit(0)
PY
}

# ── selftest ─────────────────────────────────────────────────────────────
if [ "${SELFTEST:-0}" = "1" ]; then
  say "selftest: can this check refuse? (green, red, half-finished, absent, unreadable)"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  fixture() { # fixture <file> <status> <conclusion> <sha>
    cat > "$1" <<JSON
{"total_count": 1, "workflow_runs": [{"id": 4711, "head_sha": "$4", "status": "$2", "conclusion": $3, "html_url": "https://example.invalid/run/4711"}]}
JSON
    printf '%s' "$1"
  }

  sha=0123456789abcdef0123456789abcdef01234567

  if out=$(read_verdict "$(fixture "$tmp/green.json" completed '"success"' "$sha")" "$sha"); then
    say "ok      the control passes: $(printf '%s' "$out" | head -1)"
  else
    say "SELFTEST FAIL: the control fixture does not pass"; printf '%s\n' "$out"; exit 1
  fi

  expect_refusal() { # expect_refusal <wanted exit> <sentence fragment> <json file> <sha>
    local want="$1" needle="$2" file="$3" got out
    out=$(read_verdict "$file" "$4"); got=$?
    if [ "$got" != "$want" ]; then
      say "SELFTEST FAIL: wanted exit $want, got $got"; printf '%s\n' "$out"; exit 1
    fi
    case "$out" in
      *"$needle"*) say "ok      exit $got: $needle" ;;
      *) say "SELFTEST FAIL: exit $got but the sentence does not mention '$needle'"; printf '%s\n' "$out"; exit 1 ;;
    esac
  }

  expect_refusal 1 "concluded failure" \
    "$(fixture "$tmp/red.json" completed '"failure"' "$sha")" "$sha"
  expect_refusal 1 "is still in_progress" \
    "$(fixture "$tmp/busy.json" in_progress null "$sha")" "$sha"
  expect_refusal 1 "no ci run exists" \
    "$(printf '{"total_count": 0, "workflow_runs": []}' > "$tmp/none.json"; printf '%s' "$tmp/none.json")" "$sha"
  expect_refusal 1 "the API answered about" \
    "$(fixture "$tmp/other.json" completed '"success"' 9999999999999999999999999999999999999999)" "$sha"
  expect_refusal 3 "cannot read" "$tmp/absent.json" "$sha"
  expect_refusal 3 "the API answered with an error" \
    "$(printf '{"message": "Must have admin rights to Repository."}' > "$tmp/denied.json"; printf '%s' "$tmp/denied.json")" "$sha"

  say "ci-signal: SELFTEST PASS (6 refusals, 1 control)"
  exit 0
fi

case "$SHA" in
  "") say "ci-signal: usage: ci-signal.sh <sha> [--workflow ci.yml] [--json FILE] | --selftest"; exit 1 ;;
  *[!0-9a-fA-F]*) say "ci-signal: '$SHA' is not a commit sha"; exit 1 ;;
esac

# A short sha is fine for a human, not for this question: the answer has to be about one
# commit, so let git resolve a tag/branch name if that is what was handed over.
if [ "${#SHA}" -lt 40 ]; then
  if resolved=$(git rev-parse --verify --quiet "${SHA}^{commit}" 2>/dev/null); then
    SHA="$resolved"
  fi
fi

if [ -n "$JSON_FILE" ]; then
  read_verdict "$JSON_FILE" "$SHA"; exit $?
fi

if [ -z "${GITHUB_TOKEN:-}" ]; then
  say "ci-signal: N/A - no GITHUB_TOKEN, so the CI signal cannot be read"
  say "           (unreadable is not green: this is exit 3, never 0)"
  exit 3
fi
if [ -z "${GITHUB_REPOSITORY:-}" ]; then
  say "ci-signal: N/A - no GITHUB_REPOSITORY (owner/repo), so the CI signal cannot be read"
  exit 3
fi

api="https://api.github.com/repos/${GITHUB_REPOSITORY}/actions/workflows/${WORKFLOW}/runs?head_sha=${SHA}&per_page=20"
out_file="$(mktemp)"
trap 'rm -f "$out_file"' EXIT

if ! code=$(curl -sS -o "$out_file" -w '%{http_code}' \
    -H "Authorization: Bearer ${GITHUB_TOKEN}" \
    -H "Accept: application/vnd.github+json" \
    -H "X-GitHub-Api-Version: 2022-11-28" \
    "$api" 2>"$out_file.err"); then
  say "ci-signal: N/A - the request to api.github.com failed: $(head -1 "$out_file.err" 2>/dev/null)"
  rm -f "$out_file.err"
  exit 3
fi
rm -f "$out_file.err"

if [ "$code" != "200" ]; then
  say "ci-signal: N/A - the API answered HTTP $code for ${API_LABEL:-$api}"
  head -c 400 "$out_file" 2>/dev/null
  say ""
  exit 3
fi

read_verdict "$out_file" "$SHA"

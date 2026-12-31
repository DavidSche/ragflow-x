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
# Which run counts (fixed 2026-12-08, the v0.7.4 tag). `ci.yml` triggers on branches *and*
# on `v*` tags, so pushing a release tag starts a **second** run of the same tree. On
# v0.7.4 that second run (47892257258) had one job cancelled — the macOS leg — while the
# branch run for the same commit (47892240247) was green. "Newest run for the sha" then
# answered *failure*, and the tag could never be released no matter how green its branch
# was: a duplicate of the certificate was allowed to veto it. The verdict now reads the
# newest **branch** run (`refs/heads/…`); a commit whose only runs are tag runs is refused
# with a sentence that says exactly that, because that case is `exit 1`, not a green.
#
# Usage:
#   ci-signal.sh <sha> [--workflow ci.yml] [--json FILE] [--run-id-file FILE]
#   ci-signal.sh <sha> --wait [--timeout 20m] [--interval 20s]
#   ci-signal.sh --selftest
#
# `--wait` exists because of the v0.7.6 tag (2026-12-15, doc/415 F1). Pushing a release tag
# starts a run of `ci.yml` on the same commit, and at that instant the *branch* run of that
# commit is usually still queued: on v0.7.6 the tag run began at 16:50:05Z and the branch run
# at 16:52:12Z. A single read refused a release that would have been green fourteen minutes
# later - and a tag cannot be moved, so the refusal was permanent. `--wait` keeps reading the
# same newest-branch-run until it *concludes*, up to `--timeout` (default 25m). A conclusive
# red is still refused at once: waiting cannot turn a red run green. A timeout is exit 1 and
# says so; it is never a pass, and "unreadable" (exit 3) does not wait at all - a broken
# token does not get better by being asked again for twenty minutes.
#
# Every read also records which of green / running / absent / red / mismatch / unreadable it
# saw, so the wait loop decides from the verdict itself instead of grepping its own prose.
#
# `--run-id-file FILE` writes the certified run's id, and writes it only when this check
# says success — the caller that wants to fetch *that run's* artifacts must not be able to
# read an id left behind by a refusal (a stale id beside a red verdict is a report
# fetched for a commit that this check just refused).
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
RUN_ID_FILE=""
WAIT=0
WAIT_TIMEOUT="25m"
WAIT_INTERVAL="20s"

while [ $# -gt 0 ]; do
  case "$1" in
    --selftest) SELFTEST=1 ;;
    --workflow) WORKFLOW="${2:-}"; shift ;;
    --json) JSON_FILE="${2:-}"; shift ;;
    --run-id-file) RUN_ID_FILE="${2:-}"; shift ;;
    --wait) WAIT=1 ;;
    --timeout) WAIT_TIMEOUT="${2:-}"; shift ;;
    --interval) WAIT_INTERVAL="${2:-}"; shift ;;
    -h|--help) awk 'NR>1 && /^set -uo pipefail/{exit} NR>1' "$0"; exit 0 ;;
    -*) say "ci-signal: unknown option $1"; exit 1 ;;
    *) SHA="$1" ;;
  esac
  shift
done

# ── the verdict, shared by the real run and the selftest ─────────────────
# Reads a `workflow_runs` list and prints a verdict. One implementation means the
# selftest tests the code that actually runs, not a copy of it.
read_verdict() { # read_verdict <json file> <sha> [run-id-out] [state-out]
  local py
  py="$(pick_python)" || { say "ci-signal: FAIL — no python on PATH (unreadable is not green)"; return 3; }
  [ -n "$py" ] || { say "ci-signal: FAIL — no python on PATH (unreadable is not green)"; return 3; }

  "$py" - "$1" "$2" "${3:-}" "${4:-}" <<'PY'
import json
import re
import sys

path, sha = sys.argv[1], sys.argv[2]
id_out = sys.argv[3] if len(sys.argv) > 3 else ""
state_out = sys.argv[4] if len(sys.argv) > 4 else ""


def finish(code, state, *lines):
    """The verdict and the state its caller's wait loop needs, written together.

    The state goes out on *every* path, not just on green: a loop deciding "keep waiting or
    give up" must not have to grep the prose, and a state file that only existed on success
    would read as "red" to whoever looked next.
    """
    if state_out:
        try:
            with open(state_out, "w", encoding="utf-8") as handle:
                handle.write(state + "\n")
        except Exception:  # a state file we cannot write must not change the verdict
            pass
    if lines:
        print("\n".join(lines))
    sys.exit(code)


try:
    with open(path, encoding="utf-8") as handle:
        payload = json.load(handle)
except Exception as exc:  # unreadable is not green
    finish(3, "unreadable", f"ci-signal: FAIL - cannot read {path}: {exc}")

if isinstance(payload, dict) and payload.get("message") and not payload.get("workflow_runs"):
    finish(3, "unreadable", f"ci-signal: FAIL - the API answered with an error: {payload['message']}")

runs = payload.get("workflow_runs") or []
if not runs:
    finish(1, "absent", f"ci-signal: FAIL - no ci run exists for {sha}; a commit nobody tested has no certificate")


def is_branch_run(entry):
    """A run of the commit on a branch, not the duplicate a tag push starts.

    The list endpoint (`/actions/workflows/{id}/runs`) omits `ref`, so the tag is
    recognised two ways: `ref` when it is there, otherwise the name in `head_branch` —
    and the name test is the shape `release.yml` itself triggers on (`tags: ["v*"]`,
    i.e. `v1.2.3`). Both miss one way: a branch literally named `v1.2.3` would be read as
    a tag. That failure is a **refusal**, not a green (`no branch run for this commit`),
    which is the direction an unreadable fact has to fail in.
    """
    ref = entry.get("ref")
    if ref:
        return not ref.startswith("refs/tags/")
    branch = entry.get("head_branch") or ""
    return not re.match(r"^v\d+\.\d+\.\d+", branch)


# Newest first: the API returns them in reverse chronological order, and `run_attempt`
# repeats a re-run of the same run, so take the first entry that is a branch run.
branch_runs = [r for r in runs if is_branch_run(r)]
if not branch_runs:
    tag_refs = ", ".join(sorted({(r.get("ref") or r.get("head_branch") or "?") for r in runs}))
    finish(1, "absent",
           f"ci-signal: FAIL - every ci run for {sha[:12]} is a tag run ({tag_refs});",
           "           a tag push re-tests bytes a branch already tested - the certificate",
           "           is the branch run, and there is none for this commit")
run = branch_runs[0]
run_sha = (run.get("head_sha") or "")[:12]
status = run.get("status") or "unknown"
conclusion = run.get("conclusion")

if (run.get("head_sha") or "") != sha:
    finish(1, "mismatch", f"ci-signal: FAIL - asked about {sha[:12]}, the API answered about {run_sha}")

if status != "completed":
    finish(1, "running",
           f"ci-signal: FAIL - run {run.get('id')} for {run_sha} is still {status};",
           "           a run that has not finished is not a certificate",
           *([f"           {run['html_url']}"] if run.get("html_url") else []))

if conclusion != "success":
    finish(1, "red",
           f"ci-signal: FAIL - run {run.get('id')} for {run_sha} concluded {conclusion}",
           *([f"           {run['html_url']}"] if run.get("html_url") else []))

lines = [f"ci-signal: ok - run {run.get('id')} for {run_sha} concluded success"]
if run.get("html_url"):
    lines.append(f"           {run['html_url']}")
# The id is written before the verdict is reported, and only on this path: the caller
# fetches artifacts from exactly the run that was certified, not "the run for this sha"
# (there can be several).
if id_out:
    try:
        with open(id_out, "w", encoding="utf-8") as handle:
            handle.write(f"{run.get('id')}\n")
    except Exception as exc:
        finish(3, "unreadable", f"ci-signal: FAIL - the run is certified but its id could not be handed on: {exc}")
finish(0, "green", *lines)
PY
}

parse_duration() { # parse_duration 90s|25m|2h|300 -> seconds on stdout
  local v=$1 n mul
  case "$v" in
    *s) n=${v%s}; mul=1 ;;
    *m) n=${v%m}; mul=60 ;;
    *h) n=${v%h}; mul=3600 ;;
    *) n=$v; mul=1 ;;
  esac
  case "$n" in ''|*[!0-9]*) return 1 ;; esac
  printf '%s\n' $((n * mul))
}

# ── selftest ─────────────────────────────────────────────────────────────
if [ "${SELFTEST:-0}" = "1" ]; then
  say "selftest: can this check refuse? (green, red, half-finished, absent, unreadable, tag-duplicate)"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  fixture() { # fixture <file> <status> <conclusion> <sha> [ref ...]
    local file="$1" status="$2" conclusion="$3" sha="$4" refs="" sep="" i=0 ref
    shift 4
    [ "$#" -eq 0 ] && set -- refs/heads/main
    for ref in "$@"; do
      i=$((i + 1))
      refs="${refs}${sep}{\"id\": $((4700 + i)), \"head_sha\": \"${sha}\", \"status\": \"${status}\", \"conclusion\": ${conclusion}, \"ref\": \"${ref}\", \"html_url\": \"https://example.invalid/run/$((4700 + i))\"}"
      sep=,
    done
    printf '{"total_count": %s, "workflow_runs": [%s]}\n' "$i" "$refs" > "$file"
    printf '%s' "$file"
  }

  sha=0123456789abcdef0123456789abcdef01234567

  if out=$(read_verdict "$(fixture "$tmp/green.json" completed '"success"' "$sha")" "$sha" "$tmp/run-id"); then
    say "ok      the control passes: $(printf '%s' "$out" | sed -n '1p')"
    if [ "$(tr -d '[:space:]' < "$tmp/run-id")" = "4701" ]; then
      say "ok      the certified run's id is handed on (4701), so the caller can fetch that run's report"
    else
      say "SELFTEST FAIL: the run id handed on is '$(cat "$tmp/run-id" 2>/dev/null)', not the run it certified"
      exit 1
    fi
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

  # 2026-12-08, the v0.7.4 tag: the newest run for the commit was the tag's own duplicate
  # (its macOS leg cancelled) while the branch run for the same commit was green. Reading
  # "newest" made a green commit unreleasable. The branch run is the certificate.
  cat > "$tmp/tag-red.json" <<JSON
{"total_count": 2, "workflow_runs": [
  {"id": 4702, "head_sha": "$sha", "status": "completed", "conclusion": "failure", "ref": "refs/tags/v0.7.4", "html_url": "https://example.invalid/run/4702"},
  {"id": 4701, "head_sha": "$sha", "status": "completed", "conclusion": "success", "ref": "refs/heads/main", "html_url": "https://example.invalid/run/4701"}]}
JSON
  if out=$(read_verdict "$tmp/tag-red.json" "$sha"); then
    case "$out" in
      *"run 4701"*) say "ok      a red tag run does not veto a green branch run: $(printf '%s' "$out" | sed -n '1p')" ;;
      *) say "SELFTEST FAIL: the branch run was not the one read"; printf '%s\n' "$out"; exit 1 ;;
    esac
  else
    say "SELFTEST FAIL: a red tag run vetoed a green branch run - the v0.7.4 shape is back"
    printf '%s\n' "$out"; exit 1
  fi
  expect_refusal 1 "every ci run for" \
    "$(fixture "$tmp/tag-only.json" completed '"success"' "$sha" refs/tags/v0.7.4)" "$sha"

  # The list endpoint omits `ref`; the tag then has to be recognised by `head_branch`.
  # This is the payload shape the real API answered for v0.7.4 (tmp/ci-runs-987697b.json).
  cat > "$tmp/no-ref.json" <<JSON
{"total_count": 2, "workflow_runs": [
  {"id": 4802, "head_sha": "$sha", "head_branch": "v0.7.4", "status": "completed", "conclusion": "failure"},
  {"id": 4801, "head_sha": "$sha", "head_branch": "main", "status": "completed", "conclusion": "success"}]}
JSON
  if out=$(read_verdict "$tmp/no-ref.json" "$sha"); then
    case "$out" in
      *"run 4801"*) say "ok      without ref, the tag is read by head_branch: $(printf '%s' "$out" | sed -n '1p')" ;;
      *) say "SELFTEST FAIL: the api shape without ref was not handled"; printf '%s\n' "$out"; exit 1 ;;
    esac
  else
    say "SELFTEST FAIL: the ref-less api payload (the real one) still vetoes"; printf '%s\n' "$out"; exit 1
  fi

  # ── the wait loop (doc/415 F1: the tag was refused on a run that had not started yet) ──
  # The loop decides from the recorded state, so the state is asserted per verdict rather
  # than inferred from the prose: a green/red/running/absent that reads wrong here would
  # make `--wait` either hang or give up early, and neither shows in an exit code alone.
  state_of() { # state_of <json file> -> the state word
    rm -f "$tmp/state"
    read_verdict "$1" "$sha" "" "$tmp/state" >/dev/null 2>&1 || true
    tr -d '[:space:]' < "$tmp/state" 2>/dev/null
  }
  for pair in       "green:$(fixture "$tmp/s-green.json" completed '"success"' "$sha")"       "red:$(fixture "$tmp/s-red.json" completed '"failure"' "$sha")"       "running:$(fixture "$tmp/s-busy.json" in_progress null "$sha")"       "absent:$(fixture "$tmp/s-tagonly.json" completed '"success"' "$sha" refs/tags/v0.7.6)"; do
    want=${pair%%:*}; file=${pair#*:}
    got=$(state_of "$file")
    if [ "$got" = "$want" ]; then
      say "ok      state '$want' is recorded for the wait loop, from the verdict and not its prose"
    else
      say "SELFTEST FAIL: wanted state '$want', the verdict recorded '$got'"; exit 1
    fi
  done
  got=$(state_of "$tmp/none.json")
  if [ "$got" = absent ]; then
    say "ok      state 'absent' when the commit has no run at all (tag pushed before CI started)"
  else
    say "SELFTEST FAIL: the no-runs case recorded state '$got', so --wait would give up at once"; exit 1
  fi

  # A zero budget proves the loop's two edges without waiting: green finishes, still-running
  # times out with the reason, red is refused without ever claiming to wait.
  out=$(bash "$0" "$sha" --json "$tmp/green.json" --wait --timeout 0 2>&1); got=$?
  if [ "$got" = 0 ]; then
    say "ok      --wait returns 0 the moment the run has concluded"
  else
    say "SELFTEST FAIL: --wait on a concluded green run exited $got"; printf '%s
' "$out"; exit 1
  fi
  out=$(bash "$0" "$sha" --json "$tmp/busy.json" --wait --timeout 0 2>&1); got=$?
  case "$out" in
    *waited*"is still running"*)
      if [ "$got" = 1 ]; then say "ok      --wait on a run that never finishes times out (exit 1) and says why"
      else say "SELFTEST FAIL: the timeout exited $got, not 1"; printf '%s
' "$out"; exit 1; fi ;;
    *) say "SELFTEST FAIL: --wait did not report a timeout for a half-finished run"; printf '%s
' "$out"; exit 1 ;;
  esac
  out=$(bash "$0" "$sha" --json "$tmp/red.json" --wait --timeout 0 2>&1); got=$?
  case "$out" in
    *"concluded failure"*)
      if [ "$got" = 1 ] && ! grep -q "waiting -" <<< "$out"; then
        say "ok      a conclusive red is refused at once; --wait never buys a red run more time"
      else
        say "SELFTEST FAIL: a red run was waited on (exit $got)"; printf '%s
' "$out"; exit 1
      fi ;;
    *) say "SELFTEST FAIL: --wait on a red run did not report the failure"; printf '%s
' "$out"; exit 1 ;;
  esac
  out=$(bash "$0" "$sha" --json "$tmp/green.json" --wait --timeout soon 2>&1); got=$?
  if [ "$got" = 3 ]; then say "ok      a --timeout that is not a duration is exit 3, not a silent 25m"
  else say "SELFTEST FAIL: --timeout soon exited $got, not 3"; printf '%s
' "$out"; exit 1; fi

  say "ci-signal: SELFTEST PASS (7 refusals, 1 control, 2 tag-duplicate tolerances, run id handed on,"
  say "                              9 wait-loop checks: 5 recorded states, timeout, concluded green, red refused at once, bad --timeout)"
  exit 0
fi

case "$SHA" in
  "") say "ci-signal: usage: ci-signal.sh <sha> [--workflow ci.yml] [--json FILE] [--run-id-file FILE] | --selftest"; exit 1 ;;
  *[!0-9a-fA-F]*) say "ci-signal: '$SHA' is not a commit sha"; exit 1 ;;
esac

# A run id left behind by an earlier call would outlive the verdict that produced it.
if [ -n "$RUN_ID_FILE" ]; then rm -f "$RUN_ID_FILE"; fi

# A short sha is fine for a human, not for this question: the answer has to be about one
# commit, so let git resolve a tag/branch name if that is what was handed over.
if [ "${#SHA}" -lt 40 ]; then
  if resolved=$(git rev-parse --verify --quiet "${SHA}^{commit}" 2>/dev/null); then
    SHA="$resolved"
  fi
fi

# ── one read, shared by the single shot and the wait loop ────────────────
if [ -z "$JSON_FILE" ]; then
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
fi

out_file="$(mktemp)"
STATE_FILE="$(mktemp)"
trap 'rm -f "$out_file" "$out_file.err" "$STATE_FILE"' EXIT

fetch_runs() { # fetch_runs — fills $out_file; 0 = read, 3 = unreadable
  local code
  if ! code=$(curl -sS -o "$out_file" -w '%{http_code}'       -H "Authorization: Bearer ${GITHUB_TOKEN}"       -H "Accept: application/vnd.github+json"       -H "X-GitHub-Api-Version: 2022-11-28"       "$api" 2>"$out_file.err"); then
    say "ci-signal: N/A - the request to api.github.com failed: $(head -1 "$out_file.err" 2>/dev/null)"
    return 3
  fi
  if [ "$code" != "200" ]; then
    say "ci-signal: N/A - the API answered HTTP $code for ${API_LABEL:-$api}"
    head -c 400 "$out_file" 2>/dev/null
    say ""
    return 3
  fi
  return 0
}

check_once() { # check_once — prints the verdict, records its state in $STATE_FILE, returns its code
  if [ -z "$JSON_FILE" ]; then
    fetch_runs || return 3
    read_verdict "$out_file" "$SHA" "$RUN_ID_FILE" "$STATE_FILE"
    return $?
  fi
  read_verdict "$JSON_FILE" "$SHA" "$RUN_ID_FILE" "$STATE_FILE"
}

if [ "$WAIT" = "1" ]; then
  timeout_s=$(parse_duration "$WAIT_TIMEOUT") || { say "ci-signal: --timeout '$WAIT_TIMEOUT' is not a duration (90s, 25m, 2h)"; exit 3; }
  interval_s=$(parse_duration "$WAIT_INTERVAL") || { say "ci-signal: --interval '$WAIT_INTERVAL' is not a duration (90s, 25m, 2h)"; exit 3; }
  [ "$interval_s" -ge 1 ] || interval_s=1
  started=$(date +%s)
  say "ci-signal: waiting for the branch run of ${SHA:0:12} to finish (up to $WAIT_TIMEOUT, checking every ${interval_s}s)"
  while :; do
    code=0
    out=$(check_once) || code=$?
    printf '%s
' "$out"
    state=$(cat "$STATE_FILE" 2>/dev/null || true)
    case "$state" in
      green) exit 0 ;;
      running|absent) ;;  # the two states that can still change on their own
      *) exit "$code" ;;  # red / mismatch / unreadable: asking again cannot change the answer
    esac
    left=$(( timeout_s - ($(date +%s) - started) ))
    if [ "$left" -le 0 ]; then
      say "ci-signal: FAIL - waited $WAIT_TIMEOUT and the branch run for ${SHA:0:12} is still $state;"
      say "           a run that has not finished is not a certificate. Re-run the release once ci.yml has finished."
      exit 1
    fi
    if [ "$interval_s" -gt "$left" ]; then sleep_s=$left; else sleep_s=$interval_s; fi
    say "ci-signal: waiting - branch run is $state; next check in ${sleep_s}s (${left}s left)"
    sleep "$sleep_s"
  done
fi

check_once
exit $?

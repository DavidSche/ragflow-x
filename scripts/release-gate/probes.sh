#!/usr/bin/env bash
# s16.probes-selfcheck — the live probes are in the tree, and they carry no credential.
#
# Doc/304 §7 item 12: the two scripts that produced T02's candidate pool and T16's drill
# evidence lived in `localenv/probes/`, which `.gitignore` excludes, so a clone could read
# doc/305 §2.3 and §4.3 and could not run one command they quote. v1.28 moved them to
# `scripts/probes/`. That trade has exactly one failure mode worth a gate row: a tracked
# file with a working password in it, which is how a "reproducible" probe becomes a
# credential leak that nobody notices because the file is otherwise useful.
#
# A `go test` cannot cover this (no Go), and grep alone would be a list of forbidden
# strings that ages badly. So this check holds four things instead:
#
#   ① no credential is stored: no non-empty literal assigned to a *PASSWORD*/*SECRET*
#     /*TOKEN* name, and none of the drill's historical strings, in any tracked file of
#     `scripts/probes/` — and the same two shapes over every tracked shell/python in
#     `scripts/` and `test/`, because item 24's tail found that this row only ever looked
#     inside `scripts/probes/` while the two files that *had* a credential lived outside it;
#   ② a missing credential is a *usage* sentence (exit 2) that names the variable, and it
#     fires **before** the first HTTP call — so the failure is never blamed on a host;
#   ③ `--offline` still prints the whole contract: every requirement, every step. A step
#     silently deleted from `STEPS_DOC` is a step nobody notices the drill no longer runs;
#   ④ the probes share `probe_common` and not each other — T02's seed probe importing
#     the T16 drill is the coupling item 12 named, and it is what made the pair
#     un-runnable outside `localenv/` in the first place.
#
# v1.41 adds a third probe (`w4_artifact_landing.py`) to the same contract. It measures
# W-4 (doc/304 §7 item 23) and its whole point is that "not yet" must stay distinguishable
# from "done": the four states A/B/C/D are separate readings, and only A+B+C+D together may
# print as 成立 (exit 0). So this check holds one more thing for it — ⑤ its own
# `--selftest` passes, because a verdict nobody has proved can fail is a verdict that
# reads green on the day the writer starts lying.
#
# What this does NOT cover, said out loud: it never contacts a host. The live readings are
# doc/305 §2.3 (pool) and §4.3 (11/11 PASS), not this script's.
#
# Usage:
#   bash scripts/release-gate/probes.sh             # the check (hermetic, ~2s)
#   bash scripts/release-gate/probes.sh --selftest  # prove the check can fail
#
# PROBES_DIR exists for `--selftest` only: proving a refusal must not require editing a
# tracked file.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 1

DIR="${PROBES_DIR:-scripts/probes}"
T16="$DIR/t16_live_drill.py"
T02="$DIR/t02_seed_gold_pool.py"
W4="$DIR/w4_artifact_landing.py"
# The W-4 *reader* driver (doc/318 §十一 D-11). It is not a probe this check runs — it drives a
# report write — but it is a tracked file that may store a credential, and it did: the default
# argument of `os.environ.get("RGX_VERIFY_PASS", …)`. It was in none of the lists below, so the
# shape check stayed green while the drill password sat in the tree. Named here so ① walks it,
# and mutation ⑳ proves the name is live (a list entry nobody exercises is a comment).
W4D="$DIR/w4_drill.py"
# The W-4 *writer* is deliberately not a variable here: this check must never gain a
# path to it (doc/304 E97 — a gate that can start a compile can lose a dataset). What
# it runs instead is the writer's pure wait classifier, whose tests cannot write.
WAIT="$DIR/w4_wait_state.py"
WAITTEST="$DIR/test_w4_wait_state.py"
# The W-4 *diagnosis* probe. Also read-only, also not a writer: it reads the engine's
# ingestion logs, which is where the Compiler failure reason actually lives (doc/304 E103).
EVID="$DIR/w4_compiler_evidence.py"
COMMON="$DIR/probe_common.py"
README="$DIR/README.md"
# T27 (doc/301 §10.3): the chat-only role, on a deployed instance. Read-write by
# design — it provisions a role and a user — so what this check enforces is that it
# is in the tree, compiles, refuses before the network, and carries no credential.
# Its live reading is doc/304 §5.3, not this script's exit code.
T27="$DIR/t27_chat_only_role.py"
# T29 (doc/304 §4 E175): the tenant boundary between two workspaces, on a deployed
# instance. Read-write by design (it provisions two workspaces and deletes them again), so
# what this row holds for it is what it holds for T27 — in the tree, compiles, refuses
# before the network, carries no credential — plus its nine-step contract, because a drill
# that publishes eight of nine steps is a drill whose ninth nobody misses.
T29="$DIR/t29_role_tenant_isolation.py"
# T30 (doc/304 §4 E176): the front door's Accept-Encoding negotiation. Read-only, no
# credential at all — and the only probe here with a `--selftest`, because its whole job is
# to tell the fixed binary from the broken one: the selftest runs the same seven steps
# against a local server carrying E176's old substring rule and requires a red S2.
T30="$DIR/t30_webfs_encoding.py"

# `command -v python3` on Windows can resolve to the Store alias; the first one that runs
# `-c pass` wins. Same discipline as `pick_python()` in scripts/release-gate.sh.
PY="${PROBES_PYTHON:-}"
if [ -z "$PY" ]; then
  for c in python3 python py; do
    if command -v "$c" >/dev/null 2>&1 && "$c" -c 'pass' >/dev/null 2>&1; then
      PY="$c"; break
    fi
  done
fi

fail=0
say()  { printf '%s\n' "$*"; }
bad()  { printf 'FAIL  %s\n' "$*"; fail=1; }
good() { printf 'ok    %s\n' "$*"; }

# ── fixture vocabulary ───────────────────────────────────────────────────────
# The mutations need a working-*looking* credential. The real drill password lived in four
# places in this file until doc/318 §十一 D-11, which is the defect the mutations exist to
# detect: a guard that ships the credential it forbids is the leak, not the guard. The shape is
# what is under test, so the value is synthetic — and the historical names the checks grep for
# are assembled from fragments for the same reason.
SYNTH='Synthetic#NotARealCredential'
HIST_NEEDLE="Rgx""Test|Rgx""Drill|zhix""iang@|lic""tor|MPZ""MtiIw"

# ── selftest: twenty mutations, each of which must be refused ───────────────────
if [ "${1:-}" = "--selftest" ]; then
  # ── twenty mutations, five at a time ─────────────────────────────────────
  # Every mutation is "plant one defect, then run the *whole* check over a copy of the probe
  # directory and require the specific refusal". Until now all twenty shared one scratch copy
  # (mutate → run → restore), which is the only reason they had to run one after another: 20 ×
  # ~9 s of `bash $0` = the 179 s this row cost. Each mutation now gets **its own copy**, so
  # nothing is restored and nothing is skipped — the inner run is still the full check, and the
  # only thing that changed is how many of them are in flight.
  #
  # What must stay identical, and is checked by reading the output: the twenty `ok` lines, in
  # order, each naming the defect it refused (a mutation that stops being refused prints its
  # own `SELFTEST FAIL:` and the whole row goes red, as before).
  #
  # The wave size is `PROBES_SELFTEST_JOBS` (default 5). It is bounded because each inner run
  # itself starts a dozen python processes; "spawn all twenty" would measure the box's memory,
  # not the check.
  st_root="$(mktemp -d)"
  trap 'rm -rf "$st_root"' EXIT
  st_jobs="${PROBES_SELFTEST_JOBS:-5}"
  case "$st_jobs" in ''|*[!0-9]*) st_jobs=5 ;; esac
  [ "$st_jobs" -ge 1 ] 2>/dev/null || st_jobs=1
  [ "$st_jobs" -le 20 ] 2>/dev/null || st_jobs=20
  say "selftest: can this check refuse? (a re-added password, a hidden one, a deleted step, a re-coupled pair, a gate that runs the writer, a diagnosis probe that can write, a repair predicate that widens into 'safe')"
  say "selftest: 20 mutations, $st_jobs in flight"

  # The whole directory, not a list: the wait-state tests read the W-4 writer's AST by name
  # (doc/304 E97 — they must never *import* it), so a scratch copy that omits it makes two of
  # their cases fail for a reason that has nothing to do with what they assert. Naming the
  # writer here would trip `test_probes_sh_never_executes_the_writer` — and it should: this
  # script has no business holding a path to it. A directory copy hands out nothing runnable.

  # Each function receives its own scratch directory ($1, already a full copy of "$DIR") and
  # returns 0 only if the check refused the planted defect with the expected sentence. On
  # failure it prints the same two lines it always printed.
  mut_01() { # a credential put back: a name ending in _PASSWORD with a working literal.
    local d="$1" out rc
    printf '\nDEFAULT_PASSWORD = "%s"\n' "$SYNTH" >> "$d/t16_live_drill.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'stores a credential'; then
      say "SELFTEST FAIL: a password literal in a tracked probe was accepted"; say "$out"; return 1
    fi
  }
  mut_02() { # a step deleted from the *published* contract; the drill would still run S1–S10.
    local d="$1" out rc
    sed '/("S8", "acknowledge one finding/d' "$T16" > "$d/t16_live_drill.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'steps in the contract'; then
      say "SELFTEST FAIL: a deleted step went unnoticed"; say "$out"; return 1
    fi
  }
  mut_03() { # the coupling item 12 named: T02 importing the drill again.
    local d="$1" out rc
    printf '\nimport t16_live_drill  # noqa: F401\n' >> "$d/t02_seed_gold_pool.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'must not import the drill'; then
      say "SELFTEST FAIL: T02 importing the drill was accepted"; say "$out"; return 1
    fi
  }
  mut_04() { # the hole this check had on its first day: `${VAR:-literal}` hides the value.
    local d="$1" out rc
    printf '\nDEFAULT_PASS="${RGX_VERIFY_PASS:-%s}"\n' "$SYNTH" >> "$d/t16_live_drill.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'stores a credential'; then
      say "SELFTEST FAIL: a literal hidden in a \${VAR:-literal} default was accepted"; say "$out"; return 1
    fi
  }
  mut_05() { # 'not_yet' must never print as 成立: an empty revision is not established.
    local d="$1" out rc
    sed 's/if hinted <= 0:/if False:/' "$W4" > "$d/w4_artifact_landing.py"
    out="$("$PY" "$d/w4_artifact_landing.py" --selftest 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'failed'; then
      say "SELFTEST FAIL: a W-4 verdict that reports 'not yet' as established was accepted"; say "$out"; return 1
    fi
  }
  mut_06() { # a gate line that could start a compile. The mutation makes probes.sh *look like*
    # it runs the writer; nothing is executed (the copy is only read), and the wait-state tests
    # must refuse it. The name is assembled from two pieces on purpose: the test below refuses
    # any single line of *this file* that carries the writer's executable token, so the mutation
    # text itself must not look like such a line.
    local d="$1" out rc
    local W="w4_wiki_"; W="${W}pilot.py"
    { cat "$0"; printf '
%s
' "out=\"\$(\"\$PY\" \"\$DIR/$W\" --status 2>&1)\""; }     > "$d/probes-executes-writer.sh"
    out="$(PROBES_SH="$d/probes-executes-writer.sh" "$PY" "$WAITTEST" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'must not run the writer'; then
      say "SELFTEST FAIL: a gate line that runs the W-4 writer was accepted"; say "$out"; return 1
    fi
  }
  mut_07() { # a diagnosis probe that gained a writing verb: the read-only claim is the only
    # reason this file may point at a live dataset, so a `.post(` added anywhere must be refused.
    local d="$1" out rc
    { cat "$EVID"; printf '

def _post_that_should_not_exist(client, path):
    return client.session.post(path)
'; }     > "$d/w4_compiler_evidence.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'can write'; then
      say "SELFTEST FAIL: a diagnosis probe that can write was accepted"; say "$out"; return 1
    fi
  }
  mut_08() { # the guard lifted off the seam: the method is still checked *somewhere* (still
    # defined, still tested), it just no longer runs before the socket. The mutation that reads
    # as a harmless refactor.
    local d="$1" out rc
    sed 's/^        assert_read_only(method) .*$/        pass  # guard removed/'     "$EVID" > "$d/w4_compiler_evidence.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'not called above the request seam'; then
      say "SELFTEST FAIL: a read-only guard lifted off the request seam was accepted"; say "$out"; return 1
    fi
  }
  mut_09() { # doc/304 §7 item 34's forbidden downgrade, in its most plausible shape: delete
    # "there must be something to repair" and the predicate authorises a write on a healthy set —
    # `safe` under a second name. The test that must go red is the one named below, not "some
    # test failed".
    local d="$1" out rc
    sed 's/^    if not failed:$/    if False:/' "$WAIT" > "$d/w4_wait_state.py"
    out="$(PROBES_SH="$0" "$PY" "$d/test_w4_wait_state.py" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'test_a_clean_set_has_nothing_to_repair'; then
      say "SELFTEST FAIL: a repair predicate that authorises a write with nothing to repair was accepted"; say "$out"; return 1
    fi
  }
  mut_10() { # the other direction, and the one that looks helpful: keep every rule but let a
    # *busy* set be repaired. A second dispatch queues behind the parse already running, and the
    # config write in the same action is refused by the engine (code 102). A client-side gate
    # exists to refuse before the socket does.
    local d="$1" out rc
    sed 's/^    if busy:$/    if False:/' "$WAIT" > "$d/w4_wait_state.py"
    out="$(PROBES_SH="$0" "$PY" "$d/test_w4_wait_state.py" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'test_busy_refuses_the_repair'; then
      say "SELFTEST FAIL: a repair predicate that permits a second dispatch over a running parse was accepted"; say "$out"; return 1
    fi
  }
  mut_11() { # the gap item 24 left open: the credential shapes were only ever looked for inside
    # `scripts/probes/`, so a `${VAR:-literal}` default in `scripts/` or `test/e2e/` had no
    # reader. The mutation is a scratch tree instead of a tracked file (proving a refusal must
    # not require editing one); the walk's *scope* is asserted separately in the normal run — by
    # name, for the two files item 24 names. Mutation plus scope assertion, not either alone.
    local d="$1" out rc
    mkdir -p "$d/scan"
    printf '#!/usr/bin/env bash\nAX_PASS="${RAGRFLOW_X_PASS:-%s}"\n' "$SYNTH" > "$d/scan/compare.sh"
    out="$(PROBES_SCAN_ROOT="$d/scan" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'a tracked script stores a credential'; then
      say "SELFTEST FAIL: a literal hidden in a \${VAR:-literal} default outside scripts/probes was accepted"; say "$out"; return 1
    fi
  }
  mut_12() { # the other half of ⑪: the scope assertion. A walk that quietly stops covering a
    # file is a check that keeps printing `ok` while looking at less — the same failure as an
    # `--only` that selects nothing. Pointing the walk at a list that omits one of item 24's two
    # files must be refused, and by name.
    local d="$1" out rc
    git ls-files scripts test 2>/dev/null | grep -E '\.(sh|py|mjs|js)$' \
      | grep -vE '^scripts/probes/|^scripts/release-gate/probes\.sh$' \
      | grep -vF 'test/e2e/scenario-templates/e2e_scenario_templates.py' > "$d/scan-list.txt"
    out="$(PROBES_SCAN_LIST="$d/scan-list.txt" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'no longer covers a file item 24 names'; then
      say "SELFTEST FAIL: a credential walk that stopped covering an e2e script was accepted"; say "$out"; return 1
    fi
  }
  mut_13() { # the exemption's width. `WS_PASS` is allowed by variable *and* env name *and* value
    # together; changing the value must stop the exemption matching. Without this mutation the
    # exemption is a name-only allowlist, and a real password could hide behind a fixture's name.
    local d="$1" out rc
    mkdir -p "$d/scan2/scenario-templates"
    sed 's/RGX_E2E_WS_PASS", "E2e#2026pass"/RGX_E2E_WS_PASS", "E2e#2026sealed"/' \
      test/e2e/scenario-templates/e2e_scenario_templates.py > "$d/scan2/scenario-templates/e2e_scenario_templates.py"
    if ! grep -qF 'E2e#2026sealed' "$d/scan2/scenario-templates/e2e_scenario_templates.py"; then
      say "SELFTEST FAIL: the WS_PASS exemption mutation could not be built (the line moved)"; return 1
    fi
    out="$(PROBES_SCAN_ROOT="$d/scan2" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'a tracked script stores a credential'; then
      say "SELFTEST FAIL: the WS_PASS exemption accepted a changed value"; say "$out"; return 1
    fi
  }
  mut_14() { # the relaxation E133 measured, widened into the check it replaced. Dropping the
    # "nothing overtook it" filter turns every failure in the log into a contradiction with
    # `fail_count=0`, which is what the probe printed on 2026-11-24 for a dataset whose two
    # documents had both succeeded since: four named failures, all of them ours, reported as
    # someone else's inconsistency. The case that must go red is the overturned pair — not "some
    # case failed".
    local d="$1" out rc
    sed 's/^                      if id(log) not in overtaken\]$/                      ]/'     "$EVID" > "$d/w4_compiler_evidence.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'a later success overtook are historical'; then
      say "SELFTEST FAIL: a probe that reads every logged failure as a live contradiction was accepted"; say "$out"; return 1
    fi
  }
  mut_15() { # and the other direction, the one that reads as mercy: call *every* failure
    # historical. Then nothing can ever contradict the summary, and a dataset that is FAILED
    # right now with `fail_count=0` stops being an inconsistency.
    local d="$1" out rc
    sed 's/^        return int(chunks or 0) > 0$/        return True/'     "$EVID" > "$d/w4_compiler_evidence.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'a failure nothing overtook still contradicts'; then
      say "SELFTEST FAIL: a probe that treats every failure as overtaken was accepted"; say "$out"; return 1
    fi
  }
  mut_16() { # the new probe's contract is *its* line, not the shared helper's: deleting a step
    # from t27 must be visible, or a T27 drill could publish five steps and still pass this check
    # (a contract nobody counts is a contract nobody has to keep).
    local d="$1" out rc
    sed '/("S4", "boundary:/d' "$T27" > "$d/t27_chat_only_role.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 't27_chat_only_role.py prints 5 steps'; then
      say "SELFTEST FAIL: a step deleted from T27's contract went unnoticed"; say "$out"; return 1
    fi
  }
  mut_17() { # and the file has to be *inside* the credential walk, not merely next to it: a
    # literal in t27 is the same defect item 12 named, one probe over.
    local d="$1" out rc
    { printf '\n'; printf 'DEFAULT_PASSWORD = "%s"\n' "$SYNTH"; } >> "$d/t27_chat_only_role.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'stores a credential'; then
      say "SELFTEST FAIL: a credential literal in T27 was accepted (the walk does not cover the new probe)"; say "$out"; return 1
    fi
  }
  mut_18() { # T29's contract is nine steps, and each is a different sentence about one boundary.
    # Losing S7 (the assignment half) would leave a drill that proves a tenant admin cannot *edit*
    # another workspace's role while saying nothing about handing it out — the half that produced
    # E175 in the first place.
    local d="$1" out rc
    sed '/("S7", "assignment:/d' "$T29" > "$d/t29_role_tenant_isolation.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 't29_role_tenant_isolation.py prints 8 steps'; then
      say "SELFTEST FAIL: a step deleted from T29's contract went unnoticed"; say "$out"; return 1
    fi
  }
  mut_19() { # T30's own verdict rule. Its green run is the only thing that says "this deployed
    # binary is not the broken one", so the mutation puts the old substring rule back into the
    # *fake* front door the selftest builds: both doors then answer alike, and a selftest that can
    # no longer tell them apart has to notice that about itself.
    local d="$1" out rc
    sed 's/^                use_gzip = _parse_q(ae) and len(body) >= 1024$/                use_gzip = "gzip" in ae and len(body) >= 1024/' \
      "$T30" > "$d/t30_webfs_encoding.py"
    out="$("$PY" "$d/t30_webfs_encoding.py" --selftest 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'SELFTEST FAIL'; then
      say "SELFTEST FAIL: a T30 selftest whose two front doors behave alike was accepted"; say "$out"; return 1
    fi
  }
  mut_20() { # D-11, the other half of ⑰. ⑰ proves a *probe* is inside the credential walk; this
    # one proves the W-4 *driver* is. Its password sat in `os.environ.get(ENV, "…")` — exactly the
    # shape PYHIDDEN encodes — and the file appeared in no list at all, so the pattern was right
    # and the walk was short. Re-adding it must be refused, or the name above is decoration.
    local d="$1" out rc
    { printf '\n'; printf 'DEFAULT_PASS = os.environ.get("RGX_VERIFY_PASS", "%s")\n' "$SYNTH"; } >> "$d/w4_drill.py"
    out="$(PROBES_DIR="$d" bash "$0" 2>&1)"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -q 'stores a credential'; then
      say "SELFTEST FAIL: a credential default in w4_drill.py was accepted (the driver is outside the walk)"; say "$out"; return 1
    fi
  }

  # The published contract of this row: id | the `ok` line it prints, in this order. The text is
  # the same text the sequential version printed — a mutation whose sentence changed is a
  # mutation whose meaning changed, and the diff of this file is where that has to be visible.
  ST_ORDER=(
    "01|a password literal in a tracked probe -> refused"
    "02|a step deleted from the printed contract -> refused"
    "03|T02 importing the T16 drill -> refused"
    "04|a literal hidden in a \${VAR:-literal} default -> refused"
    "05|a W-4 verdict that reports 'not yet' as established -> refused"
    "06|a gate line that would run the W-4 writer -> refused"
    "07|a diagnosis probe with a .post( call -> refused"
    "08|a read-only guard lifted off the request seam -> refused"
    "09|a repair predicate that authorises a write with nothing to repair -> refused"
    "10|a repair predicate that permits a write over a running parse -> refused"
    "11|a literal hidden outside scripts/probes/ -> refused"
    "12|a credential walk that lost one of item 24's files -> refused"
    "13|the WS_PASS exemption after its value changed -> refused"
    "14|every logged failure read as a live contradiction -> refused"
    "15|every failure treated as overtaken -> refused"
    "16|a step deleted from T27's contract -> refused"
    "17|a credential literal in T27 -> refused"
    "18|a step deleted from T29's contract -> refused"
    "19|a T30 selftest that can no longer tell the two doors apart -> refused"
    "20|a credential default in the W-4 driver -> refused"
  )

  st_i=0
  st_total="${#ST_ORDER[@]}"
  st_bad=0
  while [ "$st_i" -lt "$st_total" ]; do
    st_batch=("${ST_ORDER[@]:st_i:st_jobs}")
    for st_item in "${st_batch[@]}"; do
      st_id="${st_item%%|*}"
      st_dir="$st_root/m$st_id"
      mkdir -p "$st_dir"
      cp -R "$DIR/." "$st_dir/" 2>/dev/null || true
      ( "mut_$st_id" "$st_dir" > "$st_root/m$st_id.log" 2>&1; printf '%s' "$?" > "$st_root/m$st_id.rc" ) &
    done
    wait
    for st_item in "${st_batch[@]}"; do
      st_id="${st_item%%|*}"; st_desc="${st_item#*|}"
      if [ "$(cat "$st_root/m$st_id.rc" 2>/dev/null || printf 1)" = "0" ]; then
        say "ok      $st_desc"
      else
        st_bad=1
        cat "$st_root/m$st_id.log" 2>/dev/null
      fi
    done
    [ "$st_bad" -eq 0 ] || { say ""; say "probes: FAIL (selftest)"; exit 1; }
    st_i=$((st_i + st_jobs))
  done

  say "SELFTEST OK"
  exit 0
fi

say "live probes (doc/304 §7 item 12) — tracked, hermetic half only"

# ── ⓪ the files exist and compile ───────────────────────────────────────────
missing=0
for f in "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" "$README"; do
  if [ -f "$f" ]; then
    good "$f is in the tree"
  else
    bad "$f is missing: the evidence in doc/305 would be un-runnable again"
    missing=1
  fi
done
if [ "$missing" -ne 0 ]; then
  say ""
  say "probes: FAIL"
  exit 1
fi
if [ -z "$PY" ]; then
  bad "no python on PATH: the probes cannot be compiled, and 'I did not compile' is not 'they compile'"
else
  if out="$("$PY" -m py_compile "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" 2>&1)"; then
    good "all eleven compile ($PY -m py_compile)"
  else
    bad "a probe does not compile"
    printf '%s\n' "$out" | tail -5
  fi
fi

# ── ① no credential is stored ───────────────────────────────────────────────
# The shape, not a word list: `SOMETHING_PASSWORD = "…"` with a non-empty literal. A
# requirement resolved from the environment (`os.environ.get("…", "")`) has no literal and
# is what every credential here must look like.
# Three shapes, because a literal hides in three places: assigned directly, hidden inside a
# `${VAR:-literal}` default (the value then contains a `$`, so the first pattern skips it —
# that hole was found by re-adding the old default to another script and watching this check
# stay green), and hidden as the **default argument** of `os.environ.get(ENV, "literal")`
# (doc/304 E111 — the same hole one language over: the literal sits in the call's second
# argument, which neither of the other two patterns resembles).
# Defined once, here, and reused by (1b) so the two walks cannot disagree about what a
# literal is.
PYHIDDEN='^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*(PASS|PASSWD|PASSWORD|SECRET|TOKEN|KEY)[A-Za-z0-9_]*[[:space:]]*=[[:space:]]*os\.environ\.get\([[:space:]]*"[^"]+"[[:space:]]*,[[:space:]]*"[^"$]+'
secret_hits="$(
  { grep -nE '^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*(PASS|PASSWD|PASSWORD|SECRET|TOKEN)[A-Za-z0-9_]*[[:space:]]*[:=][[:space:]]*"[^"$]+"'       "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" 2>/dev/null || true
    grep -nE '^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*(PASS|PASSWD|PASSWORD|SECRET|TOKEN)[A-Za-z0-9_]*[[:space:]]*=[[:space:]]*"\$\{[A-Za-z_][A-Za-z0-9_]*:-[^}]'       "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" 2>/dev/null || true
    grep -nE '^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*(API_KEY|APIKEY|SECRET_KEY|ACCESS_KEY|ENGINE_KEY)[[:space:]]*[:=][[:space:]]*"[^"$]+"'       "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" 2>/dev/null || true
    grep -nE "$PYHIDDEN" "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" 2>/dev/null || true
  } | sed '/^$/d')"
if [ -z "$secret_hits" ]; then
  good "no credential literal is assigned in any probe (the shape check, not a word list)"
else
  bad "a probe stores a credential"
  printf '%s\n' "$secret_hits" | head -5
fi
# The drill's own history, by name: these are the strings v1.28 removed, and a recurrence
# means someone pasted the old `localenv` copy back in.
hist_hits="$(grep -nE "$HIST_NEEDLE" "$COMMON" "$T16" "$T02" "$W4" "$W4D" "$WAIT" "$WAITTEST" "$EVID" "$T27" "$T29" "$T30" "$README" 2>/dev/null || true)"
if [ -z "$hist_hits" ]; then
  good "none of the historical drill credentials appear (the names v1.28 removed)"
else
  bad "a historical drill credential is back in the tree"
  printf '%s\n' "$hist_hits" | head -5
fi

# ── ①b the same shapes outside `scripts/probes/` (doc/304 §7 item 24) ────────
# Item 24 removed two literals and said out loud what it did not cover: the shape check
# only walks `scripts/probes/`, so the two files that actually carried a credential —
# `scripts/template-capability-compare.sh` and the e2e scenario script — were guarded by a
# hand grep rather than by this row. Two halves close it, and neither alone would:
#   · the walk covers every tracked shell/python under `scripts/` and `test/`, and *asserts
#     by name* that the two files item 24 names are still in it (a walk that silently shrinks
#     is how a check stops checking);
#   · `--selftest` mutation ⑪ puts a `${VAR:-literal}` default into a scratch tree and
#     requires a refusal.
# One exemption, by exact line shape: `WS_PASS` in the e2e scripts is created *and* used by
# the same file, which item 24 calls a fixture and not a credential. Allowed by variable, env
# name and value all together, so changing any of the three stops the exemption matching. The
# historical-name scan below takes no exemption at all.
SCAN_SKIP='^scripts/probes/|^scripts/release-gate/probes\.sh$'
scan_files() {
  if [ -n "${PROBES_SCAN_LIST:-}" ]; then   # `--selftest` only: prove the scope assertion
    cat "$PROBES_SCAN_LIST"
  elif [ -n "${PROBES_SCAN_ROOT:-}" ]; then   # `--selftest` only: read a scratch tree
    find "$PROBES_SCAN_ROOT" -type f \( -name '*.sh' -o -name '*.py' -o -name '*.mjs' -o -name '*.js' \)
  else
    git ls-files scripts test 2>/dev/null | grep -E '\.(sh|py|mjs|js)$' | grep -vE "$SCAN_SKIP"
  fi
}
SCAN_LIST="$(scan_files)"
if [ -z "${PROBES_SCAN_ROOT:-}" ]; then
  scan_n="$(printf '%s\n' "$SCAN_LIST" | grep -c . || true)"
  scan_lost=""
  for f in scripts/template-capability-compare.sh test/e2e/scenario-templates/e2e_scenario_templates.py; do
    printf '%s\n' "$SCAN_LIST" | grep -qxF "$f" || scan_lost="$scan_lost $f"
  done
  if [ -n "$scan_lost" ]; then
    bad "the credential walk no longer covers a file item 24 names:$scan_lost"
  elif [ "$scan_n" -lt 20 ]; then
    bad "the credential walk covers only $scan_n tracked file(s): a shrinking scope is how this row stops checking"
  else
    good "the credential walk covers $scan_n tracked scripts under scripts/ and test/ (item 24's two files by name)"
  fi
fi
# The three shapes, as in ①, plus the exempt line shape. `grep -n` prints `line:content`, so
# the exemption is matched against that, and the file is prefixed afterwards.
DIRECT='^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*(PASS|PASSWD|PASSWORD|SECRET|TOKEN|API_KEY|APIKEY|SECRET_KEY|ACCESS_KEY|ENGINE_KEY)[A-Za-z0-9_]*[[:space:]]*[:=][[:space:]]*"[^"$]+'
HIDDEN='^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*(PASS|PASSWD|PASSWORD|SECRET|TOKEN|API_KEY|APIKEY|SECRET_KEY|ACCESS_KEY|ENGINE_KEY)[A-Za-z0-9_]*[[:space:]]*=[[:space:]]*"\$\{[A-Za-z_][A-Za-z0-9_]*:-[^}]'
EXEMPT='^[0-9]+:WS_PASS = os\.environ\.get\("RGX_E2E_WS_PASS", "E2e#2026pass"\)$'
tree_hits=""
while IFS= read -r f; do
  [ -n "$f" ] || continue
  hits="$( { grep -nE "$DIRECT" "$f" 2>/dev/null || true; grep -nE "$HIDDEN" "$f" 2>/dev/null || true; grep -nE "$PYHIDDEN" "$f" 2>/dev/null || true; } )"
  case "$f" in
    */scenario-templates/*|test/e2e/scenario-templates/*) hits="$(printf '%s\n' "$hits" | grep -vE "$EXEMPT" || true)" ;;
  esac
  [ -n "$hits" ] && tree_hits="$tree_hits$(printf '%s\n' "$hits" | sed "s|^|$f:|")"$'\n'
done <<< "$SCAN_LIST"
if [ -z "$tree_hits" ]; then
  good "no credential literal outside scripts/probes/ either (the same three shapes, item 24's tail)"
else
  bad "a tracked script stores a credential"
  printf '%s\n' "$tree_hits" | sed '/^$/d' | head -5
fi
# The historical names, over the same walk and with no exemption: this is the check that
# would catch a re-added `WS_PASS = "…"` even though the shape exemption above allows the
# variable name. Two mechanisms, two different questions.
tree_hist=""
while IFS= read -r f; do
  [ -n "$f" ] || continue
  h="$(grep -nE "$HIST_NEEDLE" "$f" 2>/dev/null || true)"
  [ -n "$h" ] && tree_hist="$tree_hist$(printf '%s\n' "$h" | sed "s|^|$f:|")"$'\n'
done <<< "$SCAN_LIST"
if [ -z "$tree_hist" ]; then
  good "no historical drill credential anywhere in the walk (no exemption applies here)"
else
  bad "a historical drill credential is outside scripts/probes/ too"
  printf '%s\n' "$tree_hist" | sed '/^$/d' | head -5
fi
# A credential must not reach the evidence either: the drill writes `summary.json` and
# `summary.md` under `tmp/`, and a password in an artifact is a password in a chat message.
# The shape checked is "the password flows to exactly two places — the login and nothing
# else", which is what a `"password": args.password` added to a summary dict would break.
if grep -q 'client.login_with_key(api_key)' "$EVID" && ! grep -qE 'json\.dumps\([^)]*api_key|"api_key":' "$EVID"; then
  good "w4_compiler_evidence.py sends the key to the login seam and never into the evidence"
else
  bad "w4_compiler_evidence.py does not keep the API key out of the evidence"
fi
for f in "$T16" "$T02" "$W4"; do
  base="$(basename "$f")"
  uses="$(grep -c 'args\.password' "$f" || true)"
  leak="$(grep -n 'args\.password' "$f" | grep -iE 'dump|summary|json\.dumps|evidence' || true)"
  if [ "${uses:-0}" -ge 1 ] && [ -z "$leak" ]; then
    good "$base keeps the password to the login path (${uses} reference(s), none in evidence)"
  else
    bad "$base lets the password reach the evidence, or never uses it (uses=${uses:-0})"
  fi
done

# ── ② a missing credential is a usage sentence, before the network ──────────
for spec in "$T16:RGX_VERIFY_PASS:--only S1" "$T02:RGX_VERIFY_PASS:" "$W4:RGX_VERIFY_PASS:--dataset ds-placeholder" \
            "$EVID:RGX_ENGINE_KEY:--dataset ds-placeholder" "$T27:RGX_VERIFY_PASS:" \
            "$T29:RGX_BASE:" "$T30:RGX_BASE:"; do
  file="${spec%%:*}"; rest="${spec#*:}"; var="${rest%%:*}"; extra="${rest#*:}"
  base="$(basename "$file")"
  # `env -u` on every credential variable: the check must not depend on the operator's shell
  # having exported something (that is how a default silently replaces a requirement).
  # shellcheck disable=SC2086
  out="$(env -u RGX_VERIFY_PASS -u RGX_VERIFY_USER -u RGX_DRILL_SSH_PASS -u RGX_BASE \
           -u RGX_ENGINE_KEY -u RGX_ENGINE_BASE \
           "$PY" "$file" $extra 2>&1)"; rc=$?
  if [ "$rc" -eq 2 ]; then
    good "$base without a password: exit 2 (usage, not a product result)"
  else
    bad "$base without a password: exit $rc, want 2"
    printf '%s\n' "$out" | tail -3
  fi
  if printf '%s' "$out" | grep -q "$var"; then
    good "$base names $var in the refusal: the operator is told what to export"
  else
    bad "$base does not name $var: 'a credential is required' without saying which one"
  fi
  # The refusal must come before the first request, or it is a login failure wearing a
  # usage message — and a wrong host would then look like a missing variable.
  if printf '%s' "$out" | grep -qiE 'environment unavailable|ConnectionError|Max retries'; then
    bad "$base tried the network before refusing"
  else
    good "$base refuses before the first HTTP call"
  fi
done

# ── ③ --offline still prints the whole contract ─────────────────────────────
check_offline() {  # file, want_steps, want_vars
  local file="$1" want_steps="$2" want_vars="$3" base out rc got
  base="$(basename "$file")"
  out="$(env -u RGX_VERIFY_PASS -u RGX_DRILL_SSH_PASS -u RGX_ENGINE_KEY "$PY" "$file" --offline 2>&1)"; rc=$?
  if [ "$rc" -eq 0 ]; then
    good "$base --offline exits 0 (a laptop with no host can read the contract)"
  else
    bad "$base --offline exits $rc, want 0"
    printf '%s\n' "$out" | tail -3
    return
  fi
  got="$(printf '%s\n' "$out" | grep -cE '^  [SK][0-9]+ ' || true)"
  if [ "${got:-0}" = "$want_steps" ]; then
    good "$base prints its ${want_steps} steps in the contract"
  else
    bad "$base prints ${got:-0} steps in the contract, want ${want_steps}"
  fi
  for v in $want_vars; do
    if printf '%s\n' "$out" | grep -q "$v"; then
      good "$base declares $v"
    else
      bad "$base does not declare $v: the requirement would be discovered at failure time"
    fi
  done
  if printf '%s\n' "$out" | grep -q 'nothing was contacted'; then
    good "$base says it contacted nothing: offline is not a quiet live run"
  else
    bad "$base --offline does not say it contacted nothing"
  fi
  if printf '%s\n' "$out" | grep -q '3 = ran but skipped'; then
    good "$base publishes exit 3 as 'ran but skipped' (a skip is not a pass)"
  else
    bad "$base does not publish exit 3: a partial run could be read as a pass"
  fi
}

check_offline "$T16" 11 "RGX_VERIFY_BASE RGX_VERIFY_PASS RGX_DRILL_SSH_PASS"
check_offline "$T02" 5 "RGX_BASE RGX_VERIFY_PASS"
check_offline "$W4" 5 "RGX_BASE RGX_VERIFY_PASS"
check_offline "$EVID" 7 "RGX_ENGINE_BASE RGX_ENGINE_KEY"
check_offline "$T27" 6 "RGX_BASE RGX_VERIFY_PASS"
# T29 ships no `--base` default on purpose (a private drill host is not a tracked string), so
# the missing-host case is this check's second reading: exit 2 that names RGX_BASE, before
# any socket. Its eight steps each ask a different question about one boundary, and a
# shortened contract is how a drill keeps printing PASS while covering less (mutation ⑱).
check_offline "$T29" 9 "RGX_BASE RGX_VERIFY_USER RGX_VERIFY_PASS"
check_offline "$T30" 7 "RGX_BASE"

# ── ④ the pair is decoupled, and both sit on probe_common ───────────────────
for f in "$T16" "$T02" "$W4" "$EVID" "$T27" "$T29" "$T30"; do
  base="$(basename "$f")"
  if grep -qE '^from probe_common import|^    .*probe_common' "$f"; then
    good "$base imports probe_common"
  else
    bad "$base does not import probe_common: the client would be duplicated"
  fi
done
if grep -qE '(^|[^_a-z])import t16_live_drill|from t16_live_drill' "$T02"; then
  bad "$T02 must not import the drill (doc/304 §7 item 12: that coupling is why the pair could not leave localenv/)"
else
  good "T02 does not import the T16 drill (one shared client, no shared drill)"
fi
# The skip must stay a distinct sentence in the drill: a skipped step that prints as a pass
# is the failure mode exit code 3 exists to prevent.
# ── ⑤ the W-4 probe can prove its own verdicts fail ─────────────────────────
out="$("$PY" "$W4" --selftest 2>&1)"; rc=$?
if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q 'SELFTEST OK'; then
  good "w4_artifact_landing.py --selftest: $(printf '%s' "$out" | head -1)"
else
  bad "w4_artifact_landing.py --selftest failed (rc=$rc): the W-4 verdicts are unproven"
  printf '%s
' "$out" | tail -5
fi

# ── ⑥ the wait classifier decides, and it can refuse ────────────────────────
# Why here: the pilot may not write under a document whose own state is not idle, and the
# 2026-11-23 loss happened because the old check read `run` and nothing else. The tests are
# a separate file that imports only the pure module, so running them here cannot start a
# compile — that separation is itself one of the tests (`test_probes_sh_never_executes_the_writer`).
out="$(PROBES_SH="$0" "$PY" "$WAITTEST" 2>&1)"; rc=$?
if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q 'SELFTEST OK'; then
  good "test_w4_wait_state.py: $(printf '%s' "$out" | sed -n 's/.*wait-state selftest: \([0-9]*\) case.*/\1/p') case(s), idle/busy/failed/unknown, timeout fails closed"
else
  bad "test_w4_wait_state.py failed (rc=$rc): the wait classifier's refusals are unproven"
  printf '%s
' "$out" | tail -8
fi

# ── ⑦ the W-4 diagnosis probe can be wrong, and says which way ──────────────
# Its verdict is a sentence about *someone else's* system, so the failure mode that matters
# is confident, not cautious: calling an unclassified message `named` would hand W-4 a
# root cause it does not have. `--selftest` asserts the exact verdict *and* exit code for
# each case, so a permissive classifier turns it red.
out="$("$PY" "$EVID" --selftest 2>&1)"; rc=$?
if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q 'SELFTEST OK'; then
  good "w4_compiler_evidence.py --selftest: $(printf '%s' "$out" | grep -c '^ok ' ) case(s), named/unknown/no-failure/contradicted kept apart"
else
  bad "w4_compiler_evidence.py --selftest failed (rc=$rc): its verdicts are unproven"
  printf '%s
' "$out" | tail -6
fi

# ── ⑧ the diagnosis probe reads, by construction ────────────────────────────
# doc/304 E103: this probe is allowed to *read why* a compile failed and is not allowed to
# do anything else — no re-ingest, no re-trigger, no delete, no config change. Three
# properties make that checkable without trusting the docstring: exactly one request seam,
# the guard called above it, and no verb-taking helpers anywhere in the file.
seams="$(grep -c 'client\.api(' "$EVID" || true)"
if [ "${seams:-0}" = "1" ]; then
  good "w4_compiler_evidence.py has exactly one request seam (client.api appears once)"
else
  bad "w4_compiler_evidence.py has ${seams:-0} request seams, want 1: the write surface is no longer one place"
fi
if grep -qE '^[[:space:]]+assert_read_only\(method\)' "$EVID"; then
  good "the guard sits above the seam, so a refused method never reaches the socket"
else
  bad "the read-only guard is not called above the request seam"
fi
verbs="$(grep -nE '\.(post|put|patch|delete)\(' "$EVID" || true)"
if [ -z "$verbs" ]; then
  good "no .post/.put/.patch/.delete call exists in the diagnosis probe"
else
  bad "the diagnosis probe can write:"
  printf '%s
' "$verbs" | head -5
fi
if grep -q 'does NOT advance W-4' "$EVID"; then
  good "the probe says out loud that a named cause does not advance A/B/C/D"
else
  bad "the probe does not separate 'cause named' from 'artifact landed'"
fi

# ── ⑨ the front-door probe can tell the fixed binary from the broken one ────
# E176's first half is a `webfs` rule, and "the drill passed" only means something if the
# drill refuses the old rule. `--selftest` runs the same seven steps against a local server
# carrying that rule and requires S2 (q=0) to go red — the step, not "some failure", because
# a typo would produce a failure too.
out="$("$PY" "$T30" --selftest 2>&1)"; rc=$?
if [ "$rc" -eq 0 ] && printf '%s' "$out" | grep -q 'SELFTEST OK'; then
  good "t30_webfs_encoding.py --selftest: the old substring rule goes red, the q-value rule passes"
else
  bad "t30_webfs_encoding.py --selftest failed (rc=$rc): a green live run would not prove the fix"
  printf '%s
' "$out" | tail -6
fi
# …and the live drill must stay read-only: it may not carry a writing verb, because unlike
# T27 and T29 it is meant to be run against production after any deploy.
if grep -qE '\.(post|put|patch|delete)\(' "$T30"; then
  bad "t30_webfs_encoding.py can write: a front-door check must stay a GET"
else
  good "t30_webfs_encoding.py is GET-only (safe against a live instance)"
fi

if grep -q 'CaseSkip' "$T16"; then
  good "the drill still has a SKIP that is not a PASS"
else
  bad "the drill lost CaseSkip: a step whose input was missing would have to be faked"
fi
# …and the reader has to be able to find the live readings from the probes themselves.
for doc in '305' 'item 12' 'RGX_VERIFY_PASS'; do
  if grep -qF -- "$doc" "$README"; then
    good "README names $doc"
  else
    bad "README does not name $doc"
  fi
done

say ""
if [ "$fail" -ne 0 ]; then
  say "probes: FAIL"
  exit 1
fi
say "probes: PASS (tracked + credential-free; the live readings are doc/305 §2.3 and §4.3, not this script's)"
exit 0

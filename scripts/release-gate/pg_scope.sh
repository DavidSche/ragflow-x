#!/usr/bin/env bash
# pg_scope.sh — 这一轮的 `s07` 到底问了 Postgres 什么，还是只问了自己？
#
# 2026-12-02 的一笔账说明为什么需要这一行：同一个提交，01:23 那次 `--tier all` 只要 1063 s，
# 11:24 那次要 2179 s。差额不是代码变慢，是**第一次没 `export RGX_TEST_POSTGRES_DSN`**：
# 41 个引用 Postgres 的测试文件全部 `Skipf`，`s07` 少跑了一半，报告上仍然是 55/55 PASS。
# 一个包在没有 DSN 时不报错、只少跑一半 —— 这种绿在任何一屏输出里都长得像真的绿。
#
# 所以这一行不重复跑契约（那是 `s07` 的事），它只回答一个问题，并把答案写进报告：
#
#   「本次运行的 `s07`，那 N 个 Postgres 契约**是跑了，还是跳过了**？」
#
# 判据是一个**金丝雀**：`TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL`
# （`internal/db/postgres_dsn_contract_test.go`）。它有 DSN 时 0.14 s 通过、没 DSN 时立刻 SKIP，
# 所以它能被拿来当「测试工具链到底有没有拿到 DSN」的读数 —— 而且它自己就是那条规则
# （「字符串不是连接」，E179）的最小证明。
#
# 四种组合，两种是红的：
#
#   DSN 有 + 金丝雀 PASS  → PASS   「N 个契约 / M 个文件跑在 DSN 指向的那台库上」
#   DSN 有 + 金丝雀 SKIP  → FAIL   「环境带着 DSN，契约却跳过了」—— 这正是 01:23 的形状，
#                                 只是这次有人以为 DSN 已经设好了
#   DSN 无 + 金丝雀 SKIP  → PASS，但注记写明「这是彩排：N 个契约被跳过，因为它们要的
#                                 `RGX_TEST_POSTGRES_DSN` 没有设」—— 绿，但绿得说清楚绿在哪
#   DSN 无 + 金丝雀 PASS  → FAIL   「没有 DSN 它却连通了」—— 那不是连上了 Postgres，
#                                 是连上了别的东西（或 fallback 到文件库），比跳过更坏
#
# 说清楚它**不**覆盖什么：金丝雀只证明「这一个测试文件拿到的环境里有 DSN」。某个包若
# 自己把 DSN 丢掉（例如 `t.Setenv` 清空、或自成一套夹具），这一行看不见；那种情况只能由
# 那个包自己的契约红出来。
#
# 用法：
#   bash scripts/release-gate/pg_scope.sh             # 这一行本身
#   bash scripts/release-gate/pg_scope.sh --selftest   # 证明它能红（四个组合 + 两个「看不见」）
# 退出码：0 = 组合自洽（含「彩排」），1 = 组合不自洽，2 = 树里找不到金丝雀（输入缺失）
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 1

CANARY_PKG="./internal/db"
CANARY='TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL'
CANARY_FILE="internal/db/postgres_dsn_contract_test.go"

good() { printf 'ok      %s\n' "$*"; }
bad()  { printf 'FAIL    %s\n' "$*"; }
say()  { printf '%s\n' "$*"; }

# ── selftest：四个组合各推一遍，每种只有一个正确答案 ────────────────────────
# 手法是换掉 `go`（PATH 前置一个只会念台词的假 `go`），不是改树里的文件：证明一次拒绝
# 不该要求编辑一个被跟踪的测试。台词分别代表「跳过」「通过」「失败」「根本没跑」。
if [ "${1:-}" = "--selftest" ]; then
  st_tmp="$(mktemp -d)"
  trap 'rm -rf "$st_tmp"' EXIT
  st_bin="$st_tmp/bin"; mkdir -p "$st_bin"
  st_pass=0; st_fail=0
  st_ok()  { st_pass=$((st_pass + 1)); printf 'ok      %s\n' "$*"; }
  st_bad() { st_fail=$((st_fail + 1)); printf 'SELFTEST FAIL: %s\n' "$*"; }
  st_go() { printf '#!/usr/bin/env bash\n%s\nexit 0\n' "$1" > "$st_bin/go"; chmod +x "$st_bin/go"; }
  st_run() { # $1 = DSN 值，空 = 未设 -> 打印退出码
    if [ -n "${1:-}" ]; then
      PATH="$st_bin:$PATH" RGX_TEST_POSTGRES_DSN="$1" bash "$0" >"$st_tmp/out" 2>&1
    else
      env -u RGX_TEST_POSTGRES_DSN PATH="$st_bin:$PATH" bash "$0" >"$st_tmp/out" 2>&1
    fi
    printf '%s' "$?"
  }
  st_skip_line='echo "    postgres_dsn_contract_test.go:35: set RGX_TEST_POSTGRES_DSN to run the PostgreSQL contract"; echo "--- SKIP: TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL (0.00s)"'
  st_pass_line='echo "--- PASS: TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL (0.10s)"'

  # ① DSN 有 + 金丝雀 PASS -> 0（自洽）
  st_go "$st_pass_line"
  if [ "$(st_run postgres://selftest)" = "0" ] && grep -q 'really ran' "$st_tmp/out"; then
    st_ok "DSN set + canary passed -> 0 (the contracts ran)"
  else
    st_bad "a coherent run (DSN set + passed) was not accepted"
  fi

  # ② DSN 有 + 金丝雀 SKIP -> 1（01:23 的形状）
  st_go "$st_skip_line"
  if [ "$(st_run postgres://selftest)" = "1" ] && grep -q 'never opened' "$st_tmp/out"; then
    st_ok "DSN set + canary skipped -> 1 (a green report about a database that was never opened)"
  else
    st_bad "the 2026-12-02 shape (DSN set + skipped) was accepted"
  fi

  # ③ DSN 无 + 金丝雀 SKIP -> 0，且必须自己说这是彩排
  if [ "$(st_run '')" = "0" ] && grep -q 'REHEARSAL' "$st_tmp/out"; then
    st_ok "no DSN + canary skipped -> 0, and it says REHEARSAL (a green that names what it did not read)"
  else
    st_bad "a rehearsal was either rejected or not labelled as one"
  fi

  # ④ DSN 无 + 金丝雀 PASS -> 1（连上了别的东西）
  st_go "$st_pass_line"
  if [ "$(st_run '')" = "1" ] && grep -q 'reached something else' "$st_tmp/out"; then
    st_ok "no DSN + canary passed -> 1 (it dialled something the DSN does not defer)"
  else
    st_bad "a canary that connects without a DSN was accepted"
  fi

  # ⑤ 金丝雀根本没跑（改名或删掉）-> 2：「没看见」不许答成「跑了」
  st_go 'echo "=== RUN   something_else"'
  if [ "$(st_run postgres://selftest)" = "2" ] && grep -q 'did not run at all' "$st_tmp/out"; then
    st_ok "a canary that never ran -> 2 (I could not look is not they ran)"
  else
    st_bad "a run whose canary never executed was accepted"
  fi

  # ⑥ 金丝雀 FAIL -> 1，且原文要念出来（不接受「红得没有名字」）
  st_go 'echo "    x.go:1: the dial failed"; echo "--- FAIL: TestDatabaseDSNDialsWhatTheDSNSaysPostgreSQL (0.10s)"'
  if [ "$(st_run postgres://selftest)" = "1" ] && grep -q 'the dial it proves did not happen' "$st_tmp/out"; then
    st_ok "canary failed -> 1, and the test's own line is printed"
  else
    st_bad "a failing canary was accepted"
  fi

  # ⑦ 契约面数不出来 -> 2：不许把「没数」印成 0
  mkdir -p "$st_tmp/empty/scripts/release-gate" "$st_tmp/empty/internal/db"
  cp "$0" "$st_tmp/empty/scripts/release-gate/pg_scope.sh"
  printf 'package db_test\n' > "$st_tmp/empty/internal/db/postgres_dsn_contract_test.go"
  if ( cd "$st_tmp/empty" && env -u RGX_TEST_POSTGRES_DSN PATH="$st_bin:$PATH" bash scripts/release-gate/pg_scope.sh ) >"$st_tmp/out2" 2>&1; then
    st_bad "a tree whose contract surface is empty printed a green count"
  elif grep -q 'matched nothing' "$st_tmp/out2"; then
    st_ok "an empty contract surface -> 2 (a count it did not measure is not printed as 0)"
  else
    st_bad "an empty contract surface failed for an unnamed reason"
  fi

  printf '\nselftest: %d case(s) refused, %d accepted\n' "$st_pass" "$st_fail"
  [ "$st_fail" -eq 0 ] && { printf 'SELFTEST OK\n'; exit 0; }
  exit 1
fi

if [ ! -f "$CANARY_FILE" ]; then
  say "the canary is not in this tree ($CANARY_FILE): this row cannot answer whether the"
  say "contracts ran, and 'I could not look' is not 'they ran'"
  exit 2
fi

# ── ① 契约面：哪些测试文件要 DSN，里面有多少个测试 ───────────────────────────
# 数出来的，不是写下来的：新加一个 Postgres 契约文件，这个数自己会变。
mapfile -t CONTRACT_FILES < <(
  grep -rlE 'RGX_TEST_POSTGRES_DSN|dbtest\.PostgresDSN|dbtest\.PostgresTemplate|isolatedPostgres(DB|DSN)' \
    --include='*_test.go' internal cmd 2>/dev/null | sort
)
file_count="${#CONTRACT_FILES[@]}"
if [ "$file_count" -eq 0 ]; then
  say "no test file in this tree requires a Postgres DSN: the pattern above matched nothing."
  say "That is either a rename or a regression in the fixture layer — either way this row"
  say "cannot print a count it did not measure."
  exit 2
fi
test_count=0
for f in "${CONTRACT_FILES[@]}"; do
  n=$(grep -cE '^func Test' "$f" 2>/dev/null || true)
  test_count=$((test_count + ${n:-0}))
done
good "$test_count test function(s) in $file_count file(s) require a Postgres DSN"

# ── ② 金丝雀：拿真读数，不拿环境变量猜 ──────────────────────────────────────
# `-v` 是必需的：不带 -v 的 `go test` 把 SKIP 印成 `ok pkg`，跳过与通过长得一模一样。
canary_out="$(go test "$CANARY_PKG" -run "^${CANARY}\$" -count=1 -v 2>&1)"
canary_rc=$?
canary_state=""
case "$canary_out" in
  *"--- PASS: $CANARY"*) canary_state="PASS" ;;
  *"--- SKIP: $CANARY"*) canary_state="SKIP" ;;
  *"--- FAIL: $CANARY"*) canary_state="FAIL" ;;
esac
if [ -z "$canary_state" ]; then
  say "the canary neither passed, skipped nor failed: it did not run at all (rc=$canary_rc)."
  say "A row that cannot see its own canary must not answer 'they ran'."
  printf '%s\n' "$canary_out" | tail -5
  exit 2
fi
if [ "$canary_state" = "FAIL" ]; then
  bad "the canary failed: the DSN is set but the dial it proves did not happen"
  printf '%s\n' "$canary_out" | grep -vE '^(=== RUN|=== PAUSE|=== CONT)' | tail -8
  exit 1
fi
# 跳过原因要念出来：它证明「跳是因为变量没设」，而不是「因为别的原因恰好也跳了」。
skip_reason="$(printf '%s\n' "$canary_out" | sed -n 's/^[[:space:]]*[^:]*\.go:[0-9]*: \(.*\)$/\1/p' | head -1)"

# ── ③ 四种组合里的两种红 ────────────────────────────────────────────────────
if [ -n "${RGX_TEST_POSTGRES_DSN:-}" ]; then
  if [ "$canary_state" = "PASS" ]; then
    good "RGX_TEST_POSTGRES_DSN is set and the canary dialled: the $test_count contract(s) in $file_count file(s) really ran"
    exit 0
  fi
  bad "RGX_TEST_POSTGRES_DSN is set, but the canary skipped${skip_reason:+ — $skip_reason}"
  bad "this is the 2026-12-02 shape: a green report about a database the suite never opened"
  exit 1
fi

if [ "$canary_state" = "PASS" ]; then
  bad "RGX_TEST_POSTGRES_DSN is not set, and the canary connected anyway${skip_reason:+ — $skip_reason}"
  bad "then it did not reach Postgres: it reached something else, and a contract that dials"
  bad "the wrong server is worse than one that says it skipped"
  exit 1
fi

# 彩排：绿，但绿得说清楚绿在哪。这一句会进 summary.md 的注记列。
say "REHEARSAL (not a failure): RGX_TEST_POSTGRES_DSN is not set, so the canary skipped"
say "  reason: ${skip_reason:-<the test did not print one>}"
say "  skipped: $test_count test function(s) in $file_count file(s) — the whole Postgres half"
say "  of s07 did not run. Green here means 'the run was coherent', not 'the contracts hold'."
say "  set RGX_TEST_POSTGRES_DSN to read the contracts (doc/environment/verification/46 §5)"
good "the skip is attributable to the missing DSN, and this run is labelled a rehearsal"
exit 0

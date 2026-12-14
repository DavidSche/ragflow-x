#!/usr/bin/env bash
# s37.develop-index — doc/develop/README.md §5 must index the band it claims to index.
#
# The defect this row exists for: doc/390 §8 records that README §5 was once overwritten with a
# copy of doc/341 while rows 355–390 stayed in the workspace only. Nothing read that table, so
# "the index of the current work" was a sentence maintained by hand and, for 36 documents,
# false. Writing the rows by hand again (doc/393) does not fix that; a reader does.
#
# What it checks, and what it deliberately does not:
#   * every `NNN-*.md` in doc/develop with NNN ≥ FLOOR has exactly one row in §5;
#   * every row's link resolves to a file that exists (a `%20`-escaped name is decoded first);
#   * a row with no link is allowed only when its title says 占用 (a reserved number);
#   * rows ascend by number, and no number repeats.
#
# It does NOT read the summary cell. A summary is prose written by whoever finished the work;
# a checker that "verified" it could only compare it against itself. The claim this row makes is
# the narrow one: the table cannot silently lose a row, point at a file that is gone, or list
# the same number twice. `docs-ledger.sh` (s18) checks a different table and does not read this one.
#
# Usage:
#   bash scripts/release-gate/develop-index.sh             # <1s
#   bash scripts/release-gate/develop-index.sh --selftest   # prove it refuses four mutations
#   bash scripts/release-gate/develop-index.sh --if-stale   # silent unless a doc is newer than §5
#
# `--if-stale` is the mode `scripts/git-hooks/pre-commit` calls. A document newer than the table is
# the moment its row is missing, and only then is the check worth 0.3s on a commit; the hook exists
# because a stale §5 is otherwise invisible until the release run that carries doc/ (s24.doc-present
# on a `--from-worktree` clone). That mode answers one of two ways and nothing else:
#   * "nothing to say" — exit 0, no output (no table here, or every doc is older than the table);
#   * the same refusal lines the plain mode prints, then exit 1.
# It never prints PASS: a caller that runs it on the success path would be claiming a check it did
# not run. A machine with no python reader is likewise "nothing to say" here — the plain mode fails
# loudly on it, and blocking a commit because this checkout cannot read the table would be a rule
# people route around with `--no-verify`. And mtime is a reminder, not proof —
# `touch doc/develop/README.md` silences the hook, so the gate row (s37, run by `doc-present.sh` on a
# checkout that carries doc/) stays the only proof.
#
# DI_README / DI_DIR exist for `--selftest` only.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT" || exit 1

README="${DI_README:-doc/develop/README.md}"
DIR="${DI_DIR:-doc/develop}"
FLOOR=300   # §5 is titled "当前工作"; the band it covers starts at the v0.7 plan (doc/300).

IF_STALE=0
for arg in "$@"; do
  [ "$arg" = "--if-stale" ] && IF_STALE=1
done

say() { printf '%s\n' "$*"; }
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
PYTHON="$(pick_python)" || {
  # The hook must not block a commit because this machine cannot read the table — "no reader" is a
  # fact about the checkout, and the gate row (which has no --if-stale) still fails loudly on it.
  [ "$IF_STALE" = "1" ] && exit 0
  say "develop-index: FAIL — no python on PATH (unreadable is not 'consistent')"; exit 1
}

if [ "${1:-}" = "--selftest" ]; then
  say "selftest: can this check refuse? (a document with no row, a row pointing at nothing, a duplicate row, a table out of order, and an absent README — and does --if-stale stay quiet while the index is in sync?)"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  fixture() {  # fixture <dir> — a three-row table that does pass
    local d="$1"; mkdir -p "$d/docs"
    : > "$d/docs/300-plan.md"; : > "$d/docs/301-plan.md"; : > "$d/docs/302-review.md"
    cat > "$d/README.md" <<'MD'
| 编号 | 文档 | 类型 |
|---|---|---|
| 300 | [plan](./300-plan.md) | 方案稿 |
| 301 | [plan](./301-plan.md) | 方案稿 |
| 302 | [review](./302-review.md) | 评审意见 |
MD
    printf '%s' "$d/README.md"
  }
  run_fixture() { DI_README="$1/README.md" DI_DIR="$1/docs" bash "$0" 2>&1; }

  d="$tmp/ok"; r="$(fixture "$d")"
  out="$(DI_README="$r" DI_DIR="$d/docs" bash "$0" 2>&1)" || { say "SELFTEST FAIL: the control fixture does not pass"; printf '%s\n' "$out"; exit 1; }
  say "ok      the control fixture passes"

  expect_refusal() {  # expect_refusal <sentence fragment> <dir>
    local want="$1" dir="$2" out rc
    out="$(run_fixture "$dir")"; rc=$?
    if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -qF -- "$want"; then
      say "SELFTEST FAIL: a broken index was accepted (or refused for the wrong reason)"
      say "  wanted: $want"; printf '%s\n' "$out" | sed -n '1,12p'; exit 1
    fi
    say "ok      $want"
  }

  # ① a document with no row — the doc/390 §8 defect itself.
  d="$tmp/m1"; fixture "$d" >/dev/null; : > "$d/docs/303-review.md"
  expect_refusal "303 在 disk 上有文档，表里没有行" "$d"

  # ② a row pointing at a file that is gone.
  d="$tmp/m2"; fixture "$d" >/dev/null
  "$PYTHON" - "$d/README.md" <<'PY'
import io,sys
p=sys.argv[1]; s=io.open(p,encoding='utf-8').read()
io.open(p,'w',encoding='utf-8',newline='\n').write(s.replace('./302-review.md','./302-review-renamed.md'))
PY
  expect_refusal "302 的行指向一个不存在的文件" "$d"

  # ③ the same number twice — a table that lists a document twice reads as two documents.
  d="$tmp/m3"; fixture "$d" >/dev/null
  printf '| 302 | [again](./302-review.md) | 重复 |\n' >> "$d/README.md"
  expect_refusal "302 出现了 2 次" "$d"

  # ④ rows out of order — the reason "355 after 390" can be invisible.
  d="$tmp/m4"; fixture "$d" >/dev/null
  "$PYTHON" - "$d/README.md" <<'PY'
import io,sys
p=sys.argv[1]; lines=io.open(p,encoding='utf-8').read().split('\n')
rows=[i for i,l in enumerate(lines) if l.startswith('| 30')]
a,b=rows[0],rows[1]
lines[a],lines[b]=lines[b],lines[a]
io.open(p,'w',encoding='utf-8',newline='\n').write('\n'.join(lines))
PY
  expect_refusal "行不是按编号升序" "$d"

  # ⑤ no README at all: exit 3, "this tree cannot answer", never "consistent".
  d="$tmp/m5"; fixture "$d" >/dev/null
  out="$(DI_README="$d/nope.md" DI_DIR="$d/docs" bash "$0" 2>&1)"; rc=$?
  if [ "$rc" -ne 3 ]; then
    say "SELFTEST FAIL: an absent index answered exit $rc, want 3 (not applicable, not PASS)"; printf '%s\n' "$out"; exit 1
  fi
  say "ok      an absent index exits 3"

  # ⑥ --if-stale is silent while the index is in sync. The hook runs on every commit, so a mode
  # that spoke when there is nothing to say would be turned off within a day.
  d="$tmp/s1"; fixture "$d" >/dev/null
  "$PYTHON" - "$d/README.md" <<'PY'
import os,sys,time
t=time.time()+10
os.utime(sys.argv[1],(t,t))
PY
  out="$(DI_README="$d/README.md" DI_DIR="$d/docs" bash "$0" --if-stale 2>&1)"; rc=$?
  if [ "$rc" -ne 0 ] || [ -n "$out" ]; then
    say "SELFTEST FAIL: --if-stale spoke while the index was in sync (exit $rc)"; printf '%s\n' "$out"; exit 1
  fi
  say "ok      --if-stale is silent while the index is in sync"

  # ⑦ a document newer than the table is the moment the hook must speak — and it borrows the same
  # sentence, so the rule still lives in one place.
  d="$tmp/s2"; fixture "$d" >/dev/null; : > "$d/docs/303-review.md"
  "$PYTHON" - "$d/docs/303-review.md" "$d/README.md" <<'PY'
import os,sys
t=os.path.getmtime(sys.argv[2])+10
os.utime(sys.argv[1],(t,t))
PY
  out="$(DI_README="$d/README.md" DI_DIR="$d/docs" bash "$0" --if-stale 2>&1)"; rc=$?
  if [ "$rc" -eq 0 ] || ! printf '%s' "$out" | grep -qF '303 在 disk 上有文档，表里没有行'; then
    say "SELFTEST FAIL: --if-stale accepted a document newer than the table"; printf '%s\n' "$out"; exit 1
  fi
  say "ok      --if-stale refuses a document newer than the table"

  say "SELFTEST OK"
  exit 0
fi

# --if-stale asks one question first: is any document at or above the floor newer than the table
# that is supposed to index it? Exit 0 from the probe means "stale, run the real check"; exit 1
# means "nothing to say here" and the mode ends without a word.
if [ "$IF_STALE" = "1" ]; then
  if ! "$PYTHON" - "$README" "$DIR" "$FLOOR" <<'PY'
import os, re, sys
readme, dirpath, floor = sys.argv[1], sys.argv[2], int(sys.argv[3])
if not os.path.isfile(readme):
    sys.exit(1)                     # no table in this tree: nothing can be stale
newest = 0.0
try:
    for name in os.listdir(dirpath):
        m = re.match(r'^(\d{3})[-_].*\.md$', name)
        if not m or int(m.group(1)) < floor:
            continue
        newest = max(newest, os.path.getmtime(os.path.join(dirpath, name)))
except OSError:
    sys.exit(1)                     # unreadable is not "stale"; the gate decides what that means
sys.exit(0 if newest > os.path.getmtime(readme) else 1)
PY
  then
    exit 0
  fi
fi

if [ ! -f "$README" ]; then
  say "develop-index: N/A — $README is not in this checkout"
  exit 3
fi

run_check() {
say "develop index (§5 of $README: every doc ≥ $FLOOR has one row, links resolve, order ascends)"
"$PYTHON" - "$README" "$DIR" "$FLOOR" <<'PY'
import io, os, re, sys
from urllib.parse import unquote

readme, dirpath, floor = sys.argv[1], sys.argv[2], int(sys.argv[3])
fails, oks = [], 0

def ok(m):
    global oks; oks += 1; print("ok    " + m)
def bad(m):
    fails.append(m); print("FAIL  " + m)

lines = io.open(readme, encoding='utf-8').read().split('\n')
rows, no_link = [], []
for ln in lines:
    m = re.match(r'^\|\s*(\d{3})\s*\|(.*)$', ln)
    if not m:
        continue
    num, rest = int(m.group(1)), m.group(2)
    linked = re.search(r'\[\s*[^\]]*\]\(\./([^)]+)\)', rest)
    if linked:
        rows.append((num, unquote(linked.group(1)), ln))
    else:
        no_link.append((num, rest, ln))

nums = [n for n, _, _ in rows]
# ① one row per number. Two rows for one number is not "more information", it is two claims.
dupes = sorted({n for n in nums if nums.count(n) > 1})
if dupes:
    for n in dupes:
        bad("%d 出现了 %d 次——同一个编号只能有一行" % (n, nums.count(n)))
else:
    ok("%d 行带链接，编号互不重复" % len(nums))

# ② ascending. A table sorted by number is what makes an appended row land where it is looked for.
unsorted = [b for a, b in zip(nums, nums[1:]) if b <= a]
if unsorted:
    bad("行不是按编号升序（第一个倒序处：%d 之后是 %d）" % ([a for a, b in zip(nums, nums[1:]) if b <= a][0],
                                                          unsorted[0]))
else:
    ok("行按编号升序（%d → %d）" % (nums[0], nums[-1]) if nums else "行按编号升序（空表）")

# ③ every link resolves. A row whose file was renamed is a dead pointer that still *looks* like
# the index is complete.
missing = [(n, f) for n, f, _ in rows if not os.path.exists(os.path.join(dirpath, f))]
if missing:
    for n, f in missing:
        bad("%d 的行指向一个不存在的文件：%s" % (n, f))
else:
    ok("%d 个链接全部落在盘上的文件" % len(rows))

# ④ a row without a link must say 占用 — a reserved number is a decision, a broken link is not.
bogus = [n for n, rest, _ in no_link if '占用' not in rest]
if bogus:
    for n in bogus:
        bad("%d 的行没有链接，标题里也不说「占用」——要么补链接，要么写明这个号被占" % n)
elif no_link:
    ok("%d 行无链接且都是「占用」号：%s" % (len(no_link), ', '.join(str(n) for n, _, _ in no_link)))

# ⑤ the band: every document ≥ floor has a row. This is the half that was false for 355–390.
on_disk = {}
for name in sorted(os.listdir(dirpath)):
    # `NNN-` is the convention; `310_API…md` is the one historical file that used `_`, and a
    # reader that could not see it would report that row as an orphan row.
    m = re.match(r'^(\d{3})[-_].*\.md$', name)
    if m and int(m.group(1)) >= floor:
        on_disk.setdefault(int(m.group(1)), []).append(name)
unlisted = sorted(set(on_disk) - set(nums))
if unlisted:
    bad("%s 在 disk 上有文档，表里没有行——§5 声称是本目录的工作索引，漏一行就是一个没人读得到的决议"
        % ', '.join(str(n) for n in unlisted))
else:
    ok("disk 上 %d 份 ≥%d 的文档全部有行" % (len(on_disk), floor))

# Reversed direction: a row for a number that has no document and is not 占用.
orphan = [n for n in nums if n >= floor and n not in on_disk]
reserved = {n for n, _, _ in no_link}
for n in orphan:
    if n not in reserved:
        bad("%d 有行但 disk 上没有对应文档（若这是保留号，标题写「占用」）" % n)
if not orphan:
    ok("每一行都能在 disk 上找到文档（保留号除外）")

print("")
if fails:
    print("develop-index: FAIL (%d ok, %d problem(s))" % (oks, len(fails)))
    sys.exit(1)
print("develop-index: PASS (%d checks; a row exists, ascends, and points at a file — the summary"
      " cell is prose and is not read)" % oks)
PY
}

if [ "$IF_STALE" = "0" ]; then
  run_check
  exit $?
fi

# --if-stale, and a document is newer than the table: run the real check, but speak only when it
# refuses — a quiet success is what a commit needs, and the gate row is what prints PASS.
if out="$(run_check)"; then
  exit 0
fi
printf '%s\n' "$out"
exit 1

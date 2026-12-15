#!/usr/bin/env bash
# secret-scan.sh -- secret & local-environment leakage guard.
#
# Scans changed files (pre-commit, default) or every tracked file (CI, --all)
# for credential material and local-environment fingerprints that must never
# be committed. Exits 1 (hard block) on real-credential patterns or red-line
# paths; prints warnings (does not block) for soft signals such as RFC1918
# addresses or local user paths so developers can judge test placeholders.
#
# Usage:
#   bash scripts/secret-scan.sh           # scan staged changes (pre-commit)
#   bash scripts/secret-scan.sh --all     # scan every tracked file (CI)
#   bash scripts/secret-scan.sh --selftest  # prove the scanner still bites (CI)
#
# The file list is read NUL-separated with core.quotepath=false. That is not
# cosmetic: git C-quotes non-ASCII paths by default, so the previous reader
# received "doc/develop/\346\225\264..." for every Chinese-named file, the
# `[ -f "$f" ]` guard failed, and the file was skipped in silence. A tree made
# almost entirely of Chinese-named documents therefore reported "clean" while
# scanning seven files. `--selftest` is the control case for exactly that.
#
# Two readers, one pattern set. The pre-commit reader greps each staged file, because a
# commit is a handful of files. `--all` asks `git grep -l` once which of the 2567 tracked
# files can match and reads only those (36 of them on 2026-12-15): the per-file `grep` cost
# 2m34s per release, the single `git grep` costs 0.27s, and the judgment is unchanged -- the
# file set considered is still `git ls-files`, so a red-line path is blocked on its path
# alone. s01a's `--all` case is the control that both readers still see a non-ASCII name.
#
# Install as a local pre-commit hook:
#   cp scripts/git-hooks/pre-commit .git/hooks/pre-commit && chmod +x .git/hooks/pre-commit
# or set the hooks path once:
#   git config core.hooksPath scripts/git-hooks
set -u

MODE="${1:-staged}"
SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"

# Remaining flags. Read in a loop rather than positionally: the previous reader
# accepted `--allow-empty` only as `$2`, so `--all --baseline x --allow-empty` would have
# silently dropped it (and `--baseline` did not exist at all).
shift || true
allow_empty=0
baseline_file=""
write_baseline=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --allow-empty) allow_empty=1 ;;
    --baseline) baseline_file="${2:-}"; shift || true ;;
    --write-baseline) write_baseline="${2:-}"; shift || true ;;
    *)
      echo "secret-scan: FAIL (unknown flag: $1) — use --all, --allow-empty, --baseline FILE, --write-baseline FILE" >&2
      exit 1
      ;;
  esac
  shift || true
done

# Mode names are normalised and unknown ones are refused. The scanner used to treat
# *anything* that was not the literal word `staged` as "scan every tracked file", so
# `--staged` (the obvious spelling, and the one the docs used) silently ran a
# repository-wide scan: the caller believed it had checked the commit, and the
# reading it printed was about a different question.
case "$MODE" in
  staged | --staged) MODE=staged ;;
  all | --all) MODE=all ;;
  --selftest) ;;
  *)
    echo "secret-scan: FAIL (unknown mode: $MODE) — use staged, --all, or --selftest" >&2
    exit 1
    ;;
esac

# --selftest runs throwaway repositories through this same script: (a) a
# credential behind a Chinese filename (must exit 1), (b) a clean tree (must exit
# 0), (c) an empty input set (must exit 1 unless --allow-empty), (d) `--all` from
# a subdirectory (must exit 1). See the header for why (a) is the case that
# regressed, and the list-versus-read check below for what (c)/(d) protect.
if [ "$MODE" = "--selftest" ]; then
  # Assembled at runtime: this file is exempt from its own scan, so a token
  # spelled out here would be the one credential no scan can ever see.
  tok="ghp_""SyntheticNotARealToken0000"
  fails=0
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' EXIT

  mkdir -p "$work/dirty" "$work/clean"
  ( cd "$work/dirty" && git init -q . && \
    printf 'token: %s\n' "$tok" > "证据与凭据-中文文件名.md" && \
    printf 'nothing here\n' > plain.md && git add -A ) >/dev/null 2>&1
  if ( cd "$work/dirty" && bash "$SELF" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a credential behind a Chinese filename was not blocked" >&2
    fails=$((fails + 1))
  fi

  ( cd "$work/clean" && git init -q . && \
    printf '中文文档，没有凭据\n' > "干净-中文文件名.md" && git add -A ) >/dev/null 2>&1
  if ! ( cd "$work/clean" && bash "$SELF" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a clean Chinese-named document was rejected" >&2
    fails=$((fails + 1))
  fi

  # Third case: an empty input set must not read as clean. This is the shape the
  # scanner had for its whole first year (`nothing to scan` + exit 0).
  mkdir -p "$work/empty"
  ( cd "$work/empty" && git init -q . ) >/dev/null 2>&1
  if ( cd "$work/empty" && bash "$SELF" --all ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: --all over an empty repository reported clean" >&2
    fails=$((fails + 1))
  fi
  if ! ( cd "$work/empty" && bash "$SELF" --all --allow-empty ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: --allow-empty was not honoured for a genuinely empty set" >&2
    fails=$((fails + 1))
  fi

  # Fourth case: `--all` from a subdirectory. `git ls-files` happily lists the
  # subtree and the scan reports clean about everything it never looked at.
  mkdir -p "$work/sub/inner"
  ( cd "$work/sub" && git init -q . && printf 'module x\n' > go.mod && \
    printf 'nothing here\n' > inner/plain.md && git add -A ) >/dev/null 2>&1
  if ( cd "$work/sub/inner" && bash "$SELF" --all ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: --all from a subdirectory reported clean" >&2
    fails=$((fails + 1))
  fi
  if ! ( cd "$work/sub" && bash "$SELF" --all ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: --all from the repository root was rejected" >&2
    fails=$((fails + 1))
  fi

  # Fifth case: the same Chinese filename, through the *other* reader. `--all` no longer
  # greps each file; it asks `git grep -l` which files can match and reads only those, so
  # the path it hands back has to survive a round trip through git's quoting rules. This
  # is the case that says "both readers still see a Chinese-named file".
  mkdir -p "$work/allcn"
  ( cd "$work/allcn" && git init -q . && printf 'module x
' > go.mod &&     printf 'token: %s
' "$tok" > "凭据-全量扫描.md" && git add -A ) >/dev/null 2>&1
  if ( cd "$work/allcn" && bash "$SELF" --all ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: --all missed a credential behind a Chinese filename" >&2
    fails=$((fails + 1))
  fi

  # Sixth case: the documentation red line. An RFC1918 address is a WARNING in
  # code (a fixture may legitimately dial a private host), but under doc/ it is
  # a lie the moment the reader is on another machine — and it publishes the
  # internal topology. Both directions are checked, because "blocks everything"
  # and "blocks the right thing" print the same green.
  addr="192.168.""4.151"
  mkdir -p "$work/docdirty/doc" "$work/codedirty/internal"
  ( cd "$work/docdirty" && git init -q . && \
    printf '连接 http://%s:19193/readyz\n' "$addr" > doc/runbook.md && git add -A ) >/dev/null 2>&1
  if ( cd "$work/docdirty" && bash "$SELF" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: doc/ carrying a private address was not blocked" >&2
    fails=$((fails + 1))
  fi
  ( cd "$work/codedirty" && git init -q . && \
    printf 'url := "http://%s:19193"\n' "$addr" > internal/probe_test.go && git add -A ) >/dev/null 2>&1
  if ! ( cd "$work/codedirty" && bash "$SELF" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a private address in Go test code was blocked (it is a warning, not a red line)" >&2
    fails=$((fails + 1))
  fi

  # Seventh case: the baseline. Three directions, because "known" and "silenced" print the same
  # green: (a) a listed warning passes, (b) a second one in the same file reds (count grew),
  # (c) an entry with no reason is refused.
  mkdir -p "$work/baselined/internal"
  ( cd "$work/baselined" && git init -q . && printf 'module x\n' > go.mod && \
    printf 'url := "http://%s:19193"\n' "$addr" > internal/known_test.go && git add -A ) >/dev/null 2>&1
  printf 'addr\tinternal/known_test.go\t1\tfixture\n' > "$work/baselined.baseline"
  if ! ( cd "$work/baselined" && bash "$SELF" --all --baseline "$work/baselined.baseline" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a baselined warning was rejected" >&2
    fails=$((fails + 1))
  fi
  ( cd "$work/baselined" && printf 'other := "http://%s:19193"\n' "$addr" >> internal/known_test.go && git add -A ) >/dev/null 2>&1
  if ( cd "$work/baselined" && bash "$SELF" --all --baseline "$work/baselined.baseline" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a second warning in a baselined file was not reported as new" >&2
    fails=$((fails + 1))
  fi
  printf 'addr\tinternal/known_test.go\t1\n' > "$work/baselined.baseline"
  if ( cd "$work/baselined" && bash "$SELF" --all --baseline "$work/baselined.baseline" ) >/dev/null 2>&1; then
    echo "SELFTEST FAIL: a baseline entry without a reason was accepted" >&2
    fails=$((fails + 1))
  fi

  if [ "$fails" -ne 0 ]; then exit 1; fi
  echo "secret-scan: selftest ok (9/9 cases)" >&2
  exit 0
fi

# Build a temporary file list (NUL-separated). A temp file avoids piping git
# output into a consumer that exits early (e.g. `grep -q`), which can stall git
# on some platforms when it keeps writing to a closed pipe.
list_file="$(mktemp)"
if [ "$MODE" = "staged" ]; then
  git -c core.quotepath=false diff --cached --name-only -z --diff-filter=ACM > "$list_file"
  list_status=$?
else
  git -c core.quotepath=false ls-files -z > "$list_file"
  list_status=$?
fi

# A file list that could not be built is not an empty repository, and "nothing
# matched" is not "clean". Both used to print `nothing to scan` and exit 0, so a
# reader that broke could only ever look greener.
if [ "$list_status" -ne 0 ]; then
  echo "secret-scan: FAIL (git could not list files, exit $list_status) [$MODE]" >&2
  rm -f "$list_file"
  exit 1
fi

list_size=0
if [ -s "$list_file" ]; then
  list_size=$(tr -cd '\0' < "$list_file" | wc -c | tr -d ' ')
fi
if [ "$list_size" -eq 0 ]; then
  rm -f "$list_file"
  if [ "$allow_empty" -eq 1 ]; then
    echo "secret-scan: 0 file(s) to scan ($MODE), allowed by --allow-empty" >&2
    exit 0
  fi
  echo "secret-scan: FAIL (0 file(s) to scan [$MODE]) — a scan without input proves nothing;" >&2
  echo "secret-scan: pass --allow-empty if an empty set is genuinely what you meant." >&2
  exit 1
fi

# `--all` claims "every tracked file". Only a scan started at the repository root
# can make that claim: `git ls-files` in a subdirectory lists that subtree and
# prints a clean result for it, which reads exactly like a clean repository. The
# probe is a file only the root has.
if [ "$MODE" != "staged" ]; then
  at_root=0
  while IFS= read -r -d '' entry; do
    [ "$entry" = "go.mod" ] && { at_root=1; break; }
  done < "$list_file"
  if [ "$at_root" -ne 1 ]; then
    echo "secret-scan: FAIL (--all did not see go.mod: $list_size file(s) listed, so this is a" >&2
    echo "secret-scan: subtree rather than the repository root) — run it from the root; a" >&2
    echo "secret-scan: subdirectory scan reports clean about the part it cannot see." >&2
    rm -f "$list_file"
    exit 1
  fi
fi

hard_failed=0
soft_count=0
# Every soft warning is also written here as `kind<TAB>path`, so the baseline check
# below can ask "is this one of the 52 we already read?" instead of a person re-reading
# the same 52 lines on every release (doc/403 §9).
warn_file="$(mktemp)"

# path-based hard blocks: this project's red-line files must never be staged.
path_redline() {
  case "$1" in
    config/config.drill*.yaml | config/.master.key | config/.master.key.* | \
    config/runtime.secrets.json | config/runtime.secrets.json.* | \
    config/rsa_setup.pem | *.secret)
      echo "HARD BLOCK: red-line secret path staged: $1" >&2
      return 0
      ;;
  esac
  return 1
}

# The patterns, defined once. Two readers share them: the pre-commit path greps each
# staged file (a commit is a handful of files), and `--all` asks git which tracked files
# can match and reads only those. Before 2026-12-15 `--all` spawned one `grep` per
# tracked file — 2567 processes, 2m34s of wall clock per release for a judgment `git
# grep` returns in 0.27s. The forks were the cost, not the reading.
#
# The last two alternatives are the drill host's own user/password fragments (the SSH
# account localenv/ uses). They are assembled from pieces on purpose: this file is exempt
# from its own scan (it has to be — it *is* the patterns), so a needle spelled out here
# would be the one credential in the tree that no scan can see, and it would ship in
# `git grep` output forever. doc/318 §十一 removed the same shape from probes.sh.
local_needles="zhix""iang|llm""2024"
PATTERN='-----BEGIN (RSA |EC |OPENSSH |DSA |ENCRYPTED )?PRIVATE KEY-----|(^|[^A-Za-z0-9])(sk-[A-Za-z0-9]{24,}|ghp_[A-Za-z0-9]{24,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,})([^A-Za-z0-9]|$)|192\.168\.[0-9]+\.[0-9]+|10\.[0-9]+\.[0-9]+\.[0-9]+|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]+\.[0-9]+|/data/[A-Za-z0-9_-]+/|'"$local_needles"
EXEMPT_MARK='secret-scan-exempt: synthetic fixture only'

# Paths and content are asked separately, because they are answered by different things.
# `path_checks` runs for every listed file and is builtins only; `scan_content` is the
# expensive half and only runs on files that can match.
path_checks() { # <file>
  local f="$1"
  [ -n "$f" ] || return 0
  [ -f "$f" ] || return 0
  read_count=$((read_count + 1))
  path_redline "$f" && hard_failed=1
  return 0
}

scan_content() { # <file>
  local f="$1" out aws
  [ -n "$f" ] || return 0

  # The scanner itself defines the token patterns, so it (and its hook) must
  # not be scanned; and files that explicitly declare synthetic fixtures (fake
  # credentials used only to exercise masking logic) are exempt from the hard
  # credential check -- their content is deliberate.
  case "$f" in
    scripts/secret-scan.sh | scripts/git-hooks/pre-commit) return 0 ;;
    *) ;;
  esac
  if grep -qF "$EXEMPT_MARK" "$f" 2>/dev/null; then
    return 0
  fi

  # One grep for this file, then a single awk classifies every hit as hard-block or
  # soft-warning.
  out="$(grep -nE -- "$PATTERN" "$f" 2>/dev/null)"
  [ -n "$out" ] || return 0

  # 一条 grep、一次分类。第一类是没有争议的硬阻断（真凭据）；第二类是私网地址，
  # 第三类是本地路径。后两类在代码里可能是一个合法的夹具，在文档里永远是错的：
  # 读者换一台机器它就不成立，而且它把内网拓扑写进了发布物。分界按路径判，不按
  # 字符串判 —— 同一串 192.168.x.x 落在 `internal/..._test.go` 里是警告，落在
  # `doc/` 下就是红线（2026-12-06）。
  aws="$(printf '%s\n' "$out" | awk -v fn="$f" '
    /PRIVATE KEY-----/ || /(^|[^A-Za-z0-9])(sk-[A-Za-z0-9]{24,}|ghp_[A-Za-z0-9]{24,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{20,})([^A-Za-z0-9]|$)/ {
      print "credential\t" $1; next
    }
    /192\.168\.[0-9]+\.[0-9]+|(^|[^0-9])10\.[0-9]+\.[0-9]+\.[0-9]+|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]+\.[0-9]+/ {
      print "addr\t" $1; next
    }
    /localenv\/|\/data\/compose\// {
      print "localpath\t" $1; next
    }
    { print "path\t" $1 }
  ' 2>/dev/null)"
  while IFS="$(printf '\t')" read -r kind line; do
    [ -n "$line" ] || continue
    if [ "$kind" = "credential" ]; then
      echo "HARD BLOCK: credential -> $f:$line" >&2
      hard_failed=1
      continue
    fi
    # `/data/ragflow-x/ragflow-x.db` 是产品自己的默认安装路径，写在文档里是对的；
    # 只有「这台机器上的目录」（`localenv/`、`/data/compose/`）才算本地指纹。
    if [ "${f#doc/}" != "$f" ] && [ "$kind" != "path" ]; then
      what="私网地址"; [ "$kind" = "localpath" ] && what="这台机器上的目录"
      echo "HARD BLOCK: doc/ 里出现了本地环境指纹（$what）-> $f:$line —— 文档不该长在任何一台机器上；" >&2
      echo "HARD BLOCK: 换成 <平台地址> 这类占位符，真实地址只留在工作区。" >&2
      hard_failed=1
      continue
    fi
    echo "WARN: RFC1918 address/local path -> $f:$line" >&2
    printf '%s\t%s\n' "$kind" "$f" >> "$warn_file"
    soft_count=$((soft_count + 1))
  done <<< "$aws"
}

scanned=0
read_count=0
cand_file=""
cand_size=0
if [ "$MODE" = "staged" ]; then
  while IFS= read -r -d '' f; do
    [ -n "$f" ] || continue
    scanned=$((scanned + 1))
    path_checks "$f"
    scan_content "$f"
  done < "$list_file"
else
  # `--all`: one `git grep` decides which of the listed files can match; only those are
  # read line by line. The set of files *considered* is still the `git ls-files` list, so a
  # red-line path is blocked whether or not its content matches, and `scanned`/`read_count`
  # still count every listed file (that pair is what caught the 2026-11 quotepath bug).
  cand_file="$(mktemp)"
  # Two things keep the paths the reader gets back identical to the `git ls-files` paths
  # it checks them against: `-z` (NUL-separated output is never C-quoted, whatever the
  # config says) and core.quotepath=false. Measured on 2026-12-15 by removing each in
  # turn: with `-z` gone that path comes back C-quoted (octal escapes) and the selftest
  # case for it fails -- the 2026-11 quotepath failure, one layer down. With only the
  # config gone it still passes, so the config is the half that covers the day someone
  # drops `-z`; neither half is decoration.
  git -c core.quotepath=false grep -l -z -E -e "$PATTERN" -- . > "$cand_file" 2>/dev/null
  while IFS= read -r -d '' f; do
    [ -n "$f" ] || continue
    scanned=$((scanned + 1))
    path_checks "$f"
  done < "$list_file"
  while IFS= read -r -d '' f; do
    [ -n "$f" ] || continue
    cand_size=$((cand_size + 1))
    scan_content "$f"
  done < "$cand_file"
  rm -f "$cand_file"
fi
rm -f "$list_file"

# Listed versus opened: the 2026-11 quotepath bug listed every file and opened
# almost none, and the only visible symptom was a lower `scanned` number nobody
# was comparing against anything. Counting both turns that silent skip into a red
# row, in every mode, without needing a fixed floor (a staged commit of one file
# is legitimate; a staged commit of one file out of two listed is not).
if [ "$read_count" -ne "$scanned" ]; then
  echo "secret-scan: FAIL (listed $scanned file(s) but only $read_count existed on disk) [$MODE] —" >&2
  echo "secret-scan: the path reader is losing entries, which is how it reports clean." >&2
  exit 1
fi

# Printed so "clean" reads as "N files were looked at", not "nothing matched":
# before the quotepath fix those two were the same sentence.
if [ "$MODE" = "staged" ]; then
  echo "secret-scan: scanned $scanned file(s) [$MODE]" >&2
else
  # Printed as two numbers on purpose: "2567 scanned" alone reads as "2567 read", and the
  # difference between considered and read is exactly what the quotepath bug hid.
  echo "secret-scan: scanned $scanned file(s) [$MODE]; $cand_size matched the patterns and were read line by line" >&2
fi

if [ "$hard_failed" -ne 0 ]; then
  rm -f "$warn_file"
  echo "secret-scan: FAIL (hard blocks found); fix before committing." >&2
  exit 1
fi

if [ -n "$write_baseline" ]; then
  sort "$warn_file" | awk -F'\t' '{ n[$1 "\t" $2]++ } END { for (k in n) printf "%s\t%d\n", k, n[k] }' \
    | sort > "$write_baseline"
  entries=$(wc -l < "$write_baseline" | tr -d ' ')
  rm -f "$warn_file"
  echo "secret-scan: baseline written to $write_baseline ($entries file(s), $soft_count warning(s))." >&2
  exit 0
fi

if [ -n "$baseline_file" ]; then
  if [ ! -f "$baseline_file" ]; then
    rm -f "$warn_file"
    echo "secret-scan: FAIL (baseline not found: $baseline_file) — a baseline that is not there" >&2
    echo "secret-scan: excuses nothing; drop --baseline or restore the file." >&2
    exit 1
  fi
  # An entry with no reason is a blind spot wearing a baseline's clothes: the next reader
  # cannot tell "we looked and it is a test fixture" from "someone silenced this in a hurry".
  unreasoned="$(awk -F'\t' '
    /^[[:space:]]*#/ { next }
    NF == 0 { next }
    NF < 4 || $4 ~ /^[[:space:]]*$/ { printf "%s:%s\n", $1, $2 }
  ' "$baseline_file")"
  if [ -n "$unreasoned" ]; then
    rm -f "$warn_file"
    echo "secret-scan: FAIL (baseline entries without a reason: $baseline_file)" >&2
    printf '%s\n' "$unreasoned" | while IFS= read -r entry; do
      [ -n "$entry" ] && echo "secret-scan: no reason -> $entry" >&2
    done
    echo "secret-scan: add a 4th column saying why this one is acceptable." >&2
    exit 1
  fi

  # Counts per (kind, path), never line numbers: a line number moves when someone adds a
  # comment above it, and a baseline keyed on line numbers turns every unrelated edit into
  # either a false alarm or (once regenerated out of habit) a permanent blind spot.
  report="$(awk -F'\t' '
    NF == 0 || $1 ~ /^[[:space:]]*#/ { next }
    FNR == NR { base[$1 "\t" $2] = $3 + 0; next }
    { cur[$1 "\t" $2]++; kind[$1 "\t" $2] = $1; path[$1 "\t" $2] = $2 }
    END {
      newn = 0; known = 0
      for (k in cur) {
        if (cur[k] > base[k] + 0) { printf "NEW\t%s\t%s\t%d\n", kind[k], path[k], cur[k] - (base[k] + 0); newn++ }
        else known += cur[k]
      }
      gone = 0
      for (k in base) if (base[k] + 0 > cur[k] + 0) { printf "GONE\t%s\n", k; gone++ }
      printf "TOTAL\t%d\t%d\t%d\n", known, newn, gone
    }' "$baseline_file" "$warn_file")"
  rm -f "$warn_file"
  new_lines="$(printf '%s\n' "$report" | sed -n 's/^NEW\t\(.*\)$/\1/p')"
  totals="$(printf '%s\n' "$report" | sed -n 's/^TOTAL\t//p')"
  known="$(printf '%s' "$totals" | cut -f1)"
  newn="$(printf '%s' "$totals" | cut -f2)"
  gone="$(printf '%s' "$totals" | cut -f3)"
  if [ "${newn:-0}" -gt 0 ]; then
    printf '%s\n' "$new_lines" | while IFS="$(printf '\t')" read -r kind path delta; do
      [ -n "$path" ] || continue
      echo "NEW WARNING: $kind -> $path (+$delta) — this one is not in $baseline_file;" >&2
    done
    echo "secret-scan: FAIL (WARNINGS=$soft_count known=$known new=$newn) — a new local-environment" >&2
    echo "secret-scan: fingerprint has to be read and either fixed or added to the baseline with a" >&2
    echo "secret-scan: reason. Regenerating the baseline to get green is the one move that makes" >&2
    echo "secret-scan: this file worthless." >&2
    exit 1
  fi
  if [ "${gone:-0}" -gt 0 ]; then
    echo "secret-scan: WARNINGS=$soft_count known=$known new=0 gone=$gone (baseline $baseline_file)" >&2
    echo "secret-scan: note: $gone baseline entr(ies) no longer match — the baseline can shrink; see --write-baseline." >&2
    exit 0
  fi
  echo "secret-scan: WARNINGS=$soft_count known=$known new=0 (baseline $baseline_file)." >&2
  exit 0
fi

rm -f "$warn_file"
if [ "$soft_count" -gt 0 ]; then
  echo "secret-scan: WARNINGS=$soft_count (review before push)." >&2
else
  echo "secret-scan: clean ($MODE)." >&2
fi
exit 0

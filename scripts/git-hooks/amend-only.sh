#!/bin/sh
# amend-only.sh — the whole judgement behind the pre-commit hook's one exception.
#
# `secret-scan.sh` refuses to call an empty input set clean, and that is right: a commit
# whose content was never scanned must not look scanned. The one honest boundary is
# `git commit --amend` that stages nothing — it commits exactly the tree HEAD already
# holds, and that tree passed this hook when it was written. Without this exception the
# only way to fix a typo in a commit message was `--no-verify`, i.e. the rule pushed the
# maintainer to switch the rule off (done once in this repo, 2026-11-29).
#
# Kept as a separate script with three plain words as arguments so the decision can be
# tested without manufacturing an amend: the hook passes what git and the index actually
# say, and a control case can pass all eight combinations.
#
# usage: amend-only.sh <GIT_REFLOG_ACTION> <has_head:0|1> <index_equals_head:0|1>
# exit 0 = message-only amend, the staged scan has nothing to read
# exit 1 = scan normally
[ "$#" -eq 3 ] || { echo "amend-only: expected 3 arguments, got $#" >&2; exit 2; }
[ "$1" = "commit (amend)" ] && [ "$2" = "1" ] && [ "$3" = "1" ] && exit 0
exit 1

#!/bin/sh
# amend-only.sh — the whole judgement behind the pre-commit hook's one exception.
#
# `secret-scan.sh` refuses to call an empty input set clean, and that is right: a commit
# whose content was never scanned must not look scanned. The exception is the case where
# there is genuinely nothing to scan: a commit whose index is byte-identical to HEAD's tree.
# Whatever the command was (`git commit --amend`, or `git commit --allow-empty`), the tree
# it records is the tree HEAD already holds, and that tree passed this hook when it was
# written.
#
# 2026-12-06: the first version of this file required `GIT_REFLOG_ACTION == "commit (amend)"`.
# That word is NOT delivered to a `pre-commit` hook by git 2.52.0.windows.1 — an amend ran
# the hook with the variable unset, so the exception never fired and the only way to fix a
# commit message was `--no-verify` (which is exactly the outcome this exception exists to
# prevent; it happened again today, and it is what prompted this rewrite). The unit test
# passed because it handed the judgement the word itself: it tested the branch, not the
# seam where git is supposed to supply it. Same shape as doc/385.
#
# So the judgement now depends only on facts the hook can read for itself:
#   has_head            HEAD exists (a fresh repo has nothing to compare with)
#   index_equals_head   `git diff --cached --quiet HEAD` succeeded
# The reflog word is still accepted as an argument and printed as context, but it does not
# gate anything: a condition on a fact git does not provide is a condition that is always
# false, which reads as "narrow" while actually meaning "off".
#
# usage: amend-only.sh <GIT_REFLOG_ACTION> <has_head:0|1> <index_equals_head:0|1>
# exit 0 = nothing staged relative to HEAD, the staged scan has nothing to read
# exit 1 = scan normally
[ "$#" -eq 3 ] || { echo "amend-only: expected 3 arguments, got $#" >&2; exit 2; }
[ "$2" = "1" ] && [ "$3" = "1" ] && exit 0
exit 1

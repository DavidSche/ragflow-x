#!/usr/bin/env bash
# assert-build-tree.sh — refuse to build on a tree that Go would scan by accident.
#
# Why this exists (doc/339 N-01):
#   `go build ./...` walks the working tree, and .gitignore is invisible to the Go
#   tool. On 2026-11-30 a pgAdmin installer had been extracted into test-results/
#   (1.2 GB, incl. `.../pgAdmin 4/runtime/.../flatted.go`). Every `go build ./...`,
#   `go vet ./...`, `make check` therefore died with
#     malformed import path ".../pgAdmin 4/...": invalid char ' '
#   i.e. the terminal was red while the code was fine — the exact confusion
#   doc/336 separated. Deleting the directory fixes today; this check keeps the
#   next extraction from being silently read as a code failure.
#
# Contract: test-results/ holds *outputs* (coverage, logs, reports). Source code in
# it is never intentional. Anything else (a real package) belongs under internal/,
# cmd/ or scripts/, where `go build ./...` is supposed to find it.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="$ROOT/test-results"

# Absent output dir is normal (fresh clone, clean tree).
[ -d "$OUT_DIR" ] || { echo "build tree ok: test-results/ absent"; exit 0; }

found="$(find "$OUT_DIR" -type f -name '*.go' 2>/dev/null || true)"
if [ -n "$found" ]; then
	{
		echo "environment pollution: Go source under test-results/ (go build ./... would scan it):"
		while IFS= read -r f; do printf '  %s\n' "$f"; done <<< "$found"
		echo
		echo "Move the extraction outside the repository root (e.g. ../_local-artifacts/),"
		echo "then re-run. Do NOT narrow 'go build ./...' to hide this: that would also"
		echo "skip any package that legitimately moves."
	} >&2
	exit 1
fi

echo "build tree ok: no Go source under test-results/"

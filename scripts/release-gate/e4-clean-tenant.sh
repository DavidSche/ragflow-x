#!/usr/bin/env bash
# E4-T3 clean demo tenant acceptance runner.
#
# Drives cmd/demo-tenant twice against a fresh temporary SQLite database with
# the mock engine. The first run must create a tenant, admin, project, both
# priority scenario packs (policy-compliance / quality-system), their pack
# defaults (all unconfirmed suggestions), and sample documents. The second run
# must be a pure replay: same tenant/user/project/app/dataset ids, no duplicate
# objects, and no newly confirmed governance origins.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
DB="$WORK/e4-demo-tenant.db"

run_demo() {
  GOGC=60 go run ./cmd/demo-tenant \
    -dsn "$DB" -mock-engine \
    -tenant "E4 clean tenant" -project "E4 demo project" \
    -username "e4-demo-admin" -email "e4-demo-admin@example.local" \
    2>"$WORK/stderr.log"
}

run_demo >"$WORK/first.txt"
run_demo >"$WORK/second.txt"

assert_contains() {
  local file="$1" needle="$2"
  if ! grep -Fq -- "$needle" "$file"; then
    echo "ASSERTION FAILED: missing [$needle] in $file" >&2
    cat "$file" >&2
    exit 1
  fi
}

assert_contains "$WORK/first.txt" "created_tenant=true"
assert_contains "$WORK/first.txt" "created_user=true"
assert_contains "$WORK/first.txt" "created_project=true"
assert_contains "$WORK/first.txt" 'pack=policy-compliance'
assert_contains "$WORK/first.txt" 'replayed=false'
assert_contains "$WORK/first.txt" 'governance_domain="制度合规" review_interval_days=180 confirmed_origins=0'
assert_contains "$WORK/first.txt" 'governance_domain="质量体系" review_interval_days=90 confirmed_origins=0'
assert_contains "$WORK/first.txt" "demo_tenant_ready=true"

assert_contains "$WORK/second.txt" "created_tenant=false"
assert_contains "$WORK/second.txt" "created_user=false"
assert_contains "$WORK/second.txt" "created_project=false"
assert_contains "$WORK/second.txt" 'pack=policy-compliance'
assert_contains "$WORK/second.txt" 'pack=quality-system'
assert_contains "$WORK/second.txt" 'replayed=true'
assert_contains "$WORK/second.txt" 'confirmed_origins=0'
assert_contains "$WORK/second.txt" "demo_tenant_ready=true"

for file in first second; do
  count=$(grep -c '^pack=' "$WORK/$file.txt")
  if [[ "$count" -ne 2 ]]; then
    echo "ASSERTION FAILED: $file run emitted $count pack lines, want 2" >&2
    cat "$WORK/$file.txt" >&2
    exit 1
  fi
done

first_ids="$(sed -n 's/^pack=\([^ ]*\).*dataset_id=\([^ ]*\).*/\1=\2/p' "$WORK/first.txt" | sort)"
second_ids="$(sed -n 's/^pack=\([^ ]*\).*dataset_id=\([^ ]*\).*/\1=\2/p' "$WORK/second.txt" | sort)"
if [[ "$first_ids" != "$second_ids" ]]; then
  echo "ASSERTION FAILED: replay changed dataset ids" >&2
  echo "first: $first_ids" >&2
  echo "second: $second_ids" >&2
  exit 1
fi

echo "E4-T3 clean tenant replay acceptance: PASS"

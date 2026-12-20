#!/usr/bin/env bash
# E4-T2 <=15-minute golden path acceptance (doc/develop/427 E4, doc/develop/432 E4-T2).
#
# Prerequisite is an installed and initialised instance with dependencies ready.
# Deployment, schema migration and backup/recovery are separate drills:
#   scripts/release-gate/e4-migration-compat.sh
#   scripts/release-gate/e4-backup-restore-drill.sh
#
# Steps replayed by TestE4GoldenPathAcceptance:
#   1. access a local folder (manual local_folder connector)
#   2. automatic registration (ledger active + logical document + active revision)
#   3. modify one policy file and rescan (new draft revision)
#   4. workbench impact analysis and validation gate
#   5. approval decision and publication
#   6. chat citation trace and citation impact
#   7. retirement: retrieval blocked, cleanup verified, confirmed
#
# The provider is the in-memory RAGFlow mock so the drill certifies the product
# loop without a GPU or a live engine. Expected readings are asserted below.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

START_EPOCH="$(date +%s)"
GOGC=60 go test ./internal/service -run '^TestE4GoldenPathAcceptance$' -v -count=1 -timeout 5m \
  >"$WORK/golden.out" 2>"$WORK/golden.err" || {
  cat "$WORK/golden.out" >&2
  cat "$WORK/golden.err" >&2
  exit 1
}
END_EPOCH="$(date +%s)"

grep -oE 'golden_[a-z_]+=[^[:space:]]+' "$WORK/golden.out" | sort -u >"$WORK/readings.txt"
cat "$WORK/readings.txt"

assert_reading() {
  local expected="$1"
  if ! grep -Fxq -- "$expected" "$WORK/readings.txt"; then
    echo "ASSERTION FAILED: missing reading [$expected]" >&2
    cat "$WORK/readings.txt" >&2
    exit 1
  fi
}

assert_reading "golden_source_files=2"
assert_reading "golden_registered_documents=2"
assert_reading "golden_active_ledger_sources=2"
assert_reading "golden_modified_revision_version=2"
assert_reading "golden_modified_revision_draft=true"
assert_reading "golden_validation_state=approval_pending"
assert_reading "golden_publish_state=published"
assert_reading "golden_published_version=2"
assert_reading "golden_citation_rows=1"
assert_reading "golden_citation_revision=2"
assert_reading "golden_citation_impact_status=computed"
assert_reading "golden_retirement_state=retired"

IMPACT="$(sed -n 's/^golden_impact_level=//p' "$WORK/readings.txt")"
if [ -z "$IMPACT" ] || [ "$IMPACT" = "unknown" ]; then
  echo "ASSERTION FAILED: impact analysis did not resolve an impact level" >&2
  exit 1
fi

ELAPSED="$(sed -n 's/^golden_path_elapsed_seconds=//p' "$WORK/readings.txt")"
if [ -z "$ELAPSED" ]; then
  echo "ASSERTION FAILED: missing golden_path_elapsed_seconds" >&2
  exit 1
fi
# Compare in integer seconds: ceil-shaped check via awk avoids float parsing quirks.
if awk -v value="$ELAPSED" 'BEGIN { exit !(value > 900) }'; then
  echo "ASSERTION FAILED: golden path elapsed ${ELAPSED}s exceeds 15-minute budget" >&2
  exit 1
fi

WALL="$((END_EPOCH - START_EPOCH))"
if [ "$WALL" -gt 900 ]; then
  echo "ASSERTION FAILED: golden path wall time ${WALL}s exceeds 15-minute budget" >&2
  exit 1
fi

echo "golden_path_wall_seconds=${WALL}"
echo "E4-T2 golden path acceptance: PASS (budget 900s)"

#!/usr/bin/env bash
# E4-T5 cross-version migration compatibility drill (SQLite, fresh database).
#
# Proves:
#   - a v219 database with legacy rows migrates via the v220 checkpoint to LatestMigrationVersion()
#   - schema evolution 219 -> head is additive-only (no baseline table/column removed
#     or retyped) and legacy/E2 rows survive every step
#   - re-running db.Migrate is idempotent
#   - MigrateTo below head is a no-op: there are no down migrations, rollback is
#     snapshot restore (see backup-restore/ and doc/develop/436)
# Target version is taken from db.LatestMigrationVersion() rather than a literal.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
if command -v cygpath >/dev/null 2>&1; then
  WORK="$(cygpath -m "$WORK")"
fi

BIN="$WORK/migration-drill.exe"
GOGC=30 go build -p 1 -o "$BIN" ./cmd/migration-drill

DB="$WORK/migration-219-head.db"
"$BIN" -dsn "$DB" >"$WORK/migration.out" 2>"$WORK/migration.err" || {
  cat "$WORK/migration.err" >&2
  exit 1
}
cat "$WORK/migration.out"

assert_contains() {
  local needle="$1"
  if ! grep -Fq -- "$needle" "$WORK/migration.out"; then
    echo "ASSERTION FAILED: missing [$needle] in migration drill output" >&2
    cat "$WORK/migration.out" >&2
    exit 1
  fi
}

assert_contains "migration_drill=PASS"
assert_contains "from=219 via=220 to="
assert_contains "latest_migration_version="
assert_contains "additive_only=true"
assert_contains "e2_tables_present=true"
assert_contains "e3_tables_present=true"
assert_contains "e3_columns_present=true"
assert_contains "e3_phase2_tables_present=true"
assert_contains "e2_row_preserved=true"
assert_contains "idempotent_rerun=true"
assert_contains "migrate_to_lower_noop=true"
assert_contains "rollback_mode=backup_restore"

# Guard against accidentally mutating an existing non-empty drill database.
if "$BIN" -dsn "$DB" >"$WORK/refuse.out" 2>&1; then
  echo "ASSERTION FAILED: migration drill accepted an existing non-empty database" >&2
  exit 1
fi
if ! grep -Fq -- "refusing to run on existing non-empty database" "$WORK/refuse.out"; then
  echo "ASSERTION FAILED: expected refusal message on existing database" >&2
  cat "$WORK/refuse.out" >&2
  exit 1
fi

echo "E4-T5 migration compatibility drill: PASS"

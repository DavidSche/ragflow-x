#!/usr/bin/env bash
# E4-T4 local backup/restore drill (SQLite ragflow-x DB + mock engine metadata +
# objects + config/secrets). Produces measured local RPO/RTO readings only;
# these are drill readings on a single workstation, never a production promise.
#
# Steps:
#   1. create a clean demo tenant (cmd/demo-tenant -mock-engine)
#   2. seed E2/E3/citation fixture rows
#   3. backup all four domains with backup-restore/rgx_backup.py
#   4. verify manifest/artifact hashes/audit chain/critical table counts/digests
#   5. mutate source DB + files after backup
#   6. restore into an isolated target, verify hashes + fixture, check mutations absent
#   7. replay cmd/demo-tenant on a copy of the restored DB (app-level read/write check)
#   8. prove tampered artifact and overwrite-without-force are rejected
#
# Usage:
#   bash scripts/release-gate/e4-backup-restore-drill.sh             # run the drill
#   bash scripts/release-gate/e4-backup-restore-drill.sh --selftest  # baseline + 3 refused faults
# E4_DRILL_FAULT exists for --selftest only and injects post-backup drift or a leaked secret.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

SELFTEST=0
if [[ "${1:-}" == "--selftest" ]]; then
  SELFTEST=1
  shift
fi

run_selftest() {
  local tmp fault expect log
  tmp="$(mktemp -d)"
  log="$tmp/drill.log"
  if ! bash "$ROOT/scripts/release-gate/e4-backup-restore-drill.sh" >"$log" 2>&1; then
    echo "selftest FAILED: baseline drill did not pass" >&2
    cat "$log" >&2
    rm -rf "$tmp"
    exit 1
  fi
  grep -Fq "e4_backup_restore_drill=PASS" "$log" || {
    echo "selftest FAILED: baseline drill did not emit PASS" >&2
    rm -rf "$tmp"
    exit 1
  }
  for pair in \
    "manifest_secret|secret content leaked into manifest" \
    "restored_config_drift|config drift leaked into restore" \
    "restored_object_drift|post-backup object leaked into restore"; do
    fault="${pair%%|*}"
    expect="${pair#*|}"
    if E4_DRILL_FAULT="$fault" bash "$ROOT/scripts/release-gate/e4-backup-restore-drill.sh" >"$log" 2>&1; then
      echo "selftest FAILED: fault $fault was not rejected" >&2
      rm -rf "$tmp"
      exit 1
    fi
    if ! grep -Fq "$expect" "$log"; then
      echo "selftest FAILED: fault $fault failed for the wrong reason" >&2
      cat "$log" >&2
      rm -rf "$tmp"
      exit 1
    fi
  done
  rm -rf "$tmp"
  echo "e4-backup-restore-drill selftest: PASS (baseline + 3 refused faults)"
  exit 0
}

if [[ "$SELFTEST" == "1" ]]; then
  run_selftest
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
if command -v cygpath >/dev/null 2>&1; then
  WORK="$(cygpath -m "$WORK")"
fi

PY=python
SOURCE="$WORK/source"
DB="$SOURCE/ragflow-x.db"
mkdir -p "$SOURCE/engine" "$SOURCE/objects/tenant-a/policy" "$SOURCE/config"

# Deterministic non-secret drill fixtures for engine metadata / objects / config.
printf '{"engine":"ragflow","metadata_version":"v1","tenant":"e4-drill"}\n' >"$SOURCE/engine/metadata.json"
printf 'chunk-e4-drill: 员工请假须经主管审批，并保留审批记录。\n' >"$SOURCE/objects/tenant-a/policy/attendance.txt"
printf '{"dataset":"policy-compliance","chunk":"chunk-e4-drill"}\n' >"$SOURCE/objects/tenant-a/policy/index.json"
printf 'listen: 127.0.0.1:9191\ndatabase:\n  driver: sqlite\n' >"$SOURCE/config/config.yaml"
printf 'DRILL_ONLY_TOKEN=local-drill-not-a-real-secret\n' >"$SOURCE/config/secret.env"

BIN="$WORK/demo-tenant.exe"
GOGC=30 go build -p 1 -o "$BIN" ./cmd/demo-tenant

# 1. Clean demo tenant.
"$BIN" \
  -dsn "$DB" -mock-engine \
  -tenant "E4 backup drill tenant" -project "E4 backup drill project" \
  -username "e4-drill-admin" -email "e4-drill-admin@example.local" \
  >"$WORK/demo-first.out" 2>"$WORK/demo-first.err"
grep -Fq "demo_tenant_ready=true" "$WORK/demo-first.out"
grep -Fq "created_tenant=true" "$WORK/demo-first.out"
grep -Fq "confirmed_origins=0" "$WORK/demo-first.out"

# 2. Seed citation + E2 case + E3 judge rows.
"$PY" backup-restore/drill_fixture.py seed "$DB"

# 3. Backup all four domains.
"$PY" backup-restore/rgx_backup.py backup \
  --output "$WORK/backups" --label e4-drill \
  --sqlite "$DB" \
  --engine-dir "$SOURCE/engine" \
  --objects-dir "$SOURCE/objects" \
  --config-dir "$SOURCE/config" \
  >"$WORK/backup.out" 2>"$WORK/backup.err"
cat "$WORK/backup.out"
BACKUP_DIR="$(sed -n 's/^backup_dir=//p' "$WORK/backup.out" | sed -n '1p')"
if [[ -z "$BACKUP_DIR" || ! -f "$BACKUP_DIR/manifest.json" ]]; then
  echo "ASSERTION FAILED: backup did not produce manifest.json" >&2
  cat "$WORK/backup.err" >&2
  exit 1
fi
BACKUP_DURATION="$(sed -n 's/^backup_duration_seconds=//p' "$WORK/backup.out" | sed -n '1p')"
RPO_SECONDS="$(sed -n 's/^rpo_seconds_at_backup=//p' "$WORK/backup.out" | sed -n '1p')"
SCHEMA_VERSION="$(sed -n 's/^schema_version=//p' "$WORK/backup.out" | sed -n '1p')"
grep -Fq "audit_chain_valid=true" "$WORK/backup.out"
if [[ "${E4_DRILL_FAULT:-}" == "manifest_secret" ]]; then
  printf 'secret=local-drill-not-a-real-secret\n' >>"$BACKUP_DIR/manifest.json"
fi
if grep -Fq "local-drill-not-a-real-secret" "$BACKUP_DIR/manifest.json"; then
  echo "ASSERTION FAILED: secret content leaked into manifest" >&2
  exit 1
fi
if [[ -z "$RPO_SECONDS" ]]; then
  echo "ASSERTION FAILED: backup did not emit measured rpo_seconds_at_backup" >&2
  exit 1
fi

# 4. Verify backup.
"$PY" backup-restore/rgx_backup.py verify --backup "$BACKUP_DIR" >"$WORK/verify.out" 2>"$WORK/verify.err"
cat "$WORK/verify.out"
grep -Fq "verify=PASS" "$WORK/verify.out"
CRITICAL_TABLES="$(sed -n 's/^critical_tables=//p' "$WORK/verify.out" | sed -n '1p')"

# 5. Mutate source database and files after backup.
"$PY" backup-restore/drill_fixture.py mutate "$DB"
"$PY" backup-restore/drill_fixture.py check "$DB" mutated
printf 'POST_BACKUP_DRIFT\n' >>"$SOURCE/engine/metadata.json"
printf 'drift-file-after-backup\n' >"$SOURCE/objects/tenant-a/policy/drift.txt"
printf 'DRIFT_AFTER_BACKUP=1\n' >>"$SOURCE/config/secret.env"

# 6. Restore into isolated target.
RESTORED="$WORK/restored"
"$PY" backup-restore/rgx_backup.py restore \
  --backup "$BACKUP_DIR" --target "$RESTORED" \
  --sqlite "$RESTORED/ragflow-x.sqlite3" \
  --engine-dir "$RESTORED/engine" \
  --objects-dir "$RESTORED/objects" \
  --config-dir "$RESTORED/config" \
  >"$WORK/restore.out" 2>"$WORK/restore.err"
cat "$WORK/restore.out"
grep -Fq "restore=PASS" "$WORK/restore.out"
grep -Fq "db_live_verified=true" "$WORK/restore.out"
grep -Fq "audit_chain_valid=true" "$WORK/restore.out"
RTO_SECONDS="$(sed -n 's/^rto_seconds=//p' "$WORK/restore.out" | sed -n '1p')"
RESTORE_DURATION="$(sed -n 's/^restore_duration_seconds=//p' "$WORK/restore.out" | sed -n '1p')"
if [[ -z "$RTO_SECONDS" ]]; then
  echo "ASSERTION FAILED: restore did not emit measured rto_seconds" >&2
  exit 1
fi

# Restored files must match pre-backup content and have no post-backup drift.
if [[ "${E4_DRILL_FAULT:-}" == "restored_config_drift" ]]; then
  printf 'DRIFT_AFTER_BACKUP=1\n' >>"$RESTORED/config/secret.env"
fi
if [[ "${E4_DRILL_FAULT:-}" == "restored_object_drift" ]]; then
  printf 'drift-file-after-backup\n' >"$RESTORED/objects/tenant-a/policy/drift.txt"
fi
grep -Fq '"metadata_version":"v1"' "$RESTORED/engine/metadata.json"
if grep -Fq "POST_BACKUP_DRIFT" "$RESTORED/engine/metadata.json"; then
  echo "ASSERTION FAILED: engine metadata drift leaked into restore" >&2
  exit 1
fi
if [[ -e "$RESTORED/objects/tenant-a/policy/drift.txt" ]]; then
  echo "ASSERTION FAILED: post-backup object leaked into restore" >&2
  exit 1
fi
grep -Fq "员工请假须经主管审批" "$RESTORED/objects/tenant-a/policy/attendance.txt"
if grep -Fq "DRIFT_AFTER_BACKUP" "$RESTORED/config/secret.env"; then
  echo "ASSERTION FAILED: config drift leaked into restore" >&2
  exit 1
fi
grep -Fq "DRILL_ONLY_TOKEN=local-drill-not-a-real-secret" "$RESTORED/config/secret.env"

# DB fixture: citation/E2/E3 rows restored, post-backup mutations absent.
"$PY" backup-restore/drill_fixture.py check "$RESTORED/ragflow-x.sqlite3" restored | tee "$WORK/fixture-restored.out"
grep -Fq "e3_phase2_tables_ok=true" "$WORK/fixture-restored.out"

# 7. App-level replay on a copy of the restored DB (keeps restored evidence intact).
cp "$RESTORED/ragflow-x.sqlite3" "$WORK/restored-replay.db"
"$BIN" \
  -dsn "$WORK/restored-replay.db" -mock-engine \
  -tenant "E4 backup drill tenant" -project "E4 backup drill project" \
  -username "e4-drill-admin" -email "e4-drill-admin@example.local" \
  >"$WORK/demo-replay.out" 2>"$WORK/demo-replay.err"
grep -Fq "demo_tenant_ready=true" "$WORK/demo-replay.out"
grep -Fq "created_tenant=false" "$WORK/demo-replay.out"
grep -Fq "created_user=false" "$WORK/demo-replay.out"
grep -Fq "created_project=false" "$WORK/demo-replay.out"
grep -Fq "replayed=true" "$WORK/demo-replay.out"
grep -Fq "confirmed_origins=0" "$WORK/demo-replay.out"
if [[ "$(grep -c '^pack=' "$WORK/demo-replay.out")" -ne 2 ]]; then
  echo "ASSERTION FAILED: restored DB replay emitted unexpected pack count" >&2
  cat "$WORK/demo-replay.out" >&2
  exit 1
fi

# 8. Failure paths: overwrite refusal and tampered artifact detection.
if "$PY" backup-restore/rgx_backup.py restore --backup "$BACKUP_DIR" --target "$RESTORED" \
  --sqlite "$RESTORED/ragflow-x.sqlite3" >"$WORK/overwrite.out" 2>&1; then
  echo "ASSERTION FAILED: restore overwrote an existing target without --force" >&2
  exit 1
fi
grep -Fq "already exists" "$WORK/overwrite.out"

cp -r "$BACKUP_DIR" "$WORK/tampered-backup"
printf 'tamper' >>"$WORK/tampered-backup/database/ragflow-x.sqlite3"
if "$PY" backup-restore/rgx_backup.py verify --backup "$WORK/tampered-backup" >"$WORK/tamper.out" 2>&1; then
  echo "ASSERTION FAILED: tampered backup verified successfully" >&2
  exit 1
fi
grep -Eq "size mismatch|sha256 mismatch" "$WORK/tamper.out"

cat <<EOF
e4_backup_restore_drill=PASS
schema_version=$SCHEMA_VERSION
critical_tables=$CRITICAL_TABLES
backup_duration_seconds=$BACKUP_DURATION
rpo_seconds_at_backup=$RPO_SECONDS
restore_duration_seconds=$RESTORE_DURATION
rto_seconds=$RTO_SECONDS
audit_chain_valid=true
all_four_domains_restored=true
post_backup_mutation_absent=true
restored_app_replay=true
tamper_detection=true
overwrite_refusal=true
drill_scope=local_sqlite_mock_engine_not_production_promise
EOF
echo "E4-T4 local backup/restore drill: PASS"

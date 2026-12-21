# Backup, Restore, Upgrade and Rollback SOP

> Applies to: RAGFlow-X v0.7.7 (schema migration v222 and later) | Updated: 2026-12-21

## Scope

This SOP covers operations with the standalone backup tool `backup-restore/rgx_backup.py`
for private RAGFlow-X deployments. It protects four domains:

1. ragflow-x database (PostgreSQL in production; SQLite for local and drill environments);
2. RAGFlow engine metadata (engine metadata directory or engine database);
3. object storage / uploaded files (object storage directory or mount);
4. configuration and secrets (config directory; secret files are hashed for validation and
   never embedded in the manifest).

The tool uses only the Python standard library. PostgreSQL and engine-database export/restore
invoke the target environment's `pg_dump`/`pg_restore`/`psql` (or `mysqldump`/`mysql`).
Confirm those clients are installed before a production drill.

**RPO/RTO rule**: do not promise RPO/RTO values to a customer before measuring them in that
customer's target environment. `rpo_seconds_at_backup` (backup completion time minus the
database's latest commit time) and `rto_seconds` (measured restore time) are drill readings and
must be recorded for that environment. Local SQLite drill readings cannot substitute for
production measurements.

## 1. Backup

### Run backup

```bash
python backup-restore/rgx_backup.py backup \
  --output /backup/ragflow-x \
  --label prod \
  --db-url "$RGX_DATABASE_URL" \
  --engine-dir /data/ragflow/engine \
  --objects-dir /data/ragflow/objects \
  --config-dir /etc/ragflow-x
```

- For SQLite drills use `--sqlite /path/to/ragflow-x.db` instead of `--db-url`.
- For engine metadata stored in a database use `--engine-db-url "$ENGINE_DB_URL"` instead of
  `--engine-dir` (both may be provided).
- The backup is staged in a temporary directory and atomically renamed to
  `<label>-<UTC timestamp>`; repeated runs in the same second get a numeric suffix.
- The backup fails loudly and produces no success-looking archive when a critical table is
  missing, database integrity/foreign-key checks fail, the dump is empty, or the audit chain is
  invalid.

### Verify the manifest

```bash
python backup-restore/rgx_backup.py verify --backup /backup/ragflow-x/prod-<timestamp>
```

Verification covers:

- `manifest.sha256` against `manifest.json`;
- size and SHA-256 of every artifact;
- per-file hashes of directory artifacts;
- row counts of ragflow-x critical governance/lifecycle/quality tables;
- audit-chain validity;
- citation and retrieval digest invariants;
- absence of configuration secret contents in `manifest.json`.

Require `verify=PASS` before restoring. Any failure means the backup is treated as damaged:
re-run the backup and investigate.

### Retention

```bash
# list what would be pruned
python backup-restore/rgx_backup.py prune --directory /backup/ragflow-x --retention-days 180

# apply after confirming an off-site copy exists
python backup-restore/rgx_backup.py prune --directory /backup/ragflow-x --retention-days 180 --apply
```

Minimum retention is 180 days for production and 30 days for staging. Confirm the off-site or
object-storage copy exists before deleting expired backups.

## 2. Restore

### Restore into an isolated target (default)

```bash
python backup-restore/rgx_backup.py restore \
  --backup /backup/ragflow-x/prod-<timestamp> \
  --target /restore/ragflow-x-prod-<timestamp> \
  --sqlite /restore/ragflow-x-prod-<timestamp>/ragflow-x.sqlite3 \
  --engine-dir /restore/ragflow-x-prod-<timestamp>/engine \
  --objects-dir /restore/ragflow-x-prod-<timestamp>/objects \
  --config-dir /restore/ragflow-x-prod-<timestamp>/config
```

- The archive is verified first. Restore refuses to overwrite an existing target unless
  `--force` is passed explicitly.
- PostgreSQL restore example: pass `--db-url` pointing at an isolated target port/database
  (or restore the dump to an isolated instance and switch configuration to it). Existing target
  data also requires explicit `--force`.
- Engine metadata can be restored with `--engine-db-url`, or extracted via
  `--engine-dump-file` and restored by the database administrator on an isolated instance.
- Restore writes `restore-report.json` with `rto_seconds`, `db_live_verified`, and per-component
  results.

### Post-restore validation

A restore is not complete until these checks pass and are recorded:

1. `verify --backup <backup directory>` still reports `PASS`;
2. the restored database matches critical table counts, audit chain, and citation/retrieval digest
   invariants (the restore command verifies these; `db_live_verified=true`);
3. replay `cmd/demo-tenant` on the restored database: tenant/user/project report `replayed=true`
   (or `created_*=false`), both scenario packs report `replayed=true`, and
   `confirmed_origins=0`;
4. exercise at least one retrieval/citation/audit path through the application (the drill
   script `scripts/release-gate/e4-backup-restore-drill.sh` automates this locally);
5. verify object files match pre-backup hashes and that secrets are readable by the service
   without any post-backup drift files.
6. confirm the deployment-injected secrets (such as `RGX_MASTER_KEY`, `RGX_JWT_SECRET`, and
   Redis credentials) remain available from the deployment manifest or secret manager: these
   environment variables are not part of the four-domain archive, and without them the service
   cannot decrypt `runtime.secrets.json` (verify before restoring a container deployment).

### Cutover and fallback

- Keep a complete backup of current production data/config before stopping writes;
- after switching database/object directories/config, run health, login, retrieval, citation and
  audit-chain checks from the operations Runbook;
- if cutover fails, stop the service and switch back to the pre-cutover backup and config; do not
  keep writing to the failed target.

## 3. Upgrade and rollback

### Pre-upgrade checks

1. Run `GET /api/v1/readyz` and confirm health;
2. take a complete backup and require `verify=PASS`;
3. record the current application version, migration version from `LatestMigrationVersion()`,
   engine version, and config version;
4. confirm the target version and migration number stated at the top of the Chinese/English
   runbooks match;
5. run `bash scripts/release-gate/e4-migration-compat.sh` locally (SQLite) or `cmd/migration-drill`
   on the target environment to confirm old data upgrades only through additive changes, old rows
   are preserved, and repeated migration is idempotent.

### Reversibility per migration

All migrations in this phase are additive and have no down migration; `db.MigrateTo` to a target
below an applied version is a no-op. **Rollback is snapshot restore, not downgrade SQL.**

| Migration | Content | Reversibility | Rollback |
|---|---|---|---|
| v219 `knowledge_governance` | governance defaults, asset governance origin, etc. | additive tables/columns, no down | restore pre-upgrade backup/snapshot |
| v220 `knowledge_lifecycle` | dependencies, change cases, impact items, retrieval controls | additive tables/constraints, no down | restore pre-upgrade backup/snapshot |
| v221 `knowledge_quality` | answer binding columns, judge protocols/calibrations, change validation columns | additive tables/columns, no down | restore pre-upgrade backup/snapshot |
| v222 `quality_ops_phase2` | periodic sampling batches/items, answer-judge runs, weekly quality reports | additive tables/indexes, no down | restore pre-upgrade backup/snapshot |

Re-run the compatibility drill before every upgrade; every new migration must be annotated in
this table with its reversibility and rollback method.

### Post-upgrade checks

- Migration completes without errors and the service passes `readyz`;
- run the full acceptance scripts and documentation tests;
- run the golden path on the clean demo tenant: old data is queryable/citable and the audit chain
  reports `valid=true`;
- confirm E2/E3 tables are included in the backup list and restore reconciliation.

### Rollback decision

- **Application rollback** is allowed only when the new release has not written data structures
  unknown to the old version. Otherwise do not roll back only the image/binary; restore the
  snapshot.
- **Incompatible rollback**: stop the service → preserve a failure-scene backup → restore the
  pre-upgrade four-domain snapshot (database, engine metadata, objects, config/secrets) → start
  the old version → verify old data is usable, the audit chain is valid, and the clean demo tenant
  loop is replayable.
- **Target-below-applied migration**: `MigrateTo` never lowers the schema version; use snapshot
  restore.
- **Forbidden**: hand-dropping columns/tables, rolling back only the image without rolling back the
  database, upgrading before a backup is proven restorable.

## 4. Drill record requirements

Every drill record must include: date, environment (host/version/migration version/engine
version), operator, backup directory and duration, `schema_version`, `critical_tables`,
`rpo_seconds_at_backup`, `restore_duration_seconds`, `rto_seconds`, `db_live_verified`, audit-chain
result, post-restore application validation, failure-path results (tamper detection, overwrite
refusal), and known limits. Archive the record under `doc/develop/436-*` or a later record number;
historical leftover readings cannot substitute.

Local SQLite drill (2026-12-20, migration v221) measured: `schema_version=221`,
`critical_tables=23`, `backup_duration_seconds=0.078`, `rpo_seconds_at_backup=0.294`,
`restore_duration_seconds=0.062`, `rto_seconds=0.062`; four-domain restore, post-backup drift
absence, application replay, tamper detection, and overwrite refusal all passed. These readings
cover only the local SQLite + mock-engine drill and are not a production commitment.

## Acceptance

- `backup` fails fast on missing critical tables, integrity/FK errors, broken audit chain, or an
  empty dump;
- `verify` detects artifact or manifest tampering, and the manifest contains no plaintext secrets;
- `restore` is isolated by default and refuses to overwrite existing targets; all four domains
  match the backup after restore;
- restored audit chain, critical table counts, citation/retrieval digests, and clean-demo-tenant
  replay pass;
- upgrade drill proves additive idempotent migration, and rollback restores old data via snapshot;
- target-environment measured RPO/RTO is recorded before any external commitment.

// Command migration-drill performs the E4-T5 cross-version migration drill on a
// throwaway SQLite database: migrate to the pre-E2 baseline, seed legacy data,
// step through E2/E3 migrations, prove additive-only schema evolution and data
// preservation, and prove rollback is snapshot restore (MigrateTo never
// downgrades).
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
)

const (
	legacyTenantID   = "11111111111111111111111111111111"
	legacyDatasetID  = "22222222222222222222222222222222"
	legacyCaseID     = "33333333333333333333333333333333"
	legacyDatasetNam = "migration-drill-legacy-dataset"
)

type columnInfo struct {
	Name string
	Type string
}

func main() {
	dsn := flag.String("dsn", "", "path to a fresh SQLite database file")
	from := flag.Int64("from", 219, "baseline migration version")
	to := flag.Int64("to", db.LatestMigrationVersion(), "target migration version (default latest)")
	flag.Parse()
	if *dsn == "" {
		fatalf("-dsn is required")
	}
	if *to != db.LatestMigrationVersion() {
		fatalf("target %d does not match LatestMigrationVersion() %d; drill must land on the current head", *to, db.LatestMigrationVersion())
	}
	if *from >= 220 {
		fatalf("-from must be <= 219 to cover early E2/E3 migrations")
	}
	if fi, err := os.Stat(*dsn); err == nil && fi.Size() > 0 {
		fatalf("refusing to run on existing non-empty database %s", *dsn)
	}
	if dir := filepath.Dir(*dsn); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fatalf("create database directory: %v", err)
		}
	}

	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: *dsn})
	if err != nil {
		fatalf("open sqlite: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		fatalf("sql handle: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()

	if err := db.MigrateTo(gdb, *from); err != nil {
		fatalf("migrate to %d: %v", *from, err)
	}
	assertMaxVersion(sqlDB, *from)

	baseline, err := captureSchema(sqlDB)
	if err != nil {
		fatalf("capture baseline schema: %v", err)
	}
	if err := seedLegacyRows(sqlDB); err != nil {
		fatalf("seed legacy rows at %d: %v", *from, err)
	}
	assertLegacyRows(sqlDB)

	if err := db.MigrateTo(gdb, 220); err != nil {
		fatalf("migrate to 220: %v", err)
	}
	assertMaxVersion(sqlDB, 220)
	if err := assertAdditive(sqlDB, baseline); err != nil {
		fatalf("schema not additive at 220: %v", err)
	}
	if err := checkTables(sqlDB, []string{
		"rgx_asset_dependency", "rgx_knowledge_change_case", "rgx_change_impact_item", "rgx_retrieval_control",
	}); err != nil {
		fatalf("E2 tables missing at 220: %v", err)
	}
	assertLegacyRows(sqlDB)
	if err := seedE2Case(sqlDB); err != nil {
		fatalf("seed E2 change case at 220: %v", err)
	}
	assertE2Case(sqlDB)

	if err := db.MigrateTo(gdb, *to); err != nil {
		fatalf("migrate to %d: %v", *to, err)
	}
	assertMaxVersion(sqlDB, *to)
	if err := assertAdditive(sqlDB, baseline); err != nil {
		fatalf("schema not additive at %d: %v", *to, err)
	}
	if err := checkTables(sqlDB, []string{
		"rgx_answer_judge_protocol", "rgx_answer_judge_calibration", "rgx_tenant_eval_judge_policy",
	}); err != nil {
		fatalf("E3 tables missing at %d: %v", *to, err)
	}
	if err := checkColumns(sqlDB, map[string][]string{
		"rgx_answer_snapshot": {
			"knowledge_version", "assistant_release_id", "retrieval_config_version",
			"knowledge_binding_json", "binding_status",
		},
		"rgx_eval_case": {
			"source_answer_snapshot_id", "knowledge_version", "assistant_release_id",
			"retrieval_config_version", "binding_status", "redaction_summary_json",
			"confirmed_by", "confirmed_at",
		},
		"rgx_knowledge_change_case": {"validation_eval_set_id", "validation_wait_reason"},
	}); err != nil {
		fatalf("E3 additive columns missing at %d: %v", *to, err)
	}
	if err := checkIndexes(sqlDB, []string{
		"idx_rgx_eval_case_source_snapshot", "idx_rgx_eval_case_source_event", "idx_rgx_ajp_tenant_version",
	}); err != nil {
		fatalf("E3 indexes missing at %d: %v", *to, err)
	}
	if err := checkTables(sqlDB, []string{
		"rgx_quality_sample_batch", "rgx_quality_sample_item", "rgx_weekly_quality_report", "rgx_answer_judge_run",
	}); err != nil {
		fatalf("E3 phase-two tables missing at %d: %v", *to, err)
	}
	if err := checkIndexes(sqlDB, []string{
		"uk_rgx_qsb_tenant_period", "uk_rgx_qsi_tenant_request", "uk_rgx_qwr_tenant_week", "uk_rgx_ajr_run_protocol_cal",
	}); err != nil {
		fatalf("E3 phase-two unique indexes missing at %d: %v", *to, err)
	}
	assertLegacyRows(sqlDB)
	assertE2Case(sqlDB)

	// Re-running Migrate must be idempotent and add no schema version rows.
	beforeVersions, err := countSchemaVersions(sqlDB)
	if err != nil {
		fatalf("count versions: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		fatalf("idempotent rerun of Migrate: %v", err)
	}
	afterVersions, err := countSchemaVersions(sqlDB)
	if err != nil {
		fatalf("count versions after rerun: %v", err)
	}
	if beforeVersions != afterVersions {
		fatalf("idempotent rerun changed schema version rows: %d -> %d", beforeVersions, afterVersions)
	}

	// MigrateTo below head must be a no-op (no down migrations exist).
	if err := db.MigrateTo(gdb, 220); err != nil {
		fatalf("lower target must be a no-op, got: %v", err)
	}
	assertMaxVersion(sqlDB, *to)
	assertLegacyRows(sqlDB)
	assertE2Case(sqlDB)

	fmt.Println("migration_drill=PASS")
	fmt.Printf("from=%d via=220 to=%d\n", *from, *to)
	fmt.Printf("latest_migration_version=%d\n", db.LatestMigrationVersion())
	fmt.Printf("baseline_tables=%d\n", len(baseline))
	fmt.Println("additive_only=true")
	fmt.Println("e2_tables_present=true")
	fmt.Println("e3_tables_present=true")
	fmt.Println("e3_columns_present=true")
	fmt.Println("e3_phase2_tables_present=true")
	fmt.Println("e2_row_preserved=true")
	fmt.Println("idempotent_rerun=true")
	fmt.Println("migrate_to_lower_noop=true")
	fmt.Println("rollback_mode=backup_restore")
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "migration_drill=FAIL: "+format+"\n", args...)
	os.Exit(1)
}

func assertMaxVersion(sqlDB *sql.DB, want int64) {
	var got int64
	if err := sqlDB.QueryRow("SELECT MAX(version) FROM rgx_schema_version").Scan(&got); err != nil {
		fatalf("read max schema version: %v", err)
	}
	if got != want {
		fatalf("max schema version = %d, want %d", got, want)
	}
}

func countSchemaVersions(sqlDB *sql.DB) (int, error) {
	var n int
	err := sqlDB.QueryRow("SELECT COUNT(*) FROM rgx_schema_version").Scan(&n)
	return n, err
}

func captureSchema(sqlDB *sql.DB) (map[string]map[string]string, error) {
	tables, err := listTables(sqlDB)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]string, len(tables))
	for _, table := range tables {
		cols, err := tableColumns(sqlDB, table)
		if err != nil {
			return nil, err
		}
		m := make(map[string]string, len(cols))
		for _, c := range cols {
			m[strings.ToLower(c.Name)] = strings.ToLower(c.Type)
		}
		out[table] = m
	}
	return out, nil
}

func assertAdditive(sqlDB *sql.DB, baseline map[string]map[string]string) error {
	tables, err := listTables(sqlDB)
	if err != nil {
		return err
	}
	existing := make(map[string]bool, len(tables))
	for _, t := range tables {
		existing[t] = true
	}
	for table, wantCols := range baseline {
		if !existing[table] {
			return fmt.Errorf("baseline table %s disappeared", table)
		}
		cols, err := tableColumns(sqlDB, table)
		if err != nil {
			return err
		}
		got := make(map[string]string, len(cols))
		for _, c := range cols {
			got[strings.ToLower(c.Name)] = strings.ToLower(c.Type)
		}
		for name, typ := range wantCols {
			gotType, ok := got[name]
			if !ok {
				return fmt.Errorf("baseline column %s.%s disappeared", table, name)
			}
			if gotType != typ {
				return fmt.Errorf("baseline column %s.%s type changed: %q -> %q", table, name, typ, gotType)
			}
		}
	}
	return nil
}

func listTables(sqlDB *sql.DB) ([]string, error) {
	rows, err := sqlDB.Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func tableColumns(sqlDB *sql.DB, table string) ([]columnInfo, error) {
	rows, err := sqlDB.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []columnInfo
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		out = append(out, columnInfo{Name: name, Type: typ})
	}
	return out, rows.Err()
}

func checkTables(sqlDB *sql.DB, want []string) error {
	tables, err := listTables(sqlDB)
	if err != nil {
		return err
	}
	existing := make(map[string]bool, len(tables))
	for _, t := range tables {
		existing[t] = true
	}
	for _, table := range want {
		if !existing[table] {
			return fmt.Errorf("table %s not found", table)
		}
	}
	return nil
}

func checkColumns(sqlDB *sql.DB, want map[string][]string) error {
	tables := make([]string, 0, len(want))
	for table := range want {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	for _, table := range tables {
		cols, err := tableColumns(sqlDB, table)
		if err != nil {
			return err
		}
		got := make(map[string]bool, len(cols))
		for _, c := range cols {
			got[strings.ToLower(c.Name)] = true
		}
		for _, name := range want[table] {
			if !got[strings.ToLower(name)] {
				return fmt.Errorf("column %s.%s not found", table, name)
			}
		}
	}
	return nil
}

func checkIndexes(sqlDB *sql.DB, want []string) error {
	rows, err := sqlDB.Query("SELECT name FROM sqlite_master WHERE type='index' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	got := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		got[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range want {
		if !got[name] {
			return fmt.Errorf("index %s not found", name)
		}
	}
	return nil
}

func seedLegacyRows(sqlDB *sql.DB) error {
	tenantCols, err := tableColumns(sqlDB, "rgx_tenant")
	if err != nil {
		return err
	}
	if len(tenantCols) == 0 {
		return fmt.Errorf("rgx_tenant missing")
	}
	if _, err := sqlDB.Exec(
		`INSERT INTO rgx_tenant (id, name, type, status, created_at, updated_at, auto_route_mode, self_memory_template_version, compilation_token_budget)
		 VALUES (?, ?, 'workspace', 'active', '2026-12-01 08:00:00', '2026-12-01 08:00:00', 'recommend_only', 0, 0)`,
		legacyTenantID, "migration-drill-legacy-tenant",
	); err != nil {
		return fmt.Errorf("seed tenant: %w", err)
	}
	if _, err := sqlDB.Exec(
		`INSERT INTO rgx_dataset_link (id, tenant_id, ragflow_dataset_id, name, document_count, created_at, updated_at, review_status, quality_score, pushdown_enabled, compilation_token_budget, validity_mode, governance_version)
		 VALUES (?, ?, 'legacy-ragflow-dataset', ?, 3, '2026-12-01 08:00:00', '2026-12-01 08:00:00', 'none', 0, 0, 0, 'unset', 0)`,
		legacyDatasetID, legacyTenantID, legacyDatasetNam,
	); err != nil {
		return fmt.Errorf("seed dataset_link: %w", err)
	}
	return nil
}

func assertLegacyRows(sqlDB *sql.DB) {
	var tenantName, datasetName string
	if err := sqlDB.QueryRow("SELECT name FROM rgx_tenant WHERE id = ?", legacyTenantID).Scan(&tenantName); err != nil {
		fatalf("legacy tenant row missing: %v", err)
	}
	if tenantName != "migration-drill-legacy-tenant" {
		fatalf("legacy tenant name changed: %q", tenantName)
	}
	if err := sqlDB.QueryRow("SELECT name FROM rgx_dataset_link WHERE id = ? AND tenant_id = ?", legacyDatasetID, legacyTenantID).Scan(&datasetName); err != nil {
		fatalf("legacy dataset row missing: %v", err)
	}
	if datasetName != legacyDatasetNam {
		fatalf("legacy dataset name changed: %q", datasetName)
	}
}

func seedE2Case(sqlDB *sql.DB) error {
	_, err := sqlDB.Exec(
		`INSERT INTO rgx_knowledge_change_case
		 (id, tenant_id, project_id, asset_type, asset_id, change_type, state, open_marker, impact_level, impact_index_status,
		  impact_index_reasons_json, analysis_seq, source_event_id, source_revision_id, target_version_id, target_version_label,
		  validation_run_id, validation_decision, validation_coverage, approval_id, publish_attempt_id, retirement_request_id,
		  last_error, attempt_count, idempotency_key, row_version, created_by, updated_by, created_at, updated_at)
		 VALUES (?, ?, '', 'dataset', ?, 'update', 'detected', 'open', 'unknown', 'not_built', '[]', 1, '', '', '', '', '', '', '', '', '', '', '', 0, ?, 1, 'drill', 'drill', '2026-12-20T08:00:00Z', '2026-12-20T08:00:00Z')`,
		legacyCaseID, legacyTenantID, legacyDatasetID, "migration-drill-case-key",
	)
	if err != nil {
		return err
	}
	return nil
}

func assertE2Case(sqlDB *sql.DB) {
	var state string
	if err := sqlDB.QueryRow("SELECT state FROM rgx_knowledge_change_case WHERE id = ? AND tenant_id = ?", legacyCaseID, legacyTenantID).Scan(&state); err != nil {
		fatalf("E2 change case row missing: %v", err)
	}
	if state != "detected" {
		fatalf("E2 change case state changed: %q", state)
	}
}

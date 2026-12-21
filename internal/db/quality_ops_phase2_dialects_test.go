package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// The v222 quality-operations phase-two migration must produce the same schema,
// unique keys and built-in permissions on the PostgreSQL and MySQL dialects as
// the SQLite contract in quality_ops_phase2_migration_test.go. PostgreSQL
// replays the full migration history from empty; MySQL starts from the minimal
// baseline used by the E1 dialect contract and applies migration 222 directly.
func TestMigrationV222QualityOpsSchemaPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	assertMigrationV222QualityOpsSchema(t, gdb, "postgres")
	if err := runMigration222(t, gdb); err != nil {
		t.Fatalf("re-apply migration 222 on postgres: %v", err)
	}
}

func TestMigrationV222QualityOpsSchemaMySQL(t *testing.T) {
	gdb := openMySQLKnowledgeGovernanceBaseline(t)
	if err := runMigration222(t, gdb); err != nil {
		t.Fatalf("apply migration 222 on mysql: %v", err)
	}
	assertMigrationV222QualityOpsSchema(t, gdb, "mysql")
	if err := runMigration222(t, gdb); err != nil {
		t.Fatalf("re-apply migration 222 on mysql: %v", err)
	}
}

func runMigration222(t *testing.T, gdb *gorm.DB) error {
	t.Helper()
	m, ok := migrationByName("quality_ops_phase2")
	if !ok || m.Version != 222 {
		t.Fatalf("migration 222 quality_ops_phase2 not registered")
	}
	return m.Migrate(gdb)
}

func assertMigrationV222QualityOpsSchema(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if LatestMigrationVersion() != 222 {
		t.Fatalf("%s latest migration = %d, want 222", dialect, LatestMigrationVersion())
	}
	for _, table := range []any{
		&model.QualitySampleBatch{}, &model.QualitySampleItem{},
		&model.WeeklyQualityReport{}, &model.AnswerJudgeRun{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("%s missing phase-two table %T", dialect, table)
		}
	}
	columns := []struct {
		table  any
		fields []string
	}{
		{&model.QualitySampleBatch{}, []string{"period_start", "period_end", "quota", "sampled_count", "triggered_by"}},
		{&model.QualitySampleItem{}, []string{"tier", "review_status", "attribution", "assigned_to", "eval_case_id", "snapshot_id"}},
		{&model.WeeklyQualityReport{}, []string{"week_start", "version", "content_json", "trigger_source", "generated_at"}},
		{&model.AnswerJudgeRun{}, []string{
			"judge_method", "model_route", "model_version", "prompt_version", "prompt_hash",
			"status", "unverifiable", "accuracy", "degraded", "results_json",
		}},
	}
	for _, spec := range columns {
		for _, column := range spec.fields {
			if !gdb.Migrator().HasColumn(spec.table, column) {
				t.Fatalf("%s %T missing column %s", dialect, spec.table, column)
			}
		}
	}

	indexes := []struct {
		name    string
		columns int
	}{
		{"uk_rgx_qsb_tenant_period", 2},
		{"uk_rgx_qsi_tenant_request", 2},
		{"uk_rgx_qwr_tenant_week", 2},
		{"uk_rgx_ajr_run_protocol_cal", 4},
	}
	for _, idx := range indexes {
		var n int64
		switch dialect {
		case "postgres":
			if err := gdb.Raw("SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?", idx.name).Scan(&n).Error; err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Fatalf("%s index %s missing (count=%d)", dialect, idx.name, n)
			}
		case "mysql":
			if err := gdb.Raw(`SELECT COUNT(*) FROM information_schema.statistics
				WHERE table_schema = DATABASE() AND index_name = ? AND non_unique = 0`, idx.name).Scan(&n).Error; err != nil {
				t.Fatal(err)
			}
			if int(n) != idx.columns {
				t.Fatalf("%s unique index %s has %d columns, want %d", dialect, idx.name, n, idx.columns)
			}
		}
	}

	now := time.Now().UTC()
	// Batch: one row per tenant and period.
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_batch
		(id, tenant_id, period_start, period_end, quota, sampled_count, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"qsb1", "tenant-v222", "2026-12-14", "2026-12-20", 20, 0, now, now).Error; err != nil {
		t.Fatalf("%s insert sample batch: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_batch
		(id, tenant_id, period_start, period_end, quota, sampled_count, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"qsb2", "tenant-v222", "2026-12-14", "2026-12-20", 20, 0, now, now).Error; err == nil {
		t.Fatalf("%s duplicate tenant+period_start sample batch must be refused", dialect)
	}

	// Item: one row per tenant and request.
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_item
		(id, tenant_id, batch_id, period_start, request_id, event_id, tier, review_status, attribution, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"qsi1", "tenant-v222", "qsb1", "2026-12-14", "req-1", "event-1", model.QualitySampleTierNegative, model.QualitySampleStatusPending, "", now, now).Error; err != nil {
		t.Fatalf("%s insert sample item: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_item
		(id, tenant_id, batch_id, period_start, request_id, event_id, tier, review_status, attribution, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"qsi2", "tenant-v222", "qsb2", "2026-12-14", "req-1", "event-2", model.QualitySampleTierRandom, model.QualitySampleStatusPending, "", now, now).Error; err == nil {
		t.Fatalf("%s duplicate tenant+request_id sample item must be refused", dialect)
	}

	// Weekly report: one row per tenant and week.
	if err := gdb.Exec(`INSERT INTO rgx_weekly_quality_report
		(id, tenant_id, week_start, week_end, version, content_json, generated_by, trigger_source, generated_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"qwr1", "tenant-v222", "2026-12-14", "2026-12-20", 1, "{}", "admin", "manual", now, now).Error; err != nil {
		t.Fatalf("%s insert weekly report: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_weekly_quality_report
		(id, tenant_id, week_start, week_end, version, content_json, generated_by, trigger_source, generated_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"qwr2", "tenant-v222", "2026-12-14", "2026-12-20", 1, "{}", "admin", "manual", now, now).Error; err == nil {
		t.Fatalf("%s duplicate tenant+week_start weekly report must be refused", dialect)
	}

	// Answer judge run: one row per tenant, evaluation run, protocol, calibration.
	if err := gdb.Exec(`INSERT INTO rgx_answer_judge_run
		(id, tenant_id, evaluation_run_id, protocol_id, calibration_id, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"ajr1", "tenant-v222", "er-1", "protocol-1", "calibration-1", model.JudgeRunQueued, now, now).Error; err != nil {
		t.Fatalf("%s insert answer judge run: %v", dialect, err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_answer_judge_run
		(id, tenant_id, evaluation_run_id, protocol_id, calibration_id, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"ajr2", "tenant-v222", "er-1", "protocol-1", "calibration-1", model.JudgeRunQueued, now, now).Error; err == nil {
		t.Fatalf("%s duplicate tenant+evaluation_run+protocol+calibration judge run must be refused", dialect)
	}

	// Migration 222 reconciles the built-in permissions it introduces.
	grants := []struct {
		role     string
		action   string
		resource string
	}{
		{model.RolePlatformAdmin, "read", "knowledge-ops"},
		{model.RolePlatformAdmin, "manage", "knowledge-ops"},
		{model.RoleTenantAdmin, "read", "knowledge-ops"},
		{model.RoleTenantAdmin, "manage", "knowledge-ops"},
		{model.RoleOperator, "read", "knowledge-ops"},
		{model.RoleOperator, "manage", "knowledge-ops"},
		{model.RolePlatformAdmin, "read", "eval-judge"},
		{model.RolePlatformAdmin, "manage", "eval-judge"},
		{model.RoleTenantAdmin, "read", "eval-judge"},
		{model.RoleTenantAdmin, "manage", "eval-judge"},
	}
	for _, grant := range grants {
		var n int64
		if err := gdb.Table("rgx_permission").
			Where("role_id = ? AND action = ? AND resource = ?", grant.role, grant.action, grant.resource).
			Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("%s built-in permission %s:%s for %s count = %d, want 1", dialect, grant.resource, grant.action, grant.role, n)
		}
	}
}

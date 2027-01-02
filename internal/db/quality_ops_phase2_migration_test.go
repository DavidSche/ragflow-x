package db

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV222QualityOpsPhase2Schema(t *testing.T) {
	gdb := openMigratedSQLite(t, "quality-ops-phase2-schema.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	for _, table := range []any{
		&model.QualitySampleBatch{}, &model.QualitySampleItem{},
		&model.WeeklyQualityReport{}, &model.AnswerJudgeRun{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("missing phase-two table %T", table)
		}
	}
	for _, idx := range []string{
		"uk_rgx_qsb_tenant_period", "uk_rgx_qsi_tenant_request",
		"uk_rgx_qwr_tenant_week", "uk_rgx_ajr_run_protocol_cal",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing", idx)
		}
	}
	for _, column := range []string{
		"period_start", "period_end", "quota", "sampled_count", "triggered_by",
	} {
		if !gdb.Migrator().HasColumn(&model.QualitySampleBatch{}, column) {
			t.Fatalf("rgx_quality_sample_batch missing column %s", column)
		}
	}
	for _, column := range []string{
		"tier", "review_status", "attribution", "assigned_to", "eval_case_id", "snapshot_id",
	} {
		if !gdb.Migrator().HasColumn(&model.QualitySampleItem{}, column) {
			t.Fatalf("rgx_quality_sample_item missing column %s", column)
		}
	}
	for _, column := range []string{
		"week_start", "version", "content_json", "trigger_source", "generated_at",
	} {
		if !gdb.Migrator().HasColumn(&model.WeeklyQualityReport{}, column) {
			t.Fatalf("rgx_weekly_quality_report missing column %s", column)
		}
	}
	for _, column := range []string{
		"judge_method", "model_route", "model_version", "prompt_version", "prompt_hash",
		"status", "unverifiable", "accuracy", "degraded", "results_json",
	} {
		if !gdb.Migrator().HasColumn(&model.AnswerJudgeRun{}, column) {
			t.Fatalf("rgx_answer_judge_run missing column %s", column)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_batch
		(id, tenant_id, period_start, period_end, quota, sampled_count, created_at, updated_at)
		VALUES ('b1', 't1', '2026-12-14', '2026-12-20', 20, 0, ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("insert sample batch: %v", err)
	}
	if err := gdb.Exec(`INSERT INTO rgx_quality_sample_batch
		(id, tenant_id, period_start, period_end, quota, sampled_count, created_at, updated_at)
		VALUES ('b2', 't1', '2026-12-14', '2026-12-20', 20, 0, ?, ?)`, now, now).Error; err == nil {
		t.Fatal("duplicate tenant+period_start batch must be refused")
	}
	if _, ok := migrationByName("quality_ops_phase2"); !ok {
		t.Fatal("migration 222 quality_ops_phase2 not registered")
	}
	if m, _ := migrationByName("quality_ops_phase2"); m.Migrate != nil {
		if err := m.Migrate(gdb); err != nil {
			t.Fatalf("migration 222 must be re-runnable: %v", err)
		}
	}
}

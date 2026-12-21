package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyQualityOpsPhase2Migration adds the additive phase-two tables for weekly
// sampling, weekly quality reports and answer-judge runs. No existing table is
// rewritten and no legacy answer snapshot is touched.
func applyQualityOpsPhase2Migration(tx *gorm.DB) error {
	tables := []any{
		&model.QualitySampleBatch{},
		&model.QualitySampleItem{},
		&model.WeeklyQualityReport{},
		&model.AnswerJudgeRun{},
	}
	for _, table := range tables {
		if err := tx.AutoMigrate(table); err != nil {
			return err
		}
	}
	// The table models declare these unique keys, so AutoMigrate normally creates
	// them already. Keep an explicit create for partially migrated databases, but
	// guard it with HasIndex instead of `IF NOT EXISTS`: MySQL 8 does not accept
	// that clause on CREATE INDEX.
	indexes := []struct {
		table any
		name  string
		ddl   string
	}{
		{&model.QualitySampleBatch{}, "uk_rgx_qsb_tenant_period", "CREATE UNIQUE INDEX uk_rgx_qsb_tenant_period ON rgx_quality_sample_batch (tenant_id, period_start)"},
		{&model.QualitySampleItem{}, "uk_rgx_qsi_tenant_request", "CREATE UNIQUE INDEX uk_rgx_qsi_tenant_request ON rgx_quality_sample_item (tenant_id, request_id)"},
		{&model.WeeklyQualityReport{}, "uk_rgx_qwr_tenant_week", "CREATE UNIQUE INDEX uk_rgx_qwr_tenant_week ON rgx_weekly_quality_report (tenant_id, week_start)"},
		{&model.AnswerJudgeRun{}, "uk_rgx_ajr_run_protocol_cal", "CREATE UNIQUE INDEX uk_rgx_ajr_run_protocol_cal ON rgx_answer_judge_run (tenant_id, evaluation_run_id, protocol_id, calibration_id)"},
	}
	for _, index := range indexes {
		if tx.Migrator().HasIndex(index.table, index.name) {
			continue
		}
		if err := tx.Exec(index.ddl).Error; err != nil {
			return err
		}
	}
	return reconcileBuiltinPermissions(tx)
}

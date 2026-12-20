package db

import (
	"strings"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyKnowledgeQualityMigration adds E3's additive columns and judge tables
// (doc/develop/431 §4.2-4.4). It never backfills legacy snapshots or eval
// cases: old rows remain `unbound`, and the product reports that honestly.
func applyKnowledgeQualityMigration(tx *gorm.DB) error {
	for _, table := range []any{
		&model.AnswerSnapshot{},
		&model.EvalCase{},
		&model.KnowledgeChangeCase{},
	} {
		if err := tx.AutoMigrate(table); err != nil {
			return err
		}
	}
	for _, table := range []any{
		&model.AnswerJudgeProtocol{},
		&model.AnswerJudgeCalibration{},
		&model.TenantEvalJudgePolicy{},
	} {
		if tx.Migrator().HasTable(table) {
			continue
		}
		if err := tx.AutoMigrate(table); err != nil {
			return err
		}
	}
	indexes := []struct {
		table string
		name  string
		ddl   string
	}{
		{"rgx_eval_case", "idx_rgx_eval_case_source_snapshot",
			"CREATE INDEX IF NOT EXISTS idx_rgx_eval_case_source_snapshot ON rgx_eval_case (tenant_id, eval_set_id, source_answer_snapshot_id)"},
		{"rgx_eval_case", "idx_rgx_eval_case_source_event",
			"CREATE INDEX IF NOT EXISTS idx_rgx_eval_case_source_event ON rgx_eval_case (tenant_id, eval_set_id, source_id)"},
		{"rgx_answer_judge_protocol", "idx_rgx_ajp_tenant_version",
			"CREATE INDEX IF NOT EXISTS idx_rgx_ajp_tenant_version ON rgx_answer_judge_protocol (tenant_id, protocol_version)"},
	}
	for _, idx := range indexes {
		if err := tx.Exec(idx.ddl).Error; err != nil {
			return err
		}
	}
	if err := reapplyEvaluationScopeConstraints(tx); err != nil {
		return err
	}
	return reconcileBuiltinPermissions(tx)
}

// reapplyEvaluationScopeConstraints widens the pre-existing scope CHECK
// constraints (SQLite triggers / Postgres-MySQL check constraints) so a
// knowledge_change validation run can be stored. It mirrors
// applyEvaluationScopeConstraints but replaces the existing constraint instead
// of only adding one on fresh installs.
func reapplyEvaluationScopeConstraints(tx *gorm.DB) error {
	dialect := tx.Dialector.Name()
	constraints := []struct {
		table      string
		constraint string
	}{
		{"rgx_evaluation_run", "chk_rgx_evaluation_run_scope"},
		{"rgx_evidence_bundle", "chk_rgx_evidence_bundle_scope"},
	}
	switch dialect {
	case "postgres":
		for _, item := range constraints {
			if err := tx.Exec("ALTER TABLE " + item.table + " DROP CONSTRAINT IF EXISTS " + item.constraint).Error; err != nil {
				return err
			}
			if err := tx.Exec("ALTER TABLE " + item.table + " ADD CONSTRAINT " + item.constraint +
				" CHECK " + evaluationScopeCondition("")).Error; err != nil {
				return err
			}
		}
	case "mysql":
		for _, item := range constraints {
			if err := tx.Exec("ALTER TABLE " + item.table + " DROP CHECK " + item.constraint).Error; err != nil {
				return err
			}
			if err := tx.Exec("ALTER TABLE " + item.table + " ADD CONSTRAINT " + item.constraint +
				" CHECK " + evaluationScopeCondition("")).Error; err != nil {
				return err
			}
		}
	case "sqlite":
		for _, item := range constraints {
			triggerPrefix := strings.ReplaceAll(item.table, "rgx_", "trg_")
			condition := evaluationScopeCondition("NEW.")
			for _, suffix := range []string{"insert", "update"} {
				name := triggerPrefix + "_scope_" + suffix
				if err := tx.Exec("DROP TRIGGER IF EXISTS " + name).Error; err != nil {
					return err
				}
				statement := "CREATE TRIGGER " + name + " BEFORE " + strings.ToUpper(suffix) + " ON " + item.table +
					" FOR EACH ROW WHEN NOT " + condition + " BEGIN SELECT RAISE(ABORT, 'invalid evaluation scope attribution'); END"
				if err := tx.Exec(statement).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

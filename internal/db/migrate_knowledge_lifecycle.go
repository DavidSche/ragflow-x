package db

import (
	"strings"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func knowledgeLifecycleChecks() []namedCheck {
	return []namedCheck{
		{"rgx_asset_dependency", "chk_rgx_ad_dependency_type", "dependency_type IN ('application_reference','release_reference','evaluation_reference','report_snapshot','asset_relation')"},
		{"rgx_asset_dependency", "chk_rgx_ad_source", "source_type <> '' AND source_id <> ''"},
		{"rgx_asset_dependency", "chk_rgx_ad_target", "target_type IN ('dataset','logical_document','document_version') AND target_id <> ''"},

		{"rgx_knowledge_change_case", "chk_rgx_kcc_asset_type", "asset_type IN ('dataset','logical_document','document_version')"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_asset_id", "asset_id IS NOT NULL AND asset_id <> ''"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_change_type", "change_type IN ('update','retire','restore','revalidate')"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_state", "state IN ('detected','impact_pending','validation_pending','validation_failed','approval_pending','publish_pending','published','retirement_pending','retired','cancelled')"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_close_reason", "CASE WHEN state IN ('published','retired') THEN close_reason IS NULL OR close_reason = 'completed' WHEN state = 'cancelled' THEN close_reason IN ('approval_rejected','withdrawn','superseded','restored') ELSE close_reason IS NULL END"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_open_marker", "CASE WHEN state IN ('published','retired','cancelled') THEN open_marker IS NULL ELSE open_marker = 'open' END"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_impact_level", "impact_level IN ('low','medium','high','critical','unknown')"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_index_status", "impact_index_status IN ('complete','partial','not_built','failed')"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_analysis_seq", "analysis_seq >= 0"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_row_version", "row_version >= 1"},
		{"rgx_knowledge_change_case", "chk_rgx_kcc_risk_acceptance", "CASE WHEN risk_accepted_by IS NULL THEN risk_accepted_at IS NULL AND risk_acceptance_reason IS NULL ELSE risk_accepted_at IS NOT NULL AND risk_acceptance_reason IS NOT NULL AND trim(risk_acceptance_reason) <> '' END"},

		{"rgx_change_impact_item", "chk_rgx_cii_analysis_seq", "analysis_seq >= 1"},
		{"rgx_change_impact_item", "chk_rgx_cii_dependency_type", "dependency_type IN ('application_reference','release_reference','evaluation_reference','report_snapshot','asset_relation')"},
		{"rgx_change_impact_item", "chk_rgx_cii_impact_status", "impact_status IN ('affected','unaffected','unknown')"},
		{"rgx_change_impact_item", "chk_rgx_cii_required_action", "required_action IN ('revalidate','republish','notify','keep_snapshot','none')"},

		{"rgx_retrieval_control", "chk_rgx_rc_target", "CASE WHEN target_type = 'dataset' THEN scope = 'dataset_wide' WHEN target_type = 'logical_document' THEN scope = 'document_level' AND containing_dataset_id <> '' ELSE FALSE END"},
		{"rgx_retrieval_control", "chk_rgx_rc_state", "state IN ('blocked','released')"},
		{"rgx_retrieval_control", "chk_rgx_rc_cleanup_state", "cleanup_state IN ('pending','disabled_in_engine','verified','failed')"},
		{"rgx_retrieval_control", "chk_rgx_rc_seq", "control_seq >= 1"},
		{"rgx_retrieval_control", "chk_rgx_rc_release", "CASE WHEN state = 'released' THEN released_by IS NOT NULL AND released_by <> '' AND released_at IS NOT NULL ELSE released_by IS NULL AND released_at IS NULL END"},
	}
}

func applyKnowledgeLifecycleMigration(tx *gorm.DB) error {
	for _, table := range []any{
		&model.AssetDependency{},
		&model.KnowledgeChangeCase{},
		&model.ChangeImpactItem{},
		&model.RetrievalControl{},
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
		{"rgx_asset_dependency", "uk_rgx_asset_dependency",
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_asset_dependency ON rgx_asset_dependency (tenant_id, dependency_type, source_type, source_id, source_version, target_type, target_id, target_version)"},
		{"rgx_asset_dependency", "idx_rgx_asset_dependency_target",
			"CREATE INDEX IF NOT EXISTS idx_rgx_asset_dependency_target ON rgx_asset_dependency (tenant_id, target_type, target_id, active)"},
		{"rgx_asset_dependency", "idx_rgx_asset_dependency_source",
			"CREATE INDEX IF NOT EXISTS idx_rgx_asset_dependency_source ON rgx_asset_dependency (tenant_id, source_type, source_id, active)"},
		{"rgx_knowledge_change_case", "uk_rgx_kcc_open",
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_kcc_open ON rgx_knowledge_change_case (tenant_id, asset_type, asset_id, change_type, open_marker)"},
		{"rgx_knowledge_change_case", "uk_rgx_kcc_idempotency",
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_kcc_idempotency ON rgx_knowledge_change_case (tenant_id, created_by, idempotency_marker)"},
		{"rgx_knowledge_change_case", "idx_rgx_kcc_lookup",
			"CREATE INDEX IF NOT EXISTS idx_rgx_kcc_lookup ON rgx_knowledge_change_case (tenant_id, asset_type, asset_id, state)"},
		{"rgx_change_impact_item", "idx_rgx_cii_case",
			"CREATE INDEX IF NOT EXISTS idx_rgx_cii_case ON rgx_change_impact_item (tenant_id, case_id, analysis_seq)"},
		{"rgx_retrieval_control", "uk_rgx_rc_case",
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_rc_case ON rgx_retrieval_control (case_id)"},
		{"rgx_retrieval_control", "uk_rgx_rc_tenant_seq",
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_rc_tenant_seq ON rgx_retrieval_control (tenant_id, control_seq)"},
		{"rgx_retrieval_control", "idx_rgx_rc_target",
			"CREATE INDEX IF NOT EXISTS idx_rgx_rc_target ON rgx_retrieval_control (tenant_id, target_type, target_id, state)"},
		{"rgx_retrieval_control", "idx_rgx_rc_dataset",
			"CREATE INDEX IF NOT EXISTS idx_rgx_rc_dataset ON rgx_retrieval_control (tenant_id, containing_dataset_id, state)"},
	}
	for _, idx := range indexes {
		exists, err := indexExists(tx, idx.table, idx.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		ddl := idx.ddl
		if tx.Dialector.Name() == "mysql" {
			ddl = strings.Replace(ddl, "INDEX IF NOT EXISTS ", "INDEX ", 1)
		}
		if err := tx.Exec(ddl).Error; err != nil {
			return err
		}
	}
	if err := applyKnowledgeLifecycleConstraints(tx); err != nil {
		return err
	}
	return reconcileBuiltinPermissions(tx)
}

func applyKnowledgeLifecycleConstraints(tx *gorm.DB) error {
	checks := knowledgeLifecycleChecks()
	switch tx.Dialector.Name() {
	case "postgres", "mysql":
		for _, c := range checks {
			exists, err := constraintExists(tx, c.table, c.name)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			condition := c.condition
			if tx.Dialector.Name() == "mysql" && strings.HasPrefix(strings.TrimSpace(condition), "CASE") {
				condition = "(" + condition + ") = 1"
			}
			if err := tx.Exec("ALTER TABLE " + c.table + " ADD CONSTRAINT " + c.name + " CHECK (" + condition + ")").Error; err != nil {
				return err
			}
		}
	case "sqlite":
		columns := map[string]bool{
			"dependency_type": true, "source_type": true, "source_id": true,
			"target_type": true, "target_id": true, "source_version": true, "target_version": true,
			"asset_type": true, "asset_id": true, "change_type": true, "state": true,
			"close_reason": true, "open_marker": true, "impact_level": true,
			"impact_index_status": true, "analysis_seq": true, "row_version": true,
			"risk_accepted_by": true, "risk_accepted_at": true, "risk_acceptance_reason": true,
			"impact_status": true, "required_action": true, "scope": true,
			"project_id": true, "owner_id": true,
			"containing_dataset_id": true, "cleanup_state": true, "control_seq": true,
			"released_by": true, "released_at": true,
		}
		triggers := []struct {
			table string
			trg   string
		}{
			{"rgx_asset_dependency", "trg_rgx_asset_dependency_guard"},
			{"rgx_knowledge_change_case", "trg_rgx_knowledge_change_case_guard"},
			{"rgx_change_impact_item", "trg_rgx_change_impact_item_guard"},
			{"rgx_retrieval_control", "trg_rgx_retrieval_control_guard"},
		}
		for _, t := range triggers {
			cond := qualifyLifecycleTriggerCondition(checks, t.table, columns)
			for _, suffix := range []string{"insert", "update"} {
				name := t.trg + "_" + suffix
				stmt := "CREATE TRIGGER IF NOT EXISTS " + name + " BEFORE " + strings.ToUpper(suffix) + " ON " + t.table +
					" FOR EACH ROW WHEN NOT (" + cond + ") BEGIN SELECT RAISE(ABORT, '" + name + "'); END"
				if err := tx.Exec(stmt).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func qualifyLifecycleTriggerCondition(checks []namedCheck, table string, columns map[string]bool) string {
	var parts []string
	for _, c := range checks {
		if c.table != table {
			continue
		}
		parts = append(parts, "("+qualifySQLColumns(c.condition, columns)+")")
	}
	return strings.Join(parts, " AND ")
}

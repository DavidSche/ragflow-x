package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyDataScopeMigration creates the G1 DataScope tables frozen by
// doc/develop/450. It is additive: no existing table or row is rewritten. The
// unique keys make the fact table's 7-column scope key, the audit chain's
// (tenant, seq), one explanation per request and one declaration/relation per
// object enforceable on every dialect. Permission reconciliation is included so
// a fresh or upgraded database gets the data-scope resource grants.
func applyDataScopeMigration(tx *gorm.DB) error {
	tables := []any{
		&model.DataScopeState{},
		&model.DataScopeGrant{},
		&model.DataScopeAuditEvent{},
		&model.DataScopeDecision{},
		&model.DataScopeCapabilityDeclaration{},
		&model.DataScopePassthroughException{},
		&model.DataScopeEmergencyException{},
		&model.DataScopeAssistantRelation{},
		&model.DataScopeTurnEvidence{},
	}
	if err := autoMigrateMissingTables(tx, tables...); err != nil {
		return err
	}
	indexes := []struct {
		table any
		name  string
		ddl   string
	}{
		{&model.DataScopeGrant{}, "uk_rgx_dsgrant_scope_key", "CREATE UNIQUE INDEX uk_rgx_dsgrant_scope_key ON rgx_data_scope_grant (tenant_id, subject_type, subject_id, resource_type, selector_type, selector_id, effect)"},
		{&model.DataScopeAuditEvent{}, "uk_rgx_dsaudit_tenant_seq", "CREATE UNIQUE INDEX uk_rgx_dsaudit_tenant_seq ON rgx_data_scope_audit_event (tenant_id, seq)"},
		{&model.DataScopeDecision{}, "uk_rgx_dsdecision_request", "CREATE UNIQUE INDEX uk_rgx_dsdecision_request ON rgx_data_scope_decision (request_id)"},
		{&model.DataScopeCapabilityDeclaration{}, "uk_rgx_dscap_dataset", "CREATE UNIQUE INDEX uk_rgx_dscap_dataset ON rgx_data_scope_capability_declaration (tenant_id, dataset_id)"},
		{&model.DataScopeAssistantRelation{}, "uk_rgx_dsrelation_assistant", "CREATE UNIQUE INDEX uk_rgx_dsrelation_assistant ON rgx_data_scope_assistant_relation (tenant_id, assistant_id)"},
		{&model.DataScopeTurnEvidence{}, "uk_rgx_dsturn_key", "CREATE UNIQUE INDEX uk_rgx_dsturn_key ON rgx_data_scope_turn_evidence (tenant_id, conversation_id, turn_id)"},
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

// applyDataScopeTurnEvidenceChainMigration extends the frozen v2 turn-evidence
// table with the DS-24/DS-30 source-chain columns. It is additive and
// idempotent so databases already at 223 upgrade in place without rewriting the
// 223 baseline table definition.
func applyDataScopeTurnEvidenceChainMigration(tx *gorm.DB) error {
	if tx.Dialector.Name() == "mysql" {
		// MySQL's GORM AutoMigrate is not idempotent for tables carrying a
		// uniqueIndex (it attempts to drop a generated unique constraint on a
		// second pass), and MySQL DDL cannot run inside the migration
		// transaction. Add only the missing DS-24/DS-30 columns so an existing
		// 223 table upgrades in place; TEXT defaults use expression syntax,
		// which is the only form MySQL 8 accepts for LOB defaults.
		columns := []struct {
			name string
			ddl  string
		}{
			{"assistant_id", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN assistant_id varchar(32) NOT NULL DEFAULT ''"},
			{"target_kind", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN target_kind varchar(16) NOT NULL DEFAULT ''"},
			{"evidence_mode", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN evidence_mode varchar(16) NOT NULL DEFAULT 'passthrough'"},
			{"attribution_completeness", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN attribution_completeness varchar(16) NOT NULL DEFAULT 'unknown'"},
			{"sources_json", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN sources_json text NOT NULL DEFAULT ('[]')"},
			{"acl_summary_json", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN acl_summary_json text NOT NULL DEFAULT ('{}')"},
			{"evidence_digest", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN evidence_digest varchar(64) NOT NULL DEFAULT ''"},
			{"relation_valid_until", "ALTER TABLE rgx_data_scope_turn_evidence ADD COLUMN relation_valid_until datetime(3) NULL"},
		}
		for _, column := range columns {
			if tx.Migrator().HasColumn("rgx_data_scope_turn_evidence", column.name) {
				continue
			}
			if err := tx.Exec(column.ddl).Error; err != nil {
				return err
			}
		}
		return nil
	}
	return tx.AutoMigrate(&model.DataScopeTurnEvidence{})
}

// autoMigrateMissingTables creates each table on first run. On MySQL, GORM's
// AutoMigrate attempts to drop a generated unique constraint when a table has
// a single-column uniqueIndex, so an existing table is left to the explicit
// index and column guards instead of being auto-migrated again.
func autoMigrateMissingTables(tx *gorm.DB, tables ...any) error {
	for _, table := range tables {
		if tx.Dialector.Name() == "mysql" && tx.Migrator().HasTable(table) {
			continue
		}
		if err := tx.AutoMigrate(table); err != nil {
			return err
		}
	}
	return nil
}

// applyAttachmentTicketMigration creates the G2 attachment ticket, consume
// request, result snapshot and orphan compensation tables. It is additive and
// idempotent; migration 223/224 stay frozen.
func applyAttachmentTicketMigration(tx *gorm.DB) error {
	return autoMigrateMissingTables(tx,
		&model.AttachmentTicket{},
		&model.AttachmentConsumeRequest{},
		&model.AttachmentResultSnapshot{},
		&model.AttachmentOrphanCleanup{},
	)
}

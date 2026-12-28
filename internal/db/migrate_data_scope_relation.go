package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyDataScopeRelationVerificationMigration extends the DS-32 assistant
// relation snapshot with an explicit verification status, the last verified
// timestamp and the upstream revision observed when the relation was parsed.
// Existing rows default to relation_status="unverifiable": their hash was
// captured from a shadow copy before DS-32 wired live upstream reads, so they
// must fail closed until the reconciliation worker verifies them against live
// RAGFlow. The migration only adds columns and normalizes blank statuses; it
// never invents a verified relation.
func applyDataScopeRelationVerificationMigration(tx *gorm.DB) error {
	dialect := tx.Dialector.Name()
	if dialect == "mysql" {
		columns := []struct {
			name string
			ddl  string
		}{
			{"relation_status", "ALTER TABLE rgx_data_scope_assistant_relation ADD COLUMN relation_status VARCHAR(16) NOT NULL DEFAULT 'unverifiable'"},
			{"relation_verified_at", "ALTER TABLE rgx_data_scope_assistant_relation ADD COLUMN relation_verified_at DATETIME(3) NULL"},
			{"upstream_revision", "ALTER TABLE rgx_data_scope_assistant_relation ADD COLUMN upstream_revision VARCHAR(128) NOT NULL DEFAULT ''"},
		}
		for _, col := range columns {
			if tx.Migrator().HasColumn(&model.DataScopeAssistantRelation{}, col.name) {
				continue
			}
			if err := tx.Exec(col.ddl).Error; err != nil {
				return err
			}
		}
	} else if err := tx.AutoMigrate(&model.DataScopeAssistantRelation{}); err != nil {
		return err
	}
	return tx.Exec("UPDATE rgx_data_scope_assistant_relation SET relation_status = ? WHERE relation_status IS NULL OR relation_status = ''", model.DataScopeRelationUnverifiable).Error
}

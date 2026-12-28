package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyDataScopeModeMigration adds the DS-27 runtime mode fields to the
// tenant DataScope state row. Legacy rows are normalized to "enforcing", the
// only mode a post-activation tenant with no restricted-mode evidence could
// have been operating in; an empty stored mode must never be read as a third,
// weaker state. Restricted mode itself is only ever entered by the explicit
// audited service transition, so this migration never invents a restricted row.
func applyDataScopeModeMigration(tx *gorm.DB) error {
	if tx.Dialector.Name() == "mysql" {
		columns := []struct {
			name string
			ddl  string
		}{
			{"mode", "ALTER TABLE rgx_data_scope_state ADD COLUMN mode VARCHAR(16) NOT NULL DEFAULT 'enforcing'"},
			{"restricted_reason", "ALTER TABLE rgx_data_scope_state ADD COLUMN restricted_reason VARCHAR(512) NOT NULL DEFAULT ''"},
			{"restricted_at", "ALTER TABLE rgx_data_scope_state ADD COLUMN restricted_at DATETIME(3) NULL"},
		}
		for _, column := range columns {
			if tx.Migrator().HasColumn(&model.DataScopeState{}, column.name) {
				continue
			}
			if err := tx.Exec(column.ddl).Error; err != nil {
				return err
			}
		}
	} else if err := tx.AutoMigrate(&model.DataScopeState{}); err != nil {
		return err
	}
	return tx.Exec("UPDATE rgx_data_scope_state SET mode = ? WHERE mode IS NULL OR mode = ''", model.DataScopeModeEnforcing).Error
}

package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyDataScopePreActivationWindowMigration adds the DS-27 window table that
// binds an unactivated active workspace tenant to an explicitly approved owner
// and finite deadline. It is additive and idempotent: existing tables and rows
// are never modified, and a tenant without a row remains an unapproved
// pre-activation gap.
func applyDataScopePreActivationWindowMigration(tx *gorm.DB) error {
	return tx.AutoMigrate(&model.DataScopePreActivationWindow{})
}

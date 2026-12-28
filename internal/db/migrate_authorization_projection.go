package db

import (
	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// applyAuthorizationProjectionValidityMigration adds the DS-29 time boundary
// and policy revision fields to authorization projections. The answer-delivery
// tables are immutable (update/delete triggers), so recomputation cannot
// overwrite a row in place: it appends a new immutable projection row and the
// latest row by (created_at, id) is authoritative. The old unique key on
// (answer_snapshot_id, principal_id, channel) would reject that append, so it
// is replaced by a non-unique lookup index.
func applyAuthorizationProjectionValidityMigration(tx *gorm.DB) error {
	dialect := tx.Dialector.Name()
	if dialect == "mysql" {
		// MySQL rejects the model's TEXT default on retrieval_pushdown_json
		// during AutoMigrate's ALTER TABLE, even when the column already
		// exists. Add only the three DS-29 columns explicitly so migration
		// 227 remains replayable on the MySQL dialect.
		columns := []struct {
			name string
			ddl  string
		}{
			{"policy_revision", "ALTER TABLE rgx_answer_authorization_projection ADD COLUMN policy_revision BIGINT NOT NULL DEFAULT 0"},
			{"policy_schema_version", "ALTER TABLE rgx_answer_authorization_projection ADD COLUMN policy_schema_version VARCHAR(32) NOT NULL DEFAULT ''"},
			{"policy_valid_until", "ALTER TABLE rgx_answer_authorization_projection ADD COLUMN policy_valid_until DATETIME(3) NULL"},
		}
		for _, col := range columns {
			if tx.Migrator().HasColumn(&model.AuthorizationProjection{}, col.name) {
				continue
			}
			if err := tx.Exec(col.ddl).Error; err != nil {
				return err
			}
		}
	} else if err := tx.AutoMigrate(&model.AuthorizationProjection{}); err != nil {
		return err
	}
	if tx.Migrator().HasIndex(&model.AuthorizationProjection{}, "uk_authz_snapshot_principal") {
		switch dialect {
		case "postgres", "sqlite":
			// GORM's PostgreSQL DropIndex emits `DROP INDEX CURRENT_SCHEMA()."..."`,
			// which PostgreSQL rejects with a syntax error (42601). Drop by name
			// with the dialect that actually accepts it; SQLite has the same
			// `DROP INDEX` form.
			if err := tx.Exec(`DROP INDEX IF EXISTS uk_authz_snapshot_principal`).Error; err != nil {
				return err
			}
		case "mysql":
			if err := tx.Exec(`ALTER TABLE rgx_answer_authorization_projection DROP INDEX uk_authz_snapshot_principal`).Error; err != nil {
				return err
			}
		default:
			if err := tx.Migrator().DropIndex(&model.AuthorizationProjection{}, "uk_authz_snapshot_principal"); err != nil {
				return err
			}
		}
	}
	if !tx.Migrator().HasIndex(&model.AuthorizationProjection{}, "idx_authz_snapshot_principal") {
		if err := tx.Exec("CREATE INDEX idx_authz_snapshot_principal ON rgx_answer_authorization_projection (answer_snapshot_id, principal_id, channel)").Error; err != nil {
			return err
		}
	}
	return nil
}

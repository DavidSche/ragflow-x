package db

import (
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

type namedCheck struct {
	table     string
	name      string
	condition string
}

func knowledgeGovernanceChecks() []namedCheck {
	return []namedCheck{
		{"rgx_tenant_governance_default", "chk_rgx_tgd_policy_version", "policy_version >= 1"},
		{"rgx_tenant_governance_default", "chk_rgx_tgd_owner_team", "default_owner_team_id IS NULL OR default_owner_team_id <> ''"},
		{"rgx_tenant_governance_default", "chk_rgx_tgd_sensitivity", "default_sensitivity IS NULL OR default_sensitivity IN ('public','internal','restricted','confidential','top_secret')"},
		{"rgx_tenant_governance_default", "chk_rgx_tgd_business_domain", "default_business_domain IS NULL OR (length(trim(default_business_domain)) >= 1 AND length(default_business_domain) <= 64)"},
		{"rgx_tenant_governance_default", "chk_rgx_tgd_validity", "CASE WHEN default_validity_mode IS NULL THEN default_validity_days IS NULL WHEN default_validity_mode = 'indefinite' THEN default_validity_days IS NULL WHEN default_validity_mode = 'expires' THEN default_validity_days IS NOT NULL AND default_validity_days > 0 ELSE FALSE END"},
		{"rgx_tenant_governance_default", "chk_rgx_tgd_review_interval", "default_review_interval_days IS NULL OR default_review_interval_days > 0"},

		{"rgx_asset_governance_origin", "chk_rgx_ago_asset_type", "asset_type IN ('dataset','logical_document')"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_asset_id", "asset_id IS NOT NULL AND asset_id <> ''"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_field", "field IN ('owner','sensitivity','business_domain','validity','review')"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_state", "confirmation_state IN ('unclassified','suggested','pending_confirmation','confirmed')"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_source", "CASE WHEN confirmation_state = 'unclassified' THEN source IS NULL WHEN confirmation_state IN ('suggested','pending_confirmation','confirmed') THEN source IS NOT NULL AND source IN ('tenant_default','creator','manual','approval','system_sync') ELSE FALSE END"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_confirmed_evidence", "CASE WHEN confirmation_state = 'confirmed' THEN confirmed_by IS NOT NULL AND confirmed_by <> '' AND confirmed_at IS NOT NULL ELSE confirmed_by IS NULL AND confirmed_at IS NULL END"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_confirm_reason", "CASE WHEN confirmation_state = 'confirmed' AND field IN ('sensitivity','validity') THEN confirm_reason IS NOT NULL AND trim(confirm_reason) <> '' WHEN confirmation_state = 'confirmed' THEN TRUE WHEN confirmation_state <> 'confirmed' THEN confirm_reason IS NULL ELSE FALSE END"},
		{"rgx_asset_governance_origin", "chk_rgx_ago_policy_version", "CASE WHEN source = 'tenant_default' THEN policy_version IS NOT NULL AND policy_version > 0 WHEN source IS NULL THEN policy_version IS NULL ELSE policy_version IS NULL END"},

		{"rgx_dataset_link", "chk_rgx_dataset_link_validity_mode", "validity_mode IN ('unset','indefinite','expires')"},
		{"rgx_dataset_link", "chk_rgx_dataset_link_review_interval", "review_interval_days IS NULL OR review_interval_days > 0"},
		{"rgx_dataset_link", "chk_rgx_dataset_link_governance_version", "governance_version >= 0"},
		{"rgx_dataset_link", "chk_rgx_dataset_link_validity_expiry", "CASE WHEN validity_mode = 'indefinite' THEN expires_at IS NULL WHEN validity_mode = 'expires' THEN expires_at IS NOT NULL ELSE TRUE END"},
	}
}

func applyKnowledgeGovernanceMigration(tx *gorm.DB) error {
	for _, table := range []any{&model.TenantGovernanceDefault{}, &model.AssetGovernanceOrigin{}} {
		if tx.Migrator().HasTable(table) {
			// The tables belong to this migration; on a re-run their columns and
			// indexes are already in place. Skipping AutoMigrate on an existing
			// table also avoids the MySQL driver treating the migration's named
			// unique index as a column-level UNIQUE constraint and trying to
			// drop it.
			continue
		}
		if err := tx.AutoMigrate(table); err != nil {
			return err
		}
	}
	columnAdds := []struct {
		table  string
		column string
		ddl    string
	}{
		{"rgx_dataset_link", "validity_mode", "ALTER TABLE rgx_dataset_link ADD COLUMN validity_mode VARCHAR(16) NOT NULL DEFAULT 'unset'"},
		{"rgx_dataset_link", "review_interval_days", "ALTER TABLE rgx_dataset_link ADD COLUMN review_interval_days INTEGER NULL"},
		{"rgx_dataset_link", "governance_version", "ALTER TABLE rgx_dataset_link ADD COLUMN governance_version BIGINT NOT NULL DEFAULT 0"},
	}
	for _, c := range columnAdds {
		if !tx.Migrator().HasColumn(c.table, c.column) {
			if err := tx.Exec(c.ddl).Error; err != nil {
				return err
			}
		}
	}
	if tx.Dialector.Name() == "postgres" {
		for _, stmt := range []string{
			"ALTER TABLE rgx_dataset_link ALTER COLUMN validity_mode SET DEFAULT 'unset'",
			"ALTER TABLE rgx_dataset_link ALTER COLUMN governance_version SET DEFAULT 0",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
	}
	indexes := []struct {
		table  string
		name   string
		unique bool
		create string
	}{
		{"rgx_tenant_governance_default", "uk_rgx_tenant_governance_default_tenant", true,
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_tenant_governance_default_tenant ON rgx_tenant_governance_default (tenant_id)"},
		{"rgx_asset_governance_origin", "uk_rgx_asset_governance_origin", true,
			"CREATE UNIQUE INDEX IF NOT EXISTS uk_rgx_asset_governance_origin ON rgx_asset_governance_origin (tenant_id, asset_type, asset_id, field)"},
		{"rgx_asset_governance_origin", "idx_rgx_asset_governance_origin_state", false,
			"CREATE INDEX IF NOT EXISTS idx_rgx_asset_governance_origin_state ON rgx_asset_governance_origin (tenant_id, confirmation_state)"},
	}
	for _, idx := range indexes {
		exists, err := indexExists(tx, idx.table, idx.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		create := idx.create
		if tx.Dialector.Name() == "mysql" {
			// MySQL 8 has no CREATE INDEX IF NOT EXISTS; the existence check
			// above already makes this path idempotent.
			create = strings.Replace(create, "INDEX IF NOT EXISTS ", "INDEX ", 1)
		}
		if err := tx.Exec(create).Error; err != nil {
			return err
		}
	}
	if err := applyKnowledgeGovernanceConstraints(tx); err != nil {
		return err
	}
	if err := backfillAssetGovernanceOrigins(tx); err != nil {
		return err
	}
	return reconcileBuiltinPermissions(tx)
}

func applyKnowledgeGovernanceConstraints(tx *gorm.DB) error {
	checks := knowledgeGovernanceChecks()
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
				// MySQL 8 rejects a bare CASE expression as a CHECK predicate;
				// compare the 0/1 result explicitly.
				condition = "(" + condition + ") = 1"
			}
			if err := tx.Exec("ALTER TABLE " + c.table + " ADD CONSTRAINT " + c.name + " CHECK (" + condition + ")").Error; err != nil {
				return err
			}
		}
	case "sqlite":
		triggers := []struct {
			table string
			trg   string
		}{
			{"rgx_tenant_governance_default", "trg_rgx_tenant_governance_default_guard"},
			{"rgx_asset_governance_origin", "trg_rgx_asset_governance_origin_guard"},
			{"rgx_dataset_link", "trg_rgx_dataset_link_guard"},
		}
		for _, t := range triggers {
			// Each table's checks are combined and NEW-qualified once per check.
			cond := qualifyTriggerCondition(checks, t.table)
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

func qualifyTriggerCondition(checks []namedCheck, table string) string {
	columns := map[string]bool{
		"policy_version": true, "default_owner_team_id": true, "default_sensitivity": true,
		"default_business_domain": true, "default_validity_mode": true, "default_validity_days": true,
		"default_review_interval_days": true, "asset_type": true, "asset_id": true, "field": true,
		"confirmation_state": true, "source": true, "confirmed_by": true, "confirmed_at": true,
		"confirm_reason": true, "validity_mode": true, "review_interval_days": true,
		"governance_version": true, "expires_at": true,
	}
	var parts []string
	for _, c := range checks {
		if c.table != table {
			continue
		}
		parts = append(parts, "("+qualifySQLColumns(c.condition, columns)+")")
	}
	return strings.Join(parts, " AND ")
}

// qualifySQLColumns prefixes bare column identifiers with NEW. while leaving
// string literals and already-qualified references untouched.
func qualifySQLColumns(cond string, columns map[string]bool) string {
	var b strings.Builder
	for i := 0; i < len(cond); {
		ch := cond[i]
		if ch == '\'' {
			start := i
			i++
			for i < len(cond) {
				if cond[i] == '\'' {
					i++
					if i < len(cond) && cond[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			b.WriteString(cond[start:i])
			continue
		}
		if isIdentStart(ch) {
			start := i
			i++
			for i < len(cond) && isIdentChar(cond[i]) {
				i++
			}
			word := cond[start:i]
			prevDot := start > 0 && cond[start-1] == '.'
			if columns[word] && !prevDot {
				b.WriteString("NEW.")
			}
			b.WriteString(word)
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func indexExists(tx *gorm.DB, table, name string) (bool, error) {
	var count int64
	switch tx.Dialector.Name() {
	case "postgres":
		if err := tx.Raw("SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = ? AND indexname = ?", table, name).Scan(&count).Error; err != nil {
			return false, err
		}
	case "mysql":
		if err := tx.Raw("SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?", table, name).Scan(&count).Error; err != nil {
			return false, err
		}
	default:
		if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name = ?", table, name).Scan(&count).Error; err != nil {
			return false, err
		}
	}
	return count > 0, nil
}

func constraintExists(tx *gorm.DB, table, name string) (bool, error) {
	if tx.Dialector.Name() == "postgres" {
		var count int64
		if err := tx.Raw("SELECT COUNT(*) FROM pg_constraint WHERE conname = ?", name).Scan(&count).Error; err != nil {
			return false, err
		}
		return count > 0, nil
	}
	var count int64
	if err := tx.Raw("SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_schema = DATABASE() AND table_name = ? AND constraint_name = ?", table, name).Scan(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// backfillAssetGovernanceOrigins writes one unclassified/pending_confirmation origin row
// per existing dataset and field. Missing keys only: a re-run never overwrites a row.
func backfillAssetGovernanceOrigins(tx *gorm.DB) error {
	now := time.Now().UTC()
	var links []model.DatasetLink
	if err := tx.Find(&links).Error; err != nil {
		return err
	}
	for _, link := range links {
		ownerNonEmpty := strings.TrimSpace(link.OwnerID) != "" || strings.TrimSpace(link.OwnerTeamID) != ""
		sensitivityNonEmpty := strings.TrimSpace(link.Sensitivity) != ""
		domainNonEmpty := strings.TrimSpace(link.BusinessDomain) != ""
		validityNonEmpty := link.ExpiresAt != nil
		rows := []struct {
			field  string
			nonEmp bool
		}{
			{model.GovernanceFieldOwner, ownerNonEmpty},
			{model.GovernanceFieldSensitivity, sensitivityNonEmpty},
			{model.GovernanceFieldBusinessDomain, domainNonEmpty},
			{model.GovernanceFieldValidity, validityNonEmpty},
			{model.GovernanceFieldReview, false},
		}
		for _, row := range rows {
			var count int64
			if err := tx.Model(&model.AssetGovernanceOrigin{}).
				Where("tenant_id = ? AND asset_type = ? AND asset_id = ? AND field = ?",
					link.TenantID, model.GovernanceAssetTypeDataset, link.ID, row.field).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				continue
			}
			origin := model.AssetGovernanceOrigin{
				ID:                id.New(),
				TenantID:          link.TenantID,
				AssetType:         model.GovernanceAssetTypeDataset,
				AssetID:           link.ID,
				Field:             row.field,
				ConfirmationState: model.GovernanceStateUnclassified,
				CreatedBy:         "system",
				UpdatedBy:         "system",
				CreatedAt:         now,
				UpdatedAt:         now,
			}
			if row.nonEmp {
				source := model.OriginGovernanceSourceSystemSync
				origin.ConfirmationState = model.GovernanceStatePendingConfirmation
				origin.Source = &source
			}
			if err := tx.Create(&origin).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

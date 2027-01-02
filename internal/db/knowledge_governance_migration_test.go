package db

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"path/filepath"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func openFreshSQLite(t *testing.T, name string) *gorm.DB {
	t.Helper()
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), name)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gdb
}

// openMigratedSQLite opens a sqlite copy of the full migrated schema. Tests
// that only assert the latest schema call this instead of replaying all 235
// migrations from an empty file.
func openMigratedSQLite(t *testing.T, name string) *gorm.DB {
	t.Helper()
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, name)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gdb
}

// openFreshSQLiteAtVersion opens a sqlite copy already at baseline, for tests
// that seed legacy rows at that version and then apply the next migration.
func openFreshSQLiteAtVersion(t *testing.T, name string, version int64) *gorm.DB {
	t.Helper()
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedToTestDSN(t, name, version)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gdb
}

func TestMigrationV219KnowledgeGovernanceSchema(t *testing.T) {
	gdb := openMigratedSQLite(t, "gov-schema.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	if !gdb.Migrator().HasTable(&model.TenantGovernanceDefault{}) || !gdb.Migrator().HasTable(&model.AssetGovernanceOrigin{}) {
		t.Fatal("knowledge governance tables missing")
	}
	for _, col := range []string{"validity_mode", "review_interval_days", "governance_version"} {
		if !gdb.Migrator().HasColumn(&model.DatasetLink{}, col) {
			t.Fatalf("rgx_dataset_link missing column %s", col)
		}
	}
	for _, idx := range []string{
		"uk_rgx_tenant_governance_default_tenant",
		"uk_rgx_asset_governance_origin",
		"idx_rgx_asset_governance_origin_state",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing (count=%d)", idx, n)
		}
	}
	for _, trg := range []string{
		"trg_rgx_tenant_governance_default_guard_insert",
		"trg_rgx_tenant_governance_default_guard_update",
		"trg_rgx_asset_governance_origin_guard_insert",
		"trg_rgx_asset_governance_origin_guard_update",
		"trg_rgx_dataset_link_guard_insert",
		"trg_rgx_dataset_link_guard_update",
	} {
		var n int64
		if err := gdb.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name=?", trg).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("trigger %s missing (count=%d)", trg, n)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	// Valid tenant default row.
	if err := gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_owner_team_id, default_sensitivity, default_business_domain,
		 default_validity_mode, default_validity_days, default_review_interval_days,
		 policy_version, updated_by, created_at, updated_at)
		VALUES (?, ?, NULL, 'internal', '领域', 'expires', 30, NULL, 1, 'admin', ?, ?)`,
		"tgd1", "tenant-check", now, now).Error; err != nil {
		t.Fatalf("valid tenant default insert: %v", err)
	}
	// Invalid sensitivity → tenant default guard.
	err := gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_sensitivity, policy_version, updated_by, created_at, updated_at)
		VALUES ('tgd2', 'tenant-check', 'secret', 1, 'admin', ?, ?)`, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_tenant_governance_default_guard_insert") {
		t.Fatalf("invalid sensitivity expected guard trigger, got %v", err)
	}
	// Invalid validity combination (expires without days) → guard.
	err = gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_sensitivity, default_validity_mode, default_validity_days, policy_version, updated_by, created_at, updated_at)
		VALUES ('tgd3', 'tenant-check', 'internal', 'expires', NULL, 1, 'admin', ?, ?)`, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_tenant_governance_default_guard_insert") {
		t.Fatalf("invalid expiry default expected guard trigger, got %v", err)
	}
	// Update guard rejects zero policy_version.
	err = gdb.Exec(`UPDATE rgx_tenant_governance_default SET policy_version = 0 WHERE id = 'tgd1'`).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_tenant_governance_default_guard_update") {
		t.Fatalf("invalid default update expected guard trigger, got %v", err)
	}

	// Origin guard: tenant_default requires policy_version > 0.
	err = gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-bad1', 'tenant-check', 'dataset', 'ds1', 'sensitivity', 'suggested', 'tenant_default', 'sys', 'sys', ?, ?)`, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_asset_governance_origin_guard_insert") {
		t.Fatalf("tenant_default without policy_version expected guard trigger, got %v", err)
	}
	// Confirmed sensitivity requires confirm_reason and evidence.
	err = gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, confirmed_by, confirmed_at, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-bad2', 'tenant-check', 'dataset', 'ds1', 'sensitivity', 'confirmed', 'manual', 'u1', ?, 'u1', 'u1', ?, ?)`, now, now, now).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_asset_governance_origin_guard_insert") {
		t.Fatalf("confirmed sensitivity without reason expected guard trigger, got %v", err)
	}
	// Valid confirmed owner without reason is allowed.
	if err := gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, confirmed_by, confirmed_at, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-ok', 'tenant-check', 'dataset', 'ds1', 'owner', 'confirmed', 'manual', 'u1', ?, 'u1', 'u1', ?, ?)`, now, now, now).Error; err != nil {
		t.Fatalf("valid confirmed owner insert: %v", err)
	}

	// Dataset link guard: expires requires expires_at.
	if err := gdb.Exec(`INSERT INTO rgx_dataset_link
		(id, tenant_id, ragflow_dataset_id, name, created_at, updated_at)
		VALUES ('ds-check', 'tenant-check', 'rag-ds-check', 'check', ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("insert dataset link: %v", err)
	}
	err = gdb.Exec(`UPDATE rgx_dataset_link SET validity_mode = 'expires' WHERE id = 'ds-check'`).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_dataset_link_guard_update") {
		t.Fatalf("expires without expires_at expected guard trigger, got %v", err)
	}
	err = gdb.Exec(`UPDATE rgx_dataset_link SET review_interval_days = 0 WHERE id = 'ds-check'`).Error
	if err == nil || !strings.Contains(err.Error(), "trg_rgx_dataset_link_guard_update") {
		t.Fatalf("zero review interval expected guard trigger, got %v", err)
	}
	if err := gdb.Exec(`UPDATE rgx_dataset_link SET validity_mode = 'indefinite', review_interval_days = 15 WHERE id = 'ds-check'`).Error; err != nil {
		t.Fatalf("valid dataset link governance update: %v", err)
	}
}

func TestMigrationV219BackfillIdempotentAndPermissions(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "gov-backfill.db", 218)
	if err := MigrateTo(gdb, 218); err != nil {
		t.Fatalf("migrate to 218: %v", err)
	}
	now := time.Now().UTC()
	// Existing dataset at 218 with legacy governance values (non-empty sensitivity/domain/expires, empty owner).
	if err := gdb.Exec(`INSERT INTO rgx_dataset_link
		(id, tenant_id, ragflow_dataset_id, name, sensitivity, business_domain, expires_at, created_at, updated_at)
		VALUES ('legacy-1', 'tenant-bf', 'rag-bf-1', 'legacy dataset', 'confidential', '财务', ?, ?, ?)`,
		now.Add(48*time.Hour), now, now).Error; err != nil {
		t.Fatalf("insert legacy link: %v", err)
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate to 219: %v", err)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	var origins []model.AssetGovernanceOrigin
	if err := gdb.Where("tenant_id = ? AND asset_type = ? AND asset_id = ?", "tenant-bf", "dataset", "legacy-1").Find(&origins).Error; err != nil {
		t.Fatal(err)
	}
	if len(origins) != 5 {
		t.Fatalf("backfill expected 5 origins, got %d", len(origins))
	}
	byField := map[string]model.AssetGovernanceOrigin{}
	for _, o := range origins {
		byField[o.Field] = o
		if o.PolicyVersion != nil || o.ConfirmedBy != nil || o.ConfirmedAt != nil || o.ConfirmReason != nil {
			t.Fatalf("backfill must not fabricate evidence: %+v", o)
		}
		if o.CreatedBy != "system" || o.UpdatedBy != "system" {
			t.Fatalf("backfill actor mismatch: %+v", o)
		}
	}
	for _, field := range []string{"owner"} {
		o := byField[field]
		if o.ConfirmationState != model.GovernanceStateUnclassified || o.Source != nil {
			t.Fatalf("%s should be unclassified for empty legacy value: %+v", field, o)
		}
	}
	for _, field := range []string{"sensitivity", "business_domain", "validity"} {
		o := byField[field]
		if o.ConfirmationState != model.GovernanceStatePendingConfirmation || o.Source == nil || *o.Source != model.OriginGovernanceSourceSystemSync {
			t.Fatalf("%s should be pending_confirmation/system_sync: %+v", field, o)
		}
	}
	review := byField["review"]
	if review.ConfirmationState != model.GovernanceStateUnclassified || review.Source != nil {
		t.Fatalf("review should be unclassified: %+v", review)
	}
	var link model.DatasetLink
	if err := gdb.Where("id = ?", "legacy-1").First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.GovernanceVersion != 0 || link.ValidityMode != model.ValidityModeUnset {
		t.Fatalf("legacy link governance columns mismatch: version=%d mode=%q", link.GovernanceVersion, link.ValidityMode)
	}
	if link.Sensitivity != "confidential" || link.BusinessDomain != "财务" || link.ExpiresAt == nil {
		t.Fatalf("backfill must preserve legacy business columns: %+v", link)
	}

	// User confirmation after migration must survive a re-run (idempotent, never overwrite).
	if err := gdb.Exec(`UPDATE rgx_asset_governance_origin
		SET confirmation_state = 'confirmed', source = 'manual', confirmed_by = 'u1', confirmed_at = ?, confirm_reason = '人工确认'
		WHERE tenant_id = 'tenant-bf' AND asset_id = 'legacy-1' AND field = 'sensitivity'`, now).Error; err != nil {
		t.Fatalf("confirm origin for idempotency test: %v", err)
	}
	if err := applyKnowledgeGovernanceMigration(gdb); err != nil {
		t.Fatalf("re-run migration 219: %v", err)
	}
	var count int64
	if err := gdb.Model(&model.AssetGovernanceOrigin{}).
		Where("tenant_id = ? AND asset_type = ? AND asset_id = ?", "tenant-bf", "dataset", "legacy-1").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("re-run duplicated origins: %d", count)
	}
	var confirmed model.AssetGovernanceOrigin
	if err := gdb.Where("tenant_id = ? AND asset_id = ? AND field = ?", "tenant-bf", "legacy-1", "sensitivity").First(&confirmed).Error; err != nil {
		t.Fatal(err)
	}
	if confirmed.ConfirmationState != model.GovernanceStateConfirmed || confirmed.ConfirmReason == nil || *confirmed.ConfirmReason != "人工确认" {
		t.Fatalf("re-run overwrote user confirmation: %+v", confirmed)
	}

	// Permission matrix includes knowledge-lifecycle:confirm:own for exactly the three roles.
	roles := map[string]bool{"tenant_admin": false, "team_admin": false, "operator": false}
	for _, p := range BuiltinPermissionMatrix() {
		if p.Resource == "knowledge-lifecycle" && p.Action == "confirm:own" {
			if _, ok := roles[p.Role]; ok {
				roles[p.Role] = true
			}
		}
	}
	for role, ok := range roles {
		if !ok {
			t.Fatalf("BuiltinPermissionMatrix missing knowledge-lifecycle:confirm:own for %s", role)
		}
	}
	var permCount int64
	if err := gdb.Model(&model.Permission{}).
		Where("action = ? AND resource = ?", "confirm:own", "knowledge-lifecycle").Count(&permCount).Error; err != nil {
		t.Fatal(err)
	}
	if permCount < 3 {
		t.Fatalf("expected confirm:own permission rows for at least 3 roles, got %d", permCount)
	}
}

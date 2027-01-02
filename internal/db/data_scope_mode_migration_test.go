package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV229DataScopeRuntimeModeSQLite(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "ds-mode-v229.db", 228)
	if err := MigrateTo(gdb, 228); err != nil {
		t.Fatalf("migrate to 228: %v", err)
	}
	seedLegacyDataScopeStateTable(t, gdb, "sqlite")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v229: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "sqlite", model.DataScopeModeEnforcing, "")
	enterRestrictedForMigrationRerun(t, gdb)
	if err := applyDataScopeModeMigration(gdb); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "sqlite", model.DataScopeModeRestricted, "incident-42")
}

func TestMigrationV229DataScopeRuntimeModeMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.AutoMigrate(&model.SchemaVersion{}); err != nil {
		t.Fatalf("create schema version table: %v", err)
	}
	seedLegacyDataScopeStateTable(t, gdb, "mysql")
	m, ok := migrationByName("data_scope_runtime_mode")
	if !ok || m.Version != 229 {
		t.Fatalf("migration 229 not registered")
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := m.Migrate(tx); err != nil {
			return err
		}
		return tx.Create(&model.SchemaVersion{Version: m.Version, AppliedAt: time.Now().UTC()}).Error
	}); err != nil {
		t.Fatalf("migrate v229 mysql: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "mysql", model.DataScopeModeEnforcing, "")
	enterRestrictedForMigrationRerun(t, gdb)
	if err := m.Migrate(gdb); err != nil {
		t.Fatalf("mysql idempotent rerun: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "mysql", model.DataScopeModeRestricted, "incident-42")
}

func TestMigrationV229DataScopeRuntimeModePostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 228); err != nil {
		t.Fatalf("migrate to 228: %v", err)
	}
	seedLegacyDataScopeStateTable(t, gdb, "postgres")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v229: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "postgres", model.DataScopeModeEnforcing, "")
	enterRestrictedForMigrationRerun(t, gdb)
	if err := applyDataScopeModeMigration(gdb); err != nil {
		t.Fatalf("postgres idempotent rerun: %v", err)
	}
	assertDataScopeModeV229(t, gdb, "postgres", model.DataScopeModeRestricted, "incident-42")
}

func seedLegacyDataScopeStateTable(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if err := gdb.Exec("DROP TABLE IF EXISTS rgx_data_scope_state").Error; err != nil {
		t.Fatalf("drop state table: %v", err)
	}
	timestamp := "DATETIME"
	switch dialect {
	case "mysql":
		timestamp = "DATETIME(3)"
	case "postgres":
		timestamp = "TIMESTAMPTZ"
	}
	ddl := `CREATE TABLE rgx_data_scope_state (
		tenant_id VARCHAR(32) PRIMARY KEY,
		policy_version BIGINT NOT NULL DEFAULT 0,
		policy_schema_version VARCHAR(32) NOT NULL DEFAULT 'authorization.v2',
		activated_by VARCHAR(32) NOT NULL DEFAULT '',
		activated_approver VARCHAR(32) NOT NULL DEFAULT '',
		activated_at ` + timestamp + ` NOT NULL,
		updated_at ` + timestamp + ` NOT NULL
	)`
	if err := gdb.Exec(ddl).Error; err != nil {
		t.Fatalf("create legacy state table: %v", err)
	}
	now := time.Now().UTC()
	if err := gdb.Exec(`INSERT INTO rgx_data_scope_state
		(tenant_id, policy_version, policy_schema_version, activated_by, activated_approver, activated_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"tenant-legacy-1", 7, model.DataScopePolicySchemaVersion, "actor-1", "approver-1", now, now).Error; err != nil {
		t.Fatalf("seed legacy state row: %v", err)
	}
}

func assertDataScopeModeV229(t *testing.T, gdb *gorm.DB, dialect, wantMode, wantReason string) {
	t.Helper()
	for _, col := range []string{"mode", "restricted_reason", "restricted_at"} {
		if !gdb.Migrator().HasColumn(&model.DataScopeState{}, col) {
			t.Fatalf("rgx_data_scope_state missing column %s (%s)", col, dialect)
		}
	}
	var row struct {
		PolicyVersion    int64      `gorm:"column:policy_version"`
		Mode             string     `gorm:"column:mode"`
		RestrictedReason string     `gorm:"column:restricted_reason"`
		RestrictedAt     *time.Time `gorm:"column:restricted_at"`
	}
	if err := gdb.Raw("SELECT policy_version, mode, restricted_reason, restricted_at FROM rgx_data_scope_state WHERE tenant_id = ?", "tenant-legacy-1").Scan(&row).Error; err != nil {
		t.Fatalf("read legacy state row: %v", err)
	}
	if row.PolicyVersion != 7 {
		t.Fatalf("legacy policy_version = %d, want 7", row.PolicyVersion)
	}
	if row.Mode != wantMode || row.RestrictedReason != wantReason {
		t.Fatalf("mode/reason = %q/%q, want %q/%q", row.Mode, row.RestrictedReason, wantMode, wantReason)
	}
	if wantMode == model.DataScopeModeEnforcing && row.RestrictedAt != nil {
		t.Fatalf("enforcing restricted_at = %v, want nil", row.RestrictedAt)
	}
}

func enterRestrictedForMigrationRerun(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	if err := gdb.Exec("UPDATE rgx_data_scope_state SET mode = ?, restricted_reason = ?, restricted_at = ? WHERE tenant_id = ?",
		model.DataScopeModeRestricted, "incident-42", time.Now().UTC(), "tenant-legacy-1").Error; err != nil {
		t.Fatalf("enter restricted mode: %v", err)
	}
}

package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV228DataScopeRelationVerificationSQLite(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "ds-relation-v228.db", 227)
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("migrate to 227: %v", err)
	}
	seedLegacyDataScopeRelationTable(t, gdb, "sqlite")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v228: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "sqlite")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "sqlite")
}

func TestMigrationV228DataScopeRelationVerificationMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.AutoMigrate(&model.SchemaVersion{}); err != nil {
		t.Fatalf("create mysql schema version table: %v", err)
	}
	seedLegacyDataScopeRelationTable(t, gdb, "mysql")
	m, ok := migrationByName("data_scope_relation_verification")
	if !ok || m.Version != 228 {
		t.Fatalf("migration 228 not registered")
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := m.Migrate(tx); err != nil {
			return err
		}
		return tx.Create(&model.SchemaVersion{Version: m.Version, AppliedAt: time.Now().UTC()}).Error
	}); err != nil {
		t.Fatalf("migrate v228 mysql: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "mysql")
	if err := m.Migrate(gdb); err != nil {
		t.Fatalf("mysql idempotent rerun: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "mysql")
}

func TestMigrationV228DataScopeRelationVerificationPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("migrate to 227: %v", err)
	}
	seedLegacyDataScopeRelationTable(t, gdb, "postgres")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v228: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "postgres")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
	assertDataScopeRelationV228(t, gdb, "postgres")
}

func seedLegacyDataScopeRelationTable(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if err := gdb.Exec("DROP TABLE IF EXISTS rgx_data_scope_assistant_relation").Error; err != nil {
		t.Fatalf("drop relation table: %v", err)
	}
	timestamp := "DATETIME"
	switch dialect {
	case "mysql":
		timestamp = "DATETIME(3)"
	case "postgres":
		timestamp = "TIMESTAMPTZ"
	}
	ddl := `CREATE TABLE rgx_data_scope_assistant_relation (
		id VARCHAR(32) PRIMARY KEY,
		tenant_id VARCHAR(32) NOT NULL,
		assistant_id VARCHAR(32) NOT NULL,
		relation_hash VARCHAR(64) NOT NULL,
		source VARCHAR(32) NOT NULL DEFAULT '',
		relation_valid_until ` + timestamp + ` NOT NULL,
		policy_version BIGINT NOT NULL DEFAULT 0,
		policy_schema_version VARCHAR(32) NOT NULL DEFAULT 'authorization.v2',
		updated_at ` + timestamp + ` NOT NULL
	)`
	if err := gdb.Exec(ddl).Error; err != nil {
		t.Fatalf("create legacy relation table: %v", err)
	}
	if err := gdb.Exec("CREATE UNIQUE INDEX uk_rgx_dsrelation_assistant ON rgx_data_scope_assistant_relation (tenant_id, assistant_id)").Error; err != nil {
		t.Fatalf("create legacy relation index: %v", err)
	}
	now := time.Now().UTC()
	if err := gdb.Exec(`INSERT INTO rgx_data_scope_assistant_relation
		(id, tenant_id, assistant_id, relation_hash, source, relation_valid_until, policy_version, policy_schema_version, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"rel-legacy-1", "tenant-1", "assistant-1", "legacy-hash", "shadow", now.Add(time.Hour), 1, model.DataScopePolicySchemaVersion, now).Error; err != nil {
		t.Fatalf("seed legacy relation row: %v", err)
	}
}

func assertDataScopeRelationV228(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	var maxVersion int64
	if err := gdb.Raw("SELECT MAX(version) FROM rgx_schema_version").Scan(&maxVersion).Error; err != nil {
		t.Fatalf("read max schema version: %v", err)
	}
	wantVersion := LatestMigrationVersion()
	if dialect == "mysql" {
		// The MySQL contract invokes migration 228 directly instead of running
		// Migrate to the newest version, so its schema_version table only
		// records 228.
		wantVersion = 228
	}
	if maxVersion > 0 && maxVersion != wantVersion {
		t.Fatalf("max schema version = %d, want %d", maxVersion, wantVersion)
	}
	for _, col := range []string{"relation_status", "relation_verified_at", "upstream_revision"} {
		if !gdb.Migrator().HasColumn(&model.DataScopeAssistantRelation{}, col) {
			t.Fatalf("rgx_data_scope_assistant_relation missing column %s (%s)", col, dialect)
		}
	}
	var row struct {
		RelationStatus string     `gorm:"column:relation_status"`
		VerifiedAt     *time.Time `gorm:"column:relation_verified_at"`
		UpstreamRev    string     `gorm:"column:upstream_revision"`
	}
	if err := gdb.Raw("SELECT relation_status, relation_verified_at, upstream_revision FROM rgx_data_scope_assistant_relation WHERE id = ?", "rel-legacy-1").Scan(&row).Error; err != nil {
		t.Fatalf("read legacy relation row: %v", err)
	}
	if row.RelationStatus != model.DataScopeRelationUnverifiable {
		t.Fatalf("legacy relation status = %q, want %q", row.RelationStatus, model.DataScopeRelationUnverifiable)
	}
	if row.VerifiedAt != nil {
		t.Fatalf("legacy relation verified_at = %v, want NULL fail-closed", row.VerifiedAt)
	}
	if row.UpstreamRev != "" {
		t.Fatalf("legacy relation upstream_revision = %q, want empty", row.UpstreamRev)
	}
}

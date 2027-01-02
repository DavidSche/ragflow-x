package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestMigrationV227AuthorizationProjectionValiditySQLite(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "authz-projection-v227.db", 226)
	if err := MigrateTo(gdb, 226); err != nil {
		t.Fatalf("migrate to 226: %v", err)
	}
	seedLegacyAuthorizationProjectionIndex(t, gdb)
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("migrate v227: %v", err)
	}
	assertAuthorizationProjectionV227(t, gdb, "sqlite")
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
}

func TestMigrationV227AuthorizationProjectionValidityMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.AutoMigrate(&model.SchemaVersion{}); err != nil {
		t.Fatalf("create mysql schema version table: %v", err)
	}
	// Create the pre-227 table shape explicitly: MySQL rejects the model's
	// TEXT default on retrieval_pushdown_json during AutoMigrate CREATE TABLE,
	// and a real pre-227 deployment already has this table without the three
	// DS-29 columns and with the old unique lookup index.
	if err := gdb.Exec(`CREATE TABLE rgx_answer_authorization_projection (
		id VARCHAR(32) PRIMARY KEY,
		tenant_id VARCHAR(32) NOT NULL,
		project_id VARCHAR(32) NULL,
		answer_snapshot_id VARCHAR(32) NOT NULL,
		principal_id VARCHAR(32) NOT NULL,
		channel VARCHAR(32) NOT NULL,
		policy_version VARCHAR(32) NOT NULL,
		policy_evaluated_at DATETIME(3) NOT NULL,
		policy_input_hash VARCHAR(64) NOT NULL,
		decision_hash VARCHAR(64) NOT NULL,
		answer_visibility VARCHAR(16) NOT NULL,
		content_visibility VARCHAR(16) NOT NULL,
		citation_visibility VARCHAR(16) NOT NULL,
		artifact_visibility VARCHAR(16) NOT NULL,
		execution_visibility VARCHAR(16) NOT NULL,
		metadata_visibility VARCHAR(16) NOT NULL,
		actions_visibility VARCHAR(16) NOT NULL,
		redaction_reasons_json LONGTEXT NOT NULL,
		retrieval_pushdown_json LONGTEXT NOT NULL,
		sensitivity_routing_json LONGTEXT NOT NULL,
		created_at DATETIME(3) NOT NULL,
		UNIQUE KEY uk_authz_snapshot_principal (answer_snapshot_id, principal_id, channel)
	)`).Error; err != nil {
		t.Fatalf("seed legacy mysql projection: %v", err)
	}
	m, ok := migrationByName("authorization_projection_validity")
	if !ok || m.Version != 227 {
		t.Fatalf("migration 227 not registered")
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := m.Migrate(tx); err != nil {
			return err
		}
		return tx.Create(&model.SchemaVersion{Version: m.Version, AppliedAt: time.Now().UTC()}).Error
	}); err != nil {
		t.Fatalf("migrate v227 mysql: %v", err)
	}
	assertAuthorizationProjectionV227(t, gdb, "mysql")
	if err := m.Migrate(gdb); err != nil {
		t.Fatalf("mysql idempotent rerun: %v", err)
	}
	assertAuthorizationProjectionV227(t, gdb, "mysql")
}

func TestMigrationV227AuthorizationProjectionValidityPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 226); err != nil {
		t.Fatalf("migrate to 226: %v", err)
	}
	seedLegacyAuthorizationProjectionIndex(t, gdb)
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("migrate v227: %v", err)
	}
	assertAuthorizationProjectionV227(t, gdb, "postgres")
	if err := MigrateTo(gdb, 227); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
}

func assertAuthorizationProjectionV227(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	var maxVersion int64
	if err := gdb.Raw("SELECT MAX(version) FROM rgx_schema_version").Scan(&maxVersion).Error; err != nil {
		t.Fatal(err)
	}
	if maxVersion != 227 {
		t.Fatalf("max schema version = %d, want 227", maxVersion)
	}
	for _, col := range []string{"policy_revision", "policy_schema_version", "policy_valid_until"} {
		if !gdb.Migrator().HasColumn(&model.AuthorizationProjection{}, col) {
			t.Fatalf("rgx_answer_authorization_projection missing column %s", col)
		}
	}
	var uniqueIndex, lookupIndex int64
	var query string
	switch dialect {
	case "postgres":
		query = "SELECT COUNT(*) FROM pg_indexes WHERE schemaname='public' AND indexname=?"
	case "mysql":
		query = "SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'rgx_answer_authorization_projection' AND index_name = ?"
	default:
		query = "SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?"
	}
	if err := gdb.Raw(query, "uk_authz_snapshot_principal").Scan(&uniqueIndex).Error; err != nil {
		t.Fatal(err)
	}
	if uniqueIndex != 0 {
		t.Fatalf("legacy unique index uk_authz_snapshot_principal still exists")
	}
	if err := gdb.Raw(query, "idx_authz_snapshot_principal").Scan(&lookupIndex).Error; err != nil {
		t.Fatal(err)
	}
	if lookupIndex != 1 {
		t.Fatalf("lookup index idx_authz_snapshot_principal missing")
	}
}

// seedLegacyAuthorizationProjectionIndex recreates the pre-227 unique lookup
// index so the contract exercises the replacement path (a fresh database built
// from the current model already has the non-unique index).
func seedLegacyAuthorizationProjectionIndex(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	for _, stmt := range []string{
		"DROP INDEX IF EXISTS idx_authz_snapshot_principal",
		"DROP INDEX IF EXISTS uk_authz_snapshot_principal",
		"CREATE UNIQUE INDEX uk_authz_snapshot_principal ON rgx_answer_authorization_projection (answer_snapshot_id, principal_id, channel)",
	} {
		if err := gdb.Exec(stmt).Error; err != nil {
			t.Fatalf("seed legacy index: %v", err)
		}
	}
}

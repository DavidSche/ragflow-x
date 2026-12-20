package db

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// The E1 migration freezes PG/MySQL/SQLite equivalence (doc/develop/435 §2.1).
// The SQLite contract lives in knowledge_governance_migration_test.go; these
// contracts replay the same schema, guard, and idempotent-backfill assertions on
// the PostgreSQL and MySQL dialects.
//
// PostgreSQL supports the full migration history, so its contracts run Migrate
// from an empty database (isolatedPostgresDB). MySQL is not a runtime driver in
// this repository and its older migrations (for example 11/23) predate MySQL
// syntax support, so the MySQL contracts start from the minimal pre-219 schema
// (rgx_dataset_link and rgx_permission), then invoke migration 219 itself. That
// still exercises every MySQL branch migration 219 owns: AutoMigrate, column
// adds, index creation, CHECK constraints, backfill, and permission reconcile.
var isolatedMySQLSeq int64

func openIsolatedMySQLDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Parallel()
	baseDSN := strings.TrimSpace(os.Getenv("RGX_TEST_MYSQL_DSN"))
	if baseDSN == "" {
		t.Skip("set RGX_TEST_MYSQL_DSN to run the MySQL migration contract")
	}
	cfg, err := mysqldrv.ParseDSN(baseDSN)
	if err != nil {
		t.Fatalf("parse RGX_TEST_MYSQL_DSN: %v", err)
	}
	if cfg.Net != "tcp" {
		t.Fatalf("RGX_TEST_MYSQL_DSN must use a tcp address, got net=%q", cfg.Net)
	}
	adminCfg := *cfg
	adminCfg.DBName = ""
	admin, err := sql.Open("mysql", adminCfg.FormatDSN())
	if err != nil {
		t.Fatalf("open mysql admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	if err := admin.Ping(); err != nil {
		t.Fatalf("ping mysql admin: %v", err)
	}
	name := fmt.Sprintf("rgx_e1t7_gov_%x_%d", time.Now().UnixNano(), atomic.AddInt64(&isolatedMySQLSeq, 1))
	if _, err := admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("create isolated mysql database %s: %v", name, err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			t.Logf("drop isolated mysql database %s: %v (residue left behind)", name, err)
		}
	})
	isoCfg := *cfg
	isoCfg.DBName = name
	isoCfg.ParseTime = true
	gdb, err := gorm.Open(gormmysql.Open(isoCfg.FormatDSN()), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open isolated mysql database %s: %v", name, err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("mysql sql.DB: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return gdb
}

func openMySQLKnowledgeGovernanceBaseline(t *testing.T) *gorm.DB {
	t.Helper()
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.Exec(`CREATE TABLE rgx_dataset_link (
		id VARCHAR(32) PRIMARY KEY,
		tenant_id VARCHAR(32) NOT NULL,
		ragflow_dataset_id VARCHAR(64) NOT NULL,
		name VARCHAR(128) NOT NULL,
		document_count BIGINT NOT NULL DEFAULT 0,
		created_at DATETIME(3) NULL,
		updated_at DATETIME(3) NULL,
		project_id VARCHAR(32) NULL,
		owner_id VARCHAR(32) NULL,
		owner_team_id VARCHAR(32) NULL,
		source_type VARCHAR(32) NULL,
		business_domain VARCHAR(64) NULL,
		sensitivity VARCHAR(16) NULL,
		effective_at DATETIME(3) NULL,
		expires_at DATETIME(3) NULL,
		last_reviewed_at DATETIME(3) NULL,
		review_status VARCHAR(16) NOT NULL DEFAULT 'none',
		quality_score INT NOT NULL DEFAULT 0,
		pushdown_enabled TINYINT(1) NOT NULL DEFAULT 0,
		compilation_token_budget BIGINT NOT NULL DEFAULT 0
	)`).Error; err != nil {
		t.Fatalf("create legacy mysql dataset link: %v", err)
	}
	if err := gdb.AutoMigrate(&model.Permission{}); err != nil {
		t.Fatalf("create mysql permission table: %v", err)
	}
	return gdb
}

func runMigration219(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	m, ok := migrationByName("knowledge_governance")
	if !ok || m.Version != 219 {
		t.Fatalf("migration 219 knowledge_governance not registered")
	}
	if err := m.Migrate(gdb); err != nil {
		t.Fatalf("apply migration 219: %v", err)
	}
}

func governanceConstraintError(err error, constraint string) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, strings.ToLower(constraint))
}

func TestMigrationV219KnowledgeGovernanceSchemaPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	assertMigrationV219Schema(t, gdb, "postgres")
}

func TestMigrationV219KnowledgeGovernanceSchemaMySQL(t *testing.T) {
	gdb := openMySQLKnowledgeGovernanceBaseline(t)
	runMigration219(t, gdb)
	assertMigrationV219Schema(t, gdb, "mysql")
}

func assertMigrationV219Schema(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if LatestMigrationVersion() != 219 {
		t.Fatalf("%s latest migration = %d, want 219", dialect, LatestMigrationVersion())
	}
	if !gdb.Migrator().HasTable(&model.TenantGovernanceDefault{}) || !gdb.Migrator().HasTable(&model.AssetGovernanceOrigin{}) {
		t.Fatalf("%s knowledge governance tables missing", dialect)
	}
	for _, col := range []string{"validity_mode", "review_interval_days", "governance_version"} {
		if !gdb.Migrator().HasColumn(&model.DatasetLink{}, col) {
			t.Fatalf("%s rgx_dataset_link missing column %s", dialect, col)
		}
	}
	var n int64
	switch dialect {
	case "postgres":
		for _, idx := range []string{
			"uk_rgx_tenant_governance_default_tenant",
			"uk_rgx_asset_governance_origin",
			"idx_rgx_asset_governance_origin_state",
		} {
			if err := gdb.Raw("SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?", idx).Scan(&n).Error; err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Fatalf("%s index %s missing (count=%d)", dialect, idx, n)
			}
		}
	case "mysql":
		for _, idx := range []string{
			"uk_rgx_tenant_governance_default_tenant",
			"uk_rgx_asset_governance_origin",
			"idx_rgx_asset_governance_origin_state",
		} {
			if err := gdb.Raw("SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND index_name = ?", idx).Scan(&n).Error; err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				t.Fatalf("%s index %s missing", dialect, idx)
			}
		}
	}

	now := time.Now().UTC()
	// Valid tenant default row.
	if err := gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_owner_team_id, default_sensitivity, default_business_domain,
		 default_validity_mode, default_validity_days, default_review_interval_days,
		 policy_version, updated_by, created_at, updated_at)
		VALUES (?, ?, NULL, 'internal', 'domain', 'expires', 30, NULL, 1, 'admin', ?, ?)`,
		"tgd1", "tenant-check", now, now).Error; err != nil {
		t.Fatalf("%s valid tenant default insert: %v", dialect, err)
	}
	// Invalid sensitivity → named CHECK constraint.
	err := gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_sensitivity, policy_version, updated_by, created_at, updated_at)
		VALUES ('tgd2', 'tenant-check', 'secret', 1, 'admin', ?, ?)`, now, now).Error
	if !governanceConstraintError(err, "chk_rgx_tgd_sensitivity") {
		t.Fatalf("%s invalid sensitivity expected chk_rgx_tgd_sensitivity, got %v", dialect, err)
	}
	// Invalid validity combination (expires without days).
	err = gdb.Exec(`INSERT INTO rgx_tenant_governance_default
		(id, tenant_id, default_sensitivity, default_validity_mode, default_validity_days, policy_version, updated_by, created_at, updated_at)
		VALUES ('tgd3', 'tenant-check', 'internal', 'expires', NULL, 1, 'admin', ?, ?)`, now, now).Error
	if !governanceConstraintError(err, "chk_rgx_tgd_validity") {
		t.Fatalf("%s expires without days expected chk_rgx_tgd_validity, got %v", dialect, err)
	}
	// Update guard rejects zero policy_version.
	err = gdb.Exec(`UPDATE rgx_tenant_governance_default SET policy_version = 0 WHERE id = 'tgd1'`).Error
	if !governanceConstraintError(err, "chk_rgx_tgd_policy_version") {
		t.Fatalf("%s zero policy_version expected chk_rgx_tgd_policy_version, got %v", dialect, err)
	}
	// Origin guard: tenant_default requires policy_version > 0.
	err = gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-bad1', 'tenant-check', 'dataset', 'ds1', 'sensitivity', 'suggested', 'tenant_default', 'sys', 'sys', ?, ?)`, now, now).Error
	if !governanceConstraintError(err, "chk_rgx_ago_policy_version") {
		t.Fatalf("%s tenant_default without policy_version expected chk_rgx_ago_policy_version, got %v", dialect, err)
	}
	// Confirmed sensitivity requires confirm_reason and evidence.
	err = gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, confirmed_by, confirmed_at, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-bad2', 'tenant-check', 'dataset', 'ds1', 'sensitivity', 'confirmed', 'manual', 'u1', ?, 'u1', 'u1', ?, ?)`, now, now, now).Error
	if !governanceConstraintError(err, "chk_rgx_ago_confirm_reason") {
		t.Fatalf("%s confirmed sensitivity without reason expected chk_rgx_ago_confirm_reason, got %v", dialect, err)
	}
	// Valid confirmed owner without reason is allowed.
	if err := gdb.Exec(`INSERT INTO rgx_asset_governance_origin
		(id, tenant_id, asset_type, asset_id, field, confirmation_state, source, confirmed_by, confirmed_at, created_by, updated_by, created_at, updated_at)
		VALUES ('ago-ok', 'tenant-check', 'dataset', 'ds1', 'owner', 'confirmed', 'manual', 'u1', ?, 'u1', 'u1', ?, ?)`, now, now, now).Error; err != nil {
		t.Fatalf("%s valid confirmed owner insert: %v", dialect, err)
	}
	// Dataset link guard: expires requires expires_at.
	if err := gdb.Exec(`INSERT INTO rgx_dataset_link
		(id, tenant_id, ragflow_dataset_id, name, created_at, updated_at)
		VALUES ('ds-check', 'tenant-check', 'rag-ds-check', 'check', ?, ?)`, now, now).Error; err != nil {
		t.Fatalf("%s insert dataset link: %v", dialect, err)
	}
	err = gdb.Exec(`UPDATE rgx_dataset_link SET validity_mode = 'expires' WHERE id = 'ds-check'`).Error
	if !governanceConstraintError(err, "chk_rgx_dataset_link_validity_expiry") {
		t.Fatalf("%s expires without expires_at expected chk_rgx_dataset_link_validity_expiry, got %v", dialect, err)
	}
	err = gdb.Exec(`UPDATE rgx_dataset_link SET review_interval_days = 0 WHERE id = 'ds-check'`).Error
	if !governanceConstraintError(err, "chk_rgx_dataset_link_review_interval") {
		t.Fatalf("%s zero review interval expected chk_rgx_dataset_link_review_interval, got %v", dialect, err)
	}
	if err := gdb.Exec(`UPDATE rgx_dataset_link SET validity_mode = 'indefinite', review_interval_days = 15 WHERE id = 'ds-check'`).Error; err != nil {
		t.Fatalf("%s valid dataset link governance update: %v", dialect, err)
	}
}

func TestMigrationV219BackfillIdempotentPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 218); err != nil {
		t.Fatalf("migrate postgres to 218: %v", err)
	}
	now := time.Now().UTC()
	insertLegacyDatasetLink(t, gdb, "postgres", now)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate postgres to 219: %v", err)
	}
	assertInitialBackfill(t, gdb, "postgres", now)
	confirmSensitivityOrigin(t, gdb, "postgres", now)
	if err := applyKnowledgeGovernanceMigration(gdb); err != nil {
		t.Fatalf("re-run postgres migration 219: %v", err)
	}
	assertBackfillPreserved(t, gdb, "postgres")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("re-run postgres full migrate: %v", err)
	}
	assertBackfillPreserved(t, gdb, "postgres")
}

func TestMigrationV219BackfillIdempotentMySQL(t *testing.T) {
	gdb := openMySQLKnowledgeGovernanceBaseline(t)
	now := time.Now().UTC()
	insertLegacyDatasetLink(t, gdb, "mysql", now)
	runMigration219(t, gdb)
	assertInitialBackfill(t, gdb, "mysql", now)
	confirmSensitivityOrigin(t, gdb, "mysql", now)
	runMigration219(t, gdb)
	assertBackfillPreserved(t, gdb, "mysql")
	runMigration219(t, gdb)
	assertBackfillPreserved(t, gdb, "mysql")
}

func insertLegacyDatasetLink(t *testing.T, gdb *gorm.DB, dialect string, now time.Time) {
	t.Helper()
	if err := gdb.Exec(`INSERT INTO rgx_dataset_link
		(id, tenant_id, ragflow_dataset_id, name, sensitivity, business_domain, expires_at, created_at, updated_at)
		VALUES ('legacy-1', 'tenant-bf', 'rag-bf-1', 'legacy dataset', 'confidential', 'finance', ?, ?, ?)`,
		now.Add(48*time.Hour), now, now).Error; err != nil {
		t.Fatalf("%s insert legacy link: %v", dialect, err)
	}
}

func assertInitialBackfill(t *testing.T, gdb *gorm.DB, dialect string, now time.Time) {
	t.Helper()
	var origins []model.AssetGovernanceOrigin
	if err := gdb.Where("tenant_id = ? AND asset_type = ? AND asset_id = ?", "tenant-bf", "dataset", "legacy-1").Find(&origins).Error; err != nil {
		t.Fatal(err)
	}
	if len(origins) != 5 {
		t.Fatalf("%s backfill expected 5 origins, got %d", dialect, len(origins))
	}
	byField := map[string]model.AssetGovernanceOrigin{}
	for _, o := range origins {
		byField[o.Field] = o
		if o.PolicyVersion != nil || o.ConfirmedBy != nil || o.ConfirmedAt != nil || o.ConfirmReason != nil {
			t.Fatalf("%s backfill must not fabricate evidence: %+v", dialect, o)
		}
		if o.CreatedBy != "system" || o.UpdatedBy != "system" {
			t.Fatalf("%s backfill actor mismatch: %+v", dialect, o)
		}
	}
	owner := byField["owner"]
	if owner.ConfirmationState != model.GovernanceStateUnclassified || owner.Source != nil {
		t.Fatalf("%s owner should be unclassified for empty legacy value: %+v", dialect, owner)
	}
	for _, field := range []string{"sensitivity", "business_domain", "validity"} {
		o := byField[field]
		if o.ConfirmationState != model.GovernanceStatePendingConfirmation || o.Source == nil || *o.Source != model.OriginGovernanceSourceSystemSync {
			t.Fatalf("%s %s should be pending_confirmation/system_sync: %+v", dialect, field, o)
		}
	}
	review := byField["review"]
	if review.ConfirmationState != model.GovernanceStateUnclassified || review.Source != nil {
		t.Fatalf("%s review should be unclassified: %+v", dialect, review)
	}
	var link model.DatasetLink
	if err := gdb.Where("id = ?", "legacy-1").First(&link).Error; err != nil {
		t.Fatal(err)
	}
	if link.GovernanceVersion != 0 || link.ValidityMode != model.ValidityModeUnset {
		t.Fatalf("%s legacy link governance columns mismatch: version=%d mode=%q", dialect, link.GovernanceVersion, link.ValidityMode)
	}
	if link.Sensitivity != "confidential" || link.BusinessDomain != "finance" || link.ExpiresAt == nil {
		t.Fatalf("%s backfill must preserve legacy business columns: %+v", dialect, link)
	}
	var permCount int64
	if err := gdb.Model(&model.Permission{}).
		Where("action = ? AND resource = ?", "confirm:own", "knowledge-lifecycle").Count(&permCount).Error; err != nil {
		t.Fatal(err)
	}
	if permCount < 3 {
		t.Fatalf("%s expected confirm:own permission rows for at least 3 roles, got %d", dialect, permCount)
	}
}

func confirmSensitivityOrigin(t *testing.T, gdb *gorm.DB, dialect string, now time.Time) {
	t.Helper()
	if err := gdb.Exec(`UPDATE rgx_asset_governance_origin
		SET confirmation_state = 'confirmed', source = 'manual', confirmed_by = 'u1', confirmed_at = ?, confirm_reason = 'manual confirm'
		WHERE tenant_id = 'tenant-bf' AND asset_id = 'legacy-1' AND field = 'sensitivity'`, now).Error; err != nil {
		t.Fatalf("%s confirm origin for idempotency test: %v", dialect, err)
	}
}

func assertBackfillPreserved(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	var count int64
	if err := gdb.Model(&model.AssetGovernanceOrigin{}).
		Where("tenant_id = ? AND asset_type = ? AND asset_id = ?", "tenant-bf", "dataset", "legacy-1").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("%s re-run duplicated origins: %d", dialect, count)
	}
	var confirmed model.AssetGovernanceOrigin
	if err := gdb.Where("tenant_id = ? AND asset_id = ? AND field = ?", "tenant-bf", "legacy-1", "sensitivity").First(&confirmed).Error; err != nil {
		t.Fatal(err)
	}
	if confirmed.ConfirmationState != model.GovernanceStateConfirmed || confirmed.ConfirmReason == nil || *confirmed.ConfirmReason != "manual confirm" {
		t.Fatalf("%s re-run overwrote user confirmation: %+v", dialect, confirmed)
	}
	var permCount int64
	if err := gdb.Model(&model.Permission{}).
		Where("action = ? AND resource = ?", "confirm:own", "knowledge-lifecycle").Count(&permCount).Error; err != nil {
		t.Fatal(err)
	}
	if permCount < 3 {
		t.Fatalf("%s re-run expected confirm:own rows for at least 3 roles, got %d", dialect, permCount)
	}
}

package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func approvalObjectIDWidth230(t *testing.T, gdb *gorm.DB, dialect string) int64 {
	t.Helper()
	var width int64
	var query string
	switch dialect {
	case "postgres":
		query = `SELECT character_maximum_length FROM information_schema.columns
			WHERE table_name = 'rgx_approval' AND column_name = 'object_id'`
	case "mysql":
		query = `SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.columns
			WHERE table_schema = DATABASE() AND table_name = 'rgx_approval' AND column_name = 'object_id'`
	default:
		t.Fatalf("unsupported dialect %q", dialect)
	}
	if err := gdb.Raw(query).Scan(&width).Error; err != nil {
		t.Fatalf("read object_id width: %v", err)
	}
	return width
}

func TestMigrationV230ApprovalObjectIDWidthSQLite(t *testing.T) {
	gdb := openMigratedSQLite(t, "approval-object-id-v230.db")
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v230: %v", err)
	}
	var count int64
	if err := gdb.Model(&model.SchemaVersion{}).Where("version = ?", 230).Count(&count).Error; err != nil {
		t.Fatalf("count schema version 230: %v", err)
	}
	if count != 1 {
		t.Fatalf("schema version 230 rows = %d, want 1", count)
	}
	if LatestMigrationVersion() != 235 {
		t.Fatalf("latest migration = %d, want 235", LatestMigrationVersion())
	}
	if err := applyApprovalObjectIDWidthMigration(gdb); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
}

func TestMigrationV230ApprovalObjectIDWidthMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	// The shared Approval model carries `default:'{}'` on its TEXT columns for
	// SQLite/PostgreSQL. MySQL rejects defaults on TEXT columns, so this
	// dialect contract builds the legacy table directly (MySQL is not a runtime
	// driver here; the contract exercises migration 230's MODIFY branch).
	if err := gdb.Exec(`CREATE TABLE rgx_approval (
		id VARCHAR(32) PRIMARY KEY,
		tenant_id VARCHAR(32) NOT NULL,
		request_no VARCHAR(64) NOT NULL,
		object_type VARCHAR(64) NOT NULL,
		object_id VARCHAR(64) NOT NULL,
		action VARCHAR(64) NOT NULL,
		title VARCHAR(255) NOT NULL,
		reason TEXT,
		payload_json TEXT NOT NULL,
		snapshot_json TEXT NOT NULL,
		target_tenant_id VARCHAR(32) NOT NULL DEFAULT '',
		resource_version VARCHAR(128) NOT NULL DEFAULT '',
		approval_action_hash VARCHAR(80) NOT NULL DEFAULT '',
		status VARCHAR(32) NOT NULL DEFAULT 'pending_approval',
		policy_id VARCHAR(32) NOT NULL,
		policy_version BIGINT NOT NULL DEFAULT 1,
		current_step INT NOT NULL DEFAULT 1,
		requester_id VARCHAR(32) NOT NULL,
		idempotency_key VARCHAR(128) NOT NULL,
		expires_at DATETIME(3) NOT NULL,
		submitted_at DATETIME(3) NULL,
		decided_at DATETIME(3) NULL,
		executed_at DATETIME(3) NULL,
		result_json TEXT NOT NULL,
		last_error TEXT,
		created_at DATETIME(3) NULL,
		updated_at DATETIME(3) NULL
	)`).Error; err != nil {
		t.Fatalf("create legacy approval table: %v", err)
	}
	if got := approvalObjectIDWidth230(t, gdb, "mysql"); got != 64 {
		t.Fatalf("legacy width = %d, want 64", got)
	}
	if err := applyApprovalObjectIDWidthMigration(gdb); err != nil {
		t.Fatalf("migrate v230 mysql: %v", err)
	}
	if got := approvalObjectIDWidth230(t, gdb, "mysql"); got != 255 {
		t.Fatalf("widened width = %d, want 255", got)
	}
	objectID := "user|11111111111111111111111111111111|dataset|dataset|22222222222222222222222222222222|allow"
	if err := gdb.Exec(`INSERT INTO rgx_approval
		(id, tenant_id, request_no, object_type, object_id, action, title,
		 payload_json, snapshot_json, status, policy_id, requester_id, idempotency_key,
		 expires_at, result_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"approval-width-probe", "tenant-width-probe", "APR-WIDTH-1",
		"data-scope-grant", objectID, "grant", "width probe",
		"{}", "{}", "pending_approval", "policy-1", "actor-1", "width-probe",
		time.Now().UTC().Add(time.Hour), "{}").Error; err != nil {
		t.Fatalf("insert long object_id after widening: %v", err)
	}
	var stored string
	if err := gdb.Raw("SELECT object_id FROM rgx_approval WHERE id = ?", "approval-width-probe").Scan(&stored).Error; err != nil {
		t.Fatalf("read long object_id: %v", err)
	}
	if stored != objectID {
		t.Fatalf("stored object_id = %q, want %q", stored, objectID)
	}
}

func TestMigrationV230ApprovalObjectIDWidthPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 229); err != nil {
		t.Fatalf("migrate to 229: %v", err)
	}
	if err := gdb.Exec("ALTER TABLE rgx_approval ALTER COLUMN object_id TYPE varchar(64)").Error; err != nil {
		t.Fatalf("shrink object_id to legacy width: %v", err)
	}
	m, ok := migrationByName("approval_object_id_width")
	if !ok || m.Version != 230 {
		t.Fatalf("migration 230 not registered")
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := m.Migrate(tx); err != nil {
			return err
		}
		return tx.Create(&model.SchemaVersion{Version: m.Version, AppliedAt: time.Now().UTC()}).Error
	}); err != nil {
		t.Fatalf("migrate v230 postgres: %v", err)
	}
	if got := approvalObjectIDWidth230(t, gdb, "postgres"); got != 255 {
		t.Fatalf("widened width = %d, want 255", got)
	}
	objectID := "user|11111111111111111111111111111111|dataset|dataset|22222222222222222222222222222222|allow"
	row := model.Approval{
		ID: "approval-width-probe", TenantID: "tenant-width-probe", RequestNo: "APR-WIDTH-1",
		ObjectType: "data-scope-grant", ObjectID: objectID, Action: "grant", Title: "width probe",
		PayloadJSON: "{}", SnapshotJSON: "{}", Status: "pending_approval", PolicyID: "policy-1",
		RequesterID: "actor-1", IdempotencyKey: "width-probe", ExpiresAt: time.Now().UTC().Add(time.Hour),
		ResultJSON: "{}",
	}
	if err := gdb.Create(&row).Error; err != nil {
		t.Fatalf("insert long object_id after widening: %v", err)
	}
}

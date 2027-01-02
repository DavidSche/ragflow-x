package db

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func assertDataScopePreActivationWindowV231(t *testing.T, gdb *gorm.DB, dialect string) {
	t.Helper()
	if !dialectTableExists(t, gdb, dialect, "rgx_data_scope_pre_activation_window") {
		t.Fatalf("migration 231 missing window table on %s", dialect)
	}
	for _, col := range []string{"tenant_id", "owner", "deadline", "approval_id", "reason", "created_by", "created_at", "updated_by", "updated_at"} {
		if !dialectColumnExists(t, gdb, dialect, "rgx_data_scope_pre_activation_window", col) {
			t.Fatalf("migration 231 missing column %s on %s", col, dialect)
		}
	}
}

func TestMigrationV231DataScopePreActivationWindowSQLite(t *testing.T) {
	gdb := openFreshSQLiteAtVersion(t, "ds-pre-activation-v231.db", 230)
	if err := MigrateTo(gdb, 230); err != nil {
		t.Fatalf("migrate to 230: %v", err)
	}
	if dialectTableExists(t, gdb, "sqlite", "rgx_data_scope_pre_activation_window") {
		t.Fatal("window table exists before migration 231")
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v231: %v", err)
	}
	assertMigrationVersionsTo(t, gdb, 231)
	assertDataScopePreActivationWindowV231(t, gdb, "sqlite")
	now := time.Now().UTC()
	row := &model.DataScopePreActivationWindow{
		TenantID: "tenant-window-1", Owner: "owner-1", Deadline: now.Add(24 * time.Hour),
		ApprovalID: "approval-window-1", Reason: "test", CreatedBy: "actor-1", CreatedAt: now, UpdatedBy: "actor-1", UpdatedAt: now,
	}
	if err := gdb.Create(row).Error; err != nil {
		t.Fatalf("insert window row: %v", err)
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("idempotent migrate v231: %v", err)
	}
	var got model.DataScopePreActivationWindow
	if err := gdb.Where("tenant_id = ?", row.TenantID).Take(&got).Error; err != nil {
		t.Fatalf("read window row after rerun: %v", err)
	}
	if got.Owner != "owner-1" || got.ApprovalID != "approval-window-1" {
		t.Fatalf("window row changed after rerun: %+v", got)
	}
}

func TestMigrationV231DataScopePreActivationWindowMySQL(t *testing.T) {
	gdb := openIsolatedMySQLDB(t)
	if err := gdb.AutoMigrate(&model.SchemaVersion{}); err != nil {
		t.Fatalf("create mysql schema version table: %v", err)
	}
	runNamedMigration(t, gdb, "data_scope_pre_activation_window", "mysql", true)
	assertMigrationVersionsTo(t, gdb, 231)
	assertDataScopePreActivationWindowV231(t, gdb, "mysql")
	if err := gdb.Create(&model.DataScopePreActivationWindow{
		TenantID: "tenant-window-1", Owner: "owner-1", Deadline: time.Now().UTC().Add(24 * time.Hour),
		ApprovalID: "approval-window-1", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("mysql insert window row: %v", err)
	}
	runNamedMigration(t, gdb, "data_scope_pre_activation_window", "mysql", false)
	assertDataScopePreActivationWindowV231(t, gdb, "mysql")
}

func TestMigrationV231DataScopePreActivationWindowPostgres(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := MigrateTo(gdb, 230); err != nil {
		t.Fatalf("migrate to 230: %v", err)
	}
	if dialectTableExists(t, gdb, "postgres", "rgx_data_scope_pre_activation_window") {
		t.Fatal("window table exists before migration 231")
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate v231: %v", err)
	}
	assertMigrationVersionsTo(t, gdb, 231)
	assertDataScopePreActivationWindowV231(t, gdb, "postgres")
	if err := gdb.Create(&model.DataScopePreActivationWindow{
		TenantID: "tenant-window-1", Owner: "owner-1", Deadline: time.Now().UTC().Add(24 * time.Hour),
		ApprovalID: "approval-window-1", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("postgres insert window row: %v", err)
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("idempotent migrate v231: %v", err)
	}
	assertDataScopePreActivationWindowV231(t, gdb, "postgres")
}

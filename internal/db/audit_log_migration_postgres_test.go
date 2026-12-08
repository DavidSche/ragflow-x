package db

import (
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// TestAuditLogResourceIDWidthPostgreSQL proves the widening on the driver that
// enforces it.
//
// The SQLite guard next door reads the model tag, which catches a shrink but not a
// database migrated before the widening landed: the tag would say 255 while the
// physical column is still 64, and SQLite would never notice. So this reads the
// catalogue and then writes a real connector source key through GORM — the
// catalogue is the fact, the insert is the consequence.
func TestAuditLogResourceIDWidthPostgreSQL(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	key := "connector:" + strings.Repeat("a", 32) + ":postgresql:rgx_src:id=3.md"
	var width *int
	row := gdb.Raw(`SELECT character_maximum_length FROM information_schema.columns
		WHERE table_name = 'rgx_audit_log' AND column_name = 'resource_id'`).Row()
	if err := row.Scan(&width); err != nil {
		t.Fatalf("rgx_audit_log.resource_id is missing: %v", err)
	}
	if width == nil {
		t.Fatal("rgx_audit_log.resource_id has no declared width")
	}
	if *width < len(key) {
		t.Fatalf("rgx_audit_log.resource_id is varchar(%d), a connector source key is %d bytes", *width, len(key))
	}

	entry := model.AuditLog{
		ID: id.New(), TenantID: id.New(), UserID: "system", Action: "dataset.document.incremental.changed",
		Resource: "document", ResourceID: key, At: time.Now().UTC(),
	}
	if err := gdb.Create(&entry).Error; err != nil {
		t.Fatalf("an audit row must accept its own resource id (%d bytes): %v", len(key), err)
	}
	var stored string
	if err := gdb.Model(&model.AuditLog{}).Where("id = ?", entry.ID).Pluck("resource_id", &stored).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if stored != key {
		t.Fatalf("resource_id round-trip = %q, want %q", stored, key)
	}
}

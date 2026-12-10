package db

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// doc/410 §4.3/§11.2: migration 211 adds the re-key approval column and must
// change nothing else. The two "nothing else" claims are the ones a release can
// silently break:
//
//   - `spec_json` stays byte-for-byte what it was. Rewriting it into the v2 shape
//     here would re-key every existing binding on upgrade — a knowledge base
//     changing document identity because a binary was deployed.
//   - `rekey_approved_at` stays NULL. Backfilling it would pre-authorize the next
//     run to retire every document under the old keys, which is the one action
//     that needs a human.
func TestConnectorRekeyMigrationAddsApprovalOnly(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "connector-rekey.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := gdb.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := MigrateTo(gdb, 210); err != nil {
		t.Fatalf("migrate to 210: %v", err)
	}
	const spec = `{"database":"rgx_src","host":"db.test","port":5432,"primary_key":["id"],` +
		`"schema":"public","table":"kb_articles","table_scope":"public.kb_articles"}`
	const cursor = `{"postgresql:rgx_src:id=1":"9"}`
	if err := gdb.Exec(`INSERT INTO rgx_connector
		(id, tenant_id, name, provider, target_dataset_id, spec_json, credential_crypted,
		 has_credential, cursor_json, schedule_kind, schedule_value, schedule_tz_offset_min,
		 sensitive, enabled, status, last_run_status, created_by)
		VALUES ('c-legacy', 'tenant-a', 'legacy', 'postgresql', 'ds-1', ?, '', 0, ?,
		        'manual', 0, 480, 0, 1, 'idle', '', 'legacy')`, spec, cursor).Error; err != nil {
		t.Fatalf("seed legacy connector: %v", err)
	}

	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}

	var row struct {
		SpecJSON        string
		CursorJSON      string
		RekeyApprovedAt *string
	}
	if err := gdb.Raw(`SELECT spec_json, cursor_json, rekey_approved_at FROM rgx_connector WHERE id = 'c-legacy'`).
		Scan(&row).Error; err != nil {
		t.Fatalf("read migrated connector: %v", err)
	}
	if row.SpecJSON != spec {
		t.Fatalf("spec_json was rewritten by the migration:\n got %s\nwant %s", row.SpecJSON, spec)
	}
	if row.CursorJSON != cursor {
		t.Fatalf("cursor_json changed by the migration: got %s", row.CursorJSON)
	}
	if row.RekeyApprovedAt != nil {
		t.Fatalf("rekey_approved_at backfilled to %q; nobody approved that migration", *row.RekeyApprovedAt)
	}

	if err := Migrate(gdb); err != nil {
		t.Fatalf("migration 211 must be idempotent: %v", err)
	}
}

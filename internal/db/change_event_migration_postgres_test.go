package db

// The knowledge-update tables have to be proven on the driver production runs, not
// only on SQLite (doc/319 §9.3). Two facts are PostgreSQL-only:
//
//   - the partial unique indexes are created and *stay* partial. SQLite accepts the
//     same syntax, so a dropped `WHERE` would still pass the unit suite on SQLite if
//     the behaviour it loses were only observable under concurrent load. Here it is
//     observable directly: content and ACL must coexist, and two content events must
//     not.
//   - `size:64` / `size:16` are enforced as varchar widths. SQLite stores text
//     regardless, so an over-long `source_key_hash` or status would silently land.
//
// Skips without RGX_TEST_POSTGRES_DSN, like every other contract in this package.

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestChangeEventTablesPostgreSQL(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, table := range []interface{ TableName() string }{&model.ChangeEvent{}, &model.SourceEventHead{}} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("table %s is missing after migrate", table.TableName())
		}
	}
	for _, idx := range []string{
		"uk_rgx_source_event_head_source",
		"uk_rgx_change_event_idempotency",
		"uk_rgx_change_event_open_content",
		"uk_rgx_change_event_open_acl",
		"idx_rgx_change_event_claim",
	} {
		var predicate *string
		row := gdb.Raw(`SELECT indexdef FROM pg_indexes WHERE indexname = ?`, idx).Row()
		if err := row.Scan(&predicate); err != nil {
			t.Fatalf("index %s is missing: %v", idx, err)
		}
		if predicate == nil {
			t.Fatalf("index %s has no definition", idx)
		}
		// Reading the catalogue (instead of trusting the DDL we just sent) is what makes
		// "the index is partial" a fact rather than an intention.
		if idx == "uk_rgx_change_event_open_content" || idx == "uk_rgx_change_event_open_acl" {
			if !containsAll(*predicate, "WHERE", "open_dedupe_key IS NOT NULL") {
				t.Fatalf("index %s must be partial on the open key, got: %s", idx, *predicate)
			}
		}
	}

	now := time.Now().UTC()
	dataset, hash := id.New(), id.New()
	content := changeEventFixture(now, dataset, hash, model.ChangeOpUpsert, model.ChangeEventPending, "dedupe-a")
	if err := gdb.Create(&content).Error; err != nil {
		t.Fatalf("create content event: %v", err)
	}
	acl := changeEventFixture(now, dataset, hash, model.ChangeOpACLUpdate, model.ChangeEventPending, "dedupe-acl")
	if err := gdb.Create(&acl).Error; err != nil {
		t.Fatalf("an ACL update must coexist with an open content event: %v", err)
	}
	second := changeEventFixture(now, dataset, hash, model.ChangeOpDelete, model.ChangeEventPending, "dedupe-b")
	if err := gdb.Create(&second).Error; err == nil {
		t.Fatal("a second open content event must be refused by the partial unique index")
	}

	// The declared widths. A 65-character hash is not a hash the head table can be
	// keyed by, and PG says so instead of truncating.
	tooLong := changeEventFixture(now, id.New(), hash, model.ChangeOpUpsert, model.ChangeEventPending, "")
	tooLong.SourceKeyHash = string(make([]byte, 65))
	if err := gdb.Create(&tooLong).Error; err == nil {
		t.Fatal("source_key_hash must be bounded by its declared width on PostgreSQL")
	}
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		found := false
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

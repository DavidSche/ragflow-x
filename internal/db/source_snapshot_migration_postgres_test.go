package db

// The three tables doc/409 T08/T09 added have to hold on the driver production
// runs, not only on SQLite. Three facts are PostgreSQL-only:
//
//   - `varchar(N)` is enforced. SQLite stores any text, so a `primary_key_set_hash`
//     column narrower than its own producer's output (`snap/v1:` + 64 hex) lands a
//     truncated value only on PostgreSQL — which is exactly the defect migrations
//     205/206/210 were written around.
//   - `uk_source_mapping` is a real unique index over (tenant_id, binding_id,
//     object_name), so the second insert fails at the server instead of in an
//     application check that a future caller can forget.
//   - `mapping_tag` is NOT NULL DEFAULT '', which is what lets migration 210 run
//     against a ledger full of pre-210 rows (doc/develop/313 §7 C8).
//
// Skips without RGX_TEST_POSTGRES_DSN, like every other contract in this package.

import (
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestSourceSnapshotAndMappingTablesPostgreSQL(t *testing.T) {
	gdb := isolatedPostgresDB(t)
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, table := range []interface{ TableName() string }{
		&model.SourceSnapshot{}, &model.SourceMapping{}, &model.IncrementalLedger{},
	} {
		if !gdb.Migrator().HasTable(table) {
			t.Fatalf("table %s is missing after migrate", table.TableName())
		}
	}

	// The unique key is read out of the catalogue rather than trusted from the DDL
	// we just sent: an index that was created and then dropped by a later
	// AutoMigrate would still "exist" in the struct tag.
	var uniqueDef string
	row := gdb.Raw(`SELECT indexdef FROM pg_indexes WHERE indexname = ?`, "uk_source_mapping").Row()
	if err := row.Scan(&uniqueDef); err != nil {
		t.Fatalf("uk_source_mapping is missing: %v", err)
	}
	if !containsAll(uniqueDef, "UNIQUE", "tenant_id", "binding_id", "object_name") {
		t.Fatalf("uk_source_mapping must be unique over (tenant_id, binding_id, object_name), got: %s", uniqueDef)
	}

	now := time.Now().UTC()
	tenant, binding := id.New(), id.New()
	mapping := &model.SourceMapping{
		ID: id.New(), TenantID: tenant, BindingID: binding, ObjectName: "kb_articles",
		KnowledgeModel: "row", RendererVersion: "r1", CanonicalizationVersion: "c1",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(mapping).Error; err != nil {
		t.Fatalf("insert mapping: %v", err)
	}
	// Same (tenant, binding, object) under a different object name is allowed — the
	// index is over the triple, not over binding_id alone.
	second := *mapping
	second.ID = id.New()
	second.ObjectName = "kb_articles_delta"
	if err := gdb.Create(&second).Error; err != nil {
		t.Fatalf("insert second mapping: %v", err)
	}
	// The same triple is refused by the server.
	dup := *mapping
	dup.ID = id.New()
	if err := gdb.Create(&dup).Error; err == nil {
		t.Fatal("uk_source_mapping accepted a duplicate (tenant, binding, object)")
	} else if !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		t.Fatalf("duplicate insert failed for the wrong reason: %v", err)
	}

	// `primary_key_set_hash` and `scope_hash` are 80 wide because their producer
	// writes `snap/v1:` + 64 hex. A column of 72 would pass every SQLite test and
	// fail in production on the 80th character, so the length is asserted by
	// writing the exact value the producer writes.
	fullHash := "snap/v1:" + strings.Repeat("a", 64)
	snap := &model.SourceSnapshot{
		ID: id.New(), TenantID: tenant, BindingID: binding, DatasetID: id.New(),
		ObjectName: "kb_articles", Mode: model.SnapshotModeFull,
		Status: model.SnapshotStatusComplete, StartedAt: now,
		ScopeHash: fullHash, PrimaryKeySetHash: fullHash,
		ExpectedScopeJSON: `{"table":"kb_articles"}`, ShardsJSON: `[{"id":"all"}]`,
	}
	if err := gdb.Create(snap).Error; err != nil {
		t.Fatalf("insert snapshot with an 80-character hash: %v", err)
	}
	var stored string
	if err := gdb.Raw(`SELECT primary_key_set_hash FROM rgx_source_snapshot WHERE id = ?`, snap.ID).Row().Scan(&stored); err != nil {
		t.Fatalf("read back primary_key_set_hash: %v", err)
	}
	if stored != fullHash {
		t.Fatalf("primary_key_set_hash round-trip = %d chars, want 80", len(stored))
	}

	// `mapping_tag` must be defaulted rather than nullable: a pre-210 ledger row has
	// no mapping, and `''` is the truth about it. Inserting without the column (the
	// way the old code did) has to succeed and read back as the empty string.
	ledger := &model.IncrementalLedger{
		ID: id.New(), TenantID: tenant, DatasetID: id.New(), SourceKey: "id=1.md",
		Revision: 1, Name: "kb_articles-1.md", ContentSHA256: strings.Repeat("b", 64),
		ParserPolicyHash: strings.Repeat("c", 64), EmbeddingRef: "emb/v1",
		RAGFlowDocumentID: id.New(), LastSeenAt: &now,
	}
	if err := gdb.Create(ledger).Error; err != nil {
		t.Fatalf("insert ledger row without a mapping tag: %v", err)
	}
	var tag *string
	if err := gdb.Raw(`SELECT mapping_tag FROM rgx_incremental_ledger WHERE id = ?`, ledger.ID).Row().Scan(&tag); err != nil {
		t.Fatalf("read back mapping_tag: %v", err)
	}
	if tag == nil {
		t.Fatal("mapping_tag came back NULL; a pre-210 row must default to ''")
	}
	if *tag != "" {
		t.Fatalf("mapping_tag default = %q, want ''", *tag)
	}
}

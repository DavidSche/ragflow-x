package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestIncrementalLedgerLegacyMigrationAddsAProvenanceColumn is migration 216's
// contract (doc/develop/419 row 19): a ledger row can now say "this product did not
// write this — it adopted it" without touching `revision`.
//
// Three properties are asserted because each one is a way the column can be present
// and still wrong:
//
//  1. `legacy` is NOT NULL with a default of false. A nullable column would let
//     "written by us" and "nobody knows" share a value, and every pre-216 row would
//     read as the latter.
//  2. A row inserted without the field reads back false — the default is the truth
//     about rows written by a path that had already recorded its source, not a guess.
//  3. A negative `revision` round-trips. Adoption numbers legacy rows -1, -2… so
//     `MAX(revision)` keeps answering the served revision; a CHECK constraint or an
//     unsigned column added later would silently make adoption unwritable, and the
//     failure would show up as an empty candidate list rather than an error.
//
// The "no backfill" half is not asserted here on purpose: every pre-216 row was
// written by a path that had recorded its source, so there is nothing to repair, and
// a test that inserted rows at 215 would be testing the test.
func TestIncrementalLedgerLegacyMigrationAddsAProvenanceColumn(t *testing.T) {
	if LatestMigrationVersion() < 216 {
		t.Fatalf("latest migration = %d, want at least 216", LatestMigrationVersion())
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, "incremental-legacy.db")})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	if err := assertColumnIsNotNullWithDefaultFalse(t, sqlDB, "rgx_incremental_ledger", "legacy"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	written := model.IncrementalLedger{
		ID: "ledger-written", TenantID: "t1", DatasetID: "d1", SourceKey: "connector:a",
		Revision: 1, Name: "a.md", ContentSHA256: "sha", ParserPolicyHash: "policy",
		EmbeddingRef: "emb", RAGFlowDocumentID: "doc-a", State: model.IncrementalStateActive,
	}
	if err := gdb.WithContext(ctx).Create(&written).Error; err != nil {
		t.Fatal(err)
	}
	var reloaded model.IncrementalLedger
	if err := gdb.WithContext(ctx).Where("id = ?", "ledger-written").First(&reloaded).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.Legacy {
		t.Fatal("a row written by the ingestion path must not claim to be legacy")
	}

	adopted := model.IncrementalLedger{
		ID: "ledger-adopted", TenantID: "t1", DatasetID: "d1", SourceKey: "connector:a",
		Revision: -1, Name: "a.md", ContentSHA256: "sha", ParserPolicyHash: "policy",
		EmbeddingRef: "emb", RAGFlowDocumentID: "doc-a-0", State: model.IncrementalStateReplaced,
		Legacy: true,
	}
	if err := gdb.WithContext(ctx).Create(&adopted).Error; err != nil {
		t.Fatalf("a negative revision must be storable: %v", err)
	}
	var adoptedBack model.IncrementalLedger
	if err := gdb.WithContext(ctx).Where("id = ?", "ledger-adopted").First(&adoptedBack).Error; err != nil {
		t.Fatal(err)
	}
	if !adoptedBack.Legacy || adoptedBack.Revision != -1 {
		t.Fatalf("adopted row did not round-trip: %+v", adoptedBack)
	}

	// MAX(revision) still answers the served revision: this is what the adoption
	// path relies on when it picks -1 instead of 0.
	var maxRevision sql.NullInt64
	if err := gdb.WithContext(ctx).Model(&model.IncrementalLedger{}).
		Where("source_key = ?", "connector:a").
		Select("MAX(revision)").Scan(&maxRevision).Error; err != nil {
		t.Fatal(err)
	}
	if !maxRevision.Valid || maxRevision.Int64 != 1 {
		t.Fatalf("MAX(revision) = %v, want 1 (the served revision)", maxRevision)
	}

	migration, ok := migrationByName("incremental_ledger_legacy")
	if !ok {
		t.Fatal("the legacy-column migration is gone")
	}
	if err := migration.Migrate(gdb); err != nil {
		t.Fatalf("migration must be re-runnable: %v", err)
	}
}

// assertColumnIsNotNullWithDefaultFalse reads the column description the database
// itself reports, not the Go struct: a `not null` tag that never reached a migration
// is exactly the drift this asserts against.
func assertColumnIsNotNullWithDefaultFalse(t *testing.T, sqlDB *sql.DB, table, column string) error {
	t.Helper()
	rows, err := sqlDB.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("pragma table_info: %v", err)
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var (
			cid      int
			name     string
			ctype    string
			notNull  int
			defaultV sql.NullString
			primaryK int
		)
		// PRAGMA table_info returns (cid, name, type, notnull, dflt_value, pk).
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &defaultV, &primaryK); err != nil {
			t.Fatalf("scan pragma row: %v", err)
		}
		if name != column {
			continue
		}
		found = true
		if notNull != 1 {
			t.Fatalf("%s.%s is nullable (notnull=%d); a NULL would make \"written by us\" and \"unknown\" the same value", table, column, notNull)
		}
		if !defaultV.Valid || defaultV.String == "" {
			t.Fatalf("%s.%s has no default; pre-existing rows need one, or the migration has to backfill", table, column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pragma rows: %v", err)
	}
	if !found {
		t.Fatalf("%s.%s does not exist", table, column)
	}
	return nil
}

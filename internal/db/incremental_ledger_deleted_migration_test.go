package db

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestIncrementalLedgerDeletedStateMigrationRepairsCompletedDeletions is the A5
// half of doc/350 §2: the write path was fixed, but the rows it had already
// written are still expired tombstones, and those rows are what keep a document
// undeletable. The migration must move exactly the rows the old writer marked as
// completed deletions and must leave a genuine observation-window tombstone
// alone — that one is still a governance question.
func TestIncrementalLedgerDeletedStateMigrationRepairsCompletedDeletions(t *testing.T) {
	if LatestMigrationVersion() < 197 {
		t.Fatalf("latest migration = %d, want at least 197", LatestMigrationVersion())
	}
	gdb, err := Open(config.Database{Driver: "sqlite", DSN: migratedTestDSN(t, "incremental-deleted.db")})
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

	ctx := context.Background()
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	future := now.Add(model.IncrementalTombstoneObservation)
	rows := []model.IncrementalLedger{
		{
			// What the old delete path wrote: state=tombstone, purge deadline = now.
			ID: "ledger-done", TenantID: "t1", DatasetID: "d1", SourceKey: "connector:a",
			Revision: 1, Name: "a.md", ContentSHA256: "sha", ParserPolicyHash: "policy",
			EmbeddingRef: "emb", RAGFlowDocumentID: "doc-a", State: model.IncrementalStateTombstone,
			FailureReason: "approved document deletion completed", TombstonedAt: &past, PurgeAfterAt: &past,
		},
		{
			// A real removal waiting out its observation window.
			ID: "ledger-window", TenantID: "t1", DatasetID: "d1", SourceKey: "connector:b",
			Revision: 1, Name: "b.md", ContentSHA256: "sha", ParserPolicyHash: "policy",
			EmbeddingRef: "emb", RAGFlowDocumentID: "doc-b", State: model.IncrementalStateTombstone,
			FailureReason: "source removed from snapshot", TombstonedAt: &past, PurgeAfterAt: &future,
		},
	}
	for _, row := range rows {
		if err := gdb.WithContext(ctx).Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	migration := migrations[len(migrations)-1]
	if migration.Name != "incremental_ledger_deleted_state" {
		t.Fatalf("last migration is %q, expected the deleted-state repair", migration.Name)
	}
	if err := migration.Migrate(gdb); err != nil {
		t.Fatalf("run repair: %v", err)
	}

	var repaired model.IncrementalLedger
	if err := gdb.WithContext(ctx).Where("id = ?", "ledger-done").First(&repaired).Error; err != nil {
		t.Fatal(err)
	}
	if repaired.State != model.IncrementalStateDeleted {
		t.Fatalf("completed deletion should be state=deleted, got %q", repaired.State)
	}
	if repaired.PurgeAfterAt != nil {
		t.Fatalf("state=deleted carries no purge deadline, got %v", repaired.PurgeAfterAt)
	}

	var untouched model.IncrementalLedger
	if err := gdb.WithContext(ctx).Where("id = ?", "ledger-window").First(&untouched).Error; err != nil {
		t.Fatal(err)
	}
	if untouched.State != model.IncrementalStateTombstone || untouched.PurgeAfterAt == nil {
		t.Fatalf("observation-window tombstone must be left alone: %+v", untouched)
	}

	// A second run is a no-op: the repair selects on the old writer's marker.
	if err := migration.Migrate(gdb); err != nil {
		t.Fatalf("repair must be re-runnable: %v", err)
	}
}

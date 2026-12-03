package repository

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

// newPublishAttemptStore is a migrated SQLite store, enough for a query whose only
// predicate is `engine_phase`.
func newPublishAttemptStore(t *testing.T) Store {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "publish_attempt.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	store := NewStore(gdb)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestListVersionPublishAttemptsByEnginePhaseIsTheCleanupQueue pins what the sweep
// reads. Three properties matter, and each one is a way a "cleanup" can quietly
// become a no-op or a mass action:
//
//   - it returns *only* the requested step, because a row in `new_enabled` is an open
//     publish and disabling its previous document would act on an unfinished attempt;
//   - it does not take a tenant, because a publish that stopped halfway belongs to the
//     engine, and a debt scoped to "my" tenant would never be retried by a system job;
//   - an unknown step is an error, not an empty page: a typo would otherwise read as
//     "no debt", which is the one answer this query must never invent.
func TestListVersionPublishAttemptsByEnginePhaseIsTheCleanupQueue(t *testing.T) {
	ctx := context.Background()
	store := newPublishAttemptStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	seed := func(id, tenantID, phase string, updatedAt time.Time) {
		t.Helper()
		attempt := &model.VersionPublishAttempt{
			ID: id, TenantID: tenantID, LogicalDocumentID: "logical-" + id,
			NewVersionID: "version-" + id, State: model.VersionPublishCommitted,
			SourceStatus: model.DocumentVersionDraft, EnginePhase: phase,
			DesiredMetadata: "{}", RollbackMetadata: "{}",
			CreatedAt: updatedAt, UpdatedAt: updatedAt,
		}
		if err := store.CreateVersionPublishAttempt(ctx, attempt); err != nil {
			t.Fatalf("seed attempt %s: %v", id, err)
		}
	}
	seed("a", "tenant-1", model.VersionPublishStepOldCleanupPending, now.Add(-3*time.Minute))
	seed("b", "tenant-2", model.VersionPublishStepOldCleanupPending, now.Add(-2*time.Minute))
	seed("c", "tenant-1", model.VersionPublishStepOldCleanupPending, now.Add(-time.Minute))
	seed("d", "tenant-1", model.VersionPublishStepOldDisabled, now.Add(-4*time.Minute))
	seed("e", "tenant-1", model.VersionPublishStepNewEnabled, now.Add(-5*time.Minute))

	pending, err := store.ListVersionPublishAttemptsByEnginePhase(ctx, model.VersionPublishStepOldCleanupPending, 10)
	if err != nil {
		t.Fatalf("list pending cleanup: %v", err)
	}
	if len(pending) != 3 {
		t.Fatalf("pending rows = %d, want the three old_cleanup_pending attempts", len(pending))
	}
	for _, attempt := range pending {
		if attempt.EnginePhase != model.VersionPublishStepOldCleanupPending {
			t.Fatalf("query returned a %q row", attempt.EnginePhase)
		}
	}
	// Oldest first: the debt that has waited longest is retried first, and a batch
	// limit then cannot starve the same row forever.
	if pending[0].ID != "a" || pending[1].ID != "b" || pending[2].ID != "c" {
		t.Fatalf("cleanup order = %s,%s,%s", pending[0].ID, pending[1].ID, pending[2].ID)
	}
	limited, err := store.ListVersionPublishAttemptsByEnginePhase(ctx, model.VersionPublishStepOldCleanupPending, 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("limited cleanup rows = %d err=%v", len(limited), err)
	}
	if _, err := store.ListVersionPublishAttemptsByEnginePhase(ctx, "old_cleanup", 10); err == nil {
		t.Fatal("an unknown engine phase must be refused, not answered with an empty page")
	}
	settled, err := store.ListVersionPublishAttemptsByEnginePhase(ctx, model.VersionPublishStepOldDisabled, 10)
	if err != nil || len(settled) != 1 || settled[0].ID != "d" {
		t.Fatalf("settled rows = %+v err=%v", settled, err)
	}
}

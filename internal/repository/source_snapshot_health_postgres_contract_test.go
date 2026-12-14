package repository

// `SourceSnapshotHealth` is dialect-sensitive in the two places the SQLite suite cannot see:
//
//   - `MAX(...) OVER (PARTITION BY ...)` returns an aggregate-typed value. On PostgreSQL that
//     arrives as a `time.Time`; on SQLite GORM hands back the driver's text. If the parse is
//     wrong on one dialect the column is silently nil, and nil here reads as "this binding has
//     never completed" — which is a *reading*, published as a critical `never_complete` series,
//     not an error anyone would notice in a test that only asserted the status.
//   - the `ROW_NUMBER()` tie-break and the `started_at DESC` ordering compare a real timestamp
//     on PostgreSQL. A fixture inserted in chronological order cannot tell "ordered by the
//     clock" from "ordered by insertion", so the rows here go in newest-first.
//
// The status predicate inside the CASE is the third thing this pins: an implementation using
// `MAX(finished_at)` without `status = 'complete'` would report the aborted row's finish and
// make a binding that cannot prove anything look perfectly fresh.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestSourceSnapshotHealthOnPostgreSQL(t *testing.T) {
	contractStore := newPostgresContractStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	insert := func(snap *model.SourceSnapshot) {
		t.Helper()
		if err := contractStore.CreateSourceSnapshot(ctx, snap); err != nil {
			t.Fatalf("insert %s/%s at %s: %v", snap.TenantID, snap.BindingID, snap.StartedAt, err)
		}
	}

	// Newest row first, proof last: insertion-order ranking would report the old proof as the
	// current status.
	insert(statusSnapshot("tenant-a", "b1", model.SnapshotStatusAborted, now.Add(-time.Hour)))
	insert(completeSnapshot("tenant-a", "b1", now.Add(-11*time.Hour), now.Add(-10*time.Hour)))
	insert(statusSnapshot("tenant-a", "b1", model.SnapshotStatusFailed, now.Add(-20*time.Hour)))
	// A second completion, older than the one above: the *newest* complete proof must win.
	insert(completeSnapshot("tenant-a", "b1", now.Add(-30*time.Hour), now.Add(-29*time.Hour)))
	// Opened, never completed.
	insert(statusSnapshot("tenant-a", "b2", model.SnapshotStatusRunning, now.Add(-5*time.Hour)))
	// Same binding id under another tenant: its own reading, never merged into tenant-a's.
	insert(completeSnapshot("tenant-b", "b1", now.Add(-45*time.Minute), now.Add(-40*time.Minute)))

	health, err := contractStore.SourceSnapshotHealth(ctx)
	if err != nil {
		t.Fatalf("health on postgres: %v", err)
	}
	byKey := make(map[[2]string]SourceSnapshotHealth, len(health))
	for _, row := range health {
		byKey[[2]string{row.TenantID, row.BindingID}] = row
	}
	if len(byKey) != 3 {
		t.Fatalf("health rows = %d, want one per (tenant, binding): %+v", len(byKey), health)
	}

	a := byKey[[2]string{"tenant-a", "b1"}]
	if a.Status != model.SnapshotStatusAborted {
		t.Fatalf("tenant-a/b1 status = %q, want aborted (the newest row)", a.Status)
	}
	if !a.StartedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("tenant-a/b1 started_at = %s, want the newest row's %s", a.StartedAt, now.Add(-time.Hour))
	}
	if a.LastComplete == nil {
		// This is the failure mode that matters: an unparsed aggregate reads as "never
		// proved anything", which the metrics layer publishes as a critical alert.
		t.Fatal("tenant-a/b1 last_complete is nil on PostgreSQL: the windowed MAX did not parse")
	}
	if !a.LastComplete.Equal(now.Add(-10 * time.Hour)) {
		t.Fatalf("tenant-a/b1 last_complete = %s, want the newest complete finish %s", a.LastComplete, now.Add(-10*time.Hour))
	}

	b := byKey[[2]string{"tenant-a", "b2"}]
	if b.Status != model.SnapshotStatusRunning || b.LastComplete != nil {
		t.Fatalf("tenant-a/b2 = %+v, want running with no completion", b)
	}

	other := byKey[[2]string{"tenant-b", "b1"}]
	if other.LastComplete == nil || !other.LastComplete.Equal(now.Add(-40*time.Minute)) {
		t.Fatalf("tenant-b/b1 last_complete = %v, want its own finish", other.LastComplete)
	}
}

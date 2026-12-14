package repository

// doc/409 T12 reads two facts about the proof table, and both have a way of being quietly
// wrong that no HTTP test would catch:
//
//   - *which* row represents a binding. Ranking by insertion order passes every fixture
//     that inserts chronologically (the normal case), and breaks exactly when a retried run
//     is created after a newer one — the reason `LatestSourceSnapshot` orders by `started_at`,
//     and the reason a row here is inserted out of order on purpose.
//   - *which* completion the lag refers to. The newest row can be an abort; the proof it must
//     report is the newest `complete` one, which may be days older. A `MAX(finished_at)`
//     without the status predicate would report the aborted row's finish and make a source
//     that can never prove anything look fresh.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func completeSnapshot(tenantID, bindingID string, started, finished time.Time) *model.SourceSnapshot {
	snap := snapshotFixture(tenantID, bindingID, "orders", started)
	snap.Status = model.SnapshotStatusComplete
	snap.FinishedAt = &finished
	return snap
}

func statusSnapshot(tenantID, bindingID, status string, started time.Time) *model.SourceSnapshot {
	snap := snapshotFixture(tenantID, bindingID, "orders", started)
	snap.Status = status
	finished := started.Add(time.Minute)
	snap.FinishedAt = &finished
	return snap
}

func TestSourceSnapshotHealthReportsNewestRowAndNewestProof(t *testing.T) {
	ctx := context.Background()
	s, _ := newSourceSnapshotRepoStore(t)
	now := time.Now().UTC()

	// binding-a: the newest run aborted; the proof it still holds is 10 hours old. Inserted
	// newest-first so an implementation ranking by insertion order reports the old proof as
	// the current status.
	if err := s.CreateSourceSnapshot(ctx, statusSnapshot("tenant-a", "binding-a", model.SnapshotStatusAborted, now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSourceSnapshot(ctx, completeSnapshot("tenant-a", "binding-a", now.Add(-11*time.Hour), now.Add(-10*time.Hour))); err != nil {
		t.Fatal(err)
	}
	// binding-b: opened scans, never completed one.
	if err := s.CreateSourceSnapshot(ctx, statusSnapshot("tenant-a", "binding-b", model.SnapshotStatusFailed, now.Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSourceSnapshot(ctx, statusSnapshot("tenant-a", "binding-b", model.SnapshotStatusRunning, now.Add(-4*time.Hour))); err != nil {
		t.Fatal(err)
	}
	// The same binding id under another tenant is a different binding: the group key carries
	// the tenant, and a cross-tenant merge would leak one workspace's reading into another.
	if err := s.CreateSourceSnapshot(ctx, statusSnapshot("tenant-b", "binding-a", model.SnapshotStatusComplete, now.Add(-30*time.Minute))); err != nil {
		t.Fatal(err)
	}

	health, err := s.SourceSnapshotHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byKey := make(map[[2]string]SourceSnapshotHealth, len(health))
	for _, row := range health {
		byKey[[2]string{row.TenantID, row.BindingID}] = row
	}
	if len(byKey) != 3 {
		t.Fatalf("health rows = %d, want one per (tenant, binding): %+v", len(byKey), health)
	}

	a := byKey[[2]string{"tenant-a", "binding-a"}]
	if a.Status != model.SnapshotStatusAborted {
		t.Fatalf("tenant-a/binding-a status = %q, want the newest row's aborted", a.Status)
	}
	if !a.StartedAt.Equal(now.Add(-time.Hour).Truncate(time.Second)) && a.StartedAt.Sub(now.Add(-time.Hour)) > time.Second {
		t.Fatalf("tenant-a/binding-a started_at = %s, want the newest row's", a.StartedAt)
	}
	if a.LastComplete == nil {
		t.Fatal("tenant-a/binding-a must report the complete proof it aborted past")
	}
	if got := a.LastComplete.Sub(now.Add(-10 * time.Hour)); got > time.Second || got < -time.Second {
		t.Fatalf("tenant-a/binding-a last_complete = %s, want 10h ago (not the aborted row)", a.LastComplete)
	}

	b := byKey[[2]string{"tenant-a", "binding-b"}]
	if b.Status != model.SnapshotStatusFailed {
		t.Fatalf("tenant-a/binding-b status = %q, want the newest row's failed", b.Status)
	}
	if b.LastComplete != nil {
		t.Fatalf("tenant-a/binding-b never completed, got last_complete %s", b.LastComplete)
	}

	other := byKey[[2]string{"tenant-b", "binding-a"}]
	if other.Status != model.SnapshotStatusComplete || other.LastComplete == nil {
		t.Fatalf("tenant-b/binding-a = %+v, want its own complete reading", other)
	}
	// tenant-b's completion is newer than tenant-a's; a cross-tenant MAX would have handed it
	// to tenant-a and made the aborted binding look healthy.
	if !a.LastComplete.Before(*other.LastComplete) {
		t.Fatalf("tenant-a last_complete %s is not older than tenant-b %s: the windows merged", a.LastComplete, other.LastComplete)
	}
}

func TestListEnabledConnectorSchedulesSkipsDisabledAndDeleted(t *testing.T) {
	ctx := context.Background()
	s := newConnectorRepoStore(t)

	enabled := connectorFixture("tenant-a", "enabled")
	disabled := connectorFixture("tenant-a", "disabled")
	disabled.Enabled = false
	deleted := connectorFixture("tenant-a", "deleted")
	for _, c := range []*model.Connector{enabled, disabled, deleted} {
		if err := s.CreateConnector(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DeleteConnector(ctx, "tenant-a", deleted.ID); err != nil {
		t.Fatal(err)
	}

	rows, err := s.ListEnabledConnectorSchedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]ConnectorSchedule, len(rows))
	for _, row := range rows {
		got[row.ID] = row
	}
	if len(got) != 1 {
		t.Fatalf("schedules = %+v, want only the enabled binding", rows)
	}
	only, ok := got[enabled.ID]
	if !ok {
		t.Fatalf("the enabled binding is missing from %+v", rows)
	}
	// The projection must carry what the cadence needs, not just the id.
	if only.ScheduleKind != model.ConnectorScheduleInterval || only.ScheduleValue != 5 || only.TenantID != "tenant-a" {
		t.Fatalf("schedule row = %+v, want kind/value/tenant of the binding", only)
	}
}

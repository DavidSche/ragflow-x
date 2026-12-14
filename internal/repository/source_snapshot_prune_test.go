package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

func newSourceSnapshotRepoStore(t *testing.T) (Store, *gorm.DB) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "source-snapshot-repo.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	s := NewStore(gdb)
	t.Cleanup(func() { _ = s.Close() })
	return s, gdb
}

func snapshotFixture(tenantID, bindingID, object string, started time.Time) *model.SourceSnapshot {
	return &model.SourceSnapshot{
		ID:         fmt.Sprintf("%s-%s-%s", bindingID, object, started.Format("20060102T150405")),
		TenantID:   tenantID,
		BindingID:  bindingID,
		DatasetID:  "ds-" + bindingID,
		ObjectName: object,
		Mode:       model.SnapshotModeFull,
		Status:     model.SnapshotStatusComplete,
		StartedAt:  started,
		ScopeHash:  "scope-" + object,
	}
}

// TestPruneSourceSnapshotsKeepsNewestPerTable pins the two halves of the rule at
// the repository level, where the SQL lives: the newest `keep` rows of every
// (tenant, binding, object) group survive, everything else survives only while it
// is younger than the cutoff, and the count is reported per tenant so the audit
// record can say who lost rows.
func TestPruneSourceSnapshotsKeepsNewestPerTable(t *testing.T) {
	ctx := context.Background()
	s, gdb := newSourceSnapshotRepoStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -90)
	recent := now.Add(-time.Hour)

	// tenant-a/daily: 5 scans of "orders", all older than the cutoff; keep 2.
	for i := 0; i < 5; i++ {
		snap := snapshotFixture("tenant-a", "daily", "orders", old.Add(time.Duration(i)*time.Hour))
		if err := s.CreateSourceSnapshot(ctx, snap); err != nil {
			t.Fatal(err)
		}
	}
	// tenant-a/daily: the "users" table was not scanned in the newest run and its
	// last proof is old. Keep 2 leaves it alone — that proof is the answer to
	// "why did the last run stop deleting users".
	if err := s.CreateSourceSnapshot(ctx, snapshotFixture("tenant-a", "daily", "users", old)); err != nil {
		t.Fatal(err)
	}
	// tenant-b/hourly: recent history far beyond `keep`, all inside the window.
	for i := 0; i < 6; i++ {
		if err := s.CreateSourceSnapshot(ctx, snapshotFixture("tenant-b", "hourly", "events", recent.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}

	cutoff := now.AddDate(0, 0, -30)
	counts, err := s.PruneSourceSnapshots(ctx, cutoff, 2)
	if err != nil {
		t.Fatal(err)
	}
	if counts["tenant-a"] != 3 {
		t.Fatalf("pruned by tenant = %v, want tenant-a:3 (5 old orders rows, newest 2 kept)", counts)
	}
	if _, ok := counts["tenant-b"]; ok {
		t.Fatalf("recent rows must not be pruned, got %v", counts)
	}

	kept, err := listSnapshots(ctx, gdb, "tenant-a", "daily", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 {
		t.Fatalf("orders rows after prune = %d, want 2", len(kept))
	}
	// The two survivors are the newest two, not an arbitrary pair.
	if !kept[0].StartedAt.Equal(old.Add(4*time.Hour)) || !kept[1].StartedAt.Equal(old.Add(3*time.Hour)) {
		t.Fatalf("survivors = %s / %s, want the newest two", kept[0].StartedAt, kept[1].StartedAt)
	}

	// A stale binding's newest proof survives even though it is older than the cutoff.
	users, err := listSnapshots(ctx, gdb, "tenant-a", "daily", "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 {
		t.Fatalf("users rows after prune = %d, want the stale proof kept", len(users))
	}

	all, err := listSnapshots(ctx, gdb, "tenant-b", "hourly", "events")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Fatalf("recent events rows = %d, want 6 (age window, not count)", len(all))
	}

	// Idempotent: nothing left to prune, nothing reported.
	again, err := s.PruneSourceSnapshots(ctx, cutoff, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second prune = %v, want no work", again)
	}
}

// TestPruneSourceSnapshotsRefusesZeroKeep: keep=0 would allow deleting the only
// row that says the last scan completed — the row SnapshotAllowsDeletion feeds.
func TestPruneSourceSnapshotsRefusesZeroKeep(t *testing.T) {
	ctx := context.Background()
	s, gdb := newSourceSnapshotRepoStore(t)
	now := time.Now().UTC()
	if err := s.CreateSourceSnapshot(ctx, snapshotFixture("tenant-a", "b", "t", now.AddDate(0, 0, -90))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneSourceSnapshots(ctx, now, 0); err == nil {
		t.Fatal("keep=0 must be refused, not silently delete the evidence")
	}
	kept, err := listSnapshots(ctx, gdb, "tenant-a", "b", "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 {
		t.Fatalf("rows after refused prune = %d, want 1", len(kept))
	}
}

// listSnapshots reads a group straight from the table: the repo deliberately has no
// "list every row" method (nothing in the product reads history), so a test that
// wants to see what survived goes around it.
func listSnapshots(ctx context.Context, gdb *gorm.DB, tenantID, bindingID, object string) ([]model.SourceSnapshot, error) {
	var rows []model.SourceSnapshot
	err := gdb.WithContext(ctx).
		Where("tenant_id = ? AND binding_id = ? AND object_name = ?", tenantID, bindingID, object).
		Order("started_at DESC").
		Find(&rows).Error
	return rows, err
}

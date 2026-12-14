package repository

// `PruneSourceSnapshots` is the only statement in the codebase that deletes from
// `rgx_source_snapshot` (doc/409 T26), and it is dialect-sensitive in three ways a
// SQLite-only suite cannot see:
//
//   - `ROW_NUMBER() OVER (PARTITION BY ... ORDER BY started_at DESC, id DESC)` is the
//     whole rule. On PostgreSQL `started_at` is a `timestamptz`; on SQLite it is a
//     string the driver formats. If the ordering silently degraded to "newest
//     inserted wins", SQLite would look green as long as the fixture inserts rows in
//     chronological order — which every fixture does.
//   - the partition has three columns, and one of them (`tenant_id`) is the isolation
//     boundary. A prune that grouped by binding alone would let one tenant's scan
//     history decide what another tenant keeps; that is a cross-tenant write, not a
//     wrong number.
//   - the cutoff comparison runs inside the same statement that ranks the rows, so a
//     dialect that compares a timestamp against a parameter through a different cast
//     would either prune everything or nothing — and "nothing" is indistinguishable
//     from "there was nothing to prune" unless a test insists on a non-zero count.
//
// The fixture therefore inserts rows *out of order* on purpose.

import (
	"context"
	"testing"
	"time"
)

func TestPruneSourceSnapshotsOnPostgreSQL(t *testing.T) {
	contractStore := newPostgresContractStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -90)

	insert := func(tenant, binding, object string, started time.Time) {
		t.Helper()
		if err := contractStore.CreateSourceSnapshot(ctx, snapshotFixture(tenant, binding, object, started)); err != nil {
			t.Fatalf("insert %s/%s/%s at %s: %v", tenant, binding, object, started, err)
		}
	}

	// Newest row inserted first, oldest last: an implementation that ranked by
	// insertion order would keep the wrong two and still report "ok".
	insert("tenant-a", "b1", "orders", old.Add(4*time.Hour))
	insert("tenant-b", "b1", "orders", old.Add(9*time.Hour))
	insert("tenant-a", "b1", "orders", old.Add(3*time.Hour))
	insert("tenant-a", "b1", "orders", old.Add(2*time.Hour))
	insert("tenant-a", "b1", "orders", old.Add(time.Hour))
	insert("tenant-a", "b1", "orders", old) // oldest of five, inserted last
	// Same tenant and binding, different object: its own group, its own keep floor.
	insert("tenant-a", "b1", "users", old)
	// Same tenant and object name, different binding: not the same group.
	insert("tenant-a", "b2", "orders", old)

	counts, err := contractStore.PruneSourceSnapshots(ctx, now.AddDate(0, 0, -30), 2)
	if err != nil {
		t.Fatalf("prune on postgres: %v", err)
	}
	if counts["tenant-a"] != 3 {
		t.Fatalf("pruned per tenant = %v, want tenant-a:3 (five old orders rows, newest two kept)", counts)
	}
	if _, ok := counts["tenant-b"]; ok {
		t.Fatalf("tenant-b had no group above the floor and nothing older than the cutoff twice over: %v", counts)
	}

	// Read the survivors back per (tenant, binding, object) — the grouping the rule is
	// written in, since that is what "keeps its own newest proof" means.
	type group struct{ tenant, binding, object string }
	for _, tc := range []struct {
		key  group
		want []time.Time
	}{
		{group{"tenant-a", "b1", "orders"}, []time.Time{old.Add(4 * time.Hour), old.Add(3 * time.Hour)}},
		{group{"tenant-a", "b1", "users"}, []time.Time{old}},
		{group{"tenant-a", "b2", "orders"}, []time.Time{old}},
		{group{"tenant-b", "b1", "orders"}, []time.Time{old.Add(9 * time.Hour)}},
	} {
		// Read back through the concrete store: the repo interface deliberately has no
		// "list every row of a group" method (nothing in the product reads history).
		concrete, ok := contractStore.(*store)
		if !ok {
			t.Fatalf("contract store is %T, want *store", contractStore)
		}
		rows, err := listSnapshots(ctx, concrete.DB, tc.key.tenant, tc.key.binding, tc.key.object)
		if err != nil {
			t.Fatalf("list %+v: %v", tc.key, err)
		}
		if len(rows) != len(tc.want) {
			t.Fatalf("%+v kept %d rows, want %d", tc.key, len(rows), len(tc.want))
		}
		for i, want := range tc.want {
			if !rows[i].StartedAt.UTC().Equal(want) {
				t.Fatalf("%+v row %d = %s, want %s", tc.key, i, rows[i].StartedAt.UTC(), want)
			}
		}
	}
}

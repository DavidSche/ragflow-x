package repository

// `ChangeEventQueueSnapshot` is the metrics refresher's single read (doc/develop/347), and it
// has the same PostgreSQL-only half as the per-dataset aggregate beside it (doc/345):
//
//   - `MIN(observed_at)` is an aggregate with no declared type. SQLite's driver hands back a
//     *string*, PostgreSQL hands back a *time.Time*. `parseAggregateTime` has one branch per
//     dialect, and a SQLite-only suite exercises exactly one of them — so the branch that a
//     production database takes would rot silently, and `oldest_waiting_seconds` would then
//     be 0 for every tenant (the "unknown age" that reads as "nothing is waiting").
//   - the grouping columns are `tenant_id` and `status`: a cross-tenant leak here does not
//     show up as a wrong number in one row, it shows up as one workspace's backlog being
//     published under another workspace's name in Prometheus, where a threshold acts on it.
//
// The test also pins that a status with no rows produces no cell at all: the refresher turns
// absence into an explicit 0 for the roster, and it can only do that if the repository does
// not fabricate a zero row with a NULL time.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestChangeEventQueueSnapshotAggregatesInstantsOnPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	tenant := "tq-" + id.New()[:16]
	otherTenant := "tr-" + id.New()[:16]
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	appendAt := func(tenantID, dataset, dedupe string, observedAt time.Time) *model.ChangeEvent {
		t.Helper()
		scope := changeEventScope{tenant: tenantID, dataset: dataset, sourceKeyHash: "hash-" + id.New(), scan: "scan-1"}
		request := scope.request(model.ChangeOpUpsert, "sha-"+dedupe, dedupe)
		request.ObservedAt = observedAt
		request.Now = now
		event, err := store.AppendChangeEvent(ctx, request)
		if err != nil {
			t.Fatalf("append %s/%s: %v", dataset, dedupe, err)
		}
		return event
	}

	stale := time.Date(2026, 11, 20, 3, 4, 5, 123456000, time.UTC)
	fresh := stale.Add(72 * time.Hour)
	other := time.Date(2026, 11, 10, 1, 2, 3, 111111000, time.UTC)

	// Every row gets a distinct source key: two deliveries to one key would coalesce, and
	// this test is about what the aggregate reads back, not about the append path.
	first := appendAt(tenant, "dataset-a", "logical-stale", stale)
	second := appendAt(tenant, "dataset-a", "logical-fresh", fresh)
	appendAt(otherTenant, "dataset-a", "logical-other", other)
	// One *settled* row, in the other tenant. Without it the status filter below is
	// untestable: every row in this fixture would be open, and a snapshot that dropped its
	// `status IN ?` clause would return exactly the same cells — the mutation would look
	// green (doc/345 §6 pit 4).
	published := appendAt(otherTenant, "dataset-b", "logical-published", other.Add(time.Hour))

	// One tenant's two rows become dead letters, so `failed` and `pending` are both
	// non-empty and `MIN` has something to choose between.
	claimed, err := store.ClaimChangeEvents(ctx, 10, now, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	claims := map[string]*model.ChangeEvent{}
	for i := range claimed {
		claims[claimed[i].ID] = &claimed[i]
	}
	// Publish the settled row with the fence this claim returned. It has to come from the
	// *same* claim as the dead letters: a second claim would not hand out a row that is
	// still leased, and the ack would then silently not happen (which is how this test's
	// first version read a `pending` count of 2 and blamed the aggregate).
	publishedClaim, ok := claims[published.ID]
	if !ok || publishedClaim.ClaimedAt == nil {
		t.Fatalf("published candidate came back without a claim: %+v", claimed)
	}
	if _, err := store.AckChangeEvent(ctx, otherTenant, published.ID, *publishedClaim.ClaimedAt, now); err != nil {
		t.Fatalf("publish %s: %v", published.ID, err)
	}

	for _, want := range []*model.ChangeEvent{first, second} {
		claim, ok := claims[want.ID]
		if !ok || claim.ClaimedAt == nil {
			t.Fatalf("event %s was not claimed: %+v", want.ID, claimed)
		}
		if _, err := store.DeadLetterChangeEvent(ctx, tenant, want.ID, *claim.ClaimedAt, now, "test: give up"); err != nil {
			t.Fatalf("dead letter %s: %v", want.ID, err)
		}
	}

	snapshot, err := store.ChangeEventQueueSnapshot(ctx, nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	byKey := map[[2]string]ChangeEventTenantCount{}
	for _, cell := range snapshot {
		byKey[[2]string{cell.TenantID, cell.Status}] = cell
	}
	failed, ok := byKey[[2]string{tenant, model.ChangeEventFailed}]
	if !ok {
		t.Fatalf("no %s/failed cell: %+v", tenant, snapshot)
	}
	if failed.Count != 2 {
		t.Fatalf("%s/failed count = %d, want 2", tenant, failed.Count)
	}
	if failed.OldestObservedAt == nil {
		t.Fatal("no oldest_observed_at: parseAggregateTime dropped PostgreSQL's time.Time")
	}
	if !failed.OldestObservedAt.Equal(stale) {
		t.Fatalf("%s/failed oldest = %s, want the older of the two (%s)",
			tenant, failed.OldestObservedAt.UTC(), stale)
	}
	otherCell, ok := byKey[[2]string{otherTenant, model.ChangeEventPending}]
	if !ok {
		t.Fatalf("no %s/pending cell: %+v", otherTenant, snapshot)
	}
	if otherCell.Count != 1 || otherCell.OldestObservedAt == nil || !otherCell.OldestObservedAt.Equal(other) {
		t.Fatalf("%s/pending = %+v, want one row observed at %s", otherTenant, otherCell, other)
	}

	// A status with no rows produces no cell: the refresher's zeros come from the roster,
	// and a fabricated zero row with a NULL time would let a missing reading look like a
	// measured one.
	if _, exists := byKey[[2]string{tenant, model.ChangeEventPublished}]; exists {
		t.Fatalf("published cell exists with no published rows: %+v", snapshot)
	}

	if cell, exists := byKey[[2]string{otherTenant, model.ChangeEventPublished}]; !exists || cell.Count != 1 {
		t.Fatalf("%s/published = %+v (present=%v), want one settled row: %+v", otherTenant, cell, exists, snapshot)
	}

	// Status filtering narrows the cells and the aggregate with them (the refresher reads
	// the open set when it computes the age). The unsettled row must survive and the
	// settled one must not — the wrong direction here would make every tenant's age include
	// a week-old publish.
	open, err := store.ChangeEventQueueSnapshot(ctx, model.ChangeEventOpenStatuses())
	if err != nil {
		t.Fatalf("snapshot open: %v", err)
	}
	openCells := map[[2]string]ChangeEventTenantCount{}
	for _, cell := range open {
		openCells[[2]string{cell.TenantID, cell.Status}] = cell
	}
	if _, exists := openCells[[2]string{otherTenant, model.ChangeEventPublished}]; exists {
		t.Fatalf("open filter returned a published cell: %+v", open)
	}
	if cell, exists := openCells[[2]string{otherTenant, model.ChangeEventPending}]; !exists || cell.Count != 1 {
		t.Fatalf("open filter dropped the pending cell: %+v", open)
	}
}

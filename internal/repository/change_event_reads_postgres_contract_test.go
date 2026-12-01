package repository

// The two reads below are the ones the workspace surfaces stand on (doc/develop/344,
// doc/develop/345), and both have a PostgreSQL-only half that SQLite cannot show:
//
//   - `MIN(observed_at)` is an aggregate, so it arrives with no declared type. SQLite's
//     driver hands back a *string*; PostgreSQL hands back a *time.Time*. `parseAggregateTime`
//     therefore has one branch per dialect, and the SQLite suite can only ever exercise one
//     of them — delete the `time.Time` case and SQLite stays green while every dead-letter
//     age on a production database silently becomes "unknown" (`oldest_observed_at: null`,
//     which the surface prints as "no age" instead of "waiting a week").
//   - the tenant page orders by `observed_at DESC, id DESC` over a timestamptz column. On
//     SQLite the same statement sorts text; only here is it sorting instants.
//
// Both tests assert the *instant*, not merely "some time came back": a branch that parsed
// the wrong value would still hand out a pointer, and the panel would print a confident age
// computed from it.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestCountChangeEventsByDatasetAggregatesOnTheServerTimestampPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	tenant := "tc-" + id.New()[:16]
	otherTenant := "to-" + id.New()[:16]

	staleA := time.Date(2026, 11, 20, 3, 4, 5, 123456000, time.UTC)
	freshA := staleA.Add(72 * time.Hour)
	staleB := time.Date(2026, 11, 10, 1, 2, 3, 111111000, time.UTC)
	// One clock for the whole test: the aggregates are about observed_at, not about when
	// the rows were written.
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// Every delivery gets its own source key: two deliveries to one key would coalesce or
	// supersede (that is the append path's job, proven elsewhere), and this test is about
	// what the aggregate reads back.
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

	staleEvent := appendAt(tenant, "dataset-a", "logical-stale-a", staleA)
	freshEvent := appendAt(tenant, "dataset-a", "logical-fresh-a", freshA)
	appendAt(tenant, "dataset-b", "logical-b", staleB)
	// The other tenant's scope shares dataset-a's id on purpose: scoping is by tenant_id,
	// so a leak here would attribute one workspace's queue to another.
	appendAt(otherTenant, "dataset-a", "logical-o", staleB)

	// Turn dataset-a's two events into dead letters, so the status predicate is exercised
	// against a real terminal state rather than a hand-written row — and so that one cell
	// holds two rows and MIN has something to choose between.
	claimed, err := store.ClaimChangeEvents(ctx, 10, now, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	claims := map[string]*model.ChangeEvent{}
	for i := range claimed {
		claims[claimed[i].ID] = &claimed[i]
	}
	for _, want := range []*model.ChangeEvent{staleEvent, freshEvent} {
		claim, ok := claims[want.ID]
		if !ok || claim.ClaimedAt == nil {
			t.Fatalf("event %s was not claimed: %+v", want.ID, claimed)
		}
		if _, err := store.DeadLetterChangeEvent(ctx, tenant, want.ID, *claim.ClaimedAt, now, "test: give up"); err != nil {
			t.Fatalf("dead letter %s: %v", want.ID, err)
		}
	}

	// The unfiltered read: one cell per (dataset, status), each carrying the instant it
	// saw. That pointer is the PostgreSQL half of parseAggregateTime.
	cells, err := store.CountChangeEventsByDataset(ctx, tenant, nil)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if len(cells) != 2 {
		t.Fatalf("cells = %d, want 2 (dataset-a/failed, dataset-b/pending): %+v", len(cells), cells)
	}
	byKey := map[string]ChangeEventDatasetCount{}
	for _, cell := range cells {
		byKey[cell.DatasetID+"/"+cell.Status] = cell
	}
	failedA, ok := byKey["dataset-a/"+model.ChangeEventFailed]
	if !ok {
		t.Fatalf("no dataset-a/failed cell: %+v", cells)
	}
	if failedA.Count != 2 {
		t.Fatalf("dataset-a/failed count = %d, want 2 (and no other tenant's row): %+v", failedA.Count, cells)
	}
	if failedA.OldestObservedAt == nil {
		t.Fatal("dataset-a/failed has no oldest_observed_at: parseAggregateTime dropped PostgreSQL's time.Time")
	}
	if !failedA.OldestObservedAt.Equal(staleA) {
		t.Fatalf("dataset-a/failed oldest = %s, want the older of the two (%s)",
			failedA.OldestObservedAt.UTC(), staleA)
	}
	pendingB, ok := byKey["dataset-b/"+model.ChangeEventPending]
	if !ok {
		t.Fatalf("no dataset-b/pending cell: %+v", cells)
	}
	if pendingB.Count != 1 {
		t.Fatalf("dataset-b/pending count = %d, want 1", pendingB.Count)
	}
	if pendingB.OldestObservedAt == nil || !pendingB.OldestObservedAt.Equal(staleB) {
		t.Fatalf("dataset-b/pending oldest = %v, want %s", pendingB.OldestObservedAt, staleB)
	}

	// Status filtering narrows the cells, and MIN still comes from the narrowed set.
	onlyFailed, err := store.CountChangeEventsByDataset(ctx, tenant, []string{model.ChangeEventFailed})
	if err != nil {
		t.Fatalf("count failed: %v", err)
	}
	if len(onlyFailed) != 1 || onlyFailed[0].DatasetID != "dataset-a" {
		t.Fatalf("failed cells = %+v, want exactly dataset-a", onlyFailed)
	}
	if onlyFailed[0].OldestObservedAt == nil || !onlyFailed[0].OldestObservedAt.Equal(staleA) {
		t.Fatalf("failed oldest = %v, want %s", onlyFailed[0].OldestObservedAt, staleA)
	}

	// A status nobody is in returns no cells rather than a fabricated zero row: the
	// surface must not print a bucket that does not exist.
	onlyPublished, err := store.CountChangeEventsByDataset(ctx, tenant, []string{model.ChangeEventPublished})
	if err != nil {
		t.Fatalf("count published: %v", err)
	}
	if len(onlyPublished) != 0 {
		t.Fatalf("published cells = %+v, want none", onlyPublished)
	}
}

func TestListTenantChangeEventsOrdersInstantsOnPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	tenant := "tp-" + id.New()[:16]
	otherTenant := "tq-" + id.New()[:16]
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	appendAt := func(tenantID, dataset, dedupe string, observedAt time.Time) *model.ChangeEvent {
		t.Helper()
		scope := changeEventScope{tenant: tenantID, dataset: dataset, sourceKeyHash: "hash-" + id.New(), scan: "scan-1"}
		request := scope.request(model.ChangeOpUpsert, "sha-"+dedupe, dedupe)
		request.ObservedAt = observedAt
		request.Now = now
		event, err := store.AppendChangeEvent(ctx, request)
		if err != nil {
			t.Fatalf("append %s: %v", dedupe, err)
		}
		return event
	}

	oldest := time.Date(2026, 11, 20, 3, 4, 5, 123456000, time.UTC)
	middle := time.Date(2026, 11, 25, 3, 4, 5, 500000000, time.UTC)
	newest := time.Date(2026, 11, 30, 3, 4, 5, 900000000, time.UTC)

	appendAt(tenant, "dataset-a", "logical-oldest", oldest)
	appendAt(tenant, "dataset-b", "logical-newest", newest)
	appendAt(tenant, "dataset-a", "logical-middle", middle)
	appendAt(otherTenant, "dataset-a", "logical-other", newest.Add(48*time.Hour))

	// Newest first, and the row that falls off a limit=2 page is the oldest *instant*.
	page, err := store.ListTenantChangeEvents(ctx, tenant, nil, 2)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page) != 2 {
		t.Fatalf("page = %d rows, want 2", len(page))
	}
	if !page[0].ObservedAt.Equal(newest) || !page[1].ObservedAt.Equal(middle) {
		t.Fatalf("page instants = [%s %s], want [%s %s]",
			page[0].ObservedAt.UTC(), page[1].ObservedAt.UTC(), newest, middle)
	}
	for _, event := range page {
		if event.TenantID != tenant {
			t.Fatalf("page leaked tenant %q", event.TenantID)
		}
	}

	// The open-status filter is what the workspace panel defaults to; a terminal state
	// must fall out of it (doc/develop/344 §2.2). Dead letters are open by definition,
	// so the victim has to be published to be excluded — and publishing needs the fence,
	// which is exactly the path a Worker takes.
	claimed, err := store.ClaimChangeEvents(ctx, 10, now, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 4 {
		t.Fatalf("claimed = %d, want 4 (both tenants' pending rows)", len(claimed))
	}
	var victim *model.ChangeEvent
	for i := range claimed {
		if claimed[i].TenantID == tenant && claimed[i].ObservedAt.Equal(oldest) {
			victim = &claimed[i]
		}
	}
	if victim == nil || victim.ClaimedAt == nil {
		t.Fatalf("the oldest row was not claimed: %+v", claimed)
	}
	if _, err := store.AckChangeEvent(ctx, tenant, victim.ID, *victim.ClaimedAt, now); err != nil {
		t.Fatalf("ack: %v", err)
	}

	openPage, err := store.ListTenantChangeEvents(ctx, tenant, model.ChangeEventOpenStatuses(), 10)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	for _, event := range openPage {
		if event.ID == victim.ID {
			t.Fatal("a published event fell out of the open-status filter")
		}
	}
	if len(openPage) != 2 {
		t.Fatalf("open page = %d rows, want 2: %+v", len(openPage), openPage)
	}
	if !openPage[0].ObservedAt.Equal(newest) || !openPage[1].ObservedAt.Equal(middle) {
		t.Fatalf("open page instants = [%s %s], want [%s %s]",
			openPage[0].ObservedAt.UTC(), openPage[1].ObservedAt.UTC(), newest, middle)
	}

	publishedPage, err := store.ListTenantChangeEvents(ctx, tenant, []string{model.ChangeEventPublished}, 10)
	if err != nil {
		t.Fatalf("list published: %v", err)
	}
	if len(publishedPage) != 1 || publishedPage[0].ID != victim.ID {
		t.Fatalf("published page = %+v, want the published row", publishedPage)
	}
}

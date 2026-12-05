package service

// ScenarioID: SC-306-P1B (D7 — the queue's order)
//
// doc/369 §9 left the order out on purpose: that slice proved what a row says, not
// who comes first. The defect this file is written against is not "the list is
// unsorted" but "each page is sorted by itself": the queue is paged in the service,
// so an order applied after the slice gives every window a private order, and the
// union of two pages then shows one row twice and never shows another. That failure
// is invisible in a single-page test, which is why the paging assertion below exists.
//
// Three orders, and the third one exists because "sort by name" has a case problem:
// byte order puts every capitalised name before every lower-case one, which reads as
// alphabetical only by accident. The fixture names are chosen so that byte order,
// lower-case order and creation order are three different permutations.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// orderFixtureRow is one staged revision plus the two facts the orders read.
type orderFixtureRow struct {
	version *model.DocumentVersion
	name    string
}

// stagedQueue stages three revisions under three differently-named documents.
//
// Names: `Zebra` (oldest), `apple` (middle), `mango` (newest).
//
//	oldest_first   Zebra, apple, mango
//	newest_first   mango, apple, Zebra
//	document_name  apple, mango, Zebra   <- lower-case order; byte order would be Zebra first
func stagedQueue(t *testing.T) (*Service, context.Context, *model.Tenant, *DatasetSummary, []orderFixtureRow) {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	staged := []struct {
		name string
		hash string
		at   time.Time
	}{
		{"Zebra", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1", time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)},
		{"apple", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2", time.Date(2026, 7, 2, 9, 0, 0, 0, time.UTC)},
		{"mango", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa3", time.Date(2026, 7, 3, 9, 0, 0, 0, time.UTC)},
	}
	rows := make([]orderFixtureRow, 0, len(staged))
	for _, entry := range staged {
		logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
			DatasetID: dataset.ID, Name: entry.name, SourceURI: "connector:" + entry.name,
		})
		if err != nil {
			t.Fatalf("create logical document %s: %v", entry.name, err)
		}
		version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
			entry.hash, entry.at, nil,
		))
		if err != nil {
			t.Fatalf("create version for %s: %v", entry.name, err)
		}
		// `created_at` is the staged time the orders read, and CreateDocumentVersion
		// stamps it with "now"; the fixture needs three distinguishable moments, so it
		// writes them back explicitly (Save persists created_at).
		version.CreatedAt = entry.at
		version.ProcessingStage = model.DocumentStageReady
		if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
			t.Fatalf("stamp staged time for %s: %v", entry.name, err)
		}
		reloaded, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
		if err != nil || reloaded == nil {
			t.Fatalf("reload version for %s: %v", entry.name, err)
		}
		if !reloaded.CreatedAt.Equal(entry.at) {
			t.Fatalf("%s created_at = %s, want %s", entry.name, reloaded.CreatedAt, entry.at)
		}
		rows = append(rows, orderFixtureRow{version: reloaded, name: entry.name})
	}
	return svc, ctx, tenant, dataset, rows
}

// queueNames is the order the queue answered with, by document name, so a failure
// reads as "apple, Zebra, mango" instead of three ids.
func queueNames(queue *PublishQueue) []string {
	names := make([]string, 0, len(queue.Items))
	for _, item := range queue.Items {
		names = append(names, item.DocumentName)
	}
	return names
}

func assertOrder(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("queue has %d row(s) [%v], want %d", len(got), got, len(want))
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("queue order = %v, want %v", got, want)
		}
	}
}

func TestTheQueueCanBeWalkedInThreeOrders(t *testing.T) {
	svc, ctx, tenant, dataset, _ := stagedQueue(t)

	for _, testCase := range []struct {
		order string
		want  []string
	}{
		// Empty means the default, and the default is the row that has waited longest:
		// "what can I publish next" is the queue's question, so the answer must not
		// start with the revision someone staged a second ago.
		{"", []string{"Zebra", "apple", "mango"}},
		{model.PublishQueueOrderOldestFirst, []string{"Zebra", "apple", "mango"}},
		{model.PublishQueueOrderNewestFirst, []string{"mango", "apple", "Zebra"}},
		// Not `Zebra, apple, mango` (byte order) and not creation order: a name order a
		// person cannot predict is worse than no name order.
		{model.PublishQueueOrderDocumentName, []string{"apple", "mango", "Zebra"}},
	} {
		queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Order: testCase.order}, 1, 50)
		if err != nil {
			t.Fatalf("order %q: %v", testCase.order, err)
		}
		if queue.Totals.Total != 3 {
			t.Fatalf("order %q: totals.total = %d, want 3", testCase.order, queue.Totals.Total)
		}
		assertOrder(t, queueNames(queue), testCase.want...)
	}
}

func TestAnUnknownOrderIsRefusedRatherThanReplaced(t *testing.T) {
	svc, ctx, tenant, dataset, _ := stagedQueue(t)
	queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Order: "newest"}, 1, 50)
	if queue != nil {
		t.Fatalf("an unknown order must answer nothing, got %d row(s)", len(queue.Items))
	}
	if !hasCode(err, 40090) {
		t.Fatalf("an unknown order must be a 400/40090, got %v", err)
	}
	// Whitespace is not a fourth order either: it is either absent (default) or a name
	// from the closed set. `" newest_first"` travelling from a query string is the
	// caller's bug, and quietly trimming it here would hide the client that produced it.
	if _, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Order: " newest_first"}, 1, 50); !hasCode(err, 40090) {
		t.Fatalf("a padded order must be refused, got %v", err)
	}
}

// The defect this guards: sort the page, not the queue. With three rows and a window
// of two, an implementation that orders after slicing answers page 1 with
// [Zebra, apple] and then sorts those two, so page 2 still starts at `mango` — the
// union of the two pages is the default order wearing another order's name.
func TestTheOrderIsAppliedBeforeTheWindow(t *testing.T) {
	svc, ctx, tenant, dataset, _ := stagedQueue(t)
	query := PublishQueueQuery{Order: model.PublishQueueOrderNewestFirst}

	first, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, query, 1, 2)
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	assertOrder(t, queueNames(first), "mango", "apple")

	second, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, query, 2, 2)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	assertOrder(t, queueNames(second), "Zebra")

	// The two pages must partition the queue: no row twice, no row missing. Sizes alone
	// would not say that (a repeated row and a dropped row cancel out in the totals).
	seen := map[string]bool{}
	for _, item := range append(append([]PublishQueueItem{}, first.Items...), second.Items...) {
		if seen[item.ID] {
			t.Fatalf("row %s appeared on both pages", item.ID)
		}
		seen[item.ID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("two pages covered %d row(s), want 3", len(seen))
	}
	if first.Totals != second.Totals {
		t.Fatalf("the order must not move the denominator: %+v vs %+v", first.Totals, second.Totals)
	}
}

// Two rows staged in the same second are ordinary (one upload loop, one batch). An
// order that is not total gives the page boundary to the sort implementation, so each
// order ends with the same tie-break on `id` — and `document_name` ties on
// `created_at` first, because two documents can share a name while only one of them
// was staged earlier.
func TestTiesAreBrokenSoTwoPagesAgree(t *testing.T) {
	t.Run("same staged time falls through to id", func(t *testing.T) {
		svc, ctx, tenant, dataset := stagedCollision(t, collisionSameInstant)
		// Six rows staged at one instant, so `created_at` cannot order any pair of them:
		// every position in the answer has to come from the tie-break. The claim is read
		// off the whole queue first (id ascending), then off two pages walked through it —
		// a tie-break that only exists inside a page would satisfy the first and fail the
		// second.
		whole, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 1, 50)
		if err != nil {
			t.Fatalf("whole queue: %v", err)
		}
		if len(whole.Items) != 6 {
			t.Fatalf("expected six staged rows, got %d", len(whole.Items))
		}
		for index := 1; index < len(whole.Items); index++ {
			if whole.Items[index-1].ID >= whole.Items[index].ID {
				t.Fatalf("equal staged times must order on id ascending, got %s then %s",
					whole.Items[index-1].ID, whole.Items[index].ID)
			}
		}

		var walked []PublishQueueItem
		for page := 1; page <= 3; page++ {
			window, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, page, 2)
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			walked = append(walked, window.Items...)
		}
		if len(walked) != len(whole.Items) {
			t.Fatalf("three pages covered %d row(s), want %d", len(walked), len(whole.Items))
		}
		for index := range whole.Items {
			if walked[index].ID != whole.Items[index].ID {
				t.Fatalf("page boundary at %d disagrees with the whole queue: %s vs %s",
					index, walked[index].ID, whole.Items[index].ID)
			}
		}
	})

	t.Run("same name falls through to the staged time", func(t *testing.T) {
		svc, ctx, tenant, dataset := stagedCollision(t, collisionSameName)
		queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Order: model.PublishQueueOrderDocumentName}, 1, 50)
		if err != nil {
			t.Fatalf("name order: %v", err)
		}
		if len(queue.Items) != 2 {
			t.Fatalf("expected the two same-named rows, got %d", len(queue.Items))
		}
		if queue.Items[0].ID == queue.Items[1].ID {
			t.Fatal("name order lost a row to the tie-break")
		}
		// The fixture gives the same-named pair different staged times; the older one
		// must come first, or the tie-break is a coin flip dressed as an order.
		if !queue.Items[0].CreatedAt.Before(queue.Items[1].CreatedAt) {
			t.Fatalf("same-name rows must break on staged time ascending, got %s then %s",
				queue.Items[0].CreatedAt, queue.Items[1].CreatedAt)
		}
	})
}

// The two collisions the tie-breaks exist for. Each one is staged on its own, because a
// fixture that collided on both keys at once could not say which tie-break it exercised.
const (
	collisionSameInstant = "same_instant"
	collisionSameName    = "same_name"
)

// stagedCollision stages two revisions that collide on exactly one key.
//
//	same_instant  same staged second, different names  -> only `id` can order them
//	same_name     same document name, one minute apart -> `created_at` must order them
func stagedCollision(t *testing.T, kind string) (*Service, context.Context, *model.Tenant, *DatasetSummary) {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sameTime := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	count := 2
	if kind == collisionSameInstant {
		count = 6
	}
	for index := 0; index < count; index++ {
		name := "Collision"
		offset := time.Duration(index) * time.Minute
		if kind == collisionSameInstant {
			name = "Collision " + string(rune('A'+index))
			offset = 0
		}
		logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
			DatasetID: dataset.ID, Name: name, SourceURI: "connector:collision-" + string(rune('a'+index)),
		})
		if err != nil {
			t.Fatalf("create logical document %d: %v", index, err)
		}
		version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
			fmt.Sprintf("%064d", 40+index), sameTime.Add(offset), nil,
		))
		if err != nil {
			t.Fatalf("create version %d: %v", index, err)
		}
		version.CreatedAt = sameTime.Add(offset)
		version.ProcessingStage = model.DocumentStageReady
		if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
			t.Fatalf("stamp staged time %d: %v", index, err)
		}
	}
	return svc, ctx, tenant, dataset
}

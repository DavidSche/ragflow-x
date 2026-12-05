package service

// doc/386: the queue's manager filter — `wait_on=dataset` is "only show me the rows I
// can unblock today".
//
// The reason it belongs to the server and not to the panel is paging: the queue is
// paged in Go over the dataset's draft revisions, so a panel-side filter would filter
// the loaded page and answer "the queue holds three" while page two holds five more.
// The tests below pin the three ways the server-side filter could be wrong, all in the
// same direction (a screen that under-reports work):
//
//  1. the filter keeps rows that do not wait on the word — the operator sees rows they
//     cannot act on and concludes the word means something else;
//  2. the filter keeps nothing, always: an empty page reads as "nothing waiting", which
//     is the same picture as a working filter over a queue with no such rows, so one
//     case must select rows and another must not;
//  3. the totals move with the filter, which would put "12 blocked" and "2 shown" on one
//     screen with different denominators.

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func queueIDs(items []PublishQueueItem) map[string]bool {
	ids := make(map[string]bool, len(items))
	for _, item := range items {
		ids[item.ID] = true
	}
	return ids
}

// storedDiffFixture stages a queue whose rows have a computed diff, because a row
// *without* one reports its chunk checks as `skipped`/`pass` — "this pass had no diff to
// read" — and that is the one shape in which `pass` is honest. The filter's interesting
// question is about the rows a console actually shows: revisions that were parsed and
// measured, and therefore differ only in who unblocks the rest.
func storedDiffQueueFixture(t *testing.T, name string) (*versionPublishReconcilerFixture, []string) {
	t.Helper()
	fixture := createVersionPublishReconcilerFixture(t, name)
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"Retention is sixty days.", "Audit review every quarter.")
	// A second draft for the same logical document, so the queue has two rows and a
	// filter that keeps one of them is distinguishable from a filter that keeps none.
	second, _, err := fixture.svc.CreateDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.logical.ID, "admin",
		documentVersionInput(
			"7777777777777777777777777777777777777777777777777777777777777777",
			time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), nil,
		))
	if err != nil {
		t.Fatalf("create second draft: %v", err)
	}
	now := time.Now().UTC()
	for _, version := range []*model.DocumentVersion{fixture.new, second} {
		if _, err := fixture.svc.refreshDocumentDiff(fixture.ctx, fixture.dataset.RAGFlowDatasetID,
			fixture.previous, version, now); err != nil {
			t.Fatalf("store diff for %s: %v", version.ID, err)
		}
	}
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)
	setVersionStage(t, fixture.svc, fixture.ctx, second, model.DocumentStageNeedsReview)
	return fixture, []string{fixture.new.ID, second.ID}
}

func TestTheQueueCanBeReadByWhoUnblocksIt(t *testing.T) {
	fixture, ids := storedDiffQueueFixture(t, "Queue Wait Filter")
	ctx, tenant, dataset := fixture.ctx, fixture.tenant.ID, fixture.dataset.ID

	queue, err := fixture.svc.ListPublishQueue(ctx, tenant, dataset, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("list queue: %v", err)
	}
	if len(queue.Items) != len(ids) {
		t.Fatalf("queue = %+v, want %d rows", queue.Items, len(ids))
	}
	// The row's summary is the row's report, counted — not a second derivation. The
	// filter below reads `item.Gate`, so a summary computed from anything else would let
	// the count on the screen and the filter disagree about one row.
	for _, item := range queue.Items {
		if item.Gate == nil {
			t.Fatalf("every queue row carries a report: %+v", item)
		}
		sum := 0
		for _, wait := range item.GateWaits {
			sum += wait.Count
			if !model.IsDocumentGateWait(wait.WaitOn) {
				t.Fatalf("row %s carries wait_on %q, which no filter accepts", item.ID, wait.WaitOn)
			}
		}
		if sum != item.Gate.Skipped() {
			t.Fatalf("row %s: gate_waits counts %d but the report skips %d: %+v",
				item.ID, sum, item.Gate.Skipped(), item.GateWaits)
		}
	}

	// `build` must select both rows (the queue skips three build-level rows per row) and
	// `pass` must select none of them: the queue reads the whole bundle, so a row that
	// was parsed blames no read it made. One case proves the filter keeps, the other that
	// it filters — with only the first, a filter that returned everything would pass.
	for _, waitOn := range model.DocumentGateWaits() {
		filtered, err := fixture.svc.ListPublishQueue(ctx, tenant, dataset,
			PublishQueueQuery{Filter: PublishQueueFilter{WaitOn: waitOn}}, 1, 50)
		if err != nil {
			t.Fatalf("list by wait_on=%s: %v", waitOn, err)
		}
		want := map[string]bool{}
		for _, item := range queue.Items {
			if item.Gate.WaitsOn(waitOn) {
				want[item.ID] = true
			}
		}
		got := queueIDs(filtered.Items)
		if len(got) != len(want) {
			t.Fatalf("wait_on=%s selected %d rows, the reports say %d: %+v",
				waitOn, len(got), len(want), filtered.Items)
		}
		for id := range want {
			if !got[id] {
				t.Fatalf("wait_on=%s dropped %s, which waits on exactly that", waitOn, id)
			}
		}
		if waitOn == model.DocumentGateWaitBuild && len(got) != len(ids) {
			t.Fatalf("wait_on=build selected %d rows, want both: the queue skips three build rows per row", len(got))
		}
		if waitOn == model.DocumentGateWaitPass && len(got) != 0 {
			t.Fatalf("wait_on=pass selected %d rows: a queue that reads the bundle may not blame a read it made", len(got))
		}
		// The screen prints "12 blocked" beside "2 shown". If the filter moved the totals
		// those two numbers would have different denominators.
		if filtered.Totals != queue.Totals {
			t.Fatalf("wait_on=%s moved the totals: %+v vs %+v", waitOn, filtered.Totals, queue.Totals)
		}
	}

	// The rows are still distinguishable: the filter is a filter, not a collapse of the
	// queue into "everything waits on something".
	pass, err := fixture.svc.ListPublishQueue(ctx, tenant, dataset,
		PublishQueueQuery{Filter: PublishQueueFilter{WaitOn: model.DocumentGateWaitPass}}, 1, 50)
	if err != nil {
		t.Fatalf("list by pass: %v", err)
	}
	if pass.Totals.Total != len(ids) {
		t.Fatalf("an emptied page must still report the queue's size: %+v", pass.Totals)
	}
}

func TestAnEmptyWaitFilterIsNotThePassFilter(t *testing.T) {
	fixture, ids := storedDiffQueueFixture(t, "Queue Wait Filter Empty")
	ctx, tenant, dataset := fixture.ctx, fixture.tenant.ID, fixture.dataset.ID
	// `wait_on=` (empty) is "no filter", the same spelling every other filter uses. Read
	// as a value it would mean "rows waiting on pass" — an empty page on a queue that has
	// two rows in it — and the caller would not be able to tell that from a bug.
	empty, err := fixture.svc.ListPublishQueue(ctx, tenant, dataset,
		PublishQueueQuery{Filter: PublishQueueFilter{WaitOn: ""}}, 1, 50)
	if err != nil {
		t.Fatalf("list queue with an empty filter: %v", err)
	}
	if len(empty.Items) != len(ids) {
		t.Fatalf("an empty wait filter must keep every row (want %d, got %d)", len(ids), len(empty.Items))
	}
}

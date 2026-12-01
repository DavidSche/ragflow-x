package service

// doc/develop/344's service guards: the workspace queue read.
//
// What is pinned here is the difference between this surface and the dataset panel — not
// the plumbing, which is shared with doc/342. Four of the eight guards are about honesty
// under truncation (counts are exact while the page is not, and the two truncation flags
// are separate) and about the two defaults disagreeing on purpose.

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const feedTenant = "tenant-344"

type feedFixture struct {
	svc *Service
	gdb *gorm.DB
}

// newFeedFixture seeds two visible datasets. The queue rows are written through the real
// AppendChangeEvent so the head/sequence columns are what production would have; only the
// status is rewritten afterwards, because these tests are about *reading* a queue in a
// given shape, not about how a row reaches that shape (that is doc/340/342's subject).
func newFeedFixture(t *testing.T) *feedFixture {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "change-event-feed.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "change-event-feed-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	for _, datasetID := range []string{"ds-a", "ds-b"} {
		seedScanBatchDataset(t, svc, feedTenant, datasetID)
	}
	return &feedFixture{svc: svc, gdb: gdb}
}

// event appends one queue row in the requested terminal-or-not status.
func (f *feedFixture) event(t *testing.T, datasetID, sourceKey, status string, observedAt time.Time) model.ChangeEvent {
	t.Helper()
	ctx := context.Background()
	event, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID:          feedTenant,
		DatasetID:         datasetID,
		BindingID:         "binding-344",
		SourceKey:         sourceKey,
		SourceKeyHash:     "hash-" + datasetID + "-" + sourceKey,
		Op:                model.ChangeOpUpsert,
		ScanID:            "scan-344",
		SourceChangeID:    "etag-344",
		IdempotencyKey:    "delivery-" + datasetID + "-" + sourceKey,
		SourceFingerprint: "sha-" + sourceKey,
		ObservedAt:        observedAt,
		Now:               observedAt,
	})
	if err != nil {
		t.Fatalf("append event %s/%s: %v", datasetID, sourceKey, err)
	}
	if status == model.ChangeEventPending {
		return *event
	}
	// A settled status must release the stream slot, or the next event on the same key
	// would collide with the partial unique index. Nothing here reuses a key, but a row
	// left holding a slot it does not own would make the fixture lie about the invariant
	// the queue is built on.
	updates := map[string]any{"status": status}
	if !model.ChangeEventStatusIsOpen(status) {
		updates["open_dedupe_key"] = nil
	}
	if err := f.gdb.WithContext(ctx).Model(&model.ChangeEvent{}).
		Where("id = ?", event.ID).Updates(updates).Error; err != nil {
		t.Fatalf("set status %s: %v", status, err)
	}
	reloaded, err := f.svc.Store.GetChangeEvent(ctx, feedTenant, event.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("reload event: %v", err)
	}
	return *reloaded
}

func (f *feedFixture) feed(t *testing.T, status string, limit int) *TenantChangeEventFeed {
	t.Helper()
	feed, err := f.svc.GetTenantChangeEventFeed(context.Background(), feedTenant, status, limit)
	if err != nil {
		t.Fatalf("feed(status=%q, limit=%d): %v", status, limit, err)
	}
	return feed
}

// TestWorkspaceFeedDefaultsToTheDeadLetters is the one decision that deliberately differs
// from the dataset panel (doc/343): at workspace scale `pending`/`staged` are the Worker's
// in-flight work — transient, unrequeueable, and changing under the reader. `failed` is the
// only status where a person is the missing ingredient, which is what this surface answers.
//
// The second half is the other side of the same coin: the spelled-out `open` must still
// give the whole unfinished set, because a console that shows both surfaces has to be able
// to ask for the same thing in the same word.
func TestWorkspaceFeedDefaultsToTheDeadLetters(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-a", "/docs/pending.txt", model.ChangeEventPending, now)
	f.event(t, "ds-a", "/docs/staged.txt", model.ChangeEventStaged, now)
	f.event(t, "ds-a", "/docs/failed.txt", model.ChangeEventFailed, now)

	feed := f.feed(t, "", 50)
	if feed.Status != "" {
		t.Fatalf("status echoed = %q, want the empty filter echo so the caller can see what it asked for", feed.Status)
	}
	if len(feed.Items) != 1 || feed.Items[0].SourceKey != "/docs/failed.txt" {
		t.Fatalf("default items = %+v, want only the dead letter", feed.Items)
	}
	// The headline is the whole unfinished queue even though the page is one row: that is
	// what makes "3 events waiting, 1 needs a person" visible in one payload.
	if feed.Totals != (ChangeEventQueueTotals{Pending: 1, Staged: 1, Failed: 1, Datasets: 1}) {
		t.Fatalf("default totals = %+v, want 1/1/1 over one dataset", feed.Totals)
	}

	open := f.feed(t, "open", 50)
	if len(open.Items) != 3 {
		t.Fatalf("open items = %d, want the whole unfinished queue", len(open.Items))
	}
}

// TestWorkspaceFeedCountsStayExactWhenThePageTruncates is the reason counts and rows are
// two reads. One boolean for both would have to answer "which one ran out".
func TestWorkspaceFeedCountsStayExactWhenThePageTruncates(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, key := range []string{"/docs/a.txt", "/docs/b.txt", "/docs/c.txt"} {
		f.event(t, "ds-a", key, model.ChangeEventFailed, now)
	}

	feed := f.feed(t, "", 1)
	if len(feed.Items) != 1 || !feed.Truncated {
		t.Fatalf("items = %d, truncated = %v; want one row and a truncated flag", len(feed.Items), feed.Truncated)
	}
	if feed.DatasetsTruncated {
		t.Fatalf("datasets_truncated = true, want false: the dataset list itself was complete")
	}
	if feed.Totals.Failed != 3 {
		t.Fatalf("totals.failed = %d, want 3 (a cut page must not cut the count)", feed.Totals.Failed)
	}
	if len(feed.Datasets) != 1 || feed.Datasets[0].Failed != 3 {
		t.Fatalf("dataset rows = %+v, want one row saying 3", feed.Datasets)
	}
}

// TestWorkspaceFeedNeverSeesAnotherTenantsQueue: the tenant *is* the scope, so another
// workspace's dataset id must not even be a name here. This is not a check the handler
// makes; it is the shape of the query.
func TestWorkspaceFeedNeverSeesAnotherTenantsQueue(t *testing.T) {
	f := newFeedFixture(t)
	ctx := context.Background()
	seedScanBatchDataset(t, f.svc, "tenant-other", "ds-other")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if _, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: "tenant-other", DatasetID: "ds-other", BindingID: "b",
		SourceKey: "/docs/x", SourceKeyHash: "hash-other", Op: model.ChangeOpUpsert,
		ScanID: "scan-other", IdempotencyKey: "delivery-other", SourceFingerprint: "sha",
		ObservedAt: now, Now: now,
	}); err != nil {
		t.Fatalf("append other tenant event: %v", err)
	}

	feed := f.feed(t, "open", 50)
	if len(feed.Items) != 0 || len(feed.Datasets) != 0 {
		t.Fatalf("feed = %+v, want nothing from another workspace", feed)
	}
	if feed.Totals != (ChangeEventQueueTotals{}) {
		t.Fatalf("totals = %+v, want zeroes", feed.Totals)
	}
}

// TestWorkspaceFeedSaysWhenTheDatasetIsGone: deleting a dataset does not cascade its
// events, so a dead letter can outlive the thing it was going to change. A nameless row
// would read as a naming bug; the flag says the event has nowhere to be applied.
func TestWorkspaceFeedSaysWhenTheDatasetIsGone(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-gone", "/docs/orphan.txt", model.ChangeEventFailed, now)

	feed := f.feed(t, "", 50)
	if len(feed.Datasets) != 1 {
		t.Fatalf("dataset rows = %+v, want the orphan's row (it is still somebody's queue)", feed.Datasets)
	}
	row := feed.Datasets[0]
	if !row.DatasetDeleted || row.DatasetName != "" {
		t.Fatalf("row = %+v, want dataset_deleted with no name", row)
	}
	if len(feed.Items) != 1 || feed.Items[0].DatasetID != "ds-gone" {
		t.Fatalf("items = %+v, want the orphaned event", feed.Items)
	}
}

// TestWorkspaceFeedSortsWhoNeedsAttentionFirst pins the order the console relies on: dead
// letters before in-flight work, more before fewer, and the tiebreak stable so a refresh
// does not shuffle unchanged rows.
func TestWorkspaceFeedSortsWhoNeedsAttentionFirst(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-b", "/docs/b1.txt", model.ChangeEventPending, now)
	f.event(t, "ds-b", "/docs/b2.txt", model.ChangeEventFailed, now)
	f.event(t, "ds-a", "/docs/a1.txt", model.ChangeEventFailed, now)
	f.event(t, "ds-a", "/docs/a2.txt", model.ChangeEventFailed, now)

	feed := f.feed(t, "", 50)
	if len(feed.Datasets) != 2 {
		t.Fatalf("dataset rows = %+v, want two", feed.Datasets)
	}
	if feed.Datasets[0].DatasetID != "ds-a" || feed.Datasets[0].Failed != 2 {
		t.Fatalf("first row = %+v, want ds-a with two dead letters", feed.Datasets[0])
	}
	if feed.Datasets[1].DatasetID != "ds-b" {
		t.Fatalf("second row = %+v, want ds-b", feed.Datasets[1])
	}
	if feed.Totals.Datasets != 2 {
		t.Fatalf("totals.datasets = %d, want 2", feed.Totals.Datasets)
	}
}

// TestWorkspaceFeedKeepsTheOrderStableWhenNothingDistinguishesTheRows guards the last sort
// key. Two datasets with the same counts and the same oldest timestamp have no reason to
// prefer one over the other — and the rows arrive from a map, so without a tiebreak their
// order is whatever the map felt like. That is not a cosmetic problem: an operator watching
// the panel refresh sees rows swap places and reads it as a change in the queue.
func TestWorkspaceFeedKeepsTheOrderStableWhenNothingDistinguishesTheRows(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, datasetID := range []string{"ds-a", "ds-b"} {
		f.event(t, datasetID, "/docs/"+datasetID+".txt", model.ChangeEventFailed, now)
	}
	var first string
	for attempt := 0; attempt < 20; attempt++ {
		feed := f.feed(t, "", 50)
		order := feed.Datasets[0].DatasetID + "," + feed.Datasets[1].DatasetID
		if attempt == 0 {
			first = order
			continue
		}
		if order != first {
			t.Fatalf("order changed between two identical reads: %q then %q; "+
				"the rows come from a map: without a deterministic last key the panel shuffles "+
				"rows that did not change", first, order)
		}
	}
	if first != "ds-a,ds-b" {
		t.Fatalf("tie order = %q, want ds-a,ds-b (dataset_id ascending)", first)
	}
}

// TestWorkspaceFeedTotalsDoNotFollowTheFilter: the headline is "what is waiting", not "how
// many rows matched this filter". A number whose meaning changes with a dropdown is the
// same class of bug as a merged freshness score — right number, wrong question.
func TestWorkspaceFeedTotalsDoNotFollowTheFilter(t *testing.T) {
	f := newFeedFixture(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-a", "/docs/a.txt", model.ChangeEventFailed, now)
	f.event(t, "ds-a", "/docs/b.txt", model.ChangeEventFailed, now)
	f.event(t, "ds-a", "/docs/c.txt", model.ChangeEventPublished, now)

	feed := f.feed(t, model.ChangeEventPublished, 50)
	if len(feed.Items) != 1 || feed.Items[0].SourceKey != "/docs/c.txt" {
		t.Fatalf("items = %+v, want the published row the filter named", feed.Items)
	}
	if feed.Totals.Failed != 2 || feed.Totals.Pending != 0 {
		t.Fatalf("totals = %+v, want the two waiting dead letters regardless of the filter", feed.Totals)
	}
}

// TestWorkspaceFeedMeasuresHowLongTheOldestHasWaited: "how many" and "for how long" are the
// two halves of urgency, and the duration is computed server-side because a browser clock
// would turn a forgotten dead letter into a fresh one.
func TestWorkspaceFeedMeasuresHowLongTheOldestHasWaited(t *testing.T) {
	f := newFeedFixture(t)
	old := time.Now().UTC().Add(-2 * time.Hour)
	f.event(t, "ds-a", "/docs/old.txt", model.ChangeEventFailed, old)
	f.event(t, "ds-a", "/docs/new.txt", model.ChangeEventFailed, time.Now().UTC())

	feed := f.feed(t, "", 50)
	row := feed.Datasets[0]
	if row.OldestObservedAt == nil || row.OldestWaitingSeconds == nil {
		t.Fatalf("row = %+v, want the oldest timestamp and its age", row)
	}
	if *row.OldestWaitingSeconds < 7000 {
		t.Fatalf("oldest_waiting_seconds = %d, want roughly two hours", *row.OldestWaitingSeconds)
	}
}

// TestWorkspaceFeedRejectsAnUnknownStatus: the filter is a closed set, and guessing would
// show a caller the wrong queue with a 200.
func TestWorkspaceFeedRejectsAnUnknownStatus(t *testing.T) {
	f := newFeedFixture(t)
	_, err := f.svc.GetTenantChangeEventFeed(context.Background(), feedTenant, "claimed", 50)
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) || httpErr.Status != 400 || httpErr.Code != 40025 {
		t.Fatalf("feed(status=claimed) = %v, want 400/40025 (`claimed` is not a status)", err)
	}
}

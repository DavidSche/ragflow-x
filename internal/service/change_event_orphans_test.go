package service

// doc/develop/345's guards: the reconcile report has a reader, and the reader is honest
// about four things the log line never had to be.
//
// The fixtures below build the two orphan shapes the same way
// TestReconcileReportsOrphansWithoutRepairingThem does — by breaking the invariant behind
// the queue's back (a revision that stopped being active, a head pointer that stopped
// pointing) — because that is the only way these rows exist: no service path produces them,
// which is precisely why the sweep exists.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// seedTwoOrphans returns a fixture holding one orphan of each kind, ready to be read.
func seedTwoOrphans(t *testing.T) *dedupeFixture {
	t.Helper()
	return seedTwoOrphansIn(t, newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"}))
}

// seedTwoOrphansIn breaks the same two invariants on a fixture the caller built, so the
// PostgreSQL contract reuses this seeding instead of restating it. Two copies of "what an
// orphan looks like" would be two definitions of the thing under test.
func seedTwoOrphansIn(t *testing.T, f *dedupeFixture) *dedupeFixture {
	t.Helper()
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	f.publish(t)
	if report := f.settle(t, clock); report.Published != 1 {
		t.Fatalf("settle = %+v, want the event published", report)
	}
	newest, err := f.svc.Store.GetIncrementalLedger(ctx, f.conn.TenantID, f.conn.TargetDatasetID, f.sourceKey("docs/a.txt"))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	newest.State = model.IncrementalStateFailed
	newest.VerifiedAt = nil
	newest.FailureReason = "injected: the revision stopped being active"
	if err := f.svc.Store.UpdateIncrementalLedger(ctx, newest); err != nil {
		t.Fatalf("fail the revision: %v", err)
	}

	// The open orphan needs a second source key, because the first one is now settled: an
	// event only holds a slot it has not finished with.
	f.objects["docs/b.txt"] = "beta"
	f.scan(t)
	openEvents, err := f.svc.Store.ListOpenChangeEventsByTenant(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(openEvents) != 1 {
		t.Fatalf("open events = %d, want one", len(openEvents))
	}
	if err := f.gdb.WithContext(ctx).Exec(
		"UPDATE rgx_source_event_head SET open_content_event_id = NULL, open_content_event_seq = NULL WHERE source_key_hash = ?",
		openEvents[0].SourceKeyHash).Error; err != nil {
		t.Fatalf("break the head pointer: %v", err)
	}
	return f
}

// TestOrphanReadPutsTheDenominatorNextToTheFindings is the first guard, and it is the one
// that keeps this screen from lying: two findings over "we looked at nothing" is not the
// same sentence as two findings over fifty events, and a payload with only the numerator
// cannot tell them apart.
func TestOrphanReadPutsTheDenominatorNextToTheFindings(t *testing.T) {
	f := seedTwoOrphans(t)
	listing, err := f.svc.GetTenantChangeEventOrphans(context.Background(), f.conn.TenantID, "", 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if listing.Totals.PublishedWithoutRevision != 1 || listing.Totals.OpenWithoutHead != 1 {
		t.Fatalf("totals = %+v, want one of each kind", listing.Totals)
	}
	if listing.Checked.ScannedPublished == 0 || listing.Checked.ScannedOpen == 0 {
		t.Fatalf("checked = %+v, want the sweep's denominator to travel with the counts", listing.Checked)
	}
	if len(listing.Items) != 2 {
		t.Fatalf("items = %d, want both findings", len(listing.Items))
	}
	if listing.PublishedTruncated || listing.OpenTruncated {
		t.Fatal("a listing over two rows is truncated")
	}
	// The published orphan survives the fixture's settle, so it is also the sweep's single
	// scanned published event. Asserting the exact pair keeps a future refactor from
	// quietly reporting the *report's* length as the denominator.
	if listing.Checked.ScannedPublished != 1 {
		t.Fatalf("scanned_published = %d, want 1", listing.Checked.ScannedPublished)
	}
	for _, item := range listing.Items {
		if item.SourceKey == "" || item.Op == "" || item.Status == "" {
			t.Fatalf("item %+v has no coordinates", item)
		}
		if item.DatasetName != "ds-s5" {
			t.Fatalf("dataset_name = %q, want the link's name", item.DatasetName)
		}
		if item.DatasetDeleted {
			t.Fatalf("item %+v says its dataset is gone, but it is not", item)
		}
		if item.AgeSeconds == nil || *item.AgeSeconds < 0 {
			t.Fatalf("age_seconds = %v, want a non-negative server-computed age", item.AgeSeconds)
		}
		// A reason outside the closed set is untranslatable: the console would have to
		// print the English `detail` and pretend that was localization.
		known := false
		for _, reason := range ChangeEventOrphanReasons() {
			if reason == item.Reason {
				known = true
			}
		}
		if !known {
			t.Fatalf("reason %q is not in the closed set %v", item.Reason, ChangeEventOrphanReasons())
		}
		if item.Kind == ChangeOrphanPublishedWithoutRevision {
			// The fixture's ledger row exists and is `failed`, so "no revision at all" is not a
			// reading of these rows — it is a different (and wrong) sentence. Pinning both halves
			// of the reason keeps the label attached to what the ledger actually held.
			if item.Reason != ChangeOrphanReasonNewestNotActive || item.ReasonState != model.IncrementalStateFailed {
				t.Fatalf("published orphan reason = %q/%q, want newest_not_active/failed",
					item.Reason, item.ReasonState)
			}
		} else if item.Reason == ChangeOrphanReasonNewestNotActive && item.ReasonState == "" {
			t.Fatalf("reason %q without a state: the sentence would read 'the newest one is '", item.Reason)
		}
		if item.Reason == ChangeOrphanReasonNoActiveRevision || item.Reason == ChangeOrphanReasonNewestNotActive {
			if item.Kind != ChangeOrphanPublishedWithoutRevision {
				t.Fatalf("reason %q belongs to the published kind, got %q", item.Reason, item.Kind)
			}
		}
	}
}

// TestOrphanReadTotalsDoNotFollowTheKindFilter is doc/344 §2.3's rule arriving at its second
// surface: the headline is "what is wrong in this workspace", and a dropdown must not be able
// to make half of it disappear while the operator is looking at the other half.
func TestOrphanReadTotalsDoNotFollowTheKindFilter(t *testing.T) {
	f := seedTwoOrphans(t)
	listing, err := f.svc.GetTenantChangeEventOrphans(
		context.Background(), f.conn.TenantID, ChangeOrphanOpenWithoutHead, 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if len(listing.Items) != 1 || listing.Items[0].Kind != ChangeOrphanOpenWithoutHead {
		t.Fatalf("items = %+v, want only the open kind", listing.Items)
	}
	if listing.Totals.PublishedWithoutRevision != 1 || listing.Totals.OpenWithoutHead != 1 {
		t.Fatalf("totals = %+v, want both kinds even though the rows are filtered", listing.Totals)
	}
	if listing.Kind != ChangeOrphanOpenWithoutHead {
		t.Fatalf("kind = %q, want the applied filter echoed back", listing.Kind)
	}
}

// TestOrphanReadRefusesAnUnknownKind: a misspelled filter that comes back as an empty list
// reads as "nothing is wrong", which is the most reassuring wrong answer available here.
func TestOrphanReadRefusesAnUnknownKind(t *testing.T) {
	f := seedTwoOrphans(t)
	if _, err := f.svc.GetTenantChangeEventOrphans(
		context.Background(), f.conn.TenantID, "published_without_revision", 0); err == nil {
		t.Fatal("a misspelled kind was accepted, so the screen would show an empty, healthy-looking list")
	} else if he, ok := err.(*httperr.Error); !ok || he.Code != 40025 || he.Status != 400 {
		t.Fatalf("error = %v, want 400/40025 (invalid filter value)", err)
	}
}

// TestOrphanReadSaysWhenItsDatasetIsGone: the finding is then unrepairable in the strictest
// sense — the row contradicts the schema and there is nowhere to apply the answer — so the
// payload has to say so instead of handing the console an empty name to print.
func TestOrphanReadSaysWhenItsDatasetIsGone(t *testing.T) {
	f := seedTwoOrphans(t)
	ctx := context.Background()
	if err := f.gdb.WithContext(ctx).Exec(
		"DELETE FROM rgx_dataset_link WHERE id = ?", f.conn.TargetDatasetID).Error; err != nil {
		t.Fatalf("delete the dataset link: %v", err)
	}
	listing, err := f.svc.GetTenantChangeEventOrphans(ctx, f.conn.TenantID, "", 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if len(listing.Items) != 2 {
		t.Fatalf("items = %d, want the findings to survive their dataset", len(listing.Items))
	}
	for _, item := range listing.Items {
		if !item.DatasetDeleted {
			t.Fatalf("item %+v has no dataset and does not say so", item)
		}
		if item.DatasetName != "" {
			t.Fatalf("dataset_name = %q for a deleted dataset", item.DatasetName)
		}
	}
}

// TestOrphanReadPutsTheLongestStrandedFirst: the row that has been contradicting the schema
// the longest is the one that has been misleading a reader the longest.
//
// The last key is the event id, so a refresh cannot shuffle rows that did not change — the
// same trap doc/344 §2.7 recorded, in a listing whose rows also come out of a report slice.
func TestOrphanReadPutsTheLongestStrandedFirst(t *testing.T) {
	f := seedTwoOrphans(t)
	ctx := context.Background()

	// A second open orphan, observed a week earlier, with the head broken the same way.
	f.objects["docs/c.txt"] = "gamma"
	f.scan(t)
	openEvents, err := f.svc.Store.ListOpenChangeEventsByTenant(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(openEvents) != 2 {
		t.Fatalf("open events = %d, want two", len(openEvents))
	}
	oldest := ""
	for _, event := range openEvents {
		if event.SourceKey == f.sourceKey("docs/c.txt") {
			oldest = event.ID
		}
	}
	if oldest == "" {
		t.Fatal("could not find the third event")
	}
	for _, event := range openEvents {
		if err := f.gdb.WithContext(ctx).Exec(
			"UPDATE rgx_source_event_head SET open_content_event_id = NULL, open_content_event_seq = NULL WHERE source_key_hash = ?",
			event.SourceKeyHash).Error; err != nil {
			t.Fatalf("break the head pointer: %v", err)
		}
	}
	if err := f.gdb.WithContext(ctx).Exec(
		"UPDATE rgx_change_event SET observed_at = ? WHERE id = ?",
		time.Now().UTC().Add(-7*24*time.Hour).Format("2006-01-02 15:04:05.999999999-07:00"), oldest).Error; err != nil {
		t.Fatalf("age the third event: %v", err)
	}

	for attempt := 0; attempt < 5; attempt++ {
		listing, err := f.svc.GetTenantChangeEventOrphans(
			ctx, f.conn.TenantID, ChangeOrphanOpenWithoutHead, 0)
		if err != nil {
			t.Fatalf("read orphans: %v", err)
		}
		if listing.Totals.OpenWithoutHead != 2 {
			t.Fatalf("open orphans = %d, want two", listing.Totals.OpenWithoutHead)
		}
		if len(listing.Items) != 2 {
			t.Fatalf("items = %d, want two", len(listing.Items))
		}
		first, second := listing.Items[0], listing.Items[1]
		if first.EventID != oldest {
			t.Fatalf("attempt %d: first row is %s, want the week-old one %s", attempt, first.EventID, oldest)
		}
		if first.AgeSeconds == nil || *first.AgeSeconds < 6*24*3600 {
			t.Fatalf("age_seconds = %v, want the server to compute about a week", first.AgeSeconds)
		}
		if second.AgeSeconds == nil || first.ObservedAt.After(second.ObservedAt) {
			t.Fatalf("rows are not oldest-first: %s then %s", first.ObservedAt, second.ObservedAt)
		}
	}
}

// TestOrphanReadCountsAreFloorsWhenTheSweepIsPaged pins the honest half of the truncation
// story: the sweep can only count what it read, so a truncated class's number is a lower
// bound. The payload therefore carries one flag per class — a single boolean could not say
// which count the operator has to read as 「至少」.
func TestOrphanReadCountsAreFloorsWhenTheSweepIsPaged(t *testing.T) {
	f := seedTwoOrphans(t)
	// limit=1 pages each class at one row. The published class has exactly one row, so it
	// reports `truncated` too (a full page cannot be told from a page that filled exactly);
	// that over-reporting is the reconciler's existing, deliberate bias — a truncated sweep
	// that says "the rest are fine" is the one thing it must never do.
	listing, err := f.svc.GetTenantChangeEventOrphans(context.Background(), f.conn.TenantID, "", 1)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if !listing.PublishedTruncated || !listing.OpenTruncated {
		t.Fatalf("truncation = %v/%v, want both classes to report the page limit",
			listing.PublishedTruncated, listing.OpenTruncated)
	}
	if listing.Totals.PublishedWithoutRevision != 1 || listing.Totals.OpenWithoutHead != 1 {
		t.Fatalf("totals = %+v, want the counts of the rows that were read", listing.Totals)
	}
}

// TestOrphanReadIsScopedToTheTenant: the tenant is the scope and there is no dataset
// resolver, so the isolation has to come from the query — and the only way to prove it is
// to put a convincing orphan in somebody else's workspace.
func TestOrphanReadIsScopedToTheTenant(t *testing.T) {
	f := seedTwoOrphans(t)
	listing, err := f.svc.GetTenantChangeEventOrphans(context.Background(), "tenant-somebody-else", "", 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if len(listing.Items) != 0 || listing.Totals.PublishedWithoutRevision != 0 || listing.Totals.OpenWithoutHead != 0 {
		t.Fatalf("another workspace's read saw %+v", listing)
	}
	if listing.Checked.ScannedPublished != 0 || listing.Checked.ScannedOpen != 0 {
		t.Fatalf("checked = %+v, want an empty sweep", listing.Checked)
	}
}

package service

// The reconciler and its reader, on the production dialect.
//
// doc/develop/345 §7 named this file's absence as the one gap the slice left open: the
// orphan read had been proven on sqlite only, so no contract had ever produced an orphan on
// PostgreSQL — the dialect where `observed_at` is a timestamptz that pgx hands back as
// time.Time, where `status IN ('failed')` runs through the real planner, and where the
// partial unique indexes that make "an open event holds the slot" true were created by
// migration rather than by a file's index list.
//
// That is not pedantry: doc/develop/304 §4 E179 records the same shape of gap, where
// deleting the `time.Time` branch of an aggregate parser left 41 packages green while
// production would have printed no age at all. A sweep whose findings have only ever been
// produced on a file database is evidence about the file database.
//
// Two claims here, one per test. The first is that both kinds are found, with the reasons
// and denominators the console reads, and that finding them changed nothing (report, do not
// repair — doc/306 §1473). The second is that the age a person sees is computed from the
// instant PostgreSQL stores: the column is backdated seven days through SQL, and the payload
// has to say so.

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

// newPostgresDedupeFixture is the S5 fixture on PostgreSQL. It goes through db.Open with a
// config.Database rather than gorm.Open with a DSN on purpose: that is the path cmd/server
// walks, including whatever pool settings and dialector options it applies.
func newPostgresDedupeFixture(t *testing.T, objects map[string]string) *dedupeFixture {
	t.Helper()
	// A clone of a migrated template, not a fresh migration: a full db.Migrate is 18.9 s
	// against the drill box (doc/develop/352). The build callback walks db.Open — the same
	// path cmd/server takes — so the template carries that dialector setup too.
	target := dbtest.PostgresTemplate(t, "svc_contract", dbtest.TemplateFingerprint(db.LatestMigrationVersion()),
		func(tb testing.TB, template dbtest.Target) {
			gdb, err := db.Open(template.Database())
			if err != nil {
				tb.Fatalf("open postgres template database: %v", err)
			}
			if err := db.Migrate(gdb); err != nil {
				tb.Fatalf("migrate postgres template database: %v", err)
			}
			if sqlDB, err := gdb.DB(); err == nil {
				_ = sqlDB.Close()
			}
		})
	gdb, err := db.Open(target.Database())
	if err != nil {
		t.Fatalf("open isolated postgres database: %v", err)
	}
	return newDedupeFixtureOn(t, gdb, objects)
}

// TestReconcileFindsBothOrphanKindsOnPostgreSQL is the sweep's contract on the dialect that
// ships. It asserts the two findings, their closed-set reasons, the denominator that makes
// "0" readable, and — in the last block — that the sweep left the contradiction in place.
func TestReconcileFindsBothOrphanKindsOnPostgreSQL(t *testing.T) {
	f := seedTwoOrphansIn(t, newPostgresDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"}))
	ctx := context.Background()
	tenant := f.conn.TenantID

	report, err := f.svc.ReconcileTenantChangeEvents(ctx, tenant, 0)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Orphans) != 2 {
		t.Fatalf("orphans = %d (%+v), want one of each kind", len(report.Orphans), report.Orphans)
	}
	if report.ScannedPublished == 0 || report.ScannedOpen == 0 {
		t.Fatalf("scanned = %d published / %d open, want both classes examined", report.ScannedPublished, report.ScannedOpen)
	}
	if report.Truncated || report.TruncatedPublished || report.TruncatedOpen {
		t.Fatalf("truncated = %+v, want a complete sweep of six rows", report)
	}

	seen := map[string]ChangeEventOrphan{}
	for _, orphan := range report.Orphans {
		seen[orphan.Kind] = orphan
	}
	published, ok := seen[ChangeOrphanPublishedWithoutRevision]
	if !ok {
		t.Fatalf("kinds = %v, want %s", keysOf(seen), ChangeOrphanPublishedWithoutRevision)
	}
	// The fixture failed the revision on purpose, so "the newest row is not active" is the
	// honest answer; `no_active_revision` would mean the ledger row vanished, which is a
	// different repair.
	if published.Reason != ChangeOrphanReasonNewestNotActive || published.ReasonState != model.IncrementalStateFailed {
		t.Fatalf("published orphan = %+v, want %s/%s", published, ChangeOrphanReasonNewestNotActive, model.IncrementalStateFailed)
	}
	if published.Status != model.ChangeEventPublished || published.Op != model.ChangeOpUpsert {
		t.Fatalf("published orphan = %+v, want the published upsert", published)
	}

	open, ok := seen[ChangeOrphanOpenWithoutHead]
	if !ok {
		t.Fatalf("kinds = %v, want %s", keysOf(seen), ChangeOrphanOpenWithoutHead)
	}
	// The fixture nulled the head's pointer, so the head row exists and the slot is empty.
	// `no_head_row` here would mean the seeding broke the wrong thing.
	if open.Reason != ChangeOrphanReasonSlotVacant || open.HolderEventID != "" {
		t.Fatalf("open orphan = %+v, want %s with no holder", open, ChangeOrphanReasonSlotVacant)
	}

	// The reader agrees with the sweep, denominators included: it is the same derivation,
	// and this is the assertion that keeps it that way.
	listing, err := f.svc.GetTenantChangeEventOrphans(ctx, tenant, "", 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if listing.Totals.PublishedWithoutRevision != 1 || listing.Totals.OpenWithoutHead != 1 {
		t.Fatalf("totals = %+v, want one of each kind", listing.Totals)
	}
	if listing.Checked.ScannedPublished != report.ScannedPublished || listing.Checked.ScannedOpen != report.ScannedOpen {
		t.Fatalf("checked = %+v, want the report's %d/%d", listing.Checked, report.ScannedPublished, report.ScannedOpen)
	}
	if len(listing.Items) != 2 || listing.PublishedTruncated || listing.OpenTruncated {
		t.Fatalf("items = %d truncated = %v/%v, want both findings and no truncation", len(listing.Items), listing.PublishedTruncated, listing.OpenTruncated)
	}

	// Report, do not repair (doc/306 §1473). The assertion is *which* orphans, not how
	// many: a sweep that "fixed" the open orphan by publishing it would leave the count at
	// two (one published orphan becomes another), so a count-only guard would stay green
	// while the reconciler had become a second writer. This experiment is on record in
	// tmp/mutate_345_pg_service.py — the first version of this block asserted the length
	// and did not go red.
	second, err := f.svc.ReconcileTenantChangeEvents(ctx, tenant, 0)
	if err != nil {
		t.Fatalf("reconcile again: %v", err)
	}
	if got, want := kindCounts(second.Orphans), kindCounts(report.Orphans); got != want {
		t.Fatalf("orphan kinds after a second sweep = %v, want %v unchanged (a sweep that repairs turns one kind into another)", got, want)
	}
	newest, err := f.svc.Store.GetIncrementalLedger(ctx, tenant, f.conn.TargetDatasetID, f.sourceKey("docs/a.txt"))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if newest == nil || newest.State != model.IncrementalStateFailed {
		t.Fatalf("ledger = %+v, want the failed revision untouched", newest)
	}
	// And the row itself is where it was: still open, still unclaimed by the head.
	stillOpen, err := f.svc.Store.ListOpenChangeEventsByTenant(ctx, tenant, 50)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(stillOpen) != 1 || stillOpen[0].ID != open.EventID || stillOpen[0].Status != model.ChangeEventPending {
		t.Fatalf("open events = %+v, want the pending event %s untouched", stillOpen, open.EventID)
	}
	head, err := f.svc.Store.GetSourceEventHead(ctx, tenant, f.conn.TargetDatasetID, stillOpen[0].SourceKeyHash)
	if err != nil {
		t.Fatalf("read head: %v", err)
	}
	if head == nil || head.OpenEventID(stillOpen[0].Stream()) != nil {
		t.Fatalf("head = %+v, want the slot still vacant (the sweep must not have claimed it)", head)
	}
}

// kindCounts is the fixture's answer to "the same two findings": kinds, not rows. Order is
// the sweep's, so a changed kind cannot hide behind a changed id.
func kindCounts(orphans []ChangeEventOrphan) string {
	counts := make([]string, 0, len(orphans))
	for _, orphan := range orphans {
		counts = append(counts, orphan.Kind)
	}
	sort.Strings(counts)
	return strings.Join(counts, ",")
}

// TestOrphanAgeIsComputedFromThePostgresInstant backdates the column through SQL and reads
// the age back through the public payload. On sqlite `observed_at` is stored text and the
// age path would parse it; on PostgreSQL it is a timestamptz, so the value arrives as a
// time.Time and the only way the age can be right is if that instant survived the round
// trip. A parser that silently returned the zero time would print a four-decade-old
// contradiction rather than a week-old one — confidently, and with a number.
func TestOrphanAgeIsComputedFromThePostgresInstant(t *testing.T) {
	f := seedTwoOrphansIn(t, newPostgresDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"}))
	ctx := context.Background()
	tenant := f.conn.TenantID

	openEvents, err := f.svc.Store.ListOpenChangeEventsByTenant(ctx, tenant, 50)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(openEvents) != 1 {
		t.Fatalf("open events = %d, want one", len(openEvents))
	}
	backdated := time.Now().UTC().Add(-7 * 24 * time.Hour).Truncate(time.Microsecond)
	if err := f.gdb.WithContext(ctx).Exec(
		"UPDATE rgx_change_event SET observed_at = ? WHERE id = ?", backdated, openEvents[0].ID).Error; err != nil {
		t.Fatalf("backdate the open event: %v", err)
	}

	listing, err := f.svc.GetTenantChangeEventOrphans(ctx, tenant, ChangeOrphanOpenWithoutHead, 0)
	if err != nil {
		t.Fatalf("read orphans: %v", err)
	}
	if len(listing.Items) != 1 {
		t.Fatalf("items = %d, want the backdated open orphan", len(listing.Items))
	}
	item := listing.Items[0]
	if !item.ObservedAt.Equal(backdated) {
		t.Fatalf("observed_at = %s, want the instant written (%s)", item.ObservedAt.Format(time.RFC3339Nano), backdated.Format(time.RFC3339Nano))
	}
	// Not `Location() == time.UTC`: pgx hands a timestamptz back in the session's zone
	// (Local on a machine with TZ set), so demanding UTC here would assert a property the
	// database does not owe us. What the console receives is JSON, so that is the shape
	// worth pinning — the instant has to survive the wire, offset and all.
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode orphan: %v", err)
	}
	var wire struct {
		ObservedAt time.Time `json:"observed_at"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode orphan: %v", err)
	}
	if !wire.ObservedAt.Equal(backdated) {
		t.Fatalf("wire observed_at = %s, want the instant written", wire.ObservedAt.Format(time.RFC3339Nano))
	}
	if item.AgeSeconds == nil {
		t.Fatal("age_seconds = null, want the server to compute it")
	}
	// A week, with a day of slack for clock skew between this box and the drill box.
	if *item.AgeSeconds < 6*24*60*60 || *item.AgeSeconds > 8*24*60*60 {
		t.Fatalf("age_seconds = %d, want roughly seven days", *item.AgeSeconds)
	}

	// The kind filter narrows the rows but not the denominator (doc/345 §2.3). Asking for
	// one kind must not turn a six-row sweep into "we looked at one thing".
	both, err := f.svc.GetTenantChangeEventOrphans(ctx, tenant, "", 0)
	if err != nil {
		t.Fatalf("read both kinds: %v", err)
	}
	if both.Checked != listing.Checked {
		t.Fatalf("checked changed with the filter: %+v vs %+v", both.Checked, listing.Checked)
	}
	if both.Totals.OpenWithoutHead != listing.Totals.OpenWithoutHead || both.Totals.PublishedWithoutRevision != 1 {
		t.Fatalf("totals change with the filter: %+v vs %+v", both.Totals, listing.Totals)
	}
}

// keysOf is a test-only helper: a failure that prints "kinds = []" makes the reader run the
// sweep by hand.
func keysOf(orphans map[string]ChangeEventOrphan) []string {
	kinds := make([]string, 0, len(orphans))
	for kind := range orphans {
		kinds = append(kinds, kind)
	}
	return kinds
}

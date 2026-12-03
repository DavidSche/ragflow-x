package service

// doc/340 S6's guards. The queue's repository halves are pinned in
// internal/repository/change_event_queue_test.go (lease, fence, release); what is pinned
// here is the *loop*: that a pass settles what the ledger actually says, that a Worker
// which dies mid-claim is picked up by the next one instead of losing the event, that an
// event superseded while it was being worked on cannot be written back to `published`, and
// that the reconciler's report has no write side effects to hide behind.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// workerNow is the clock every guard in this file drives explicitly. The lease is the
// subject of two of them, and a test that sleeps for a real expiry is both slow and
// unable to name the boundary it crossed.
type workerClock struct{ at time.Time }

func (c *workerClock) now() time.Time          { return c.at }
func (c *workerClock) advance(d time.Duration) { c.at = c.at.Add(d) }

func newWorkerClock() *workerClock {
	return &workerClock{at: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
}

func (f *dedupeFixture) workerOptions(clock *workerClock) ChangeEventWorkerOptions {
	return ChangeEventWorkerOptions{
		Interval:   time.Minute,
		Lease:      2 * time.Minute,
		RetryDelay: time.Second,
		Now:        clock.now,
	}
}

func (f *dedupeFixture) settle(t *testing.T, clock *workerClock) ChangeEventWorkerReport {
	t.Helper()
	report, err := f.svc.SettleChangeEvents(context.Background(), f.workerOptions(clock))
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	return report
}

// TestWorkerPublishesAnEventOnlyWhenItsRevisionIsLive is the worker's basic contract, and
// the two halves are the point: before the parse comes back the event must stay open (a
// `published` event with nothing live is the reading the reconciler greps for), and after
// it must be settled — otherwise the source key's one slot is held forever and the next
// observation can only supersede.
func TestWorkerPublishesAnEventOnlyWhenItsRevisionIsLive(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	clock := newWorkerClock()

	f.scan(t)

	// The revision is still parsing: the intent is not true yet, so the pass retries it
	// rather than publishing it.
	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Retried != 1 || report.Published != 0 {
		t.Fatalf("pass while parsing = %+v, want one claim and one retry", report)
	}
	events := f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventPending {
		t.Fatalf("event status after a retry = %q, want pending", events[0].Status)
	}
	if !strings.Contains(events[0].LastError, "parsing") {
		t.Fatalf("retry cause = %q, want it to name the pending parse", events[0].LastError)
	}

	f.publish(t)
	clock.advance(2 * time.Second)
	report = f.settle(t, clock)
	if report.Claimed != 1 || report.Published != 1 || report.Retried != 0 {
		t.Fatalf("pass after the parse = %+v, want one published event", report)
	}
	events = f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventPublished || events[0].OpenDedupeKey != nil || events[0].LastError != "" {
		t.Fatalf("settled event = %+v, want published with its slot released", events[0])
	}
	if head := f.head(t, "docs/a.txt"); head.OpenContentEventID != nil {
		t.Fatalf("head still points at the published event: %v", *head.OpenContentEventID)
	}
	// The slot is free, which is what lets the next change in — the same claim the S3
	// guard makes at the repository layer, now through the loop that will actually do it.
	f.objects["docs/a.txt"] = "beta"
	if stats := f.scan(t); stats.Changed != 1 || stats.Failed != 0 {
		t.Fatalf("scan after settle = %+v, want the changed object accepted", stats)
	}
	if events := f.events(t, "docs/a.txt"); len(events) != 2 || events[1].SourceEventSeq != 2 {
		t.Fatalf("events after the next change = %+v, want a second event", events)
	}
}

// TestWorkerRecoversAfterClaimingAndDying is S28: the Worker that claimed an event is
// gone, and nobody noticed because nothing sits in a `claimed` status — the row is still
// `pending` with a lease that has not expired yet.
//
// The reading that matters is the pair: while the lease holds, a second Worker must not
// touch the event (otherwise two publishers work the same intent); after it expires, a
// second Worker must finish it *without producing a second revision*, because the crash
// was not a new change.
func TestWorkerRecoversAfterClaimingAndDying(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	clock := newWorkerClock()
	f.scan(t)
	f.publish(t)

	// The dead Worker: it claims and says nothing. Claiming is the only half of a pass
	// that survives the process, so this is exactly what a crash leaves behind.
	dead, err := f.svc.Store.ClaimChangeEvents(context.Background(), 8, clock.now(), 2*time.Minute)
	if err != nil {
		t.Fatalf("dead worker claim: %v", err)
	}
	if len(dead) != 1 {
		t.Fatalf("dead worker claimed %d events, want 1", len(dead))
	}

	clock.advance(time.Minute)
	report := f.settle(t, clock)
	if report.Claimed != 0 {
		t.Fatalf("a pass inside the dead Worker's lease claimed %d events", report.Claimed)
	}

	clock.advance(2 * time.Minute)
	report = f.settle(t, clock)
	if report.Claimed != 1 || report.Published != 1 {
		t.Fatalf("pass after the lease expired = %+v, want the event settled", report)
	}
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 || events[0].Status != model.ChangeEventPublished {
		t.Fatalf("events after recovery = %+v, want one published event", events)
	}
	// The crashed attempt consumed budget: "crash" must not be the one failure mode that
	// never spends a retry (the attempt is counted at claim time, not at failure time).
	if events[0].Attempts != 2 {
		t.Fatalf("attempts = %d, want 2: the dead Worker's claim counts", events[0].Attempts)
	}
	if rows := f.ledgerRows(t); len(rows) != 1 {
		t.Fatalf("ledger rows = %d, want 1: recovery must not upload again", len(rows))
	}
}

// TestWorkerCannotPublishAnEventItWasSupersededOn is S34, the "old Worker comes back"
// defect, and it is the reason every terminal transition carries the claim fence.
//
// The sequence: a Worker claims B. While it works, a second producer reports the same
// source key with a *different* open key (a different scan, or another writer of the same
// binding), so its append supersedes B and clears B's slot. The Worker now returns and
// tries to publish B. Two independent checks refuse it — the head no longer points at B, so
// the pass records B as superseded; and even if the pass skipped that check, the ack's
// fence demands a row that is still open, which B no longer is.
//
// The superseding event is appended through the repository on purpose: the worker's duty is
// to be correct about *any* producer that moved the head, and a test that could only
// produce supersede through one code path would stop exercising the others.
func TestWorkerCannotPublishAnEventItWasSupersededOn(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)    // A: event 1
	f.publish(t) // A is live
	clock.advance(time.Second)
	report := f.settle(t, clock)
	if report.Published != 1 {
		t.Fatalf("settle A = %+v, want it published first", report)
	}

	f.objects["docs/a.txt"] = "beta"
	f.scan(t) // B: event 2, open
	f.publish(t)

	// The Worker claims B and is still working when the second producer speaks.
	claimed, err := f.svc.Store.ClaimChangeEvents(ctx, 8, clock.now(), 2*time.Minute)
	if err != nil {
		t.Fatalf("claim B: %v", err)
	}
	if len(claimed) != 1 || claimed[0].SourceEventSeq != 2 {
		t.Fatalf("claimed %d events, want B", len(claimed))
	}
	staleB := claimed[0]
	sourceKey := f.sourceKey("docs/a.txt")
	if _, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: f.conn.TenantID, DatasetID: f.conn.TargetDatasetID, BindingID: f.conn.ID,
		SourceKey: sourceKey, SourceKeyHash: connectorSourceKeyHash(sourceKey),
		Op: model.ChangeOpUpsert, SourceChangeID: "c-change",
		IdempotencyKey: "delivery-c", OpenDedupeKey: "open-c",
		SourceFingerprint: "c-fingerprint", ScanID: "scan-c", ObservedAt: clock.now(),
	}); err != nil {
		t.Fatalf("append C: %v", err)
	}

	events := f.events(t, "docs/a.txt")
	if len(events) != 3 {
		t.Fatalf("events after C = %d, want 3", len(events))
	}
	if events[1].Status != model.ChangeEventIgnored || events[1].IgnoredReason == nil ||
		*events[1].IgnoredReason != model.ChangeIgnoredSuperseded {
		t.Fatalf("B after C = %+v, want ignored(superseded)", events[1])
	}
	if events[1].SupersededByEventID == nil || *events[1].SupersededByEventID != events[2].ID {
		t.Fatalf("B's supersede chain = %v, want C", events[1].SupersededByEventID)
	}

	// The stale Worker returns and its own write is refused by the fence, not by the
	// process remembering something.
	if _, err := f.svc.Store.AckChangeEvent(ctx, staleB.TenantID, staleB.ID, *staleB.ClaimedAt, clock.now()); !errors.Is(err, repository.ErrChangeEventLeaseLost) {
		t.Fatalf("ack of a superseded event = %v, want ErrChangeEventLeaseLost", err)
	}
	if events := f.events(t, "docs/a.txt"); events[1].Status != model.ChangeEventIgnored {
		t.Fatalf("the refused ack still wrote: %+v", events[1])
	}

	// A full pass settles C and refuses B: one published, and B's terminal word survives.
	clock.advance(time.Second)
	report = f.settle(t, clock)
	if report.Published != 1 || report.Claimed != 1 {
		t.Fatalf("pass after C = %+v, want exactly C published", report)
	}
	events = f.events(t, "docs/a.txt")
	if events[1].Status != model.ChangeEventIgnored {
		t.Fatalf("B was written back to %q; a terminal fact is not rewritten", events[1].Status)
	}
	if events[2].Status != model.ChangeEventPublished || events[2].OpenDedupeKey != nil {
		t.Fatalf("C = %+v, want published with its slot released", events[2])
	}
}

// TestWorkerPublishesAnACLEventOnceItsProjectionIsLive is the fast channel's consumer side:
// the event is published when — and only when — the projection carries the snapshot it
// announced.
//
// The write path (source_acl_update.go) records the projection before the event, so in
// practice the pass publishes on its first attempt. What is asserted here is that a pass does
// not publish *without* that proof, and that publishing releases the ACL slot: the ACL stream's
// slot is what lets the next permission change in, and holding it would coalesce every later
// snapshot into a settled event.
func TestWorkerPublishesAnACLEventOnceItsProjectionIsLive(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	f.publish(t)
	if report := f.settle(t, clock); report.Published != 1 {
		t.Fatalf("content pass = %+v, want the content event settled first", report)
	}

	outcome, err := f.svc.ApplySourceACLUpdate(ctx, f.conn.TenantID, "admin", f.conn.TargetDatasetID, f.sourceKey("docs/a.txt"), []string{"group:legal"})
	if err != nil {
		t.Fatalf("acl update: %v", err)
	}
	if outcome.EventReused {
		t.Fatalf("first observation reused a delivery: %+v", outcome)
	}

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Published != 1 || report.Retried != 0 {
		t.Fatalf("acl pass = %+v, want one published acl event", report)
	}
	settled, err := f.svc.Store.GetChangeEvent(ctx, f.conn.TenantID, outcome.ChangeEventID)
	if err != nil {
		t.Fatalf("read acl event: %v", err)
	}
	if settled.Status != model.ChangeEventPublished || settled.OpenDedupeKey != nil || settled.LastError != "" {
		t.Fatalf("acl event = %+v, want published with its slot released", settled)
	}
	if head := f.head(t, "docs/a.txt"); head.OpenACLEventID != nil {
		t.Fatalf("the head still points at the published acl event: %v", *head.OpenACLEventID)
	}
	// The content event was not disturbed: the two streams hold their own slots, which is why
	// a permission change cannot cost a content change its place in the queue.
	if head := f.head(t, "docs/a.txt"); head.OpenContentEventID != nil {
		t.Fatalf("the acl pass reopened the content slot: %v", *head.OpenContentEventID)
	}
}

// TestWorkerWaitsForAMissingACLProjectionAndThenDeadLettersIt covers the one way an ACL
// event can be early: a row that exists in the stream before anything projected it.
//
// The first answer is a *retry*, not a dead letter, because a missing projection is
// genuinely not-yet-done work (the retrieval gate is fail-closed meanwhile) and blaming the
// event for it would be a lie. The last answer is the dead letter, because the retry budget
// is finite and an event nobody can ever settle must not sit in the queue looking pending.
func TestWorkerWaitsForAMissingACLProjectionAndThenDeadLettersIt(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	f.publish(t)
	if report := f.settle(t, clock); report.Published != 1 {
		t.Fatalf("content pass = %+v, want the content event settled first", report)
	}
	sourceKey := f.sourceKey("docs/a.txt")
	event, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: f.conn.TenantID, DatasetID: f.conn.TargetDatasetID, BindingID: f.conn.ID,
		SourceKey: sourceKey, SourceKeyHash: connectorSourceKeyHash(sourceKey),
		Op: model.ChangeOpACLUpdate, SourceChangeID: "acl-1",
		IdempotencyKey: "acl-delivery-1", OpenDedupeKey: "acl-open-1",
		SourceFingerprint: "acl-fingerprint-no-projection", ScanID: "scan-acl",
		ObservedAt: clock.now(),
	})
	if err != nil {
		t.Fatalf("append acl event: %v", err)
	}

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Retried != 1 || report.DeadLettered != 0 {
		t.Fatalf("first acl pass = %+v, want one retry", report)
	}
	settled, err := f.svc.Store.GetChangeEvent(ctx, f.conn.TenantID, event.ID)
	if err != nil {
		t.Fatalf("read acl event: %v", err)
	}
	if settled.Status != model.ChangeEventPending {
		t.Fatalf("acl event status after a retry = %q, want pending", settled.Status)
	}
	if !strings.Contains(settled.LastError, "has not been written yet") {
		t.Fatalf("retry cause = %q, want it to name the missing projection", settled.LastError)
	}

	for attempt := 0; attempt < repository.ChangeEventMaxAttempts && report.DeadLettered == 0; attempt++ {
		clock.advance(2 * time.Second)
		report = f.settle(t, clock)
	}
	if report.DeadLettered != 1 {
		t.Fatalf("acl pass after the retry budget = %+v, want one dead letter", report)
	}
	settled, err = f.svc.Store.GetChangeEvent(ctx, f.conn.TenantID, event.ID)
	if err != nil {
		t.Fatalf("read acl event: %v", err)
	}
	if settled.Status != model.ChangeEventFailed {
		t.Fatalf("acl event status = %q, want failed", settled.Status)
	}
	// A dead letter keeps its slot on purpose (S43): the next observation of the same key
	// coalesces into it instead of queueing a second event.
	if settled.OpenDedupeKey == nil {
		t.Fatal("the dead letter released the slot; the next observation would queue a duplicate")
	}
}

// TestReconcileReportsOrphansWithoutRepairingThem is S76. Two inconsistent shapes are
// constructed by hand — that is what a test may do and a worker may not — and the sweep
// must name both while changing nothing.
func TestReconcileReportsOrphansWithoutRepairingThem(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	// Orphan 1: an event that says published, for a key whose revision is not active.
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
	newest.FailureReason = "injected: the revision was replaced behind the queue's back"
	if err := f.svc.Store.UpdateIncrementalLedger(ctx, newest); err != nil {
		t.Fatalf("fail the revision: %v", err)
	}

	// Orphan 2: an open event the head no longer points at. Nothing clears a head pointer
	// except a terminal transition, so this state is only reachable through a bug — which
	// is exactly why the sweep has to be able to see it.
	f.objects["docs/b.txt"] = "beta"
	f.scan(t)
	openEvents, err := f.svc.Store.ListOpenChangeEventsByTenant(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(openEvents) != 1 {
		t.Fatalf("open events = %d, want the b.txt event", len(openEvents))
	}
	orphaned := openEvents[0]
	if err := f.gdb.WithContext(ctx).Exec(
		"UPDATE rgx_source_event_head SET open_content_event_id = NULL, open_content_event_seq = NULL WHERE source_key_hash = ?",
		orphaned.SourceKeyHash).Error; err != nil {
		t.Fatalf("break the head pointer: %v", err)
	}

	before := f.queueSnapshot(t, orphaned.SourceKeyHash)
	report, err := f.svc.ReconcileTenantChangeEvents(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Orphans) != 2 {
		t.Fatalf("reconcile found %d orphans, want 2: %+v", len(report.Orphans), report.Orphans)
	}
	kinds := map[string]int{}
	for _, orphan := range report.Orphans {
		kinds[orphan.Kind]++
		if orphan.SourceKey == "" || orphan.Detail == "" {
			t.Fatalf("orphan %+v has no coordinates or no corroborating read", orphan)
		}
	}
	if kinds[ChangeOrphanPublishedWithoutRevision] != 1 || kinds[ChangeOrphanOpenWithoutHead] != 1 {
		t.Fatalf("orphan kinds = %v, want one of each", kinds)
	}
	if report.Truncated {
		t.Fatal("a report over two rows is truncated")
	}

	// Zero writes. The swept rows are the input *and* the audit: if the reconciler had
	// "fixed" anything, the same query would answer differently here.
	after := f.queueSnapshot(t, orphaned.SourceKeyHash)
	if before != after {
		t.Fatalf("the sweep modified the queue:\n before %s\n after  %s", before, after)
	}
}

// TestReconcileCountsDeadLettersAsWorkForAPerson keeps the sweep's second reading honest:
// a dead letter is not an orphan (it holds its slot by design), but in this release the
// reconcile line is the only surface that reports it at all.
func TestReconcileCountsDeadLettersAsWorkForAPerson(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()

	f.scan(t)
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	// Five attempts is the budget the repository enforces; a test may spend it by claiming
	// and dead-lettering, which is the same path a failing publisher takes.
	claimAt := time.Now().UTC()
	for i := 0; i < repository.ChangeEventMaxAttempts; i++ {
		if err := f.gdb.WithContext(ctx).Exec("UPDATE rgx_change_event SET attempts = ? WHERE id = ?", i+1, events[0].ID).Error; err != nil {
			t.Fatalf("set attempts: %v", err)
		}
	}
	claimed, err := f.svc.Store.ClaimChangeEvents(ctx, 4, claimAt, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed %d, want the single event", len(claimed))
	}
	if _, _, err := f.svc.Store.RetryChangeEvent(ctx, f.conn.TenantID, events[0].ID, *claimed[0].ClaimedAt, claimAt, time.Second, "injected"); err != nil {
		t.Fatalf("retry: %v", err)
	}

	report, err := f.svc.ReconcileTenantChangeEvents(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if report.DeadLetters != 1 {
		t.Fatalf("dead letters = %d, want 1", report.DeadLetters)
	}
	if len(report.Orphans) != 0 {
		t.Fatalf("a dead letter that the head still points at is not an orphan: %+v", report.Orphans)
	}
}

// TestReconcileDoesNotFlagPublishedDeletes is the guard against the sweep being wrong about
// the most common terminal state: a deletion publishes *absence*, and absence has no active
// revision to corroborate it.
func TestReconcileDoesNotFlagPublishedDeletes(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	f.publish(t)
	if report := f.settle(t, clock); report.Published != 1 {
		t.Fatalf("settle add = %+v", report)
	}
	delete(f.objects, "docs/a.txt")
	if stats := f.scan(t); stats.Deleted != 1 {
		t.Fatalf("scan after delete = %+v, want one removal", stats)
	}
	clock.advance(time.Second)
	if report := f.settle(t, clock); report.Published != 1 {
		t.Fatalf("settle delete = %+v, want the deletion published", report)
	}

	// A second published delete, this time for a key that never had a revision: "remove
	// something we never had" is a legitimate observation, and the ledger holds nothing to
	// corroborate it — which is why the delete half of the rule is not folded into the
	// tombstone half.
	absentKey := f.sourceKey("docs/never-existed.txt")
	absent, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: f.conn.TenantID, DatasetID: f.conn.TargetDatasetID, BindingID: f.conn.ID,
		SourceKey: absentKey, SourceKeyHash: connectorSourceKeyHash(absentKey),
		Op: model.ChangeOpDelete, SourceChangeID: "absent-1",
		IdempotencyKey: "absent-delivery-1", OpenDedupeKey: "absent-open-1",
		SourceFingerprint: "absent-fingerprint-1", ScanID: "scan-absent", ObservedAt: clock.now(),
	})
	if err != nil {
		t.Fatalf("append absent delete: %v", err)
	}
	claimed, err := f.svc.Store.ClaimChangeEvents(ctx, 8, clock.now(), 2*time.Minute)
	if err != nil {
		t.Fatalf("claim absent delete: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != absent.ID {
		t.Fatalf("claimed %d events, want the absent delete", len(claimed))
	}
	if _, err := f.svc.Store.AckChangeEvent(ctx, f.conn.TenantID, absent.ID, *claimed[0].ClaimedAt, clock.now()); err != nil {
		t.Fatalf("ack absent delete: %v", err)
	}

	report, err := f.svc.ReconcileTenantChangeEvents(ctx, f.conn.TenantID, 50)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	for _, orphan := range report.Orphans {
		if orphan.Op == model.ChangeOpDelete {
			t.Fatalf("a published delete was reported as an orphan: %+v", orphan)
		}
	}
	if len(report.Orphans) != 0 {
		t.Fatalf("clean queue reported orphans: %+v", report.Orphans)
	}
}

// TestCoalescedObservationRepointsTheEventsRevision is the half of `ledger_revision` that
// only `touchChangeEvent` can get right.
//
// The shape: an event is open for revision 1, revision 1's parse fails, and a later run
// re-observes the same source revision (a rebuilt/lost checkpoint is how that happens)
// and re-uploads it. `UploadDocumentWithSourceKey` mints revision 2 for the same content
// because the newest row is a failure rather than a live revision, and the event coalesces
// onto the earlier delivery instead of opening a second one. If the association still said
// "revision 1", the Worker would wait for a revision that can never become live again and
// dead-letter a change that is one pass away from publishing.
func TestCoalescedObservationRepointsTheEventsRevision(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	first := f.events(t, "docs/a.txt")
	if len(first) != 1 || first[0].LedgerRevision == nil || *first[0].LedgerRevision != 1 {
		t.Fatalf("first observation = %+v, want one event announcing revision 1", first)
	}

	// The engine rejected revision 1. The event stays open (a failed revision keeps the
	// slot) and the connector's checkpoint is lost, so the next run re-observes the object.
	if err := f.gdb.WithContext(ctx).Exec(
		"UPDATE rgx_incremental_ledger SET state = ?, failure_reason = ? WHERE tenant_id = ? AND dataset_id = ? AND source_key = ? AND revision = ?",
		model.IncrementalStateFailed, "engine: chunk_count=0", f.conn.TenantID, f.conn.TargetDatasetID,
		f.sourceKey("docs/a.txt"), 1,
	).Error; err != nil {
		t.Fatalf("fail revision 1: %v", err)
	}
	f.setCursor(t, map[string]string{})

	stats := f.scan(t)
	if stats.Failed != 0 {
		t.Fatalf("re-scan = %+v, want the re-upload accepted", stats)
	}
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 {
		t.Fatalf("events after the re-upload = %+v, want the delivery coalesced, not duplicated", events)
	}
	if events[0].ObservationCount < 2 {
		t.Fatalf("observation_count = %d, want the second observation recorded on the same event", events[0].ObservationCount)
	}
	if events[0].LedgerRevision == nil || *events[0].LedgerRevision != 2 {
		t.Fatalf("event announces revision %v, want the revision the re-upload produced (2)", events[0].LedgerRevision)
	}

	// And the association has to be *usable*, not just newer: once revision 2 goes live the
	// Worker publishes instead of dead-lettering against a revision that no longer exists.
	f.publish(t)
	report := f.settle(t, clock)
	if report.Published != 1 || report.DeadLettered != 0 {
		t.Fatalf("pass after the re-upload = %+v, want the event published", report)
	}
}

// TestWorkerRefusesTheRevisionAManualUploadReplaced is why the event carries a revision at// TestWorkerRefusesTheRevisionAManualUploadReplaced is why the event carries a revision at
// all (`ledger_revision`, doc/develop/342).
//
// The scenario is the one the key-level reading could not see: an event is queued for
// revision 1, and before the Worker reaches it somebody re-uploads the same source key by
// hand — revision 2, no change event, because the batch API is a different publisher. The
// ledger's newest row is then `active`, so "the newest revision is live" is *true* and the
// old check would publish an event announcing alpha while readers get beta. The event must
// instead refuse, and refuse terminally: revision 1 will never be the newest again, so a
// retry budget would only be spent to reach the same sentence.
func TestWorkerRefusesTheRevisionAManualUploadReplaced(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	queued := f.events(t, "docs/a.txt")
	if len(queued) != 1 || queued[0].LedgerRevision == nil || *queued[0].LedgerRevision != 1 {
		t.Fatalf("queued event = %+v, want one event announcing revision 1", queued)
	}

	// The parse of revision 1 comes back first: the in-flight guard refuses a second
	// upload while a revision is parsing, so the honest ordering is "revision 1 went live,
	// the Worker fell behind, somebody re-uploaded".
	f.publish(t)

	// The manual re-upload: same source key, new content, no event of its own.
	batch, err := f.svc.ApplyIncrementalSourceBatch(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "user-1",
		[]IncrementalSourceEvent{{
			Operation: "upsert",
			SourceKey: f.sourceKey("docs/a.txt"),
			Name:      "a.txt",
			Content:   []byte("beta"),
		}}, IncrementalBatchOptions{Snapshot: false})
	if err != nil {
		t.Fatalf("manual upload: %v", err)
	}
	if batch.Changed != 1 {
		t.Fatalf("manual upload = %+v, want it to mint a second revision", batch)
	}
	f.publish(t)

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Published != 0 || report.DeadLettered != 1 {
		t.Fatalf("pass after the manual upload = %+v, want the event dead-lettered", report)
	}
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 {
		t.Fatalf("events = %+v, want the manual upload to have created none", events)
	}
	if events[0].Status != model.ChangeEventFailed {
		t.Fatalf("event status = %q, want failed", events[0].Status)
	}
	// The sentence has to name both numbers, because the operator's next move is to decide
	// whether revision 2 already published the truth (it did, unless it failed).
	if !strings.Contains(events[0].LastError, "newest revision is 2") ||
		!strings.Contains(events[0].LastError, "announced revision 1") {
		t.Fatalf("dead-letter cause = %q, want it to name the announced and the live revision", events[0].LastError)
	}
	// A dead letter is exactly what the queue read offers a person, and requeue is exactly
	// what must be possible for it — otherwise the refusal above is a state with no exit.
	if !events[0].CanBeRequeued() {
		t.Fatal("a dead-lettered event must be requeueable")
	}
}

// TestWorkerReleasesTheSlotWhenTheSourceKeyHeadIsGone is the branch that has no other// TestWorkerReleasesTheSlotWhenTheSourceKeyHeadIsGone is the branch that has no other
// handler. A head row can disappear with its dataset; the event that was numbered against
// it is then unsettable — nothing will ever point at it again, so retrying it five times
// releases nothing, and leaving it open holds a slot no head can clear.
//
// The terminal transition is `ignored(superseded)` because that is what the closed reason
// set can say truthfully: the intent lost the slot it was anchored to. The warning line is
// what distinguishes "a newer intent took over" from "the anchor is gone"; the reconciler
// reports the missing head as an orphan so the two are still separable after the fact.
func TestWorkerReleasesTheSlotWhenTheSourceKeyHeadIsGone(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	clock := newWorkerClock()

	f.scan(t)
	f.publish(t)
	if err := f.gdb.WithContext(ctx).Exec("DELETE FROM rgx_source_event_head").Error; err != nil {
		t.Fatalf("delete head: %v", err)
	}

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Superseded != 1 || report.Published != 0 {
		t.Fatalf("pass without a head = %+v, want the event closed as superseded", report)
	}
	events := f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventIgnored || events[0].OpenDedupeKey != nil {
		t.Fatalf("event = %+v, want ignored with its slot released", events[0])
	}
	if events[0].IgnoredReason == nil || *events[0].IgnoredReason != model.ChangeIgnoredSuperseded {
		t.Fatalf("ignored reason = %v", events[0].IgnoredReason)
	}
}

// queueSnapshot renders the rows the reconciler reads, in an order that is stable across
// runs, so "the sweep wrote nothing" can be asserted by comparison instead of by trusting
// the absence of an UPDATE.
func (f *dedupeFixture) queueSnapshot(t *testing.T, sourceKeyHash string) string {
	t.Helper()
	var events []model.ChangeEvent
	if err := f.gdb.Where("tenant_id = ? AND source_key_hash = ?", f.conn.TenantID, sourceKeyHash).
		Order("observed_at ASC, id ASC").Find(&events).Error; err != nil {
		t.Fatalf("snapshot events: %v", err)
	}
	head, err := f.svc.Store.GetSourceEventHead(context.Background(), f.conn.TenantID, f.conn.TargetDatasetID, sourceKeyHash)
	if err != nil {
		t.Fatalf("snapshot head: %v", err)
	}
	var b strings.Builder
	for _, event := range events {
		b.WriteString(event.ID + "|" + event.Status + "|" + derefString(event.OpenDedupeKey) + "|" +
			derefString(event.IgnoredReason) + "|" + event.LastError + "\n")
	}
	if head != nil {
		b.WriteString("head|" + head.LatestEventID + "|" + derefString(head.OpenContentEventID) + "|" + derefString(head.OpenACLEventID) + "\n")
	}
	return b.String()
}

func derefString(value *string) string {
	if value == nil {
		return "<nil>"
	}
	return *value
}

// TestCancelledPassIsNotCountedAsAnErrorPass pins the shutdown sentence added on 2026-12-01.
//
// The settle loop is cancelled when the process stops, and a cancelled `SettleChangeEvents`
// returns `context.Canceled` mid-anchor. Counting that as `worker_passes_total{result="error"}`
// would put one error in the series per deploy, and `ChangeEventWorkerPassErrors` would read
// every restart as a fault — the alert would be trained to mean "someone deployed". Refreshing
// the liveness timestamp instead would be the opposite lie: a pass that stopped halfway must
// not be able to answer "the worker is alive".
func TestCancelledPassIsNotCountedAsAnErrorPass(t *testing.T) {
	instance := withTestMetrics(t)
	svc := &Service{}

	svc.publishChangeEventWorkerReport(ChangeEventWorkerReport{Published: 2}, context.Canceled,
		time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	body := scrapeMetrics(t, instance)

	if strings.Contains(body, `testsvc347_change_event_worker_passes_total{result="error"}`) {
		t.Fatalf("a cancelled pass was counted as an error pass:\n%s", body)
	}
	if !strings.Contains(body, `testsvc347_change_event_settled_total{result="published"} 2`) {
		t.Fatalf("the events a cancelled pass did settle were dropped:\n%s", body)
	}
	if value := gaugeAt(t, body, "testsvc347_change_event_worker_last_success_timestamp_seconds"); value != 0 {
		t.Fatalf("a cancelled pass refreshed the liveness timestamp (%v): the worker would look "+
			"alive while it is going down", value)
	}

	// The control: a real failure is still an error pass, so the assertion above cannot be
	// satisfied by simply never counting anything.
	svc.publishChangeEventWorkerReport(ChangeEventWorkerReport{}, errors.New("database is down"),
		time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	body = scrapeMetrics(t, instance)
	if !strings.Contains(body, `testsvc347_change_event_worker_passes_total{result="error"} 1`) {
		t.Fatalf("a failed pass was not counted as an error:\n%s", body)
	}
}

func gaugeAt(t *testing.T, body, name string) float64 {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, name+" ") {
			fields := strings.Fields(line)
			value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			return value
		}
	}
	return 0
}

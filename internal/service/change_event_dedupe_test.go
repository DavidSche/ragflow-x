package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// doc/340 S5's guards: what the scan does with an observation that looks familiar.
//
// The four cases are one argument in four parts. A→B→A must produce a third event
// (§0.5's correction is that content identity is *not* event identity); a replayed
// delivery must not produce a second one; a dead-lettered delivery must be reused by
// the next scan rather than duplicated; and a source that goes back to what is already
// active must produce nothing at all, because there is nothing to publish.
//
// What these tests do *not* claim is that retrieval only sees A after an A→B→A: that is
// P1a's staging/active-version work (doc/340 S5 "不做"). Here the claim stops at the
// state machine — the events and ledger revisions are the ones the schedule requires.

// dedupeS3Server serves a fixed object set whose ETag is derived from the body, which
// is what makes an A→B→A scan visible: a source that returns to earlier bytes gets its
// earlier revision back, and the checkpoint no longer matches it.
func dedupeS3Server(t *testing.T, objects map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/bucket" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated>`)
			for key, body := range objects {
				sum := sha256.Sum256([]byte(body))
				_, _ = fmt.Fprintf(w,
					"<Contents><Key>%s</Key><LastModified>2026-10-25T01:02:03.000Z</LastModified><ETag>\"%s\"</ETag><Size>%d</Size></Contents>",
					key, hex.EncodeToString(sum[:8]), len(body))
			}
			_, _ = fmt.Fprint(w, `</ListBucketResult>`)
			return
		}
		if r.Method == http.MethodGet {
			for key, body := range objects {
				if r.URL.Path == "/bucket/"+key {
					_, _ = w.Write([]byte(body))
					return
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type dedupeFixture struct {
	svc     *Service
	gdb     *gorm.DB
	conn    *model.Connector
	objects map[string]string
}

func newDedupeFixture(t *testing.T, objects map[string]string) *dedupeFixture {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "change-event-dedupe.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return newDedupeFixtureOn(t, gdb, objects)
}

// newDedupeFixtureOn is the same fixture on a database the caller opened and migrated.
//
// The PostgreSQL contract needs it because the scan/publish/settle path is dialect-blind
// while the columns it reads back are not: `observed_at` is a timestamptz there and a
// text column here (doc/develop/304 §4 E179). The fixture owns the service and the object
// server; the caller owns the database and its cleanup.
func newDedupeFixtureOn(t *testing.T, gdb *gorm.DB, objects map[string]string) *dedupeFixture {
	t.Helper()
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "change-event-dedupe-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	srv := dedupeS3Server(t, objects)
	seedScanBatchDataset(t, svc, "tenant-s5", "ds-s5")
	conn := seedScanBatchConnector(t, svc, "tenant-s5", "conn-s5", "ds-s5", srv.URL, `{}`)
	return &dedupeFixture{svc: svc, gdb: gdb, conn: conn, objects: objects}
}

// scan runs one full scan and returns its stats. The connector is reloaded first, the
// way runConnectorSync does it: the checkpoint lives in the row, not in the struct the
// test happens to hold.
func (f *dedupeFixture) scan(t *testing.T) *connectorRunStats {
	t.Helper()
	reloaded, err := f.svc.Store.GetConnector(context.Background(), f.conn.TenantID, f.conn.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	stats, err := f.svc.syncConnectorOnce(context.Background(), reloaded)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return stats
}

// publish is "the parse came back": SyncTaskProgress converges the ledger and, for a
// revision that parsed, makes it the active one. Without it the next scan would stop at
// the in-flight guard and never reach the code these tests are about.
func (f *dedupeFixture) publish(t *testing.T) {
	t.Helper()
	if err := f.svc.SyncTaskProgress(context.Background(), f.conn.TenantID); err != nil {
		t.Fatalf("sync task progress: %v", err)
	}
}

func (f *dedupeFixture) sourceKey(key string) string {
	return connectorSourceKey(f.conn, key)
}

// events returns every change event for one provider key, in sequence order.
func (f *dedupeFixture) events(t *testing.T, key string) []model.ChangeEvent {
	t.Helper()
	var events []model.ChangeEvent
	err := f.gdb.WithContext(context.Background()).
		Where("tenant_id = ? AND dataset_id = ? AND source_key = ?", f.conn.TenantID, f.conn.TargetDatasetID, f.sourceKey(key)).
		Order("source_event_seq ASC").
		Find(&events).Error
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	return events
}

func (f *dedupeFixture) head(t *testing.T, key string) *model.SourceEventHead {
	t.Helper()
	head, err := f.svc.Store.GetSourceEventHead(context.Background(), f.conn.TenantID, f.conn.TargetDatasetID, connectorSourceKeyHash(f.sourceKey(key)))
	if err != nil {
		t.Fatalf("read head: %v", err)
	}
	return head
}

// setCursor rewrites the checkpoint, which is how a lost or rewound scan is simulated.
// cursorJSON is the checkpoint text as the database holds it — what a commit names as
// the base it was computed from.
func (f *dedupeFixture) cursorJSON(t *testing.T) string {
	t.Helper()
	c, err := f.svc.Store.GetConnector(context.Background(), f.conn.TenantID, f.conn.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	return c.CursorJSON
}

func (f *dedupeFixture) setCursor(t *testing.T, cursor map[string]string) {
	t.Helper()
	raw, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("encode cursor: %v", err)
	}
	// SetConnectorCursor is the only writer of cursor_json (UpdateConnector deliberately
	// leaves it alone, so a concurrent scan cannot lose progress to an editor).
	if _, err := f.svc.Store.SetConnectorCursor(context.Background(), f.conn.TenantID, f.conn.ID, string(raw), nil, "", model.ConnectorStatusIdle); err != nil {
		t.Fatalf("update cursor: %v", err)
	}
}

func (f *dedupeFixture) ledgerRows(t *testing.T) []model.IncrementalLedger {
	t.Helper()
	rows, err := f.svc.Store.ListIncrementalLedger(context.Background(), f.conn.TenantID, f.conn.TargetDatasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	return rows
}

// TestAtoBtoAProducesANewEvent is S31 / doc/306 §0.5.
//
// A source goes A → B → A. The third observation has the fingerprint of the first one,
// and the first one was published long ago. Deduplicating on content identity would
// drop it — and a reader whose corpus currently holds B would never learn that the
// source went back. So the third A must be a *new* event with a new sequence, and the
// head must say 3.
//
// The three deliveries differ because each one belongs to a different scan
// (`connectorDeliveryKey` includes the scan id): "the same revision seen again" and
// "the same delivery retried" are different questions, and only the second one is
// idempotent.
func TestAtoBtoAProducesANewEvent(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()

	if stats := f.scan(t); stats.Added != 1 || stats.Failed != 0 {
		t.Fatalf("scan A stats = %+v, want one added", stats)
	}
	f.publish(t)

	f.objects["docs/a.txt"] = "beta"
	if stats := f.scan(t); stats.Changed != 1 || stats.Failed != 0 {
		t.Fatalf("scan B stats = %+v, want one changed", stats)
	}
	f.publish(t)

	f.objects["docs/a.txt"] = "alpha"
	if stats := f.scan(t); stats.Changed != 1 || stats.Failed != 0 {
		t.Fatalf("scan A again stats = %+v, want one changed (a revert is a change for a reader holding B)", stats)
	}

	events := f.events(t, "docs/a.txt")
	if len(events) != 3 {
		t.Fatalf("A→B→A produced %d events, want 3: %+v", len(events), events)
	}
	for index, event := range events {
		if event.SourceEventSeq != int64(index+1) {
			t.Fatalf("event %d has sequence %d, want %d (the sequence is the order)", index, event.SourceEventSeq, index+1)
		}
		if event.Op != model.ChangeOpUpsert {
			t.Fatalf("event %d op = %s, want upsert", index, event.Op)
		}
	}
	if head := f.head(t, "docs/a.txt"); head == nil || head.LatestEventSeq != 3 {
		t.Fatalf("head = %+v, want latest_event_seq 3", head)
	}
	// The fingerprint of the third observation is the fingerprint of the first one, and
	// that is allowed: the two are the same *content*, three months and one published B
	// apart. What may not be equal is the delivery, because a delivery is one attempt to
	// tell a publisher something.
	if events[2].SourceFingerprint != events[0].SourceFingerprint {
		t.Fatalf("third A fingerprint %q differs from first A %q; the fixture is not testing a revert",
			events[2].SourceFingerprint, events[0].SourceFingerprint)
	}
	if events[2].IdempotencyKey == events[0].IdempotencyKey || events[2].IdempotencyKey == events[1].IdempotencyKey {
		t.Fatalf("third A reuses a delivery key (%s); a re-observation is not a retry", events[2].IdempotencyKey)
	}
	if events[2].ScanID == events[0].ScanID {
		t.Fatalf("third A shares scan id %s with the first; the two scans must be tellable apart", events[2].ScanID)
	}
	// The third A is the live intent; the two before it lost their slot as newer
	// intents were committed, and each says why.
	if events[2].Status != model.ChangeEventPending || events[2].OpenDedupeKey == nil {
		t.Fatalf("third A = %+v, want an open pending event", events[2])
	}
	for index := 0; index < 2; index++ {
		if events[index].Status != model.ChangeEventIgnored || events[index].IgnoredReason == nil ||
			*events[index].IgnoredReason != model.ChangeIgnoredSuperseded {
			t.Fatalf("event %d = %+v, want ignored(superseded): a newer intent was committed", index, events[index])
		}
	}
	if events[0].SupersededByEventID == nil || *events[0].SupersededByEventID != events[1].ID {
		t.Fatalf("event 0 superseded_by = %v, want event 1 (%s)", events[0].SupersededByEventID, events[1].ID)
	}
	if events[1].SupersededByEventID == nil || *events[1].SupersededByEventID != events[2].ID {
		t.Fatalf("event 1 superseded_by = %v, want event 2 (%s)", events[1].SupersededByEventID, events[2].ID)
	}
	if ctx.Err() != nil {
		t.Fatalf("context: %v", ctx.Err())
	}
}

// TestDuplicateDeliveryReturnsTheSameEvent is S30 at the scan boundary: the same page
// committed twice (a retry after an ambiguous failure) is one delivery, so the second
// commit must return the first event rather than allocate a second sequence.
//
// The repository guard already proves AppendChangeEvent behaves; this one proves the
// *scan* produces the same delivery key for the same page, which is the half that would
// silently regress if ScanID became per-page or per-attempt.
func TestDuplicateDeliveryReturnsTheSameEvent(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	if stats := f.scan(t); stats.Added != 1 {
		t.Fatalf("first scan stats = %+v", stats)
	}
	first := f.events(t, "docs/a.txt")
	if len(first) != 1 {
		t.Fatalf("first scan produced %d events, want 1", len(first))
	}

	cursor := persistedCursor(t, f.svc, f.conn.TenantID, f.conn.ID)
	scanID := first[0].ScanID
	replay := f.svc.connectorChangeEvent(f.conn, scanID, f.sourceKey("docs/a.txt"), model.ChangeOpUpsert, cursor["docs/a.txt"], nil, time.Now().UTC())
	// Rewind the checkpoint and commit the same page again: this is the retry shape the
	// transaction is supposed to make harmless. The rewind is also what the commit base
	// has to be read from — a batch names the checkpoint text it was computed from.
	f.setCursor(t, map[string]string{})
	cursors := newConnectorCursors(map[string]string{}, f.cursorJSON(t))
	cursors.set("docs/a.txt", cursor["docs/a.txt"])
	var pending = []repository.AppendChangeEventRequest{replay}
	if err := f.svc.commitScanPage(ctx, f.conn, cursors, &pending); err != nil {
		t.Fatalf("replay commit: %v", err)
	}
	if restored := persistedCursor(t, f.svc, f.conn.TenantID, f.conn.ID); restored["docs/a.txt"] != cursor["docs/a.txt"] {
		t.Fatalf("checkpoint after the retry = %+v, want %q restored", restored, cursor["docs/a.txt"])
	}

	events := f.events(t, "docs/a.txt")
	if len(events) != 1 {
		t.Fatalf("replayed delivery produced %d events, want 1: %+v", len(events), events)
	}
	if events[0].ID != first[0].ID {
		t.Fatalf("replayed delivery returned event %s, want the original %s", events[0].ID, first[0].ID)
	}
	if head := f.head(t, "docs/a.txt"); head == nil || head.LatestEventSeq != 1 {
		t.Fatalf("head = %+v, want latest_event_seq 1: a replay allocates no sequence", head)
	}
}

// TestFailedEventIsReusedByTheNextScan is S43's first half: a delivery that failed keeps
// its slot, and the next scan that observes the same revision attaches to it instead of
// queueing a second event for one edit.
//
// "Still observes" is the interesting part: the parse has finished (the revision is
// active) but the checkpoint was rewound, so the scan re-reads the object and finds the
// bytes it already published. The event that is still open describes exactly this
// observation, so nothing new is queued — and the event is left alone rather than
// closed, because it is still the delivery for this revision.
func TestFailedEventIsReusedByTheNextScan(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	if stats := f.scan(t); stats.Added != 1 {
		t.Fatalf("first scan stats = %+v", stats)
	}
	f.publish(t)

	// The worker took the delivery and could not finish it: the event is a dead letter,
	// which stays *open* on purpose (doc/306 §5.1).
	claimed, err := f.svc.Store.ClaimChangeEvents(ctx, 10, time.Now().UTC(), time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed %d events, want 1", len(claimed))
	}
	deadLettered, err := f.svc.Store.DeadLetterChangeEvent(ctx, claimed[0].TenantID, claimed[0].ID, *claimed[0].ClaimedAt, time.Now().UTC(), "injected fault")
	if err != nil {
		t.Fatalf("dead letter: %v", err)
	}
	if deadLettered.Status != model.ChangeEventFailed || deadLettered.OpenDedupeKey == nil {
		t.Fatalf("dead letter = %+v, want an open failed event", deadLettered)
	}

	// The checkpoint is rewound (the commit that would have moved it never happened),
	// so the next scan re-observes the same revision.
	f.setCursor(t, map[string]string{})
	stats := f.scan(t)
	if stats.Failed != 0 {
		t.Fatalf("re-observing a published revision failed: %+v", stats)
	}
	if stats.Pipeline.Verified != 1 {
		t.Fatalf("stats = %+v, want the revision counted as verified: nothing was published again", stats)
	}

	events := f.events(t, "docs/a.txt")
	if len(events) != 1 {
		t.Fatalf("re-observation produced %d events, want the existing one: %+v", len(events), events)
	}
	if events[0].ID != deadLettered.ID || events[0].Status != model.ChangeEventFailed {
		t.Fatalf("event = %+v, want the dead letter %s untouched", events[0], deadLettered.ID)
	}
	if head := f.head(t, "docs/a.txt"); head == nil || head.LatestEventSeq != 1 {
		t.Fatalf("head = %+v, want latest_event_seq 1", head)
	}
	if rows := f.ledgerRows(t); len(rows) != 1 {
		t.Fatalf("ledger has %d revisions, want 1: nothing was re-uploaded", len(rows))
	}
}

// TestRollbackToActiveContentDoesNotProduceAnEvent is S43's second half and doc/306
// §0.5's rollback rule: B was handed to the engine, B's parse failed, the source went
// back to A — and A is still the active revision, so readers never lost it.
//
// The scan must not queue an A event (there is no change to publish) and must not mint a
// third ledger revision (the bytes are already live). B's event described a revision the
// source has left, so it is closed as `reverted` — the reason the model reserved for
// exactly this — instead of being left to hold the source key's only slot until its
// retry budget runs out.
func TestRollbackToActiveContentDoesNotProduceAnEvent(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	if stats := f.scan(t); stats.Added != 1 {
		t.Fatalf("scan A stats = %+v", stats)
	}
	f.publish(t)

	f.objects["docs/a.txt"] = "beta"
	if stats := f.scan(t); stats.Changed != 1 {
		t.Fatalf("scan B stats = %+v", stats)
	}
	// B's parse failed. The ledger keeps A as the active revision (B never became it),
	// which is the whole premise of the rollback rule.
	rows := f.ledgerRows(t)
	if len(rows) != 2 {
		t.Fatalf("ledger has %d revisions after B, want 2", len(rows))
	}
	bRevision, err := f.svc.Store.GetIncrementalLedger(context.Background(), f.conn.TenantID, f.conn.TargetDatasetID, f.sourceKey("docs/a.txt"))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if bRevision.State != model.IncrementalStateParsing {
		t.Fatalf("newest revision state = %s, want parsing before the injected failure", bRevision.State)
	}
	bRevision.State = model.IncrementalStateFailed
	bRevision.FailureReason = "injected parse failure"
	if err := f.svc.Store.UpdateIncrementalLedger(context.Background(), bRevision); err != nil {
		t.Fatalf("fail B: %v", err)
	}

	f.objects["docs/a.txt"] = "alpha"
	stats := f.scan(t)
	if stats.Failed != 0 {
		t.Fatalf("rollback scan failed: %+v", stats)
	}
	if stats.Unchanged != 1 || stats.Pipeline.Verified != 1 || stats.Changed != 0 || stats.Added != 0 {
		t.Fatalf("stats = %+v, want one unchanged-and-verified observation", stats)
	}

	events := f.events(t, "docs/a.txt")
	if len(events) != 2 {
		t.Fatalf("rollback produced %d events, want 2 (the B delivery and nothing for A): %+v", len(events), events)
	}
	bEvent := events[1]
	if bEvent.Status != model.ChangeEventIgnored || bEvent.IgnoredReason == nil {
		t.Fatalf("B event = %+v, want terminal", bEvent)
	}
	if *bEvent.IgnoredReason != model.ChangeIgnoredReverted {
		t.Fatalf("B event ignored as %q, want %q: the source returned to what was already active",
			*bEvent.IgnoredReason, model.ChangeIgnoredReverted)
	}
	if bEvent.OpenDedupeKey != nil {
		t.Fatalf("B event kept its slot (%v); a terminal event must release it", *bEvent.OpenDedupeKey)
	}
	if head := f.head(t, "docs/a.txt"); head == nil || head.OpenContentEventID != nil || head.LatestEventSeq != 2 {
		t.Fatalf("head = %+v, want no open pointer and latest_event_seq 2", head)
	}
	// No third revision: the rollback is not new content, so it is not uploaded again.
	if rows := f.ledgerRows(t); len(rows) != 2 {
		t.Fatalf("ledger has %d revisions after the rollback, want 2: %+v", len(rows), rows)
	}
	// The checkpoint moved, otherwise every later scan would re-download A forever.
	if cursor := persistedCursor(t, f.svc, f.conn.TenantID, f.conn.ID); cursor["docs/a.txt"] == "" {
		t.Fatalf("checkpoint = %+v, want the rollback recorded", cursor)
	}
}

// TestFingerprintMatchAloneIsNotADuplicate is the control experiment doc/340 S5 asks
// for, in its smallest form.
//
// The mutation it guards against is "return true whenever the fingerprint looks
// familiar", whose most plausible implementation is
//
//	func shouldSkipAsDuplicate(open *model.ChangeEvent, op, fingerprint string) bool {
//		return open != nil && open.SourceFingerprint == fingerprint   // ← mutant: no op check
//	}
//
// and whose full form — consulting history instead of the open slot — turns A→B→A's
// third A into a no-op and fails TestAtoBtoAProducesANewEvent. The unit table below
// pins the two directions that are cheap to get wrong: no open event is never a
// duplicate, and an open event in the *other* stream is never a duplicate either.
func TestFingerprintMatchAloneIsNotADuplicate(t *testing.T) {
	openKey := "open-key"
	open := func(op, fingerprint string) *model.ChangeEvent {
		return &model.ChangeEvent{Op: op, SourceFingerprint: fingerprint, OpenDedupeKey: &openKey}
	}
	cases := []struct {
		name        string
		open        *model.ChangeEvent
		op          string
		fingerprint string
		want        bool
	}{
		{"no open event, familiar fingerprint", nil, model.ChangeOpUpsert, "a1", false},
		{"open event describes this observation", open(model.ChangeOpUpsert, "a1"), model.ChangeOpUpsert, "a1", true},
		{"open event describes another revision", open(model.ChangeOpUpsert, "b2"), model.ChangeOpUpsert, "a1", false},
		{"open event is an ACL change", open(model.ChangeOpACLUpdate, "a1"), model.ChangeOpUpsert, "a1", false},
		{"open delete does not swallow an upsert", open(model.ChangeOpDelete, "a1"), model.ChangeOpUpsert, "a1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSkipAsDuplicate(tc.open, tc.op, tc.fingerprint); got != tc.want {
				t.Fatalf("shouldSkipAsDuplicate = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestOpenChangeEventInStreamPicksByModelStream keeps the stream filter tied to
// model.ChangeStreamOf instead of to a literal: the two partial unique indexes and this
// function have to agree, and a fourth operation must not require a third copy of the
// rule.
func TestOpenChangeEventInStreamPicksByModelStream(t *testing.T) {
	contentKey, aclKey := "content", "acl"
	events := []model.ChangeEvent{
		{ID: "content-event", Op: model.ChangeOpUpsert, OpenDedupeKey: &contentKey},
		{ID: "acl-event", Op: model.ChangeOpACLUpdate, OpenDedupeKey: &aclKey},
	}
	if got := openChangeEventInStream(events, model.ChangeStreamContent); got == nil || got.ID != "content-event" {
		t.Fatalf("content stream picked %+v", got)
	}
	if got := openChangeEventInStream(events, model.ChangeStreamACL); got == nil || got.ID != "acl-event" {
		t.Fatalf("acl stream picked %+v", got)
	}
	if got := openChangeEventInStream(nil, model.ChangeStreamContent); got != nil {
		t.Fatalf("empty list picked %+v", got)
	}
	for _, event := range events {
		if model.ChangeStreamOf(event.Op) == "" {
			t.Fatalf("op %s has no stream", event.Op)
		}
	}
}

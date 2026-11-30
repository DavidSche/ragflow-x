package repository

// The append path answers three questions, and the order in which it answers them is
// the design: replay (is this the same delivery?) → coalesce (is this the same
// unfinished change?) → new intent (supersede the previous occupant, take the next
// sequence). Each test below pins one of them, because getting the order wrong is
// silent: coalescing before replaying would make a retried delivery look like a second
// observation of the source, and superseding before coalescing would queue a
// publication for every re-read of one edited file.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func changeEventStore(t *testing.T) *store {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "change_event.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	s := &store{DB: gdb}
	t.Cleanup(func() { _ = s.Close() })
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

type changeEventScope struct {
	tenant, dataset, sourceKeyHash, scan string
}

func newChangeEventScope() changeEventScope {
	return changeEventScope{
		tenant:        "tenant-1",
		dataset:       "dataset-1",
		sourceKeyHash: "hash-" + id.New(),
		scan:          "scan-1",
	}
}

func (scope changeEventScope) request(op, fingerprint, dedupeKey string) AppendChangeEventRequest {
	return AppendChangeEventRequest{
		TenantID:          scope.tenant,
		DatasetID:         scope.dataset,
		BindingID:         "binding-1",
		SourceKey:         "/docs/" + scope.sourceKeyHash,
		SourceKeyHash:     scope.sourceKeyHash,
		Op:                op,
		ScanID:            scope.scan,
		SourceChangeID:    "etag-" + id.New(),
		IdempotencyKey:    "delivery-" + id.New(),
		OpenDedupeKey:     dedupeKey,
		SourceFingerprint: fingerprint,
	}
}

func TestAppendChangeEventAllocatesTheHeadSequence(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	var appended []*model.ChangeEvent
	for i, fingerprint := range []string{"sha-a", "sha-b", "sha-c"} {
		event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, fingerprint, "logical-"+fingerprint))
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		appended = append(appended, event)
		if event.SourceEventSeq != int64(i+1) {
			t.Fatalf("event %d got sequence %d, want %d: the sequence comes from the head, not from the clock",
				i, event.SourceEventSeq, i+1)
		}
		if event.Status != model.ChangeEventPending {
			t.Fatalf("event %d status = %q, want pending", i, event.Status)
		}
	}

	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.LatestEventSeq != 3 || head.LatestEventID != appended[2].ID {
		t.Fatalf("head latest = (%d, %s), want (3, %s)", head.LatestEventSeq, head.LatestEventID, appended[2].ID)
	}
	open, err := s.ListOpenChangeEvents(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	if len(open) != 1 || open[0].ID != appended[2].ID {
		t.Fatalf("exactly the newest event may stay open, got %d open", len(open))
	}

	// The two older intents are terminal, name their successor, and released the
	// dedupe key — otherwise a later A→B→A could never reopen the slot.
	for index, older := range appended[:2] {
		// Each append supersedes the event that was open when it committed, so the
		// chain is A→B→C, not A→C: the successor names the next observation, which is
		// what lets an operator walk the history of one source key.
		successor := appended[index+1]
		stored, err := s.GetChangeEvent(ctx, scope.tenant, older.ID)
		if err != nil || stored == nil {
			t.Fatalf("read superseded event: %v", err)
		}
		if stored.Status != model.ChangeEventIgnored {
			t.Fatalf("superseded event status = %q, want ignored", stored.Status)
		}
		if stored.IgnoredReason == nil || *stored.IgnoredReason != model.ChangeIgnoredSuperseded {
			t.Fatalf("superseded event reason = %v, want superseded", stored.IgnoredReason)
		}
		if stored.SupersededByEventID == nil || *stored.SupersededByEventID != successor.ID {
			t.Fatalf("superseded event %d successor = %v, want %s", index, stored.SupersededByEventID, successor.ID)
		}
		if stored.OpenDedupeKey != nil {
			t.Fatalf("a terminal event must carry no open dedupe key, got %q", *stored.OpenDedupeKey)
		}
	}
}

func TestAppendChangeEventReplayAllocatesNothing(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	req := scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")

	first, err := s.AppendChangeEvent(ctx, req)
	if err != nil {
		t.Fatalf("first append: %v", err)
	}
	// A scanner that timed out and retried re-sends the same delivery: same key, later
	// wall clock. It must not become a second observation of the source either.
	retry := req
	retry.Now = req.Now.Add(2 * time.Minute)
	retry.ObservedAt = req.ObservedAt.Add(2 * time.Minute)
	second, err := s.AppendChangeEvent(ctx, retry)
	if err != nil {
		t.Fatalf("replayed append: %v", err)
	}
	if second.ID != first.ID || second.SourceEventSeq != first.SourceEventSeq {
		t.Fatalf("a replayed delivery returned %s/%d, want the same event %s/%d",
			second.ID, second.SourceEventSeq, first.ID, first.SourceEventSeq)
	}
	if second.ObservationCount != 1 {
		t.Fatalf("a replay is not an observation, observation_count = %d", second.ObservationCount)
	}
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.LatestEventSeq != 1 {
		t.Fatalf("a replayed delivery allocated sequence %d, want 1", head.LatestEventSeq)
	}
}

func TestAppendChangeEventCoalescesTheSameOpenChange(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	first, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1"))
	if err != nil {
		t.Fatalf("first append: %v", err)
	}
	// Same logical change, new delivery (the next scan), same fingerprint: this is the
	// re-read of one edited file, and it must not queue a second publication.
	second, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1"))
	if err != nil {
		t.Fatalf("coalesced append: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("coalescing created a second event %s (first %s)", second.ID, first.ID)
	}
	if second.SourceEventSeq != 1 {
		t.Fatalf("coalescing allocated sequence %d, want 1", second.SourceEventSeq)
	}
	if second.ObservationCount != 2 {
		t.Fatalf("observation_count = %d, want 2: the count is how an operator sees repeated sightings", second.ObservationCount)
	}

	// A *different* logical change still gets its own event and sequence, even with the
	// same fingerprint: two identical files at two paths are two documents.
	other := scope.request(model.ChangeOpUpsert, "sha-a", "logical-2")
	third, err := s.AppendChangeEvent(ctx, other)
	if err != nil {
		t.Fatalf("second logical change: %v", err)
	}
	if third.ID == first.ID || third.SourceEventSeq != 2 {
		t.Fatalf("a different logical change reused event %s / sequence %d", third.ID, third.SourceEventSeq)
	}
}

func TestACLUpdateDoesNotSupersedeAContentEvent(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	content, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-content"))
	if err != nil {
		t.Fatalf("content append: %v", err)
	}
	acl, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpACLUpdate, "", "logical-acl"))
	if err != nil {
		t.Fatalf("acl append: %v", err)
	}
	if acl.SourceEventSeq != content.SourceEventSeq+1 {
		t.Fatalf("acl sequence = %d, want %d: one source key is one sequence", acl.SourceEventSeq, content.SourceEventSeq+1)
	}
	stillPending, err := s.GetChangeEvent(ctx, scope.tenant, content.ID)
	if err != nil || stillPending == nil {
		t.Fatalf("read content event: %v", err)
	}
	if stillPending.Status != model.ChangeEventPending {
		t.Fatalf("an ACL update superseded a content event (status now %q)", stillPending.Status)
	}

	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.OpenContentEventID == nil || *head.OpenContentEventID != content.ID {
		t.Fatalf("content pointer = %v, want %s", head.OpenContentEventID, content.ID)
	}
	if head.OpenACLEventID == nil || *head.OpenACLEventID != acl.ID {
		t.Fatalf("acl pointer = %v, want %s", head.OpenACLEventID, acl.ID)
	}

	// The next content event supersedes the content event only.
	newer, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-b", "logical-content-2"))
	if err != nil {
		t.Fatalf("second content append: %v", err)
	}
	open, err := s.ListOpenChangeEvents(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	if len(open) != 2 {
		t.Fatalf("open events = %d, want 2 (one content, one acl)", len(open))
	}
	ids := map[string]string{}
	for _, event := range open {
		ids[event.ID] = event.Op
	}
	if ids[newer.ID] != model.ChangeOpUpsert {
		t.Fatalf("newest content event is not open")
	}
	if ids[acl.ID] != model.ChangeOpACLUpdate {
		t.Fatalf("the ACL event was superseded by a content event")
	}
}

func TestAtoBtoAAllocatesASequenceForTheThirdA(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	// A → B → A, all three observed, none published. The third A is a real change
	// (doc/306 §5.2 constraint 9): the file did change, and the reader's current copy
	// is the *second* A. A permanent (source, fingerprint) unique key would reject it,
	// which is the exact mistake the idempotency/open-key split exists to avoid.
	a1, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append A: %v", err)
	}
	b, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-b", "logical-b"))
	if err != nil {
		t.Fatalf("append B: %v", err)
	}
	a2, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append A again: %v", err)
	}
	if a2.ID == a1.ID {
		t.Fatalf("the third A was treated as a replay of the first")
	}
	if a2.SourceEventSeq != 3 {
		t.Fatalf("third A sequence = %d, want 3", a2.SourceEventSeq)
	}
	if a2.SourceFingerprint != a1.SourceFingerprint {
		t.Fatalf("the third A lost its fingerprint")
	}
	// The head still knows the newest content fingerprint, which is A's again — that is
	// what a revert check reads later.
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.LatestContentFingerprint != "sha-a" {
		t.Fatalf("head fingerprint = %q, want sha-a", head.LatestContentFingerprint)
	}
	if head.LatestEventSeq != 3 || head.LatestEventID != a2.ID {
		t.Fatalf("head latest = (%d, %s), want (3, %s)", head.LatestEventSeq, head.LatestEventID, a2.ID)
	}
	_ = b
}

func TestAppendChangeEventRejectsRequestsItCannotRecord(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	cases := []struct {
		name   string
		mutate func(*AppendChangeEventRequest)
	}{
		{"unknown operation", func(r *AppendChangeEventRequest) { r.Op = "metadata" }},
		{"missing tenant", func(r *AppendChangeEventRequest) { r.TenantID = "" }},
		{"missing dataset", func(r *AppendChangeEventRequest) { r.DatasetID = "" }},
		{"missing source key hash", func(r *AppendChangeEventRequest) { r.SourceKeyHash = "" }},
		{"missing scan id", func(r *AppendChangeEventRequest) { r.ScanID = "" }},
		{"missing idempotency key", func(r *AppendChangeEventRequest) { r.IdempotencyKey = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")
			c.mutate(&req)
			if _, err := s.AppendChangeEvent(ctx, req); !errors.Is(err, ErrChangeEventInvalid) {
				t.Fatalf("err = %v, want ErrChangeEventInvalid", err)
			}
		})
	}

	// Nothing was written on the rejected paths: an invalid request must not create a
	// head row, or a broken scanner would leave one empty sequence anchor per attempt.
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil {
		t.Fatalf("read head: %v", err)
	}
	if head != nil {
		t.Fatalf("a rejected request created a head row")
	}
}

func TestSourceEventHeadIsScopedByTenantAndDataset(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	first, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	// The same source key hash under another tenant/dataset is another source: its
	// sequence starts at 1, and the first tenant's head is untouched. Sharing a head
	// across tenants would leak one tenant's publication order into another's.
	other := scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")
	other.TenantID = "tenant-2"
	other.DatasetID = "dataset-2"
	second, err := s.AppendChangeEvent(ctx, other)
	if err != nil {
		t.Fatalf("append in second tenant: %v", err)
	}
	if second.SourceEventSeq != 1 {
		t.Fatalf("second tenant sequence = %d, want 1", second.SourceEventSeq)
	}
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read first head: %v", err)
	}
	if head.LatestEventSeq != 1 || head.LatestEventID != first.ID {
		t.Fatalf("first tenant head moved: latest = (%d, %s)", head.LatestEventSeq, head.LatestEventID)
	}
}

// `open_dedupe_key IS NOT NULL` is not a convenience flag: it is how this table says
// "open". Every per-stream partial unique index is built on that predicate, and every
// supersede CAS uses it as the guard. So an open row without a key is invisible to both
// — it would hold a slot the database cannot see and the next append could not free,
// wedging its source key forever. The two tests below pin the invariant from both ends.

func TestUnnamedChangeDefaultsItsOpenKeyToTheDelivery(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	first := scope.request(model.ChangeOpUpsert, "sha-a", "")
	event1, err := s.AppendChangeEvent(ctx, first)
	if err != nil {
		t.Fatalf("append unnamed change: %v", err)
	}
	if event1.OpenDedupeKey == nil || *event1.OpenDedupeKey != first.IdempotencyKey {
		t.Fatalf("open key = %v, want the delivery key %q", event1.OpenDedupeKey, first.IdempotencyKey)
	}

	// The point of the default: the source key keeps working. A second unnamed delivery
	// is a different logical change (nothing said otherwise), so it supersedes the first
	// instead of colliding with it or wedging the slot.
	event2, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-b", ""))
	if err != nil {
		t.Fatalf("second unnamed append must not wedge the source: %v", err)
	}
	if event2.SourceEventSeq != 2 || event2.ID == event1.ID {
		t.Fatalf("second unnamed change got %s/%d, want a new event at sequence 2", event2.ID, event2.SourceEventSeq)
	}
	if *event2.OpenDedupeKey == *event1.OpenDedupeKey {
		t.Fatalf("two unnamed deliveries must not share an open key")
	}
}

func TestEveryNonTerminalEventCarriesAnOpenKey(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()

	// A mixed workload: coalesced, superseded, ACL alongside content.
	if _, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")); err != nil {
		t.Fatalf("coalesced append: %v", err)
	}
	if _, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpACLUpdate, "", "logical-acl")); err != nil {
		t.Fatalf("acl append: %v", err)
	}
	if _, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpDelete, "", "")); err != nil {
		t.Fatalf("delete append: %v", err)
	}

	var events []model.ChangeEvent
	if err := s.DB.WithContext(ctx).Order("source_event_seq ASC").Find(&events).Error; err != nil {
		t.Fatalf("load events: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no events were written, so this guard would pass vacuously")
	}
	for _, event := range events {
		open := model.ChangeEventStatusIsOpen(event.Status)
		hasKey := event.OpenDedupeKey != nil && *event.OpenDedupeKey != ""
		if open != hasKey {
			t.Fatalf("event %s (seq %d) status %q carries key = %v: `open` and `has an open key` "+
				"must be the same fact, or the partial unique indexes stop describing the table",
				event.ID, event.SourceEventSeq, event.Status, hasKey)
		}
	}
}

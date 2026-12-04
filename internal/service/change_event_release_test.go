package service

// B-1's guards (doc/371 §1). The rule is that a change event's `published` is a claim
// about the *release* table, and the ledger's `active` is only the engine's half of it.
// Two levels are pinned here: the verdict itself (one word per release status, and which
// of them can still be fixed by waiting) and the loop that acts on it (a draft revision
// dead-letters the event with a sentence naming the remedy, and publishing that revision
// plus a requeue is what actually publishes the change).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func TestChangeEventReleaseVerdictReadsOneWordPerStatus(t *testing.T) {
	revision := func(status string) *model.DocumentVersion {
		return &model.DocumentVersion{Version: 3, Status: status}
	}
	cases := []struct {
		name     string
		revision *model.DocumentVersion
		live     bool
		terminal bool
		says     string
	}{
		// The absence is a boundary, not a contradiction: a document with no revision has
		// no release word, so the ledger is the only thing there is.
		{name: "no revision", revision: nil, live: true},
		{name: "active", revision: revision(model.DocumentVersionActive), live: true},
		// A commit in flight is the one status waiting can fix.
		{name: "publishing", revision: revision(model.DocumentVersionPublishing), says: "publishing"},
		{name: "draft", revision: revision(model.DocumentVersionDraft), terminal: true, says: "draft"},
		{name: "failed", revision: revision(model.DocumentVersionFailed), terminal: true, says: "failed"},
		{name: "superseded", revision: revision(model.DocumentVersionSuperseded), terminal: true, says: "superseded"},
		{name: "archived", revision: revision(model.DocumentVersionArchived), terminal: true, says: "archived"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			live, why := changeEventReleaseVerdict(tc.revision)
			if live != tc.live {
				t.Fatalf("live = %v, want %v (reason %q)", live, tc.live, why.reason)
			}
			if live {
				return
			}
			if why.terminal != tc.terminal {
				t.Fatalf("terminal = %v, want %v (reason %q)", why.terminal, tc.terminal, why.reason)
			}
			if !strings.Contains(why.reason, tc.says) {
				t.Fatalf("reason %q does not name %q", why.reason, tc.says)
			}
			// The sentence has to say which revision it is about; "revision is draft" with
			// no number is a different, weaker claim than the one an operator needs.
			if !strings.Contains(why.reason, "revision 3") {
				t.Fatalf("reason %q does not name the revision number", why.reason)
			}
		})
	}
}

// TestWorkerPublishesAChangeOnlyWhenTheReleaseTableAgrees is B-1's loop: an event whose
// ledger row is `active` and verified, but whose engine document belongs to a revision
// nobody has published, must not be called published. It is the reading that used to be
// impossible to catch — both tables agreed with themselves.
func TestWorkerPublishesAChangeOnlyWhenTheReleaseTableAgrees(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	clock := newWorkerClock()
	f.scan(t)
	// The parse came back: the ledger now says `active` and carries a verification.
	f.publish(t)
	ledger := f.ledger(t, "docs/a.txt")
	if ledger.State != model.IncrementalStateActive || ledger.VerifiedAt == nil {
		t.Fatalf("ledger after publish = %s (verified %v), want active and verified", ledger.State, ledger.VerifiedAt)
	}

	// The governed half: a revision exists for exactly this engine document, and it is a
	// draft. Retrieval serves nothing, so the change has not landed.
	revision := f.mintRevision(t, ledger, model.DocumentVersionDraft)
	report := f.settle(t, clock)
	if report.Claimed != 1 || report.DeadLettered != 1 || report.Published != 0 {
		t.Fatalf("pass with a draft revision = %+v, want the event dead-lettered, not published", report)
	}
	events := f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventFailed {
		t.Fatalf("event status = %q, want it to stay open as failed (dead letter)", events[0].Status)
	}
	if !strings.Contains(events[0].LastError, "draft") {
		t.Fatalf("dead-letter cause = %q, want it to name the unpublished revision", events[0].LastError)
	}

	// The remedy the sentence names: the revision gets published, and the operator
	// requeues the event (the dead letter is not a state that repairs itself).
	moved, err := f.svc.Store.UpdateDocumentVersionStatus(
		context.Background(), revision.TenantID, revision.ID, model.DocumentVersionDraft, model.DocumentVersionActive,
	)
	if err != nil {
		t.Fatalf("publish revision: %v", err)
	}
	if !moved {
		t.Fatalf("publish revision: the draft row was not where the test left it")
	}
	clock.advance(2 * time.Second)
	if _, err := f.svc.RequeueDatasetChangeEvent(
		context.Background(), f.conn.TenantID, f.conn.TargetDatasetID, "user-1", events[0].ID,
		"published revision 1",
	); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	// Requeue stamps `next_retry_at` with the wall clock, so the frozen fixture clock has
	// to catch up with it before the next pass may claim the row.
	clock.at = time.Now().UTC().Add(time.Second)
	report = f.settle(t, clock)
	if report.Claimed != 1 || report.Published != 1 || report.DeadLettered != 0 {
		t.Fatalf("pass after the release = %+v, want the event published", report)
	}
	if events := f.events(t, "docs/a.txt"); events[0].Status != model.ChangeEventPublished {
		t.Fatalf("event status after the release = %q, want published", events[0].Status)
	}
}

// TestWorkerWaitsForAnInFlightRelease pins the other side of the verdict: `publishing` is
// a commit someone is in the middle of, so the event retries instead of dead-lettering —
// otherwise a fast worker would hand a person a decision the machine is already making.
func TestWorkerWaitsForAnInFlightRelease(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	clock := newWorkerClock()
	f.scan(t)
	f.publish(t)
	ledger := f.ledger(t, "docs/a.txt")
	f.mintRevision(t, ledger, model.DocumentVersionPublishing)

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Retried != 1 || report.DeadLettered != 0 {
		t.Fatalf("pass while publishing = %+v, want one retry", report)
	}
	events := f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventPending || !strings.Contains(events[0].LastError, "publishing") {
		t.Fatalf("event after the retry = %+v, want pending with the in-flight cause", events[0])
	}
}

// TestWorkerWaitsWhenTheReleaseTableCannotBeRead is the "I could not look" case (doc/366 D2),
// and it is the one no fixture can produce by accident: a read failure has to be injected. The
// table is dropped, which is the smallest honest way to make `GetDocumentVersionByRAGFlowDocument`
// fail — and the answer must be a retry. A worker that read an unreadable release table as "this
// document has no revision" would publish every change in the workspace while the release table
// was down, which is the exact claim B-1 exists to stop.
func TestWorkerWaitsWhenTheReleaseTableCannotBeRead(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	clock := newWorkerClock()
	f.scan(t)
	f.publish(t)
	ledger := f.ledger(t, "docs/a.txt")
	f.mintRevision(t, ledger, model.DocumentVersionActive)
	// The revision exists and is the serving one, so a worker that "just could not read it"
	// and moved on would publish — and the only reason it must not is that it did not look.
	if err := f.gdb.Exec("DROP TABLE rgx_document_version").Error; err != nil {
		t.Fatalf("drop the release table: %v", err)
	}

	report := f.settle(t, clock)
	if report.Claimed != 1 || report.Retried != 1 || report.Published != 0 || report.DeadLettered != 0 {
		t.Fatalf("pass with an unreadable release table = %+v, want one retry and nothing published", report)
	}
	events := f.events(t, "docs/a.txt")
	if events[0].Status != model.ChangeEventPending {
		t.Fatalf("event status = %q, want pending", events[0].Status)
	}
	if !strings.Contains(events[0].LastError, "read the release table") {
		t.Fatalf("last error = %q, want it to name the failed read rather than a verdict", events[0].LastError)
	}
}

// ledger returns the scan's row for one provider key.
func (f *dedupeFixture) ledger(t *testing.T, key string) model.IncrementalLedger {
	t.Helper()
	rows, err := f.svc.Store.ListIncrementalLedger(context.Background(), f.conn.TenantID, f.conn.TargetDatasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	want := f.sourceKey(key)
	for index := range rows {
		if rows[index].SourceKey == want {
			return rows[index]
		}
	}
	t.Fatalf("no ledger row for %q", want)
	return model.IncrementalLedger{}
}

// mintRevision gives the ledger row's engine document a release row in the given status.
// It is written directly because a real publish would also switch the engine and commit,
// and these guards are about what the worker reads, not about how the row got there.
func (f *dedupeFixture) mintRevision(t *testing.T, ledger model.IncrementalLedger, status string) *model.DocumentVersion {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 11, 55, 0, 0, time.UTC)
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: f.conn.TenantID, DatasetID: f.conn.TargetDatasetID,
		Name: ledger.Name, CreatedBy: "user-1", CreatedAt: now, UpdatedAt: now,
	}
	if err := f.svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	revision := &model.DocumentVersion{
		ID: id.New(), TenantID: f.conn.TenantID, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: ledger.RAGFlowDocumentID, Version: 1, Status: status,
		EffectiveFrom: now, ContentHash: fmt.Sprintf("hash-%d-%s", ledger.Revision, status),
		CreatedBy: "user-1", CreatedAt: now, UpdatedAt: now,
	}
	if err := f.svc.Store.CreateDocumentVersion(ctx, revision); err != nil {
		t.Fatalf("create document version: %v", err)
	}
	return revision
}

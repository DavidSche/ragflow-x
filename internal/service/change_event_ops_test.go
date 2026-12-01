package service

// doc/develop/342's service-layer guards: the operator surface around the queue.
//
// The repository halves (the CAS, the budget reset, the kept `last_error`) are pinned in
// internal/repository/change_event_queue_test.go. What is pinned here is the part only the
// service can get wrong: which refusals become *client-visible* codes, that a requeue is
// audited with the reason a person gave, and that the listing is dataset-scoped — a queue
// read is the one place where "another workspace's event id" would otherwise be
// confirmable by listing it.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// deadLetter drives one event through the whole retry budget so the tests below start
// from the state the operator surface exists for. Going through Claim/Retry rather than
// writing `status = failed` keeps the row's other fields (attempts, last_error,
// next_retry_at) exactly what a real dead letter carries.
func (f *dedupeFixture) deadLetter(t *testing.T, sourceKey string) model.ChangeEvent {
	t.Helper()
	ctx := context.Background()
	events := f.events(t, sourceKey)
	if len(events) != 1 {
		t.Fatalf("want exactly one event for %s, got %+v", sourceKey, events)
	}
	event := events[0]
	clock := newWorkerClock()
	for attempt := 1; attempt <= repository.ChangeEventMaxAttempts; attempt++ {
		claimed, err := f.svc.Store.ClaimChangeEvents(ctx, 10, clock.now(), time.Minute)
		if err != nil || len(claimed) != 1 || claimed[0].ID != event.ID {
			t.Fatalf("claim attempt %d: %v (%d events)", attempt, err, len(claimed))
		}
		if _, _, err := f.svc.Store.RetryChangeEvent(ctx, f.conn.TenantID, event.ID, *claimed[0].ClaimedAt,
			clock.now().Add(time.Second), time.Second, "engine: the parse was rejected"); err != nil {
			t.Fatalf("retry %d: %v", attempt, err)
		}
		clock.advance(time.Hour)
	}
	dead := f.events(t, sourceKey)[0]
	if dead.Status != model.ChangeEventFailed || !dead.CanBeRequeued() {
		t.Fatalf("event after the budget = %+v, want a requeueable dead letter", dead)
	}
	return dead
}

// TestRequeueRequiresAReason is the half of the requeue that no gate can check for the
// client: the Worker already tried five times on its own, so the sixth attempt has to say
// what the person knows that the Worker did not. A requeue with an empty reason is
// indistinguishable in the audit log from an unattended retry loop.
func TestRequeueRequiresAReason(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")

	_, err := f.svc.RequeueDatasetChangeEvent(context.Background(), f.conn.TenantID,
		f.conn.TargetDatasetID, "user-1", event.ID, "   ")
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) || httpErr.Status != 400 {
		t.Fatalf("requeue without a reason = %v, want a 400", err)
	}
	if kept := f.events(t, "docs/a.txt")[0]; kept.Status != model.ChangeEventFailed {
		t.Fatalf("a refused requeue wrote: status = %q", kept.Status)
	}
}

// TestRequeueRefusesAnEventThatIsNotFailed is 46002's producer. The code exists because
// "this event is not waiting for a person" is a *client-visible* answer: the console offers
// the button from `can_requeue`, so a refusal here means the row moved since the page was
// rendered, and the operator needs a sentence saying so rather than a 500.
func TestRequeueRefusesAnEventThatIsNotFailed(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	f.scan(t)
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 || events[0].Status != model.ChangeEventPending {
		t.Fatalf("queued event = %+v", events)
	}

	_, err := f.svc.RequeueDatasetChangeEvent(context.Background(), f.conn.TenantID,
		f.conn.TargetDatasetID, "user-1", events[0].ID, "trying anyway")
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) {
		t.Fatalf("requeue of a pending event = %v, want an httperr", err)
	}
	if httpErr.Status != 409 || httpErr.Code != httperr.CodeChangeEventNotRequeueable {
		t.Fatalf("requeue of a pending event = %d/%d, want 409/%d",
			httpErr.Status, httpErr.Code, httperr.CodeChangeEventNotRequeueable)
	}
}

// TestRequeueRestartsADeadLetterAndRecordsWhy is the whole operator loop: a dead letter,
// a person restarts it, the event is claimable again with the budget whole, and the audit
// row says who did it and why. Without the last part the transition is a write nobody can
// explain later, and "why did this change publish twice" has no answer.
func TestRequeueRestartsADeadLetterAndRecordsWhy(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")

	summary, err := f.svc.RequeueDatasetChangeEvent(ctx, f.conn.TenantID, f.conn.TargetDatasetID,
		"user-operator", event.ID, "upstream fixed the file encoding")
	if err != nil {
		t.Fatalf("requeue: %v", err)
	}
	if summary.Status != model.ChangeEventPending || summary.Attempts != 0 {
		t.Fatalf("requeued summary = %+v, want pending with a whole budget", summary)
	}
	if summary.CanRequeue {
		t.Fatalf("the requeue response still offers the requeue action: %+v", summary)
	}
	if summary.LastError != event.LastError {
		t.Fatalf("requeue replaced the evidence: %q → %q", event.LastError, summary.LastError)
	}

	var audit model.AuditLog
	if err := f.gdb.WithContext(ctx).
		Where("tenant_id = ? AND action = ?", f.conn.TenantID, "dataset.change_event.requeued").
		Order("seq DESC").First(&audit).Error; err != nil {
		t.Fatalf("read requeue audit row: %v", err)
	}
	if audit.UserID != "user-operator" {
		t.Fatalf("audit user = %q, want the person who requeued", audit.UserID)
	}
	for _, want := range []string{"upstream fixed the file encoding", event.ID, event.SourceKey} {
		if !strings.Contains(audit.DetailJSON, want) {
			t.Fatalf("audit detail %s does not mention %q", audit.DetailJSON, want)
		}
	}
}

// TestQueueListingSeparatesDeadLettersFromWorkInProgress pins the two readings the console
// makes of one endpoint: `status=failed` is the dead-letter view (the only rows a person can
// act on), while the unfiltered call is the queue and must *include* dead letters — a dead
// letter is open, it keeps its slot, and hiding it would be the exact blindness the queue
// read exists to prevent.
func TestQueueListingSeparatesDeadLettersFromWorkInProgress(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	dead := f.deadLetter(t, "docs/a.txt")

	failed, err := f.svc.ListDatasetChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "failed", 50)
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(failed.Items) != 1 || failed.Items[0].ID != dead.ID {
		t.Fatalf("failed view = %+v, want exactly the dead letter", failed.Items)
	}
	if !failed.Items[0].CanRequeue {
		t.Fatal("the dead-letter view does not offer the requeue")
	}

	queue, err := f.svc.ListDatasetChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "", 50)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	if len(queue.Items) != 1 || queue.Items[0].ID != dead.ID {
		t.Fatalf("default view = %+v, want the dead letter to still be in the queue", queue.Items)
	}
	if queue.Items[0].LastError == "" {
		t.Fatal("the queue row hides last_error: the operator cannot see what failed")
	}

	published, err := f.svc.ListDatasetChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "published", 50)
	if err != nil {
		t.Fatalf("list published: %v", err)
	}
	if len(published.Items) != 0 {
		t.Fatalf("published view = %+v, want empty", published.Items)
	}
}

// TestQueueListingRefusesAnUnknownStatus keeps the closed set closed. The statuses are the
// model's (`model.ChangeEventStatuses`), and an unknown one must not read as "no rows":
// a filter typo would then look like an empty queue, which is the most reassuring wrong
// answer this surface can give.
func TestQueueListingRefusesAnUnknownStatus(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	f.scan(t)
	_, err := f.svc.ListDatasetChangeEvents(context.Background(), f.conn.TenantID,
		f.conn.TargetDatasetID, "publsihed", 50)
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) || httpErr.Status != 400 {
		t.Fatalf("unknown status = %v, want a 400", err)
	}
}

// TestQueueSurfaceIsScopedToTheDatasetAndTenant is the visibility rule: an event id from a
// sibling dataset must be a 404, not an empty listing and not a 409. Otherwise the surface
// confirms which ids exist outside the caller's dataset by the shape of the refusal.
func TestQueueSurfaceIsScopedToTheDatasetAndTenant(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")
	seedScanBatchDataset(t, f.svc, "tenant-s5", "ds-sibling")
	seedScanBatchDataset(t, f.svc, "tenant-other", "ds-other-tenant")

	for _, scope := range []struct{ tenant, dataset string }{
		{"tenant-s5", "ds-sibling"},
		{"tenant-other", "ds-other-tenant"},
	} {
		_, err := f.svc.RequeueDatasetChangeEvent(ctx, scope.tenant, scope.dataset, "user-1", event.ID, "why not")
		var httpErr *httperr.Error
		if !errors.As(err, &httpErr) || httpErr.Status != 404 {
			t.Fatalf("requeue across %s/%s = %v, want a 404", scope.tenant, scope.dataset, err)
		}
		if kept := f.events(t, "docs/a.txt")[0]; kept.Status != model.ChangeEventFailed {
			t.Fatalf("a cross-dataset requeue wrote: status = %q", kept.Status)
		}
	}
}

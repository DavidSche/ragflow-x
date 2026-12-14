package service

// doc/411 T28: the second verdict on a stuck change.
//
// The requeue tests next door pin "hand it back"; these pin "end it". They are separate
// files because the two verdicts are separate decisions about one row, and a reader looking
// for what `dismiss` claims should not have to filter it out of the requeue's file.
//
// What only the service can get wrong is pinned here: the refusal that becomes 46003, the
// audit row that carries the operator's sentence, and the branch that a *concurrent* verdict
// exposes — `IgnoreOpenChangeEvent` is idempotent on "still open", so a row somebody else
// closed between the read and the write comes back describing their reason, and answering
// 200 with it would report a dismissal this request did not perform.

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

// TestDismissEndsADeadLetterForGood is the whole point of T28: the row leaves the queue, and
// the reason it was abandoned is written where a decision is auditable.
//
// The assertions after the call are the acceptance criteria read backwards: `failed` no
// longer lists it (the operator's queue can reach zero), `ignored` still holds it (the
// evidence is not deleted), and both actions are offered by nobody afterwards.
func TestDismissEndsADeadLetterForGood(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")

	summary, err := f.svc.DismissDatasetChangeEvent(ctx, f.conn.TenantID, f.conn.TargetDatasetID,
		"user-operator", event.ID, "the source row was deleted upstream; nothing will ever parse")
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if summary.Status != model.ChangeEventIgnored {
		t.Fatalf("dismissed summary status = %q, want ignored", summary.Status)
	}
	if summary.IgnoredReason == nil || *summary.IgnoredReason != model.ChangeIgnoredDismissed {
		t.Fatalf("dismissed summary reason = %v, want %q", summary.IgnoredReason, model.ChangeIgnoredDismissed)
	}
	if summary.CanRequeue || summary.CanDismiss {
		t.Fatalf("the dismissal response still offers an action: %+v", summary)
	}
	// A consequence of sharing the terminal write with the Worker (see the service comment),
	// pinned rather than left to be discovered: `last_error` is cleared, so the operator's
	// sentence lives in the audit row below and not on the row itself.
	if summary.LastError != "" {
		t.Fatalf("dismissed row kept last_error = %q, want the terminal write to clear it", summary.LastError)
	}

	failed, err := f.svc.ListDatasetChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "failed", 50)
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(failed.Items) != 0 {
		t.Fatalf("failed view after a dismissal = %+v, want the queue to be empty", failed.Items)
	}
	ignored, err := f.svc.ListDatasetChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID, "ignored", 50)
	if err != nil {
		t.Fatalf("list ignored: %v", err)
	}
	if len(ignored.Items) != 1 || ignored.Items[0].ID != event.ID {
		t.Fatalf("ignored view = %+v, want the dismissed row kept as evidence", ignored.Items)
	}

	var audit model.AuditLog
	if err := f.gdb.WithContext(ctx).
		Where("tenant_id = ? AND action = ?", f.conn.TenantID, "dataset.change_event.dismissed").
		Order("seq DESC").First(&audit).Error; err != nil {
		t.Fatalf("read dismiss audit row: %v", err)
	}
	if audit.UserID != "user-operator" {
		t.Fatalf("audit user = %q, want the person who dismissed", audit.UserID)
	}
	for _, want := range []string{"the source row was deleted upstream", event.ID, event.SourceKey} {
		if !strings.Contains(audit.DetailJSON, want) {
			t.Fatalf("audit detail %s does not mention %q", audit.DetailJSON, want)
		}
	}
}

// TestDismissRequiresAReason mirrors the requeue's rule b: a terminal verdict with no sentence
// is a row nobody can explain six months later, and `ignored_reason = dismissed` alone does
// not say why an observed change was thrown away.
func TestDismissRequiresAReason(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")

	_, err := f.svc.DismissDatasetChangeEvent(context.Background(), f.conn.TenantID,
		f.conn.TargetDatasetID, "user-1", event.ID, " \t ")
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) || httpErr.Status != 400 {
		t.Fatalf("dismiss without a reason = %v, want a 400", err)
	}
	if kept := f.events(t, "docs/a.txt")[0]; kept.Status != model.ChangeEventFailed {
		t.Fatalf("a refused dismissal wrote: status = %q", kept.Status)
	}
}

// TestDismissRefusesAnEventThatIsStillMoving is 46003's producer, and it is the reason the
// eligible set is `failed` alone: `pending` and `staged` are events the Worker is still going
// to try, and closing one would make the same observed change enqueue a fresh row on the next
// scan — an operator pressing "stop" and getting a new row with a new id is worse than a
// refusal that says "this one is still moving".
func TestDismissRefusesAnEventThatIsStillMoving(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	f.scan(t)
	events := f.events(t, "docs/a.txt")
	if len(events) != 1 || events[0].Status != model.ChangeEventPending {
		t.Fatalf("queued event = %+v", events)
	}

	_, err := f.svc.DismissDatasetChangeEvent(context.Background(), f.conn.TenantID,
		f.conn.TargetDatasetID, "user-1", events[0].ID, "never mind")
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) {
		t.Fatalf("dismiss of a pending event = %v, want an httperr", err)
	}
	if httpErr.Status != 409 || httpErr.Code != httperr.CodeChangeEventNotDismissable {
		t.Fatalf("dismiss of a pending event = %d/%d, want 409/%d",
			httpErr.Status, httpErr.Code, httperr.CodeChangeEventNotDismissable)
	}
	if kept := f.events(t, "docs/a.txt")[0]; kept.Status != model.ChangeEventPending {
		t.Fatalf("a refused dismissal wrote: status = %q", kept.Status)
	}
}

// TestDismissIsScopedToTheDataset is the visibility rule the requeue already keeps: a sibling
// dataset's event is a 404, not a 409 and not an empty success. Pressing dismiss on a row of
// another dataset must not be confirmable by the shape of the refusal.
func TestDismissIsScopedToTheDataset(t *testing.T) {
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
		_, err := f.svc.DismissDatasetChangeEvent(ctx, scope.tenant, scope.dataset, "user-1", event.ID, "why not")
		var httpErr *httperr.Error
		if !errors.As(err, &httpErr) || httpErr.Status != 404 {
			t.Fatalf("dismiss across %s/%s = %v, want a 404", scope.tenant, scope.dataset, err)
		}
		if kept := f.events(t, "docs/a.txt")[0]; kept.Status != model.ChangeEventFailed {
			t.Fatalf("a cross-dataset dismissal wrote: status = %q", kept.Status)
		}
	}
}

// verdictRaceStore closes the event as somebody else while the dismissal is between its read
// and its write. The read still returns the `failed` snapshot, which is exactly what a lost
// race looks like to the caller: the row was eligible when it was looked at.
type verdictRaceStore struct {
	repository.Store
	reason string
	fired  bool
}

func (w *verdictRaceStore) GetChangeEvent(ctx context.Context, tenantID, eventID string) (*model.ChangeEvent, error) {
	event, err := w.Store.GetChangeEvent(ctx, tenantID, eventID)
	if err != nil || event == nil || w.fired {
		return event, err
	}
	w.fired = true
	if _, cerr := w.Store.IgnoreOpenChangeEvent(ctx, tenantID, eventID, w.reason, time.Now().UTC()); cerr != nil {
		return nil, cerr
	}
	return event, nil
}

// TestDismissDoesNotOverwriteAVerdictThatLandedFirst is the idempotency branch that a naive
// implementation reports as success. `IgnoreOpenChangeEvent` is a CAS on "still open", so when
// somebody else closed the row first it matches nothing and returns the row as it stands —
// with *their* reason. Two wrong answers are available here: 200 (claiming a dismissal that
// did not happen, and hiding the reason the row actually carries) and a blind overwrite
// (replacing the scan's `reverted` with an older decision). The refusal is the honest one.
func TestDismissDoesNotOverwriteAVerdictThatLandedFirst(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()
	f.scan(t)
	event := f.deadLetter(t, "docs/a.txt")

	f.svc.Store = &verdictRaceStore{Store: f.svc.Store, reason: model.ChangeIgnoredReverted}
	_, err := f.svc.DismissDatasetChangeEvent(ctx, f.conn.TenantID, f.conn.TargetDatasetID,
		"user-1", event.ID, "never mind")
	var httpErr *httperr.Error
	if !errors.As(err, &httpErr) || httpErr.Status != 409 ||
		httpErr.Code != httperr.CodeChangeEventNotDismissable {
		t.Fatalf("dismiss of a row closed mid-flight = %v, want 409/%d",
			err, httperr.CodeChangeEventNotDismissable)
	}
	// The other verdict stands, and no dismissal was audited: a refusal that still wrote would
	// be the overwrite this test exists to prevent.
	kept := f.events(t, "docs/a.txt")[0]
	if kept.Status != model.ChangeEventIgnored || kept.IgnoredReason == nil ||
		*kept.IgnoredReason != model.ChangeIgnoredReverted {
		t.Fatalf("row after the refused dismissal = %+v, want the other verdict intact", kept)
	}
	var audits int64
	if err := f.gdb.WithContext(ctx).Model(&model.AuditLog{}).
		Where("tenant_id = ? AND action = ?", f.conn.TenantID, "dataset.change_event.dismissed").
		Count(&audits).Error; err != nil {
		t.Fatalf("count dismiss audit rows: %v", err)
	}
	if audits != 0 {
		t.Fatalf("a refused dismissal audited %d rows, want 0", audits)
	}
}

package service

// A dataset that is going away must not leave work items behind.
//
// Found on 151 on 2026-12-08 while chasing a live-gate red that looked like an engine
// problem: the workspace queue (`GET /api/v1/change-events`) returned rows whose
// `dataset_id` answered `404 dataset not found` on `GET /api/v1/datasets/{id}/change-events`.
// The events were real — they had been created before their dataset was deleted — but the
// delete path removed the engine dataset and the link and left every unfinished event open
// forever. Nothing can requeue such a row (there is no library to publish into), so the
// first thing an operator sees in the queue can be a dead end, and it stays there for good.
//
// The two delete paths are the dataset route and the external-resource reconciler (the one
// that removes local shadow rows for engine datasets that no longer exist). Both are
// fixtures here, because "we fixed it in one of them" is how the second copy survives.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// openEventsFor lists the unfinished events of one dataset, the way the queue reads them.
func openEventsFor(t *testing.T, f *dedupeFixture, datasetID string) []model.ChangeEvent {
	t.Helper()
	events, err := f.svc.Store.ListChangeEvents(context.Background(), f.conn.TenantID, datasetID,
		model.ChangeEventOpenStatuses(), 100)
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	return events
}

// engineDatasetIDOf reads the engine id behind a local dataset link.
func engineDatasetIDOf(t *testing.T, f *dedupeFixture, datasetID string) string {
	t.Helper()
	links, err := f.svc.Store.ListByTenant(context.Background(), f.conn.TenantID, repository.DatasetFilter{})
	if err != nil {
		t.Fatalf("list links: %v", err)
	}
	for _, link := range links {
		if link.ID == datasetID {
			return link.RAGFlowDatasetID
		}
	}
	t.Fatalf("dataset %q has no link", datasetID)
	return ""
}

func TestDeleteDatasetClosesItsUnfinishedChangeEvents(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha", "docs/b.txt": "beta"})
	ctx := context.Background()

	f.scan(t)
	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) == 0 {
		t.Fatal("fixture produced no open change event: nothing to prove")
	}

	if _, err := f.svc.DeleteDataset(ctx, f.conn.TenantID, f.conn.TargetDatasetID); err != nil {
		t.Fatalf("delete dataset: %v", err)
	}

	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) != 0 {
		t.Fatalf("deleted dataset still holds %d open event(s), e.g. %s/%s: the queue keeps pointing at a library nobody can publish into",
			len(open), open[0].ID, open[0].Status)
	}
	// The events are closed, not erased: the record of "the source said this changed" is
	// what an auditor reads after the fact, and doc/306 §5.2 makes the envelope durable.
	events, err := f.svc.Store.ListChangeEvents(ctx, f.conn.TenantID, f.conn.TargetDatasetID,
		[]string{model.ChangeEventIgnored}, 100)
	if err != nil {
		t.Fatalf("list ignored events: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no ignored event survived the delete: the envelope must be closed, never dropped")
	}
	for _, event := range events {
		if event.IgnoredReason == nil || *event.IgnoredReason != model.ChangeIgnoredDismissed {
			t.Fatalf("event %s ignored reason = %v, want %q (the closed set has a word for this)",
				event.ID, event.IgnoredReason, model.ChangeIgnoredDismissed)
		}
	}
}

func TestReconcileClosesEventsOfDatasetsThatLeftTheEngine(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha"})
	ctx := context.Background()

	f.scan(t)
	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) == 0 {
		t.Fatal("fixture produced no open change event: nothing to prove")
	}

	// The engine dataset disappears behind our back (an operator deleted it in RAGFlow,
	// or the deployment was repointed at another engine — the 2026-12-08 case).
	mock, ok := f.svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture provider is %T, want the mock", f.svc.RAGFlow)
	}
	if err := mock.DeleteDataset(ctx, engineDatasetIDOf(t, f, f.conn.TargetDatasetID)); err != nil {
		t.Fatalf("drop engine dataset: %v", err)
	}

	if err := f.svc.ReconcileExternalResources(ctx, f.conn.TenantID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) != 0 {
		t.Fatalf("reconciler dropped the link but left %d open event(s) behind, e.g. %s/%s",
			len(open), open[0].ID, open[0].Status)
	}
}

// TestReconcileClosesEventsOfDatasetsThatLostTheirLinkInAnEarlierRound covers the row the
// per-link loop cannot see: the dataset link is already gone (deleted by an older build, or
// by a deployment that pointed at an engine which never knew the id), so reconciliation has
// nothing to iterate over while the open event survives for good.
//
// Isolation matters here: the engine dataset is *kept*, so the loop finds a live engine id
// and deletes nothing. Whatever closes the event is the tenant-wide sweep, and a sweep that
// quietly dismissed events of datasets that still have a link would fail the second half.
func TestReconcileClosesEventsOfDatasetsThatLostTheirLinkInAnEarlierRound(t *testing.T) {
	f := newDedupeFixture(t, map[string]string{"docs/a.txt": "alpha", "docs/b.txt": "beta"})
	ctx := context.Background()

	f.scan(t)
	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) == 0 {
		t.Fatal("fixture produced no open change event: nothing to prove")
	}

	// A second dataset whose link stays: its open events are work, not debris.
	const survivorID = "ds-sweep-survivor"
	seedScanBatchDataset(t, f.svc, f.conn.TenantID, survivorID)
	now := time.Now().UTC()
	if _, err := f.svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: f.conn.TenantID, DatasetID: survivorID, BindingID: "conn-s5",
		SourceKey: "docs/survivor.txt", SourceKeyHash: "hash-survivor",
		Op: model.ChangeOpUpsert, ScanID: "scan-sweep", IdempotencyKey: "idem-survivor",
		SourceFingerprint: "fp-survivor", ObservedAt: now, Now: now,
	}); err != nil {
		t.Fatalf("seed survivor event: %v", err)
	}

	// The link goes away the way an older build left it: the row is deleted, the events stay.
	if err := f.svc.Store.DeleteDatasetLinkByTenant(ctx, f.conn.TenantID, f.conn.TargetDatasetID); err != nil {
		t.Fatalf("drop dataset link: %v", err)
	}

	if err := f.svc.ReconcileExternalResources(ctx, f.conn.TenantID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if open := openEventsFor(t, f, f.conn.TargetDatasetID); len(open) != 0 {
		t.Fatalf("the sweep left %d open event(s) on a linkless dataset, e.g. %s/%s: the queue keeps handing out an id whose every read 404s",
			len(open), open[0].ID, open[0].Status)
	}
	if open := openEventsFor(t, f, survivorID); len(open) != 1 {
		t.Fatalf("a dataset that still has a link lost its work item: %d open event(s) left, want 1", len(open))
	}
}

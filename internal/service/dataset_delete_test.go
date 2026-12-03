package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// deleteIgnoringClient is an engine that answers 200 to a delete and keeps the
// document. That combination is not hypothetical: it is what the field log of
// 2026-12-01 shows, and the old code recorded it as "deletion completed", which
// then blocked every retry behind the document's own tombstone.
type deleteIgnoringClient struct {
	ragflow.Client
	calls int
}

func (c *deleteIgnoringClient) DeleteDocuments(ctx context.Context, datasetID string, documentIDs []string) error {
	c.calls++
	return nil
}

func (s *Service) ledgerRow(t *testing.T, tenantID, datasetID, documentID string) model.IncrementalLedger {
	t.Helper()
	rows, err := s.Store.ListIncrementalLedger(context.Background(), tenantID, datasetID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.RAGFlowDocumentID == documentID {
			return row
		}
	}
	t.Fatalf("no ledger row for document %s: %+v", documentID, rows)
	return model.IncrementalLedger{}
}

// TestDeleteDocumentTwiceIsIdempotent is the regression test for the field 409:
// the first delete wrote a tombstone whose purge deadline was already in the
// past, so the second delete was refused as "an expired tombstone" — by the row
// the first delete itself had written. A deletion that completed is `deleted`,
// not `tombstone`, and repeating it must answer the same way.
func TestDeleteDocumentTwiceIsIdempotent(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	doc, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:idem", []byte("body"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID}); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	row := svc.ledgerRow(t, tenant.ID, dataset.ID, doc.ID)
	if row.State != model.IncrementalStateDeleted {
		t.Fatalf("a completed deletion must be state=deleted, not %q", row.State)
	}
	if row.PurgeAfterAt != nil {
		t.Fatalf("a completed deletion carries no purge deadline, got %v", row.PurgeAfterAt)
	}
	if err := svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID}); err != nil {
		t.Fatalf("a retried delete must be idempotent, got: %v", err)
	}
}

// TestDeleteRefusesToClaimSuccessTheEngineCannotConfirm proves the second half of
// the same bug: "200 from the engine" is not evidence that the document is gone.
// The ledger must stay untouched and the caller must be told the delete failed,
// because the alternative is the state this project shipped for a week — a
// document that is deleted, still listed, and undeletable.
func TestDeleteRefusesToClaimSuccessTheEngineCannotConfirm(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	doc, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:liar", []byte("body"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	engine := &deleteIgnoringClient{Client: svc.RAGFlow}
	svc.RAGFlow = engine
	err = svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID})
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || apiErr.Code != 50206 {
		t.Fatalf("expected 502/50206 for an unconfirmed delete, got %v", err)
	}
	if engine.calls != 1 {
		t.Fatalf("the engine must be asked once, got %d calls", engine.calls)
	}
	row := svc.ledgerRow(t, tenant.ID, dataset.ID, doc.ID)
	if row.State == model.IncrementalStateDeleted {
		t.Fatalf("an unconfirmed delete must not be written as deleted: %+v", row)
	}
	docs, listErr := svc.RAGFlow.ListDocuments(ctx, dataset.RAGFlowDatasetID)
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(docs) != 1 || docs[0].ID != doc.ID {
		t.Fatalf("the fixture must still list the document: %+v", docs)
	}
}

// TestDueTombstoneIsReportedAsTypedError pins the seam the handler needs: the
// service must name *which* documents need an approval, or the handler cannot
// submit one per object and cannot delete the rest of the batch.
func TestDueTombstoneIsReportedAsTypedError(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	doc, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:due", []byte("body"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: true}); err != nil {
		t.Fatal(err)
	}
	row := svc.ledgerRow(t, tenant.ID, dataset.ID, doc.ID)
	past := time.Now().UTC().Add(-time.Minute)
	row.PurgeAfterAt = &past
	if err := svc.Store.UpdateIncrementalLedger(ctx, &row); err != nil {
		t.Fatal(err)
	}
	err = svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID})
	var due *DueTombstoneError
	if !errors.As(err, &due) {
		t.Fatalf("expected *DueTombstoneError, got %v", err)
	}
	if len(due.DocumentIDs) != 1 || due.DocumentIDs[0] != doc.ID {
		t.Fatalf("the typed error must name the blocked document: %+v", due)
	}
	// The allow-and-audit branch of the v0.8 decision: no policy is consulted
	// here, the caller has already established that there is none.
	if err := svc.DeleteExpiredTombstonesWithoutPolicy(ctx, tenant.ID, dataset.ID, "admin", []string{doc.ID}); err != nil {
		t.Fatalf("allow-and-audit delete: %v", err)
	}
	after := svc.ledgerRow(t, tenant.ID, dataset.ID, doc.ID)
	if after.State != model.IncrementalStateDeleted {
		t.Fatalf("allow-and-audit delete must land on state=deleted: %+v", after)
	}
	audits, _, err := svc.Store.ListAudits(ctx, tenant.ID, 1, 50, repository.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, audit := range audits {
		if audit.Action == "dataset.document.delete.expired_tombstone.no_policy" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("an allowed deletion without a policy must leave an audit row; got %d rows", len(audits))
	}
}

// TestObservationPeriodTombstoneIsNeverTypedAsDue keeps the two refusals apart:
// a source inside its observation window is not something an approval can fix
// today, so it must stay a plain 409 rather than inviting the handler to submit
// an approval that could only be executed seven days later.
func TestObservationPeriodTombstoneIsNeverTypedAsDue(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	doc, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:window", []byte("body"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: true}); err != nil {
		t.Fatal(err)
	}
	err = svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID})
	var due *DueTombstoneError
	if errors.As(err, &due) {
		t.Fatalf("an unexpired tombstone must not be reported as due: %+v", due)
	}
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != 40294 {
		t.Fatalf("expected 409/40294, got %v", err)
	}
}

// TestDeletingADocumentClearsItsACLProjection guards doc/306 §11.8: the projection
// is keyed by engine document id, and a row that outlives the document would grant
// whatever the engine puts under that id next.
func TestDeletingADocumentClearsItsACLProjection(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	doc, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:acl", []byte("body"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutSourceACLProjection(ctx, tenant.ID, "admin", dataset.ID, doc.ID, ACLProjectionInput{
		Mode: model.ACLModeInherit, AllowPrincipals: []string{"user-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{doc.ID}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	row, err := svc.Store.GetSourceACLProjection(ctx, tenant.ID, dataset.ID, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row != nil {
		t.Fatalf("a deleted engine document must not keep its ACL projection: %+v", row)
	}
}

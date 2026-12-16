package service

// doc/419 row 17: deleting a dataset takes its logical documents with it.
//
// On 2026-12-16 the drill deleted a dataset (200) and five logical documents stayed
// readable at `GET /api/v1/logical-documents/{id}`, each with a `dataset_id` whose own
// read answered 404. Measuring the whole 151 tenant made the shape clear: 845 of 1 261
// logical documents (167 disappeared datasets) were orphans, and every one of them had
// zero revisions — not history anyone could open, just shells the delete never closed.
//
// The product decision (2026-12-16): a logical document has no standalone meaning
// without its dataset — every revision points at a dataset-scoped engine id and every
// read route resolves the dataset — so the delete is a cascade: logical documents,
// their revisions, their publish attempts, in one transaction with the link removal.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// createCascadeFixture makes a dataset with one logical document, one revision and
// one publish attempt, and returns everything needed to assert the cascade.
func createCascadeFixture(t *testing.T) (*Service, context.Context, *model.Tenant, *DatasetSummary, string, string, string) {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	logical := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
		Name: "cascade.md", CreatedBy: "admin", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	version := &model.DocumentVersion{
		ID: id.New(), TenantID: tenant.ID, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: "engine-cascade-1", Version: 1, Status: model.DocumentVersionDraft,
		EffectiveFrom: time.Now().UTC(), ContentHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		CreatedBy: "admin", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateDocumentVersion(ctx, version); err != nil {
		t.Fatalf("create version: %v", err)
	}
	attempt := &model.VersionPublishAttempt{
		ID: id.New(), TenantID: tenant.ID, LogicalDocumentID: logical.ID,
		NewVersionID: version.ID, State: model.VersionPublishBlocked,
		BlockedReason: "citation_unacknowledged", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateVersionPublishAttempt(ctx, attempt); err != nil {
		t.Fatalf("create publish attempt: %v", err)
	}
	return svc, ctx, tenant, dataset, logical.ID, version.ID, attempt.ID
}

func TestDeleteDatasetCascadesItsLogicalDocuments(t *testing.T) {
	svc, ctx, tenant, dataset, logicalID, versionID, attemptID := createCascadeFixture(t)

	outcome, err := svc.DeleteDataset(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("delete dataset: %v", err)
	}
	if outcome.LogicalDocuments != 1 || outcome.DocumentVersions != 1 || outcome.PublishAttempts != 1 {
		t.Fatalf("cascade counts = %d/%d/%d, want 1/1/1",
			outcome.LogicalDocuments, outcome.DocumentVersions, outcome.PublishAttempts)
	}

	if _, err := svc.GetLogicalDocument(ctx, tenant.ID, logicalID); err == nil {
		t.Fatal("the logical document is still readable after its dataset was deleted")
	}
	if version, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, versionID); err != nil || version != nil {
		t.Fatalf("revision survived the dataset delete: %+v err=%v", version, err)
	}
	if attempt, err := svc.Store.GetVersionPublishAttempt(ctx, tenant.ID, attemptID); err != nil || attempt != nil {
		t.Fatalf("publish attempt survived the dataset delete: %+v err=%v", attempt, err)
	}
}

// Repeating the delete after the first one succeeded is a clean 404, not a second
// cascade that removes somebody else's rows: the dataset link is already gone.
func TestDeleteDatasetAfterCascadeDoesNotTouchOtherDocuments(t *testing.T) {
	svc, ctx, tenant, dataset, _, _, _ := createCascadeFixture(t)
	if _, err := svc.DeleteDataset(ctx, tenant.ID, dataset.ID); err != nil {
		t.Fatalf("first delete: %v", err)
	}
	// A logical document in another dataset must stay put.
	other, err := svc.CreateDataset(ctx, tenant.ID, "Cascade Bystander Dataset")
	if err != nil {
		t.Fatalf("create bystander dataset: %v", err)
	}
	bystander := &model.LogicalDocument{
		ID: id.New(), TenantID: tenant.ID, DatasetID: other.ID,
		Name: "bystander.md", CreatedBy: "admin", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateLogicalDocument(ctx, bystander); err != nil {
		t.Fatalf("create bystander document: %v", err)
	}
	if _, err := svc.DeleteDataset(ctx, tenant.ID, dataset.ID); err == nil {
		t.Fatal("deleting an already-deleted dataset must refuse, not retry the cascade")
	}
	if _, err := svc.GetLogicalDocument(ctx, tenant.ID, bystander.ID); err != nil {
		t.Fatalf("a logical document of another dataset was removed: %v", err)
	}
}

// The engine-refused path (a dataset the engine already lost) must still cascade:
// it is the most likely shape on 151, where repointed engines left links behind.
func TestDeleteDatasetEngineGoneStillCascadesLogicalDocuments(t *testing.T) {
	svc, ctx, tenant, dataset, logicalID, versionID, attemptID := createCascadeFixture(t)
	svc.RAGFlow = &datasetDeleteFailingClient{
		Client: svc.RAGFlow,
		err:    &ragflow.Error{Type: ragflow.ErrorTypeBusiness, HTTPStatus: 200, Code: 403, Message: "Permission denied"},
	}
	outcome, err := svc.DeleteDataset(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("engine-gone delete: %v", err)
	}
	if !outcome.EngineRefused {
		t.Fatal("outcome must still record the engine refusal")
	}
	if outcome.LogicalDocuments != 1 || outcome.DocumentVersions != 1 || outcome.PublishAttempts != 1 {
		t.Fatalf("engine-gone cascade counts = %d/%d/%d, want 1/1/1",
			outcome.LogicalDocuments, outcome.DocumentVersions, outcome.PublishAttempts)
	}
	if _, err := svc.GetLogicalDocument(ctx, tenant.ID, logicalID); err == nil {
		t.Fatal("logical document survived the engine-gone delete")
	}
	if version, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, versionID); err != nil || version != nil {
		t.Fatalf("revision survived: %+v err=%v", version, err)
	}
	if attempt, err := svc.Store.GetVersionPublishAttempt(ctx, tenant.ID, attemptID); err != nil || attempt != nil {
		t.Fatalf("attempt survived: %+v err=%v", attempt, err)
	}
}

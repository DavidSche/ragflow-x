package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func TestReconcileExternalResourcesRemovesMissingShadows(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, "Reconciliation")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "missing-dataset")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "missing-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	mock := svc.RAGFlow.(*ragflow.Mock)
	if err := mock.DeleteDataset(ctx, dataset.RAGFlowDatasetID); err != nil {
		t.Fatal(err)
	}
	if err := mock.DeleteChat(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}

	if err := svc.ReconcileExternalResources(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetDataset(ctx, tenant.ID, dataset.ID); err == nil {
		t.Fatal("missing dataset shadow must be reconciled")
	}
	if _, err := svc.GetChat(ctx, tenant.ID, chat.ID, false); err == nil {
		t.Fatal("missing chat shadow must be reconciled")
	}
}

// The second removal path (doc/419 row 17). A dataset that left the engine
// out-of-band takes its logical documents with it here too: before this, only
// `DeleteDataset` was understood as "a link is going away", and the reconciler's
// links left 845 readable shells on 151. change_event_dataset_lifecycle.go says it
// plainly — a rule fixed on one path is how the second copy survives.
func TestReconcileExternalResourcesCascadesLogicalDocuments(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, "Reconciliation Cascade")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "engine-gone-with-documents")
	if err != nil {
		t.Fatal(err)
	}
	logical := &model.LogicalDocument{
		ID: "cascade-reconcile-doc", TenantID: tenant.ID, DatasetID: dataset.ID,
		Name: "reconcile.md", CreatedBy: "admin", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateLogicalDocument(ctx, logical); err != nil {
		t.Fatal(err)
	}
	version := &model.DocumentVersion{
		ID: "cascade-reconcile-version", TenantID: tenant.ID, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: "engine-reconcile", Version: 1, Status: model.DocumentVersionDraft,
		EffectiveFrom: time.Now().UTC(), ContentHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		CreatedBy: "admin", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateDocumentVersion(ctx, version); err != nil {
		t.Fatal(err)
	}
	mock := svc.RAGFlow.(*ragflow.Mock)
	if err := mock.DeleteDataset(ctx, dataset.RAGFlowDatasetID); err != nil {
		t.Fatal(err)
	}

	if err := svc.ReconcileExternalResources(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if groups, err := svc.Store.ListOrphanLogicalDocumentGroups(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	} else if len(groups) != 0 {
		t.Fatalf("reconciliation left orphans behind: %+v", groups)
	}
	if stored, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID); err != nil || stored != nil {
		t.Fatalf("revision survived the reconciliation cascade: %+v err=%v", stored, err)
	}
}

func TestResourceReconciliationWorkerRuns(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	tenant, err := svc.CreateTenant(ctx, "ReconciliationWorker")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "missing-dataset")
	if err != nil {
		t.Fatal(err)
	}
	mock := svc.RAGFlow.(*ragflow.Mock)
	if err := mock.DeleteDataset(ctx, dataset.RAGFlowDatasetID); err != nil {
		t.Fatal(err)
	}
	svc.SetupWorker(fastWorkerConfig())
	svc.Runner.Start(ctx)
	t.Cleanup(func() { _ = svc.Runner.Stop(context.Background()) })

	inserted, err := svc.EnqueueResourceReconciliation(ctx, tenant.ID)
	if err != nil || !inserted {
		t.Fatalf("enqueue reconciliation: inserted=%v err=%v", inserted, err)
	}
	job := waitJobStatus(t, svc.Store, tenant.ID, model.JobKindResourceReconciliation, model.JobStatusSucceeded, 8*time.Second)
	if job.LastError != "" {
		t.Fatalf("job failed: %s", job.LastError)
	}
	if _, err := svc.GetDataset(ctx, tenant.ID, dataset.ID); err == nil {
		t.Fatal("worker did not remove missing dataset shadow")
	}
}

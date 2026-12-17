package service

// doc/419 row 17's second lesson: the ingestion plane goes with the dataset too.
//
// Row 17 made `DeleteDataset` a cascade over the governance plane (logical
// documents, revisions, publish attempts) and taught the lesson on both removal
// paths. Everything the ingestion work added since is keyed by the same dataset and
// was never added to either path, so 151 held (2026-12-17, 182 vanished datasets):
//
//	rgx_incremental_ledger      1 450 rows   (active 1 100 / parsing 106 / …)
//	rgx_source_identity_map       890 rows   (5 of them pointing at deleted documents)
//	rgx_source_event_head         666 rows
//	rgx_source_snapshot           381 rows
//
// None of them is history anyone can read: a ledger row is picked up as "this source
// still has work", a snapshot pins bytes nothing can prune, an identity row answers
// "which document is this key" for a document row 17 already deleted.
//
// The product decision (2026-12-17): all four go in one transaction with the link, on
// both removal paths, and the delete audit records the four counts. `rgx_citation_
// reference` and `rgx_task` deliberately stay — they answer "what did that answer
// cite" and "what work did this machine do", which is not a question about the dataset.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// seedIngestedSource gives the dataset one row in each of the four tables, through
// the writers that create them in production rather than by hand: the upload writes
// the ledger row and the source identity, the change event writes its head, and the
// snapshot is written by the drill path.
func seedIngestedSource(t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, sourceKey string) {
	t.Helper()
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenantID, datasetID, "admin", "ingested.md", sourceKey, []byte("ingestion plane")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	now := time.Now().UTC()
	if _, err := svc.Store.AppendChangeEvent(ctx, repository.AppendChangeEventRequest{
		TenantID: tenantID, DatasetID: datasetID, BindingID: "conn-ingestion-cascade",
		SourceKey: sourceKey, SourceKeyHash: "hash-" + sourceKey,
		Op: model.ChangeOpUpsert, ScanID: "scan-ingestion-cascade",
		IdempotencyKey: "idem-" + sourceKey, SourceFingerprint: "fp-" + sourceKey,
		ObservedAt: now, Now: now,
	}); err != nil {
		t.Fatalf("append change event: %v", err)
	}
	if err := svc.Store.CreateSourceSnapshot(ctx, &model.SourceSnapshot{
		ID: "snap-" + datasetID, TenantID: tenantID, BindingID: "conn-ingestion-cascade",
		DatasetID: datasetID, ObjectName: sourceKey, Mode: model.SnapshotModeFull,
		Status: model.SnapshotStatusComplete, StartedAt: now,
		ExpectedScopeJSON: `{"table":"docs"}`, ScopeHash: "scope-" + datasetID,
	}); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
}

// ingestionPlaneSurvivors counts the four tables for one dataset, so a failure says
// which table the cascade missed instead of "something survived".
func ingestionPlaneSurvivors(t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, sourceKey string) (ledger, snapshots, identities, heads int) {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	ledger = len(rows)
	if snapshot, err := svc.Store.GetSourceSnapshot(ctx, tenantID, "snap-"+datasetID); err != nil {
		t.Fatalf("read snapshot: %v", err)
	} else if snapshot != nil {
		snapshots = 1
	}
	if head, err := svc.Store.GetSourceEventHead(ctx, tenantID, datasetID, "hash-"+sourceKey); err != nil {
		t.Fatalf("read event head: %v", err)
	} else if head != nil {
		heads = 1
	}
	// The identity is keyed by the hash the product computes, not by the literal the
	// change-event fixture hands its request; the head above is keyed by the latter.
	identity, err := svc.Store.GetSourceIdentityMapByKey(ctx, tenantID, datasetID, SourceKeyHash(sourceKey))
	if err != nil {
		t.Fatalf("read source identity: %v", err)
	}
	if identity != nil {
		identities = 1
	}
	return ledger, snapshots, identities, heads
}

func TestDeleteDatasetTakesTheIngestionPlaneWithIt(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	seedIngestedSource(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:ingested")

	if ledger, snapshots, identities, heads := ingestionPlaneSurvivors(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:ingested"); ledger != 1 || snapshots != 1 || identities != 1 || heads != 1 {
		t.Fatalf("fixture seed = ledger %d / snapshots %d / identities %d / heads %d, want 1/1/1/1",
			ledger, snapshots, identities, heads)
	}

	outcome, err := svc.DeleteDataset(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("delete dataset: %v", err)
	}
	want := repository.DatasetIngestionCascade{Ledger: 1, Snapshots: 1, Identities: 1, EventHeads: 1}
	if outcome.Ingestion != want {
		t.Fatalf("cascade counts = %+v, want %+v", outcome.Ingestion, want)
	}
	if ledger, snapshots, identities, heads := ingestionPlaneSurvivors(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:ingested"); ledger != 0 || snapshots != 0 || identities != 0 || heads != 0 {
		t.Fatalf("survivors after delete = ledger %d / snapshots %d / identities %d / heads %d, want 0/0/0/0",
			ledger, snapshots, identities, heads)
	}
}

// The second removal path. change_event_dataset_lifecycle.go's rule is that a rule
// fixed on one path is how the second copy survives, and row 17 had to learn it for
// documents; this test is the same sentence one table further out.
func TestReconcileTakesTheIngestionPlaneWithIt(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	seedIngestedSource(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:reconciled")

	mock := svc.RAGFlow.(*ragflow.Mock)
	if err := mock.DeleteDataset(ctx, dataset.RAGFlowDatasetID); err != nil {
		t.Fatalf("engine dataset removal: %v", err)
	}
	if err := svc.ReconcileExternalResources(ctx, tenant.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if ledger, snapshots, identities, heads := ingestionPlaneSurvivors(t, svc, ctx, tenant.ID, dataset.ID, "connector:policy:reconciled"); ledger != 0 || snapshots != 0 || identities != 0 || heads != 0 {
		t.Fatalf("survivors after reconcile = ledger %d / snapshots %d / identities %d / heads %d, want 0/0/0/0",
			ledger, snapshots, identities, heads)
	}
}

// The single-document half: deleting one document must drop the source identities
// that pointed at it, or `ensureIncrementalSourceIdentity` keeps answering "this key
// already has a document" about a document that is gone — and the next scan hands its
// new revisions to that ghost. Five rows on 151 were exactly this shape.
func TestDeletingOneDocumentDropsItsSourceIdentities(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:single"
	uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "single.md", sourceKey, []byte("single document"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	first, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenant.ID, uploaded.ID)
	if err != nil || first == nil {
		t.Fatalf("read the registered revision: %+v err=%v", first, err)
	}
	// The ledger settles without the scan, so the document stays a draft: what this
	// test is about is the identity row, not the online-revision guard (row 26).
	// `parsing` would refuse the re-upload for its own reason (40298).
	ledger, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || ledger == nil {
		t.Fatalf("read ledger: %+v err=%v", ledger, err)
	}
	ledger.State = model.IncrementalStateActive
	if err := svc.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
		t.Fatalf("settle ledger: %v", err)
	}

	if err := svc.DeleteLogicalDocument(ctx, tenant.ID, "admin", first.LogicalDocumentID); err != nil {
		t.Fatalf("delete the document: %v", err)
	}
	identity, err := svc.Store.GetSourceIdentityMapByKey(ctx, tenant.ID, dataset.ID, SourceKeyHash(sourceKey))
	if err != nil {
		t.Fatalf("read source identity: %v", err)
	}
	if identity != nil && identity.LogicalDocumentID == first.LogicalDocumentID {
		t.Fatalf("the source identity still points at the deleted document: %+v", identity)
	}

	// And the reason it matters: re-ingesting the same source key with new bytes now
	// registers a new document instead of writing revisions against the one that is
	// gone.
	reuploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "single.md", sourceKey, []byte("single document, second take"))
	if err != nil {
		t.Fatalf("re-upload after delete: %v", err)
	}
	second, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenant.ID, reuploaded.ID)
	if err != nil || second == nil {
		t.Fatalf("read the re-registered revision: %+v err=%v", second, err)
	}
	if second.LogicalDocumentID == first.LogicalDocumentID {
		t.Fatalf("the re-ingested revision was registered against the deleted document %s", first.LogicalDocumentID)
	}
	if document, err := svc.GetLogicalDocument(ctx, tenant.ID, second.LogicalDocumentID); err != nil || document == nil {
		t.Fatalf("the re-ingested revision points at no readable document: %+v err=%v", document, err)
	}
}

package service

// ScenarioID: SC-306-P1C
//
// B-4 and B-5 through the real read/write paths.
//
// Two claims are being pinned here, and both of them are about a *writer*:
//
//  1. `rgx_citation_reference.revision` names the revision the chunk came from.
//     doc/374 found it written as `0` and had to work around it in the read face;
//     the cause was that the only authority the writer asked was the incremental
//     ledger, which has no row for a document uploaded by hand. The tests below
//     exercise the ordinary upload path, the cross-dataset lie, and the two
//     fallbacks, because "it works for connector sources" is exactly the shape of
//     the original defect.
//
//  2. The queue's gate carries the permission row the queue already enforced. A
//     report that printed `acl_integrity: skipped` on a row whose `blocked_reason`
//     is `acl_not_ready` would teach an operator to distrust both lines.

import (
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// chatShadowFor makes the chat exist with the given dataset scope, which is what
// `datasetIDsForChat` reads.
func chatShadowFor(t *testing.T, fixture *versionPublishReconcilerFixture, chatID string, datasetIDs string) {
	t.Helper()
	now := time.Now().UTC()
	if err := fixture.svc.Store.UpsertChatShadow(fixture.ctx, &model.ChatShadow{
		ID: chatID, TenantID: fixture.tenant.ID, Name: chatID, Status: model.TenantStatusActive,
		DatasetIDs: datasetIDs, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed chat: %v", err)
	}
}

func citationRowsFor(t *testing.T, fixture *versionPublishReconcilerFixture, requestID string) []model.CitationReference {
	t.Helper()
	rows, err := fixture.svc.Store.ListCitationReferences(fixture.ctx, fixture.tenant.ID, requestID)
	if err != nil {
		t.Fatalf("list citations: %v", err)
	}
	return rows
}

func TestACitationNamesItsRevisionWithoutAnyLedgerRow(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Citation Revision")
	chatShadowFor(t, fixture, "chat-1", fixture.dataset.RAGFlowDatasetID)

	// The defect's precondition, asserted rather than assumed: this document arrived by
	// the ordinary path, so the incremental ledger has nothing to say about it. A test
	// that skipped this check would pass against the old writer if the fixture happened
	// to create a ledger row.
	ledger, err := fixture.svc.Store.GetIncrementalLedgerByDocument(fixture.ctx, fixture.tenant.ID, fixture.newDoc)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	if ledger != nil {
		t.Fatalf("fixture must not create an incremental ledger row, got %+v", ledger)
	}

	fixture.svc.recordCitationReferences(fixture.ctx, fixture.tenant.ID, "chat-1", "session-1", "request-1", []map[string]interface{}{{
		"dataset_id":  fixture.dataset.RAGFlowDatasetID,
		"document_id": fixture.newDoc,
		"chunk_id":    "chunk-1",
		"content":     "the revision this chunk was served from",
	}})

	rows := citationRowsFor(t, fixture, "request-1")
	if len(rows) != 1 {
		t.Fatalf("want one citation row, got %d", len(rows))
	}
	if rows[0].Revision != fixture.new.Version {
		t.Fatalf("revision = %d, want %d: the revision row names this engine document, so `0` is "+
			"a fact about the old writer and not about the citation",
			rows[0].Revision, fixture.new.Version)
	}
	if rows[0].DatasetID != fixture.dataset.ID {
		t.Fatalf("dataset = %q, want %q", rows[0].DatasetID, fixture.dataset.ID)
	}
}

// The engine document belongs to a logical document in *another* dataset: the chat
// could not have read it, so the row is dropped rather than recorded against the
// dataset the citation claims.
func TestACitationOfAnotherDatasetsDocumentIsDropped(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Citation Cross Dataset")
	chatShadowFor(t, fixture, "chat-1", fixture.dataset.RAGFlowDatasetID)

	other, err := fixture.svc.CreateDataset(fixture.ctx, fixture.tenant.ID, "Other Docs")
	if err != nil {
		t.Fatalf("create second dataset: %v", err)
	}
	otherLogical, err := fixture.svc.CreateLogicalDocument(fixture.ctx, fixture.tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: other.ID, Name: "elsewhere.md", SourceURI: "connector:elsewhere",
	})
	if err != nil {
		t.Fatalf("create other logical document: %v", err)
	}
	foreignDoc, err := fixture.svc.RAGFlow.CreateDocument(fixture.ctx, other.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "elsewhere.md"})
	if err != nil {
		t.Fatalf("create foreign engine document: %v", err)
	}
	now := time.Now().UTC()
	foreign := &model.DocumentVersion{
		ID: id.New(), TenantID: fixture.tenant.ID, LogicalDocumentID: otherLogical.ID,
		RAGFlowDocumentID: foreignDoc.ID, Version: 4, Status: model.DocumentVersionDraft,
		EffectiveFrom: now, ContentHash: "9999999999999999999999999999999999999999999999999999999999999994",
		CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.svc.Store.CreateDocumentVersion(fixture.ctx, foreign); err != nil {
		t.Fatalf("create foreign version: %v", err)
	}

	fixture.svc.recordCitationReferences(fixture.ctx, fixture.tenant.ID, "chat-1", "session-1", "request-2", []map[string]interface{}{{
		"dataset_id":  fixture.dataset.RAGFlowDatasetID,
		"document_id": foreignDoc.ID,
		"chunk_id":    "chunk-1",
		"content":     "cited from a dataset this chat cannot read",
	}})

	if rows := citationRowsFor(t, fixture, "request-2"); len(rows) != 0 {
		t.Fatalf("a document from another dataset must not be recorded, got %+v", rows)
	}
}

// Two fallbacks, both of which must be reachable without a revision row: the engine's
// own stamp, and the ledger. Neither is the common path, and both are the difference
// between "unversioned" and "revision 7" for a mention in an audit log.
func TestACitationFallsBackToTheStampThenToTheLedger(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Citation Fallbacks")
	chatShadowFor(t, fixture, "chat-1", fixture.dataset.RAGFlowDatasetID)

	// No revision row exists for this engine document (nothing in this fixture created one).
	fixture.svc.recordCitationReferences(fixture.ctx, fixture.tenant.ID, "chat-1", "session-1", "request-3", []map[string]interface{}{{
		"dataset_id":  fixture.dataset.RAGFlowDatasetID,
		"document_id": "engine-document-with-a-stamp",
		"chunk_id":    "chunk-1",
		"rgx_version": float64(7),
		"content":     "stamped by the publish path",
	}})
	rows := citationRowsFor(t, fixture, "request-3")
	if len(rows) != 1 || rows[0].Revision != 7 {
		t.Fatalf("the engine's stamp must be believed when no row names the document: %+v", rows)
	}

	// The same citation, but the document *is* in the ledger: the ledger wins, because it
	// is the row the publish path advanced. Seeded directly — this test is about the
	// reader, and driving a whole connector upload would only add noise.
	now := time.Now().UTC()
	if err := fixture.svc.Store.CreateIncrementalLedger(fixture.ctx, &model.IncrementalLedger{
		ID: id.New(), TenantID: fixture.tenant.ID, DatasetID: fixture.dataset.ID,
		SourceKey: "connector:ledger-only", RAGFlowDocumentID: "engine-document-in-ledger",
		Name: "ledger-only.md", ContentSHA256: "ledger-hash", ParserPolicyHash: "policy-hash",
		EmbeddingRef: "bge-m3", Revision: 9, State: model.IncrementalStateActive,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	fixture.svc.recordCitationReferences(fixture.ctx, fixture.tenant.ID, "chat-1", "session-1", "request-4", []map[string]interface{}{{
		"dataset_id":  fixture.dataset.RAGFlowDatasetID,
		"document_id": "engine-document-in-ledger",
		"chunk_id":    "chunk-1",
		"rgx_version": float64(3),
		"content":     "the ledger is the writer that advanced",
	}})
	rows = citationRowsFor(t, fixture, "request-4")
	if len(rows) != 1 || rows[0].Revision != 9 {
		t.Fatalf("the ledger must win over a stale stamp: %+v", rows)
	}
}

// Nothing can name the revision. The row is still recorded — dropping the evidence
// would be worse than carrying an honest zero — and the zero is what the read face
// already prints as "no revision" (doc/374 §2).
func TestACitationWithNoAuthorityIsRecordedAsRevisionZero(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Citation Unknown")
	chatShadowFor(t, fixture, "chat-1", fixture.dataset.RAGFlowDatasetID)

	fixture.svc.recordCitationReferences(fixture.ctx, fixture.tenant.ID, "chat-1", "session-1", "request-5", []map[string]interface{}{{
		"dataset_id":  fixture.dataset.RAGFlowDatasetID,
		"document_id": "engine-document-nobody-recorded",
		"chunk_id":    "chunk-1",
		"rgx_version": "not-a-number",
		"content":     "no writer can name this revision",
	}})
	rows := citationRowsFor(t, fixture, "request-5")
	if len(rows) != 1 {
		t.Fatalf("an unnameable revision must still be recorded, got %d rows", len(rows))
	}
	if rows[0].Revision != 0 {
		t.Fatalf("revision = %d, want 0: inventing the current revision would attribute an old "+
			"chunk to a revision that was never served", rows[0].Revision)
	}
}

// The permission row is a reading of the same verdict that blocks the row. Both facts
// are printed, and they agree.
func TestTheQueueGateCarriesThePermissionRowItEnforced(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate ACL Row")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	if err := fixture.svc.Store.UpsertSourceACLProjection(fixture.ctx, &model.SourceACLProjection{
		ID: "acl-gate-1", TenantID: fixture.tenant.ID, DatasetID: fixture.dataset.ID,
		RAGFlowDocumentID: fixture.newDoc, LogicalDocumentID: fixture.logical.ID,
		Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusUnavailable,
		ACLObservedAt: time.Now().UTC(), ACLProjectedAt: time.Now().UTC(), ACLEffectiveAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("write projection: %v", err)
	}

	// The queue reports the diff that a publish *request* would have computed; this test
	// asks about the report, so the diff is seeded the same way the request path seeds it.
	previous, err := fixture.svc.documentDiffBaseline(fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("diff baseline: %v", err)
	}
	if _, err := fixture.svc.refreshDocumentDiff(fixture.ctx, fixture.dataset.RAGFlowDatasetID, previous, fixture.new, time.Now().UTC()); err != nil {
		t.Fatalf("refresh diff: %v", err)
	}

	item := queueItemFor(t, fixture, fixture.new.ID)
	if !item.Blocked || item.BlockedReason != model.PublishBlockedACLNotReady {
		t.Fatalf("the row must be refused under acl_not_ready: %+v", item)
	}
	if item.Gate == nil {
		t.Fatal("the queue row carries no gate report")
	}
	check, ok := item.Gate.Check(model.DocumentGateACLIntegrity)
	if !ok {
		t.Fatal("the gate has no acl_integrity row, so the panel cannot show the permission evidence")
	}
	if check.Status != model.DocumentGateBlocking {
		t.Fatalf("acl_integrity = %q, want blocking: the report must agree with the verdict that "+
			"refused the row", check.Status)
	}
	if check.Detail == "" {
		t.Fatal("a blocking check with no sentence is not evidence")
	}
	// The rest of the report is still there: one blocking row must not collapse the list.
	if item.Gate.Measured() < 2 {
		t.Fatalf("the report lost its measured checks: %+v", item.Gate.Checks)
	}
}

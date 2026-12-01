package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// seededDueTombstone creates a dataset, one engine document, and the expired
// source tombstone that protects it.
func (e *testEnv) seededDueTombstone(t *testing.T) (datasetID, engineDatasetID, documentID string) {
	t.Helper()
	created, err := e.svc.CreateDataset(t.Context(), e.tenantID, "due tombstone "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}
	datasetID, engineDatasetID = created.ID, created.RAGFlowDatasetID
	doc, err := e.svc.RAGFlow.CreateDocument(t.Context(), engineDatasetID, &ragflow.DocumentUpload{
		Name: "policy.md", Content: []byte("body"),
	})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if err := e.svc.Store.CreateIncrementalLedger(t.Context(), &model.IncrementalLedger{
		ID: id.New(), TenantID: e.tenantID, DatasetID: datasetID,
		SourceKey: "connector:policy:due", Revision: 1, Name: "policy.md",
		ContentSHA256: "sha", ParserPolicyHash: "policy", EmbeddingRef: "embedding",
		RAGFlowDocumentID: doc.ID, State: model.IncrementalStateTombstone,
		TombstonedAt: &past, PurgeAfterAt: &past,
	}); err != nil {
		t.Fatal(err)
	}
	return datasetID, engineDatasetID, doc.ID
}

// TestDeleteExpiredTombstoneSubmitsApprovalInsteadOfRefusing is the fix for the
// field 409: with a document delete policy in place the handler must submit the
// approval (202 + X-Approval-Request-Id) and say which documents are waiting,
// instead of answering "expired tombstones require governance approval" with no
// way to reach the governance it names.
func TestDeleteExpiredTombstoneSubmitsApprovalInsteadOfRefusing(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	env.createPolicy(t, token, model.ApprovalObjectDocument, model.ApprovalActionDelete)
	datasetID, engineDatasetID, documentID := env.seededDueTombstone(t)

	resp := env.doRequest(t, http.MethodDelete, "/api/v1/datasets/"+datasetID+"/documents",
		map[string]any{"document_ids": []string{documentID}}, token)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("expected 202 (approval submitted), got %d: %s", resp.Code, resp.Body.String())
	}
	if resp.Header().Get("X-Approval-Request-Id") == "" {
		t.Fatal("a submitted approval must name itself in X-Approval-Request-Id")
	}
	data, _ := jsonResponse(t, resp)["data"].(map[string]any)
	pending, _ := data["pending_approval_document_ids"].([]any)
	if len(pending) != 1 || pending[0] != documentID {
		t.Fatalf("the answer must name the document that is waiting: %v", data)
	}
	if deleted, _ := data["deleted"].(float64); deleted != 0 {
		t.Fatalf("nothing may be reported deleted while the approval is pending: %v", data)
	}
	docs, err := env.svc.RAGFlow.ListDocuments(t.Context(), engineDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("a pending approval must not delete the document: %+v", docs)
	}
}

// TestDeleteExpiredTombstoneWithoutPolicyAllowsAndAudits is the C half of the
// decision: a workspace with no delete policy has nobody to ask, so refusing
// forever would make the document undeletable rather than governed. The delete
// happens and an audit row says why it was allowed.
func TestDeleteExpiredTombstoneWithoutPolicyAllowsAndAudits(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	datasetID, engineDatasetID, documentID := env.seededDueTombstone(t)

	resp := env.doRequest(t, http.MethodDelete, "/api/v1/datasets/"+datasetID+"/documents",
		map[string]any{"document_ids": []string{documentID}}, token)
	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200 (allowed and audited), got %d: %s", resp.Code, resp.Body.String())
	}
	data, _ := jsonResponse(t, resp)["data"].(map[string]any)
	if deleted, _ := data["deleted"].(float64); deleted != 1 {
		t.Fatalf("the document should be deleted: %v", data)
	}
	docs, err := env.svc.RAGFlow.ListDocuments(t.Context(), engineDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("the document should be gone: %+v", docs)
	}
	audits, _, err := env.svc.Store.ListAudits(t.Context(), env.tenantID, 1, 100, repository.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, audit := range audits {
		if audit.Action == "dataset.document.delete.expired_tombstone.no_policy" {
			found = true
		}
	}
	if !found {
		t.Fatal("an allowed deletion without a policy must leave an audit row")
	}
}

// TestDeleteBatchSplitsDeletableFromWaiting proves the batch shape: the
// documents that may be deleted are deleted now, and only the expired tombstone
// becomes an approval. A single 409 for the whole batch would have left the two
// ordinary documents in place for no reason.
func TestDeleteBatchSplitsDeletableFromWaiting(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	env.createPolicy(t, token, model.ApprovalObjectDocument, model.ApprovalActionDelete)
	datasetID, engineDatasetID, tombstoned := env.seededDueTombstone(t)
	plain, err := env.svc.RAGFlow.CreateDocument(t.Context(), engineDatasetID, &ragflow.DocumentUpload{
		Name: "appendix.md", Content: []byte("body"),
	})
	if err != nil {
		t.Fatal(err)
	}

	resp := env.doRequest(t, http.MethodDelete, "/api/v1/datasets/"+datasetID+"/documents",
		map[string]any{"document_ids": []string{plain.ID, tombstoned}}, token)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", resp.Code, resp.Body.String())
	}
	data, _ := jsonResponse(t, resp)["data"].(map[string]any)
	if deleted, _ := data["deleted"].(float64); deleted != 1 {
		t.Fatalf("the ordinary document should be deleted now: %v", data)
	}
	pending, _ := data["pending_approval_document_ids"].([]any)
	if len(pending) != 1 || pending[0] != tombstoned {
		t.Fatalf("only the expired tombstone should be waiting: %v", data)
	}
	docs, err := env.svc.RAGFlow.ListDocuments(t.Context(), engineDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].ID != tombstoned {
		t.Fatalf("exactly the pending document must remain: %+v", docs)
	}
}

// TestPurgeExpiredTombstoneRepairsTheDeadlock covers the administrative escape
// hatch: without it, the only repair for a document whose expired tombstone
// blocks deletion is a DBA running SQL (doc/350 §4).
func TestPurgeExpiredTombstoneRepairsTheDeadlock(t *testing.T) {
	env := setupTestEnv(t)
	// The repair hatch is governance work inside one tenant; the cross-tenant
	// variant is exercised by the router-level access rule, not here.
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)
	datasetID, engineDatasetID, documentID := env.seededDueTombstone(t)

	// No reason: the hatch is guarded by one, exactly like a requeue.
	rec := env.doRequest(t, http.MethodPost, "/api/v1/datasets/"+datasetID+"/tombstones/purge",
		map[string]any{"document_ids": []string{documentID}, "delete_documents": true}, token)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a purge without a reason must be refused, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = env.doRequest(t, http.MethodPost, "/api/v1/datasets/"+datasetID+"/tombstones/purge",
		map[string]any{"document_ids": []string{documentID}, "delete_documents": true, "reason": "field incident 2026-12-01"}, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	data, _ := jsonResponse(t, rec)["data"].(map[string]any)
	if purged, _ := data["purged"].([]any); len(purged) != 1 {
		t.Fatalf("the expired tombstone should be purged: %v", data)
	}
	if upstream, _ := data["upstream_deleted"].([]any); len(upstream) != 1 {
		t.Fatalf("the engine document should be deleted too: %v", data)
	}
	docs, err := env.svc.RAGFlow.ListDocuments(t.Context(), engineDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("the document should be gone: %+v", docs)
	}
	// The repaired row is deletable again: the delete that used to answer 409
	// now answers 200.
	rec = env.doRequest(t, http.MethodDelete, "/api/v1/datasets/"+datasetID+"/documents",
		map[string]any{"document_ids": []string{documentID}}, env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("the repaired document must be deletable, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestPurgeRefusesTombstoneInsideObservationWindow is the boundary the hatch must
// not cross: a removed source inside its seven-day window is not a deadlock, it
// is the protection working, and an operator must be told which of the two they
// are looking at.
func TestPurgeRefusesTombstoneInsideObservationWindow(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)
	datasetID, _, documentID := env.seededDueTombstone(t)
	future := time.Now().UTC().Add(48 * time.Hour)
	rows, err := env.svc.Store.ListIncrementalLedger(t.Context(), env.tenantID, datasetID)
	if err != nil {
		t.Fatal(err)
	}
	row := rows[0]
	row.PurgeAfterAt = &future
	if err := env.svc.Store.UpdateIncrementalLedger(t.Context(), &row); err != nil {
		t.Fatal(err)
	}

	rec := env.doRequest(t, http.MethodPost, "/api/v1/datasets/"+datasetID+"/tombstones/purge",
		map[string]any{"document_ids": []string{documentID}, "reason": "trying anyway"}, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected a 200 report (nothing purged), got %d: %s", rec.Code, rec.Body.String())
	}
	data, _ := jsonResponse(t, rec)["data"].(map[string]any)
	if purged, _ := data["purged"].([]any); len(purged) != 0 {
		t.Fatalf("an unexpired tombstone must not be purged: %v", data)
	}
	failed, _ := data["failed"].([]any)
	if len(failed) != 1 {
		t.Fatalf("the refusal must name the document and the reason: %v", data)
	}
	entry, _ := failed[0].(map[string]any)
	if reason, _ := entry["reason"].(string); !strings.Contains(reason, "observation") {
		t.Fatalf("the reason must say the window is still open, got %q", reason)
	}
}

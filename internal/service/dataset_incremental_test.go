package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func createIncrementalFixture(t *testing.T) (*Service, context.Context, *model.Tenant, *DatasetSummary) {
	t.Helper()
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, t.Name())
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Incremental Docs")
	if err != nil {
		t.Fatal(err)
	}
	return svc, ctx, &tenant, dataset
}

func TestUploadDocumentReusesUnchangedIncrementalRevision(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"

	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if first.ParseTaskID == "" {
		t.Fatalf("first upload must expose a parse task id: %+v", first)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync first revision: %v", err)
	}

	second, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	if err != nil {
		t.Fatalf("unchanged upload should reuse active revision: %v", err)
	}
	if second.ID != first.ID || second.ParseTaskID != first.ParseTaskID {
		t.Fatalf("unchanged upload created a new revision: first=%+v second=%+v", first, second)
	}
	docs, err := svc.ListDocuments(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("unchanged upload must not create another RAGFlow document: %+v", docs)
	}
}

func TestChangedRevisionOnlyReplacesActiveAfterVerification(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"

	active, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("active upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify active upload: %v", err)
	}
	changed, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("new"))
	if err != nil {
		t.Fatalf("changed upload: %v", err)
	}
	if changed.ID == active.ID {
		t.Fatal("changed content must create a new RAGFlow document")
	}

	docs, err := svc.ListDocuments(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 {
		t.Fatalf("old revision must remain while the new revision is parsing: %+v", docs)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync changed revision: %v", err)
	}

	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected old and new ledger revisions: %+v", rows)
	}
	for _, row := range rows {
		switch row.RAGFlowDocumentID {
		case active.ID:
			if row.State != model.IncrementalStateReplaced || row.VerifiedAt == nil {
				t.Fatalf("old revision should be replaced after verification: %+v", row)
			}
		case changed.ID:
			if row.State != model.IncrementalStateActive || row.VerifiedAt == nil {
				t.Fatalf("new revision should become verified active: %+v", row)
			}
		default:
			t.Fatalf("unexpected ledger row: %+v", row)
		}
	}
}

func TestRemovedSourceTombstonesDuringObservationPeriod(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old")); err != nil {
		t.Fatalf("upload removed source: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}

	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, true)
	if err != nil {
		t.Fatalf("source batch without the seen key should tombstone: %v", err)
	}
	if result.Removed != 1 || result.ReadyForApproval != 0 {
		t.Fatalf("unexpected removal result: %+v", result)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != model.IncrementalStateTombstone || rows[0].PurgeAfterAt == nil {
		t.Fatalf("removed source should be tombstoned for observation: %+v", rows)
	}
	// The deadline is a property of the row, not of the clock: assert that it sits exactly one
	// observation window after the tombstone. The previous form compared it against
	// `time.Now().Truncate(time.Second)` on both sides, so a tombstone stamped at 04:17:50.9996
	// and an assertion running at 04:17:51.0001 disagreed by 0.4 ms of wall clock — and CI lost
	// the coin flip on 2026-12-02 (v0.7.2's Release run 46808250357, diff printed 50.99964402
	// against a "now" that had already rolled over to :51). A test that can fail because the
	// machine was 0.4 ms late is measuring the machine.
	if rows[0].TombstonedAt == nil {
		t.Fatalf("tombstoned row must carry the instant it was tombstoned: %+v", rows[0])
	}
	if got := rows[0].PurgeAfterAt.Sub(*rows[0].TombstonedAt); got != model.IncrementalTombstoneObservation {
		t.Fatalf("purge deadline should sit exactly %s after the tombstone (got %s): %+v",
			model.IncrementalTombstoneObservation, got, rows[0])
	}
	documentID := rows[0].RAGFlowDocumentID
	if err := svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{documentID}); err == nil {
		t.Fatal("observed tombstone must not be deleted before the deadline")
	}
}

func TestStreamedCitationReferencesPreserveRevisionSnapshot(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("citation"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-1", TenantID: tenant.ID, Name: "Incremental Chat", Status: model.TenantStatusActive,
		DatasetIDs: dataset.RAGFlowDatasetID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	citation := []map[string]interface{}{{
		"dataset_id":  dataset.RAGFlowDatasetID,
		"document_id": document.ID,
		"chunk_id":    "chunk-1",
		"content":     "citation snapshot",
	}}
	svc.recordCitationReferences(ctx, tenant.ID, "chat-1", "session-1", "request-1", citation)

	rows, err := svc.Store.ListCitationReferences(ctx, tenant.ID, "request-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ChunkID != "chunk-1" || rows[0].Revision != 1 || rows[0].Content != "citation snapshot" {
		t.Fatalf("citation snapshot was not preserved: %+v", rows)
	}
}

func TestIncrementalRevisionStatesGuardReuploads(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	first, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	if err != nil {
		t.Fatalf("initial upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}

	setLatestState := func(state, reason string) {
		t.Helper()
		rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
		if err != nil {
			t.Fatal(err)
		}
		rows[0].State = state
		rows[0].FailureReason = reason
		if err := svc.Store.UpdateIncrementalLedger(ctx, &rows[0]); err != nil {
			t.Fatal(err)
		}
	}
	setLatestState(model.IncrementalStateParsing, "")
	_, err = svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	assertIncrementalConflict(t, err)

	setLatestState(model.IncrementalStateNeedsReview, "run=done but chunk_count/token_count is zero")
	_, err = svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	assertIncrementalConflict(t, err)

	setLatestState(model.IncrementalStateFailed, "engine parse did not complete")
	retry, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("same"))
	if err != nil {
		t.Fatalf("failed revision should allow a new retry revision: %v", err)
	}
	if retry.ID == first.ID {
		t.Fatal("retry after failure must create a new engine revision")
	}
}

func TestEmptyIncrementalBatchRequiresExplicitSnapshot(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same")); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 || result.ReadyForApproval != 0 {
		t.Fatalf("partial scan must not tombstone by absence: %+v", result)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != model.IncrementalStateActive {
		t.Fatalf("partial scan must preserve active source: %+v", rows)
	}
	result, err = svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("explicit empty snapshot should tombstone by absence: %+v", result)
	}
}

func TestVerifiedRevisionDisablesPreviousEngineDocument(t *testing.T) {
	svc, ctx, tenant, _ := createIncrementalFixture(t)
	baseMock := ragflow.NewMock()
	svc.RAGFlow = baseMock
	verifiedDataset, err := svc.CreateDataset(ctx, tenant.ID, "Verified Replace Docs")
	if err != nil {
		t.Fatal(err)
	}
	recorder := &documentStatusRecorder{Client: baseMock, disabled: map[string]bool{}}
	svc.RAGFlow = recorder
	active, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, verifiedDataset.ID, "admin", "policy.md", "connector:policy:1", []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, verifiedDataset.ID, "admin", "policy.md", "connector:policy:1", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if !recorder.disabled[active.ID] {
		t.Fatalf("replaced revision must be disabled: %+v", recorder.disabled)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, verifiedDataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].State != model.IncrementalStateReplaced || rows[1].State != model.IncrementalStateActive {
		t.Fatalf("revision states are incorrect: %+v", rows)
	}
}

func TestDueTombstoneRequiresApprovalExecutor(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same")); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, true); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	rows[0].PurgeAfterAt = &past
	if err := svc.Store.UpdateIncrementalLedger(ctx, &rows[0]); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDocuments(ctx, tenant.ID, dataset.ID, []string{rows[0].RAGFlowDocumentID}); err == nil {
		t.Fatal("public delete path must not remove a due tombstone")
	}
	if err := svc.DeleteApprovedDocuments(ctx, tenant.ID, dataset.ID, []string{rows[0].RAGFlowDocumentID}); err != nil {
		t.Fatalf("approval executor should remove due tombstone: %v", err)
	}
}

func TestUploadFailsWithoutParseTaskProjection(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	svc.Store = &failingTaskStore{Store: svc.Store}
	_, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same"))
	if err == nil {
		t.Fatal("upload must fail when parse task projection cannot be persisted")
	}
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 50212 {
		t.Fatalf("expected parse projection failure, got %v", err)
	}
	docs, err := svc.RAGFlow.ListDocuments(ctx, dataset.RAGFlowDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("engine document must roll back when projection fails: %+v", docs)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != model.IncrementalStateFailed {
		t.Fatalf("failure evidence must remain in ledger: %+v", rows)
	}
}

func assertIncrementalConflict(t *testing.T, err error) {
	t.Helper()
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != 40298 {
		t.Fatalf("expected incremental conflict, got %v", err)
	}
}

type documentStatusRecorder struct {
	ragflow.Client
	disabled map[string]bool
}

func (r *documentStatusRecorder) Name() string { return "http" }

func (r *documentStatusRecorder) GetDatasetConfig(ctx context.Context, datasetID string) (*ragflow.DatasetConfig, error) {
	return &ragflow.DatasetConfig{
		ID: datasetID, ChunkMethod: "naive", Permission: "team",
		EmbeddingModel: "canonical-embedding",
		ParserConfig:   map[string]interface{}{},
	}, nil
}

func (r *documentStatusRecorder) ListModels(ctx context.Context, modelType string) ([]ragflow.AddedModel, error) {
	if modelType != "embedding" {
		return nil, nil
	}
	return []ragflow.AddedModel{{ModelID: "canonical-embedding", Name: "canonical-embedding", Type: []string{"embedding"}}}, nil
}

func (r *documentStatusRecorder) ListDocuments(ctx context.Context, datasetID string) ([]ragflow.Document, error) {
	docs, err := r.Client.ListDocuments(ctx, datasetID)
	if err != nil {
		return nil, err
	}
	for index := range docs {
		docs[index].Enabled = "1"
		docs[index].ChunkCount = 1
		docs[index].TokenCount = 1
	}
	return docs, nil
}

func (r *documentStatusRecorder) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]ragflow.Chunk, int64, error) {
	if page != 1 || pageSize != 1 {
		return nil, 0, nil
	}
	return []ragflow.Chunk{{ID: "sample", DocumentID: documentID, Available: true}}, 1, nil
}

func (r *documentStatusRecorder) SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error {
	if enabled {
		return nil
	}
	for _, documentID := range documentIDs {
		r.disabled[documentID] = true
	}
	return nil
}

type failingTaskStore struct {
	repository.Store
}

func (s *failingTaskStore) CreateTask(ctx context.Context, task *model.Task) error {
	return errors.New("task store unavailable")
}

func TestIncrementalNeedsReviewRecoversAfterVerificationPasses(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:recover"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("recover")); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ledger: rows=%d err=%v", len(rows), err)
	}
	rows[0].State = model.IncrementalStateNeedsReview
	rows[0].FailureReason = "sample chunk is unavailable for document " + rows[0].RAGFlowDocumentID
	if err := svc.Store.UpdateIncrementalLedger(ctx, &rows[0]); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ledger after recovery: rows=%d err=%v", len(rows), err)
	}
	if rows[0].State != model.IncrementalStateActive || rows[0].FailureReason != "" || rows[0].VerifiedAt == nil {
		t.Fatalf("transient needs_review should recover: %+v", rows[0])
	}
}

// TestIncrementalBatchAppliesMoveAsDeleteAndUpsert is doc/306 §5.2's default move
// semantics: delete(old)+upsert(new). Our ledger identity *is* the source key, so a
// source that cannot prove the stable identity behind both keys is unchanged gets the
// default — and the default has to be applied as two ledger transitions, not as one
// optimistic re-key of an existing row (which would leave the old key's engine document
// enabled and its knowledge retrievable under an identity nobody observes any more).
func TestIncrementalBatchAppliesMoveAsDeleteAndUpsert(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	oldKey, newKey := "connector:policy:old", "connector:policy:new"
	original, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", oldKey, []byte("same bytes"))
	if err != nil {
		t.Fatalf("seed old key: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}

	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "move", SourceKey: newKey, PreviousSourceKey: oldKey,
		Name: "policy.md", Content: []byte("same bytes"),
	}}, false)
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if result.Moved != 1 || result.Added != 0 || result.Changed != 0 || result.Removed != 0 || len(result.Failures) != 0 {
		t.Fatalf("move result = %+v, want exactly one move", result)
	}
	old, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, oldKey)
	if err != nil {
		t.Fatalf("read old key: %v", err)
	}
	if old == nil || old.State != model.IncrementalStateTombstone || old.RAGFlowDocumentID != original.ID {
		t.Fatalf("old key = %+v, want the original revision tombstoned", old)
	}
	destination, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, newKey)
	if err != nil {
		t.Fatalf("read new key: %v", err)
	}
	if destination == nil || destination.State != model.IncrementalStateParsing {
		t.Fatalf("new key = %+v, want a fresh revision", destination)
	}
	if destination.RAGFlowDocumentID == original.ID {
		t.Fatal("a move must not reuse the deleted key's engine document: the old one is disabled")
	}

	// A snapshot that lists the destination must not tombstone it, and must not try to
	// tombstone the source a second time. The destination's parse has to come back first,
	// otherwise the snapshot upsert is refused by the in-flight guard (40298) instead of
	// being the no-op this test is about.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("publish destination: %v", err)
	}
	result, err = svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "upsert", SourceKey: newKey, Name: "policy.md", Content: []byte("same bytes"),
	}}, true)
	if err != nil {
		t.Fatalf("snapshot after move: %v", err)
	}
	if len(result.Failures) != 0 {
		t.Fatalf("snapshot after move failed: %+v", result.Failures)
	}
	old, err = svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, oldKey)
	if err != nil || old == nil || old.State != model.IncrementalStateTombstone {
		t.Fatalf("old key after snapshot = %+v err=%v", old, err)
	}
}

// TestIncrementalBatchRefusesMoveWithoutBothKeys keeps the default semantics honest: a
// `move` that names one key is a payload bug, and applying it as an upsert would tell the
// caller a rename happened while the ledger still holds the old identity.
func TestIncrementalBatchRefusesMoveWithoutBothKeys(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	for _, event := range []IncrementalSourceEvent{
		{Operation: "move", SourceKey: "connector:policy:new", Name: "policy.md"},
		{Operation: "move", SourceKey: "connector:policy:same", PreviousSourceKey: "connector:policy:same", Name: "policy.md"},
	} {
		result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{event}, false)
		if err != nil {
			t.Fatalf("move %+v: %v", event, err)
		}
		if result.Moved != 0 || len(result.Failures) != 1 {
			t.Fatalf("move %+v result = %+v, want one refusal and no move", event, result)
		}
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a refused move wrote %d ledger rows: %+v", len(rows), rows)
	}
}

// TestIncrementalBatchRefusesACLUpdateWithoutAProjection records S5's boundary for the
// ACL stream. doc/306 §524 says an ACL change updates the permission projection and never
// creates a content revision; the projection is P1a's work, so in this release the
// operation is routed to a named refusal rather than to a written event.
//
// The alternative — recording the event now — would leave a row in the ACL stream that no
// component consumes: invisible to freshness, unclaimable until a Worker exists, and read
// by every later investigation as pending work. A refusal that says "not projectable in
// this release" is the honest state of the system; a stored event would not be.
func TestIncrementalBatchRefusesACLUpdateWithoutAProjection(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "acl_update", SourceKey: "connector:policy:1", ACL: []string{"group:legal", "user:alice"},
	}}, false)
	if err != nil {
		t.Fatalf("acl_update: %v", err)
	}
	if len(result.Failures) != 1 || result.Added+result.Changed+result.Moved+result.Removed != 0 {
		t.Fatalf("result = %+v, want one refusal and no ledger change", result)
	}
	if !strings.Contains(result.Failures[0].Error, "not projectable") {
		t.Fatalf("refusal = %q, want it to say the projection is not here yet", result.Failures[0].Error)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("an ACL observation created %d content revisions: %+v", len(rows), rows)
	}
	// A payload without principals is a different mistake and says so.
	result, err = svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "acl_update", SourceKey: "connector:policy:1",
	}}, false)
	if err != nil {
		t.Fatalf("acl_update without principals: %v", err)
	}
	if len(result.Failures) != 1 || !strings.Contains(result.Failures[0].Error, "acl principals") {
		t.Fatalf("refusal for a missing payload = %+v", result.Failures)
	}
}

// TestIncrementalBatchDoesNotReuploadOnRollback is doc/306 §0.5 applied to the HTTP entry
// point: B was handed over and failed, the source went back to A, and A is still the
// active revision — so the batch reports `unchanged` and creates no third revision.
//
// Without this the same observation that the connector scan now recognizes as "nothing to
// do" would still mint a revision here, which is how the two entry points would drift.
func TestIncrementalBatchDoesNotReuploadOnRollback(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("alpha")); err != nil {
		t.Fatalf("upload A: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("beta")); err != nil {
		t.Fatalf("upload B: %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ledger after B: rows=%d err=%v", len(rows), err)
	}
	newest, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil {
		t.Fatalf("newest: %v", err)
	}
	newest.State = model.IncrementalStateFailed
	newest.FailureReason = "injected parse failure"
	if err := svc.Store.UpdateIncrementalLedger(ctx, newest); err != nil {
		t.Fatalf("fail B: %v", err)
	}

	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{{
		Operation: "upsert", SourceKey: sourceKey, Name: "policy.md", Content: []byte("alpha"),
	}}, false)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if result.Unchanged != 1 || result.Changed != 0 || result.Added != 0 || len(result.Failures) != 0 {
		t.Fatalf("rollback result = %+v, want one unchanged observation", result)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rollback created a revision: rows=%d err=%v %+v", len(rows), err, rows)
	}
}

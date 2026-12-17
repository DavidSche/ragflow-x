package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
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

	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: true})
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
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: false})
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
	result, err = svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: true})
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
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil, IncrementalBatchOptions{Snapshot: true}); err != nil {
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

func TestFailedDisableIsRetriedUntilTheOldRevisionIsOffline(t *testing.T) {
	svc, ctx, tenant, _ := createIncrementalFixture(t)
	baseMock := ragflow.NewMock()
	svc.RAGFlow = baseMock
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Retried Replace Docs")
	if err != nil {
		t.Fatal(err)
	}
	recorder := &documentStatusRecorder{
		Client: baseMock, disabled: map[string]bool{}, failDisable: map[string]bool{},
	}
	svc.RAGFlow = recorder
	sourceKey := "connector:policy:retried"
	active, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("publish the first revision: %v", err)
	}

	// The engine refuses to take the first document offline. The second revision is
	// still publishable — the disable is a debt of the commit, not part of it — so the
	// scan must report the debt and must not pretend it was paid.
	recorder.failDisable[active.ID] = true
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("new")); err != nil {
		t.Fatal(err)
	}
	err = svc.SyncTaskProgress(ctx, tenant.ID)
	if err == nil {
		t.Fatal("a refused disable must be reported, not swallowed")
	}
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || apiErr.Code != 50206 {
		t.Fatalf("expected 502/50206 for the refused disable, got %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected two ledger revisions: %+v", rows)
	}
	for _, row := range rows {
		switch row.RAGFlowDocumentID {
		case active.ID:
			if row.State == model.IncrementalStateReplaced {
				t.Fatalf("a revision the engine still serves must not be marked replaced: %+v", row)
			}
		default:
			if row.State != model.IncrementalStateActive {
				t.Fatalf("the new revision must be published regardless of the debt: %+v", row)
			}
		}
	}
	if recorder.disabled[active.ID] {
		t.Fatal("the recorder must not have recorded a disable that failed")
	}

	// The retry is the whole point: the next scan of the same dataset pays the debt. That
	// debt is engine-side, so the superseded row still reads `active` and no unsettled
	// signal points at the dataset — the full sweep is what revisits it (doc/409 T25 §7).
	delete(recorder.failDisable, active.ID)
	forceFullConverge(svc)
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("retry the disable: %v", err)
	}
	if !recorder.disabled[active.ID] {
		t.Fatal("the retried scan must take the superseded document offline")
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.RAGFlowDocumentID == active.ID && row.State != model.IncrementalStateReplaced {
			t.Fatalf("the superseded revision must settle once the engine agrees: %+v", row)
		}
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
	// disabled is the last status the service asked for, per engine document. Both
	// directions write here: a restore test needs to see the enable, not just the
	// disable, and one map keeps the two from disagreeing.
	disabled map[string]bool
	// calls lists the status requests in order ("disable:<id>" / "enable:<id>"), which
	// is how a test pins that a restore happened *after* the retirement.
	calls []string
	// chunks overrides the sample read. The default sample carries no text, and the
	// structural gate refuses a parse that produced nothing (doc/306 §8.4), so a test
	// about the publish path has to supply real content.
	chunks []ragflow.Chunk
	// failDisable makes the engine refuse to take a document offline. The settle of a
	// superseded revision is a post-commit debt (doc/364 §3), so the interesting case
	// is the engine saying no: the row must not claim `replaced` and the next scan
	// must ask again.
	failDisable map[string]bool
	// failEnable makes the engine refuse to turn a document on. Staging now creates
	// documents disabled (doc/306 §8.2), so the enable is on the critical path of every
	// publish and "the engine said no" has to keep the revision staged rather than
	// publish a row retrieval cannot serve.
	failEnable map[string]bool
	// offline is what the engine would answer with right now, per document: a
	// document created disabled is offline until something enables it. It exists
	// because `disabled` alone cannot say that — that map only records the status
	// calls a test made, and a staged revision was never "disabled" by a call, it
	// was born that way (doc/306 §8.2).
	offline map[string]bool
	// createdStatuses keeps the creation-time status of every upload in order, so a
	// test can pin that the staging path asked for a disabled document at creation
	// rather than asking afterwards.
	createdStatuses []string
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
		if r.offline[docs[index].ID] {
			docs[index].Enabled = "0"
		}
		docs[index].ChunkCount = 1
		docs[index].TokenCount = 1
	}
	return docs, nil
}

// CreateDocument records the requested creation status and, like the engine, hands
// back a document that is not being served when it was created disabled.
func (r *documentStatusRecorder) CreateDocument(ctx context.Context, datasetID string, doc *ragflow.DocumentUpload) (*ragflow.Document, error) {
	created, err := r.Client.CreateDocument(ctx, datasetID, doc)
	if err != nil {
		return nil, err
	}
	r.createdStatuses = append(r.createdStatuses, doc.Status)
	if doc.Status == ragflow.DocumentStatusDisabled {
		if r.offline == nil {
			r.offline = map[string]bool{}
		}
		r.offline[created.ID] = true
		created.Enabled = "0"
	}
	return created, nil
}

func (r *documentStatusRecorder) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]ragflow.Chunk, int64, error) {
	if r.chunks != nil {
		if page != 1 {
			return nil, int64(len(r.chunks)), nil
		}
		return r.chunks, int64(len(r.chunks)), nil
	}
	if page != 1 || pageSize != 1 {
		return nil, 0, nil
	}
	return []ragflow.Chunk{{ID: "sample", DocumentID: documentID, Available: true}}, 1, nil
}

func (r *documentStatusRecorder) SetDocumentsStatus(ctx context.Context, datasetID string, documentIDs []string, enabled bool) error {
	for _, documentID := range documentIDs {
		if !enabled && r.failDisable[documentID] {
			return errors.New("engine refused to disable the document")
		}
		if enabled && r.failEnable[documentID] {
			return errors.New("engine refused to enable the document")
		}
		r.disabled[documentID] = !enabled
		if r.offline == nil {
			r.offline = map[string]bool{}
		}
		r.offline[documentID] = !enabled
		if enabled {
			r.calls = append(r.calls, "enable:"+documentID)
			continue
		}
		r.calls = append(r.calls, "disable:"+documentID)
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
	}}, IncrementalBatchOptions{Snapshot: false})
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
	}}, IncrementalBatchOptions{Snapshot: true})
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
		result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", []IncrementalSourceEvent{event}, IncrementalBatchOptions{Snapshot: false})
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
	}}, IncrementalBatchOptions{Snapshot: false})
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

// TestScannerRegistersTheSourceIdentityItObserves is B1 (doc/358 §187): the sync is
// the process that sees sources, so it is the one that has to answer "which logical
// document is this". Before the change `rgx_source_identity_map` was empty for every
// sync-managed source, and the status page had nothing to resolve a key with.
//
// Since ingestion registers a revision per ingest (doc/419 row 26) the row arrives one
// step earlier — with the write that creates the document and its revision, and it says
// so (`manual` for a person's upload, `connector` for the connector's own). The scan's
// `legacy` origin is now only what its name says: a mapping backfilled for a source the
// ledger already tracked before any producer wrote one.
func TestScannerRegistersTheSourceIdentityItObserves(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:identity"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("identity"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}

	rows, total, err := svc.Store.ListSourceIdentityMaps(ctx, tenant.ID, dataset.ID, repository.SourceIdentityFilter{}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("one source is one identity: total=%d rows=%+v", total, rows)
	}
	identity := rows[0]
	if identity.SourceKey != sourceKey || identity.SourceKeyHash != SourceKeyHash(sourceKey) {
		t.Fatalf("identity must be keyed by the hash of the source key: %+v", identity)
	}
	if identity.MappingOrigin != model.SourceIdentityOriginManual {
		t.Fatalf("a person's upload registers the mapping as manual: %+v", identity)
	}
	if identity.Confidence != model.SourceIdentityConfidenceExact || identity.Status != model.SourceIdentityActive {
		t.Fatalf("the document was created for the key, so the mapping is exact and active: %+v", identity)
	}
	if identity.LogicalDocumentID == "" || identity.Reason == "" {
		t.Fatalf("an identity row must name its document and its reason: %+v", identity)
	}

	// A second scan is a second observation of the same source, not a second
	// document: the unique key is the arbiter and the row must not move.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	again, total, err := svc.Store.ListSourceIdentityMaps(ctx, tenant.ID, dataset.ID, repository.SourceIdentityFilter{}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || again[0].ID != identity.ID || again[0].LogicalDocumentID != identity.LogicalDocumentID {
		t.Fatalf("a rescan must be idempotent and must never re-point the identity: %+v", again)
	}

	// The reader that makes this a landed change: the status page resolves the ledger
	// through the identity and stops reporting the mapping as unavailable.
	status, err := svc.GetDocumentStatus(ctx, tenant.ID, identity.LogicalDocumentID)
	if err != nil {
		t.Fatalf("status of the registered document: %v", err)
	}
	if status.LedgerState != model.IncrementalStateActive {
		t.Fatalf("the identity must let the page find the ledger: %+v", status)
	}
	if status.Publication.ObservedFingerprint == "" {
		t.Fatalf("the observed fingerprint must come from the resolved ledger: %+v", status.Publication)
	}
	for _, stage := range status.Unavailable {
		if strings.HasPrefix(stage, "binding_to_document_identity") {
			t.Fatalf("a mapped document must not report its identity as unavailable: %+v", status.Unavailable)
		}
	}
	// The revision the upload registered is reachable through the same identity: the page
	// does not need the engine id to find it, which is the point of the mapping.
	if status.Publication.ActiveRevision == nil {
		t.Fatalf("the ingested revision must be visible through the identity: %+v", status.Publication)
	}
	if status.Publication.ActiveRAGFlowDocument != document.ID {
		t.Fatalf("the active revision must be the engine document this upload created: got %q want %q",
			status.Publication.ActiveRAGFlowDocument, document.ID)
	}
	if status.Publication.NewestRevisionStatus != model.DocumentVersionActive {
		t.Fatalf("the scan settled the source, so the revision it registered is online: %+v", status.Publication)
	}

	// The mapping is registered *once*. A rescan that creates a logical document and
	// then loses the race on the unique key would leave one orphan document per scan —
	// invisible in the identity listing, and wrong in every count that reads documents.
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	logicals, total, err := svc.ListLogicalDocuments(ctx, tenant.ID, admin.ID, repository.DocumentVersionFilter{DatasetID: dataset.ID}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(logicals) != 1 || logicals[0].ID != identity.LogicalDocumentID {
		t.Fatalf("a rescan must not create a second logical document: total=%d rows=%+v", total, logicals)
	}
}

// TestMissingListingEntryDoesNotSettleTheRevision pins the second rule of the settle
// (doc/364 §3): a document the engine no longer lists is not evidence that it was
// taken offline. A short listing must never move a ledger row, so the row keeps the
// state the rest of the scan gave it (`failed`: the engine document is gone) instead of
// claiming `replaced`.
func TestMissingListingEntryDoesNotSettleTheRevision(t *testing.T) {
	svc, ctx, tenant, _ := createIncrementalFixture(t)
	baseMock := ragflow.NewMock()
	svc.RAGFlow = baseMock
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Missing Listing Docs")
	if err != nil {
		t.Fatal(err)
	}
	sourceKey := "connector:policy:vanished"
	old, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := baseMock.DeleteDocuments(ctx, dataset.RAGFlowDatasetID, []string{old.ID}); err != nil {
		t.Fatalf("remove the superseded engine document: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("scan with a vanished superseded document: %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.RAGFlowDocumentID != old.ID {
			continue
		}
		if row.State == model.IncrementalStateReplaced {
			t.Fatalf("a missing listing entry must not be read as a successful disable: %+v", row)
		}
		if row.State != model.IncrementalStateFailed {
			t.Fatalf("the vanished document is a failed observation, not a retired revision: %+v", row)
		}
	}
}

// TestOneFailingSettleDoesNotStopTheRestOfTheScan covers the reporting half of the
// sweep (doc/364 §3). The rows are seeded directly so the revisions are controlled:
// ascending `revision` order is what the repository guarantees, so source B's failure
// (revision 2) sits strictly before source A's settle (revision 3).
//
// Before the change a failed settle returned on the spot, which also meant the rest of
// the ledger was never projected — one source's engine failure cost every later source
// its scan. The failure must still be reported; it must not be a stopping condition.
func TestOneFailingSettleDoesNotStopTheRestOfTheScan(t *testing.T) {
	svc, ctx, tenant, _ := createIncrementalFixture(t)
	baseMock := ragflow.NewMock()
	svc.RAGFlow = baseMock
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Settle Isolation Docs")
	if err != nil {
		t.Fatal(err)
	}
	recorder := &documentStatusRecorder{
		Client: baseMock, disabled: map[string]bool{}, failDisable: map[string]bool{},
	}
	svc.RAGFlow = recorder

	engineDoc := func(name string) string {
		t.Helper()
		document, err := baseMock.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: name})
		if err != nil {
			t.Fatalf("create engine document %s: %v", name, err)
		}
		if err := baseMock.SetDocumentExecutionState(ctx, dataset.RAGFlowDatasetID, document.ID, "3", 1, time.Now().UTC().Unix()); err != nil {
			t.Fatalf("mark %s parsed: %v", name, err)
		}
		return document.ID
	}
	now := time.Now().UTC()
	seed := func(sourceKey, engineID string, revision int64) *model.IncrementalLedger {
		t.Helper()
		ledger := &model.IncrementalLedger{
			ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: sourceKey,
			Revision: revision, Name: sourceKey + ".md", ContentSHA256: fmt.Sprintf("%064d", revision),
			ParserPolicyHash: "policy", EmbeddingRef: "canonical-embedding",
			RAGFlowDocumentID: engineID, State: model.IncrementalStateActive,
			VerifiedAt: &now, LastSeenAt: &now, CreatedAt: now, UpdatedAt: now,
		}
		if err := svc.Store.CreateIncrementalLedger(ctx, ledger); err != nil {
			t.Fatalf("seed ledger %s#%d: %v", sourceKey, revision, err)
		}
		return ledger
	}
	b1 := seed("connector:policy:b-fails", engineDoc("b-v1"), 1)
	seed("connector:policy:b-fails", engineDoc("b-v2"), 2)
	a1 := seed("connector:policy:a-survives", engineDoc("a-v1"), 1)
	a2 := seed("connector:policy:a-survives", engineDoc("a-v2"), 2)
	seed("connector:policy:a-survives", engineDoc("a-v3"), 3)
	recorder.failDisable[b1.RAGFlowDocumentID] = true

	err = svc.SyncTaskProgress(ctx, tenant.ID)
	if err == nil {
		t.Fatal("the refused disable must be reported")
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]string{}
	for _, row := range rows {
		state[row.RAGFlowDocumentID] = row.State
	}
	if state[b1.RAGFlowDocumentID] == model.IncrementalStateReplaced {
		t.Fatalf("a revision the engine still serves must not be marked replaced: %s", state[b1.RAGFlowDocumentID])
	}
	for _, settled := range []*model.IncrementalLedger{a1, a2} {
		if state[settled.RAGFlowDocumentID] != model.IncrementalStateReplaced {
			t.Fatalf("a later source must still be settled after an earlier failure: %+v", state)
		}
	}
}

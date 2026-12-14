package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// stagedStatusFixture is the smallest loop that can observe a creation-time status:
// a dataset whose engine answers honestly (a document created disabled is not
// served until something enables it), one upload, and the ledger row that upload
// wrote. The recorder is the same one the settle and restore tests use, so "the
// engine was asked to enable X" is a fact this file inherits rather than re-invents.
func stagedStatusFixture(t *testing.T) (*Service, context.Context, *documentStatusRecorder, string, string) {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	recorder := &documentStatusRecorder{
		Client:      svc.RAGFlow,
		disabled:    map[string]bool{},
		failDisable: map[string]bool{},
		failEnable:  map[string]bool{},
	}
	svc.RAGFlow = recorder
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("the retention window is thirty days")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	return svc, ctx, recorder, tenant.ID, dataset.ID
}

// TestStagedRevisionsAreCreatedDisabledAndEnabledOnlyWhenTheScanPublishesThem is the
// assertion doc/306 §8.2 was missing: "create then disable" and "create disabled"
// produce the same engine row, the same ledger row and the same eventual state, and
// they differ only in a window nobody can inspect after the fact. The only way to
// tell them apart is to look at what the *request* said, which this test does, and
// then to look at what the scan did with it, which is the second half.
func TestStagedRevisionsAreCreatedDisabledAndEnabledOnlyWhenTheScanPublishesThem(t *testing.T) {
	svc, ctx, recorder, tenantID, datasetID := stagedStatusFixture(t)

	if len(recorder.createdStatuses) != 1 || recorder.createdStatuses[0] != ragflow.DocumentStatusDisabled {
		t.Fatalf("the upload must ask for a disabled document, got %v", recorder.createdStatuses)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if len(rows) != 1 || rows[0].State != model.IncrementalStateParsing {
		t.Fatalf("an uploaded revision is staged, not published: %+v", rows)
	}
	if rows[0].RAGFlowDocumentID == "" {
		t.Fatal("ledger row carries no engine document id")
	}
	for _, call := range recorder.calls {
		if strings.HasPrefix(call, "enable:") {
			t.Fatalf("an upload must not enable its own document: %v", recorder.calls)
		}
	}

	if err := svc.SyncTaskProgress(ctx, tenantID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger after scan: %v", err)
	}
	if len(rows) != 1 || rows[0].State != model.IncrementalStateActive {
		t.Fatalf("a verified revision must be published by the scan: %+v", rows)
	}
	enables := 0
	for _, call := range recorder.calls {
		if call == "enable:"+rows[0].RAGFlowDocumentID {
			enables++
		}
	}
	if enables != 1 {
		t.Fatalf("the publish must enable the document exactly once, got %d in %v", enables, recorder.calls)
	}
}

// TestAFailedEnableKeepsTheRevisionStagedInsteadOfPublishingIt pins the ordering
// doc/306 §8.5 step 3 asks for: the enable comes *before* the ledger claims the
// revision is active. If the engine refuses, the row must stay `parsing` and the
// failure must be visible — the alternative is an `active` row whose chunks the
// engine will not serve, i.e. a queue that says published and a search that returns
// nothing. The retry half is part of the same claim: the next scan asks again.
func TestAFailedEnableKeepsTheRevisionStagedInsteadOfPublishingIt(t *testing.T) {
	svc, ctx, recorder, tenantID, datasetID := stagedStatusFixture(t)
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	documentID := rows[0].RAGFlowDocumentID
	recorder.failEnable[documentID] = true

	err = svc.SyncTaskProgress(ctx, tenantID)
	if err == nil {
		t.Fatal("a refused enable must be reported, not swallowed")
	}
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 50331 {
		t.Fatalf("expected 502/50331, got %v", err)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger after refusal: %v", err)
	}
	if rows[0].State != model.IncrementalStateParsing {
		t.Fatalf("a refused enable must not publish the row, got %q", rows[0].State)
	}
	if !strings.Contains(rows[0].FailureReason, "staged document") {
		t.Fatalf("the refusal must be legible on the row, got %q", rows[0].FailureReason)
	}

	delete(recorder.failEnable, documentID)
	if err := svc.SyncTaskProgress(ctx, tenantID); err != nil {
		t.Fatalf("the retry must be able to publish: %v", err)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger after retry: %v", err)
	}
	if rows[0].State != model.IncrementalStateActive || rows[0].FailureReason != "" {
		t.Fatalf("the retried enable must publish and clear the reason: %+v", rows[0])
	}
}

// TestAnAlreadyPublishedRevisionIsNotReEnabledByTheScanner is the other half of the
// same distinction. A row that is already `active` and finds its engine document
// disabled is not a staging problem: someone turned that document off (quarantine,
// a parser review, an empty re-parse). Enabling it here would let a periodic scan
// undo a human decision, silently, and the only trace would be a document that came
// back online. So the state stays `needs_review` and no enable is sent.
func TestAnAlreadyPublishedRevisionIsNotReEnabledByTheScanner(t *testing.T) {
	svc, ctx, recorder, tenantID, datasetID := stagedStatusFixture(t)
	if err := svc.SyncTaskProgress(ctx, tenantID); err != nil {
		t.Fatalf("publish: %v", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if rows[0].State != model.IncrementalStateActive {
		t.Fatalf("fixture precondition: %+v", rows[0])
	}
	documentID := rows[0].RAGFlowDocumentID

	// Someone disables the live document behind the scanner's back.
	recorder.offline[documentID] = true
	enableCallsBefore := 0
	for _, call := range recorder.calls {
		if call == "enable:"+documentID {
			enableCallsBefore++
		}
	}

	// The document went offline out of band, so no ledger state or task says "walk me":
	// only the full sweep can notice (doc/409 T25 §7).
	forceFullConverge(svc)
	if err := svc.SyncTaskProgress(ctx, tenantID); err != nil {
		t.Fatalf("scan: %v", err)
	}
	rows, err = svc.Store.ListIncrementalLedger(ctx, tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger after quarantine: %v", err)
	}
	if rows[0].State != model.IncrementalStateNeedsReview {
		t.Fatalf("a disabled live document must go to review, got %q", rows[0].State)
	}
	if !strings.Contains(rows[0].FailureReason, "disabled") {
		t.Fatalf("the review must say what happened, got %q", rows[0].FailureReason)
	}
	enableCallsAfter := 0
	for _, call := range recorder.calls {
		if call == "enable:"+documentID {
			enableCallsAfter++
		}
	}
	if enableCallsAfter != enableCallsBefore {
		t.Fatalf("the scanner must not re-enable a quarantined document: %v", recorder.calls)
	}
}

// TestEnginePayloadNamesTheCreationStatusInBothForms exists because the loop test
// above only ever takes the in-memory branch: a connector snapshot arrives as
// []byte. The upload endpoint takes the other one, and it is the branch that
// carries real 100 MiB files — a `status` that only exists on the small path would
// be a fix that misses every document big enough to matter.
func TestEnginePayloadNamesTheCreationStatusInBothForms(t *testing.T) {
	directory := t.TempDir()
	path := directory + "/policy.md"
	if err := os.WriteFile(path, []byte("thirty days"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	inMemory, closeInMemory, err := documentUpload{content: []byte("thirty days")}.enginePayload("policy.md")
	if err != nil {
		t.Fatalf("in-memory payload: %v", err)
	}
	closeInMemory()
	if inMemory.Status != ragflow.DocumentStatusDisabled {
		t.Fatalf("in-memory payload status = %q, want %q", inMemory.Status, ragflow.DocumentStatusDisabled)
	}

	streamed, closeStreamed, err := documentUpload{path: path, size: int64(len("thirty days"))}.enginePayload("policy.md")
	if err != nil {
		t.Fatalf("streamed payload: %v", err)
	}
	defer closeStreamed()
	if streamed.Status != ragflow.DocumentStatusDisabled {
		t.Fatalf("streamed payload status = %q, want %q", streamed.Status, ragflow.DocumentStatusDisabled)
	}
	if streamed.Reader == nil || streamed.Size != int64(len("thirty days")) {
		t.Fatalf("streamed payload lost its bytes: %+v", streamed)
	}
}

package service

// ScenarioID: SC-306-P1C
//
// doc/306 §8.3/§8.4: the diff is stored with the revision and is the evidence the
// approval acts on. The tests below pin the four ways this wiring could look right
// while being wrong:
//
//  1. the request records the intent but forgets the diff (the approver then sees an
//     empty panel and reads it as "nothing changed");
//  2. an unreadable engine fails the *request* (losing the record that someone asked);
//  3. an unreadable engine still lets the approval through (acting blind);
//  4. the first revision is reported as "0 added" instead of "nothing to compare".

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

type failingChunksClient struct {
	ragflow.Client
}

func (c failingChunksClient) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]ragflow.Chunk, int64, error) {
	return nil, 0, errors.New("simulated chunk listing failure")
}

// partialChunksClient claims more chunks than it returns: the shape of a provider
// that filtered after paginating, which is exactly the bug the completeness check
// exists for.
type partialChunksClient struct {
	ragflow.Client
}

func (c partialChunksClient) ListDocumentChunks(ctx context.Context, datasetID, documentID string, page, pageSize int) ([]ragflow.Chunk, int64, error) {
	if page > 1 {
		return nil, 5, nil
	}
	return []ragflow.Chunk{
		{ID: "chunk-1", DocumentID: documentID, Content: "first"},
		{ID: "chunk-2", DocumentID: documentID, Content: "second"},
	}, 5, nil
}

func seedDiffChunks(t *testing.T, svc *Service, datasetID, documentID string, contents ...string) {
	t.Helper()
	mock, ok := svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture does not use the in-memory RAGFlow mock")
	}
	for index, content := range contents {
		mock.SeedDocumentChunk(datasetID, documentID, documentID+"-chunk-"+string(rune('a'+index)), content, true)
	}
}

func blockNewVersionForReview(t *testing.T, fixture *versionPublishReconcilerFixture) *PublishOutcome {
	t.Helper()
	fixture.new.ProcessingStage = model.DocumentStageNeedsReview
	if err := fixture.svc.Store.UpdateDocumentVersion(fixture.ctx, fixture.new); err != nil {
		t.Fatalf("stage new version for review: %v", err)
	}
	outcome, err := fixture.svc.RequestDocumentVersionPublish(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, SupersedeDocumentVersionInput{
		VersionID: fixture.new.ID, Reason: "publish the refreshed revision",
	})
	if err != nil {
		t.Fatalf("request publish: %v", err)
	}
	if outcome.Intent == nil || outcome.Intent.State != model.VersionPublishBlocked {
		t.Fatalf("expected a blocked intent, got %+v", outcome.Intent)
	}
	if outcome.Intent.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %q, want needs_review", outcome.Intent.BlockedReason)
	}
	return outcome
}

func storedDiff(t *testing.T, svc *Service, tenantID, versionID string) *model.DocumentDiffSummary {
	t.Helper()
	version, err := svc.Store.GetDocumentVersion(context.Background(), tenantID, versionID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if version == nil {
		t.Fatalf("version %s disappeared", versionID)
		return nil // t.Fatalf marks the test failed but does not stop the goroutine
	}
	summary, err := model.ParseDocumentDiffSummary(version.DiffSummaryJSON)
	if err != nil {
		t.Fatalf("stored diff is not readable: %v", err)
	}
	return summary
}

func TestPublishRequestStoresTheDiffBeforeRecordingTheIntent(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Stored With Intent")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc,
		"The retention period is thirty days.", "Access requires owner approval.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"The retention period is ninety days.", "Access requires owner approval.",
		"Audit logs are reviewed every quarter.")
	blockNewVersionForReview(t, fixture)

	summary := storedDiff(t, fixture.svc, fixture.tenant.ID, fixture.new.ID)
	if summary == nil {
		t.Fatal("the blocked intent carries no diff: the approver would see an empty panel")
		return
	}
	if summary.Status != model.DocumentDiffComputed {
		t.Fatalf("diff status = %q (%s), want computed", summary.Status, summary.Reason)
	}
	if summary.NewVersionID != fixture.new.ID || summary.PreviousVersionID != fixture.previous.ID {
		t.Fatalf("diff names the wrong revisions: %+v", summary)
	}
	chunks := summary.Chunks
	if chunks.Previous != 2 || chunks.Current != 3 {
		t.Fatalf("diff denominators = %d/%d, want 2/3", chunks.Previous, chunks.Current)
	}
	if chunks.Unchanged != 1 || chunks.Modified != 1 || chunks.Added != 1 || chunks.Removed != 0 {
		t.Fatalf("chunk classification = %+v, want 1 unchanged, 1 modified, 1 added", chunks)
	}

	// The queue read must expose the same summary; a panel that shows counts the
	// service never validated would be a second source of truth.
	queue, err := fixture.svc.ListPublishQueue(fixture.ctx, fixture.tenant.ID, fixture.dataset.ID, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("list queue: %v", err)
	}
	found := false
	for _, item := range queue.Items {
		if item.ID != fixture.new.ID {
			continue
		}
		found = true
		if item.Diff == nil || item.Diff.Status != model.DocumentDiffComputed {
			t.Fatalf("queue item has no usable diff: %+v", item.Diff)
		}
		if item.Diff.Chunks.Added != 1 {
			t.Fatalf("queue diff disagrees with the stored summary: %+v", item.Diff)
		}
	}
	if !found {
		t.Fatalf("the blocked revision is missing from the queue: %+v", queue.Items)
	}
}

func TestAnUnreadableEngineIsRecordedInTheDiffInsteadOfFailingTheRequest(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Provider Failure")
	fixture.svc.RAGFlow = failingChunksClient{Client: fixture.svc.RAGFlow}
	// The revision is still mid-pipeline, so the refusal is the stage's. The point
	// measured here is that the *request* survives an unreadable engine and records
	// what happened, instead of returning 500 and losing the record that someone
	// asked.
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageParsing)
	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.BlockedReason != model.PublishBlockedStageNotReady {
		t.Fatalf("blocked reason = %+v, want stage_not_ready", outcome.Intent)
	}

	summary := storedDiff(t, fixture.svc, fixture.tenant.ID, fixture.new.ID)
	if summary == nil {
		t.Fatal("a provider failure left no diff record: the panel cannot tell that anything went wrong")
		return
	}
	if summary.Status != model.DocumentDiffUnavailable {
		t.Fatalf("diff status = %q, want unavailable", summary.Status)
	}
	if !strings.Contains(summary.Reason, "simulated chunk listing failure") {
		t.Fatalf("the reason must name the failure, got %q", summary.Reason)
	}
	if summary.Chunks.Added != 0 || summary.Chunks.Removed != 0 || summary.Chunks.Unchanged != 0 {
		t.Fatalf("an unavailable diff must carry no counts at all: %+v", summary.Chunks)
	}
}

func TestApprovalRefusesWhenTheDiffCannotBeShown(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Blocks Approval")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.", "New: audit review.")
	outcome := blockNewVersionForReview(t, fixture)
	if preview := storedDiff(t, fixture.svc, fixture.tenant.ID, fixture.new.ID); preview == nil || preview.Status != model.DocumentDiffComputed {
		t.Fatalf("preview diff = %+v, want computed", preview)
	}
	// The engine stops being readable between the request and the decision — the
	// realistic order, and the one that matters: the stored preview still shows
	// counts, so an approval that trusted it would be approving evidence about
	// content nobody can read any more.
	fixture.svc.RAGFlow = failingChunksClient{Client: fixture.svc.RAGFlow}

	_, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "looks good",
	})
	if err == nil {
		t.Fatal("the approval went through without a diff: a human approved content nobody compared")
	}
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed error, got %T: %v", err, err)
	}
	if apiErr.Code != httperr.CodePublishIntentNotOpen {
		t.Fatalf("error code = %d, want %d", apiErr.Code, httperr.CodePublishIntentNotOpen)
	}
	if !strings.Contains(apiErr.Message, "diff") {
		t.Fatalf("the refusal must name the missing diff, got %q", apiErr.Message)
	}
	version, loadErr := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if loadErr != nil {
		t.Fatalf("reload version: %v", loadErr)
	}
	if version.Status != model.DocumentVersionDraft {
		t.Fatalf("a refused approval still moved the revision to %q", version.Status)
	}
	intent, loadErr := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, outcome.Intent.ID)
	if loadErr != nil {
		t.Fatalf("reload intent: %v", loadErr)
	}
	if intent.State != model.VersionPublishBlocked {
		t.Fatalf("a refused approval closed the intent (%q): the operator lost the row", intent.State)
	}
}

func TestApprovalPublishesWithADiffThatCoversTheRevision(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Releases Approval")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc,
		"Retention is thirty days.", "Access requires owner approval.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"Retention is thirty days for customer records.", "Access requires owner approval.")
	outcome := blockNewVersionForReview(t, fixture)

	decision, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "approved by the data owner",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decision.Published == nil {
		t.Fatal("the approval released the intent but published nothing")
	}
	if decision.Diff == nil || decision.Diff.Status != model.DocumentDiffComputed {
		t.Fatalf("the decision did not echo the diff it acted on: %+v", decision.Diff)
	}
	version, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("reload published version: %v", err)
	}
	if version.Status != model.DocumentVersionActive {
		t.Fatalf("published version status = %q, want active", version.Status)
	}
	summary := storedDiff(t, fixture.svc, fixture.tenant.ID, version.ID)
	if summary == nil || summary.Status != model.DocumentDiffComputed || summary.NewVersionID != version.ID {
		t.Fatalf("the active revision lost its diff: %+v", summary)
	}
}

func TestApprovalRecomputesTheDiffInsteadOfTrustingThePreview(t *testing.T) {
	// A RAGFlow document can be re-parsed under the same version id. The preview
	// stored by the request then describes content that no longer exists, and an
	// approval granted on it would be approving the wrong change set.
	fixture := createVersionPublishReconcilerFixture(t, "Diff Recompute At Decision")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.", "Audit review every quarter.")
	outcome := blockNewVersionForReview(t, fixture)
	preview := storedDiff(t, fixture.svc, fixture.tenant.ID, fixture.new.ID)
	if preview == nil || preview.Status != model.DocumentDiffComputed || preview.Chunks.Unchanged != 1 || preview.Chunks.Added != 1 {
		t.Fatalf("preview diff = %+v, want 1 unchanged + 1 added", preview)
	}

	mock, ok := fixture.svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture does not use the in-memory RAGFlow mock")
	}
	// Re-parse: the shared chunk disappears, an unrelated paragraph appears.
	if err := mock.DeleteChunks(fixture.ctx, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, []string{fixture.newDoc + "-chunk-a", fixture.newDoc + "-chunk-b"}); err != nil {
		t.Fatalf("delete re-parsed chunks: %v", err)
	}
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Handling of access requests is reviewed annually.")

	decision, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "approved by the data owner",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decision.Diff == nil {
		t.Fatal("the decision echoed no diff")
	}
	if decision.Diff.Chunks.Unchanged != 0 || decision.Diff.Chunks.Added != 1 || decision.Diff.Chunks.Removed != 1 {
		t.Fatalf("the approval acted on the stale preview: %+v", decision.Diff.Chunks)
	}
}

func TestTheFirstRevisionSaysThereWasNothingToCompare(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff First Revision")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Only chunk.")
	summary := fixture.svc.buildDocumentDiffSummary(fixture.ctx, fixture.dataset.RAGFlowDatasetID, nil, fixture.new, time.Now().UTC())
	if summary.Status != model.DocumentDiffNoPrevious {
		t.Fatalf("status = %q, want no_previous", summary.Status)
	}
	if summary.Chunks.Added != 0 || summary.Chunks.Removed != 0 {
		// "0 added" would claim a comparison happened and found the documents
		// identical, which is false: there was no comparison.
		t.Fatalf("a first revision must not report chunk deltas: %+v", summary.Chunks)
	}
	if summary.Chunks.Current != 1 {
		t.Fatalf("the current chunk count is still worth reporting: %+v", summary.Chunks)
	}
}

func TestDocumentDiffReadsEveryPageOfChunks(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Paging")
	contents := make([]string, 0, 150)
	for index := 0; index < 150; index++ {
		contents = append(contents, "paragraph "+strings.Repeat("x", 1)+string(rune('a'+index%26))+" number "+string(rune('0'+index%10)))
	}
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, contents...)
	snapshot, err := fixture.svc.documentChunkSnapshots(fixture.ctx, fixture.dataset.RAGFlowDatasetID, fixture.newDoc)
	if err != nil {
		t.Fatalf("read chunks: %v", err)
	}
	if len(snapshot) != 150 {
		t.Fatalf("read %d of 150 chunks: a single page would make the rest look deleted", len(snapshot))
	}
}

func TestDocumentDiffRefusesAShortListing(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Diff Short Listing")
	fixture.svc.RAGFlow = partialChunksClient{Client: fixture.svc.RAGFlow}
	_, err := fixture.svc.documentChunkSnapshots(fixture.ctx, fixture.dataset.RAGFlowDatasetID, fixture.newDoc)
	if err == nil {
		t.Fatal("a listing shorter than the provider's total was accepted: the unread chunks would be counted as deleted")
	}
	if !errors.Is(err, errDocumentDiffIncomplete) {
		t.Fatalf("error = %v, want errDocumentDiffIncomplete", err)
	}
}

func TestStoredDiffForAnotherRevisionIsDroppedFromTheQueue(t *testing.T) {
	// A stale summary is the shape a retried request leaves behind: the row was
	// refused against content that has since been replaced. Showing it beside the
	// approve button is worse than showing nothing.
	stale := model.DocumentDiffSummary{Status: model.DocumentDiffComputed, NewVersionID: "some-other-version"}
	encoded, err := json.Marshal(stale)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	version := &model.DocumentVersion{ID: "this-version", DiffSummaryJSON: string(encoded)}
	if diff := storedPublishQueueDiff(version); diff != nil {
		t.Fatalf("a diff about another revision reached the queue: %+v", diff)
	}
	if diff := storedPublishQueueDiff(&model.DocumentVersion{ID: "this-version", DiffSummaryJSON: "{not json"}); diff != nil {
		t.Fatalf("a corrupt column reached the queue: %+v", diff)
	}
}

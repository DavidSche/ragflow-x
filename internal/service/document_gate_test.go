package service

// ScenarioID: SC-306-P1C
//
// doc/306 §8.4 through the publish path: the structural gate is *evidence*, not a
// badge. The tests below pin what a green report would have hidden:
//
//  1. a revision whose parse produced nothing is refused under its own reason, not
//     as `stage_failed` (the stage column never learns about an empty parse);
//  2. the refusal is not overridable — an approver cannot fix a parser;
//  3. an anomaly *is* overridable, because §8.4 asks a human to confirm, and first
//     revision / missing diff must not manufacture a warning either;
//  4. the approval re-derives the report, so a re-parse between request and approval
//     cannot be approved on a stale preview.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

func requestPublish(t *testing.T, fixture *versionPublishReconcilerFixture) *PublishOutcome {
	t.Helper()
	outcome, err := fixture.svc.RequestDocumentVersionPublish(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, SupersedeDocumentVersionInput{
		VersionID: fixture.new.ID, Reason: "publish the refreshed revision",
	})
	if err != nil {
		t.Fatalf("request publish: %v", err)
	}
	return outcome
}

func queueItemFor(t *testing.T, fixture *versionPublishReconcilerFixture, versionID string) PublishQueueItem {
	t.Helper()
	queue, err := fixture.svc.ListPublishQueue(fixture.ctx, fixture.tenant.ID, fixture.dataset.ID, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("list queue: %v", err)
	}
	for _, item := range queue.Items {
		if item.ID == versionID {
			return item
		}
	}
	t.Fatalf("revision %s is missing from the queue", versionID)
	return PublishQueueItem{}
}

func TestAParseThatProducedNoChunksBlocksThePublishRequest(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Empty Parse")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)
	// The new revision has no chunks at all: the parse finished and produced nothing.
	// Every other column says the revision is ready, which is exactly why the gate
	// has to read the chunks.

	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.State != model.VersionPublishBlocked {
		t.Fatalf("an empty parse published: %+v", outcome)
	}
	if outcome.Intent.BlockedReason != model.PublishBlockedParseIntegrity {
		t.Fatalf("blocked reason = %q, want %q (stage_failed would quote a column that still says ready)",
			outcome.Intent.BlockedReason, model.PublishBlockedParseIntegrity)
	}
	if !strings.Contains(outcome.Intent.BlockedDetail, model.DocumentGateParseIntegrity) {
		t.Fatalf("the detail must name the check, got %q", outcome.Intent.BlockedDetail)
	}
	if model.PublishBlockedReasonOverridable(outcome.Intent.BlockedReason) {
		t.Fatal("an empty parse was marked overridable: approval cannot fix a parser")
	}

	// The queue row repeats the same judgement, with the check that produced it.
	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.Gate == nil {
		t.Fatal("the queue row carries no gate report: the operator sees a refusal with no evidence")
	}
	check, ok := item.Gate.Check(model.DocumentGateParseIntegrity)
	if !ok || check.Status != model.DocumentGateBlocking {
		t.Fatalf("queue gate = %+v, want a blocking parse_integrity check", item.Gate.Checks)
	}

	_, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "please publish anyway",
	})
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != httperr.CodePublishIntentBlocked {
		t.Fatalf("approving an empty parse must be 41194, got %v", err)
	}
}

func TestBlankChunksBlockEvenWhenTheStageIsReady(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Blank Chunks")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"Retention is thirty days.", "  \n\t ", "")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)

	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.BlockedReason != model.PublishBlockedParseIntegrity {
		t.Fatalf("blank chunks published: %+v", outcome.Intent)
	}
	if !strings.Contains(outcome.Intent.BlockedDetail, "2 of 3") {
		t.Fatalf("the detail must say how many of how many, got %q", outcome.Intent.BlockedDetail)
	}
}

// §8.4 asks for a human on a >3× volume change; it does not refuse the revision.
// The distinction has to survive the publish path, otherwise the advisory check is
// indistinguishable from the blocking one.
func TestAVolumeJumpAsksForReviewAndAnApprovalCanReleaseIt(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Volume Jump")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"Retention is thirty days.", "Access requires owner approval.", "Audit logs are reviewed quarterly.", "Table of contents.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)

	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %+v, want needs_review for a 1 -> 4 chunk jump", outcome.Intent)
	}
	if !strings.Contains(outcome.Intent.BlockedDetail, model.DocumentGateVolumeAnomaly) {
		t.Fatalf("the detail must name the anomaly, got %q", outcome.Intent.BlockedDetail)
	}

	decision, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "layout change confirmed",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decision.Published == nil {
		t.Fatal("an advisory block refused the approval: the check became a refusal")
	}
	if decision.Gate == nil {
		t.Fatal("the decision echoed no gate: the approver cannot see what they confirmed")
	}
	if check, ok := decision.Gate.Check(model.DocumentGateVolumeAnomaly); !ok || check.Status != model.DocumentGateAdvisory {
		t.Fatalf("decision gate = %+v, want volume_anomaly advisory", decision.Gate.Checks)
	}
}

func TestApprovalRecomputesTheGateSoALostParseCannotBeApproved(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Recompute At Decision")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.", "Audit review every quarter.")
	outcome := blockNewVersionForReview(t, fixture)
	if outcome.Intent.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("fixture blocked for the wrong reason: %q", outcome.Intent.BlockedReason)
	}

	// The document is re-parsed under the same version id and this time produces
	// nothing. The stored preview still says "1 unchanged, 1 added".
	mock, ok := fixture.svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture does not use the in-memory RAGFlow mock")
	}
	if err := mock.DeleteChunks(fixture.ctx, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		[]string{fixture.newDoc + "-chunk-a", fixture.newDoc + "-chunk-b"}); err != nil {
		t.Fatalf("clear re-parsed chunks: %v", err)
	}

	_, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "approved on the preview",
	})
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed refusal, got %T: %v", err, err)
	}
	if apiErr.Code != httperr.CodePublishIntentBlocked {
		t.Fatalf("error code = %d, want %d", apiErr.Code, httperr.CodePublishIntentBlocked)
	}
	if !strings.Contains(apiErr.Message, model.PublishBlockedParseIntegrity) {
		t.Fatalf("the refusal must name the current reason, got %q", apiErr.Message)
	}

	version, loadErr := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if loadErr != nil {
		t.Fatalf("reload version: %v", loadErr)
	}
	if version.Status != model.DocumentVersionDraft {
		t.Fatalf("the refused approval moved the revision to %q", version.Status)
	}
	// The queue re-derives the verdict, so the row the operator returns to is the
	// true one even though the intent row still records the reason it was opened with.
	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.BlockedReason != model.PublishBlockedParseIntegrity {
		t.Fatalf("queue blocked reason = %q, want parse_integrity", item.BlockedReason)
	}
	if summary := storedDiff(t, fixture.svc, fixture.tenant.ID, fixture.new.ID); summary == nil || summary.Chunks.Current != 0 {
		t.Fatalf("the recomputed diff was not written back: %+v", summary)
	}
}

// A blocked stage must still show the structural report: "the pipeline is still
// running" and "nothing is wrong with the parse" are two facts, and the second is
// what tells the operator the wait is the only thing left.
func TestTheQueueShowsTheGateEvenWhenTheRefusalIsAboutTheStage(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Beside Stage Block")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageParsing)
	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.BlockedReason != model.PublishBlockedStageNotReady {
		t.Fatalf("blocked reason = %+v, want stage_not_ready", outcome.Intent)
	}

	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.Gate == nil {
		t.Fatal("a stage-blocked row lost its gate report")
	}
	parse, ok := item.Gate.Check(model.DocumentGateParseIntegrity)
	if !ok || parse.Status != model.DocumentGatePassed {
		t.Fatalf("parse_integrity = %+v, want passed (one non-empty chunk)", parse)
	}
	if volume, ok := item.Gate.Check(model.DocumentGateVolumeAnomaly); !ok || volume.Status != model.DocumentGateSkipped {
		t.Fatalf("volume_anomaly = %+v, want skipped (previous side had no chunks)", volume)
	}
}

// A revision that never had a diff (draft listed but never requested) must report
// `skipped`, not a warning: the queue exists to show drafts, and a gate that
// warned about every unmeasured draft would train the operator to ignore it.
func TestAnUnmeasuredDraftIsSkippedNotAdvisory(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Unmeasured Draft")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageStaged)
	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.Diff != nil {
		t.Fatalf("a draft that was never requested has a diff: %+v", item.Diff)
	}
	if item.Gate == nil {
		t.Fatal("no gate report for an unmeasured draft")
	}
	if _, ok := item.Gate.Blocking(); ok {
		t.Fatalf("an unmeasured draft blocks: %+v", item.Gate.Checks)
	}
	if _, ok := item.Gate.Advisory(); ok {
		t.Fatalf("an unmeasured draft advises: %+v", item.Gate.Checks)
	}
	// Every *chunk-based* check is skipped: nothing was measured, so nothing is reported.
	// `acl_integrity` is the one row that is measured here, and that is not a contradiction:
	// the queue listing reads the dataset's ACL projections anyway (to refuse a row whose
	// inherited permission is unprovable), so "can anyone be proven to read this" has a real
	// answer even for a draft nobody asked to publish. Slice 3 put that answer in the report
	// instead of leaving the row absent.
	for _, check := range item.Gate.Checks {
		if check.Key == model.DocumentGateACLIntegrity {
			if check.Status != model.DocumentGatePassed {
				t.Fatalf("acl_integrity = %q, want passed for a dataset with no projection: %+v",
					check.Status, check)
			}
			continue
		}
		if check.Status != model.DocumentGateSkipped {
			t.Fatalf("%s = %q, want skipped", check.Key, check.Status)
		}
	}
	if item.BlockedReason != model.PublishBlockedStageNotReady {
		t.Fatalf("blocked reason = %q, want stage_not_ready", item.BlockedReason)
	}
}

// A corrupt column must not blind the queue *and* must not invent a check that
// blocks. Same discipline as `storedPublishQueueDiff`.
func TestACorruptDiffColumnYieldsSkippedChecks(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Corrupt Column")
	fixture.new.DiffSummaryJSON = "{not json"
	fixture.new.UpdatedAt = time.Now().UTC()
	if err := fixture.svc.Store.UpdateDocumentVersion(fixture.ctx, fixture.new); err != nil {
		t.Fatalf("store corrupt diff: %v", err)
	}
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)

	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.Gate == nil {
		t.Fatal("a corrupt diff column removed the gate entirely")
	}
	if _, ok := item.Gate.Blocking(); ok {
		t.Fatalf("a corrupt column invented a blocking check: %+v", item.Gate.Checks)
	}
	if record := publicationGateReport(&item.DocumentVersion, publicationEvidence{}); len(record.Checks) != len(model.DocumentGateChecks()) {
		t.Fatalf("the report lost rows: %+v", record.Checks)
	}
}

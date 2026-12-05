package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// P1b tests (doc/360). Three claims are measured here and nowhere else:
//
//	1. the gate's verdict is a pure function of (stage, ACL projection) and the
//	   reason it names decides which remedy applies;
//	2. a refusal is recorded as an intent row, and the revision does not move;
//	3. a decision releases only the reason it is allowed to release.

func publishGateFixture(t *testing.T) (*Service, context.Context, *model.Tenant, *DatasetSummary, *model.LogicalDocument, *model.DocumentVersion) {
	t.Helper()
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Gated Policy", SourceURI: "connector:gated",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	engineDoc, err := svc.RAGFlow.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "gated-v1"})
	if err != nil {
		t.Fatalf("create engine document: %v", err)
	}
	version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	version.RAGFlowDocumentID = engineDoc.ID
	version.UpdatedAt = time.Now().UTC()
	if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
		t.Fatalf("bind engine document: %v", err)
	}
	// Since doc/306 §8.4 (P1c) a revision whose parse produced nothing is refused
	// as `parse_integrity` before any stage question is asked. Every test in this
	// file is about a *publishable* revision gated by stage/ACL, so the fixture must
	// model a parse that produced text — otherwise the gate is being measured
	// against a document that could never go online anyway.
	seedDiffChunks(t, svc, dataset.RAGFlowDatasetID, engineDoc.ID, "Retention is thirty days.")
	return svc, ctx, tenant, dataset, logical, version
}

func setVersionStage(t *testing.T, svc *Service, ctx context.Context, version *model.DocumentVersion, stage string) {
	t.Helper()
	version.ProcessingStage = stage
	version.UpdatedAt = time.Now().UTC()
	if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
		t.Fatalf("set stage %q: %v", stage, err)
	}
}

func TestPublicationVerdictNamesTheRemedy(t *testing.T) {
	cases := []struct {
		name        string
		stage       string
		projection  *model.SourceACLProjection
		engineDoc   string
		blocked     bool
		reason      string
		overridable bool
	}{
		{name: "ready and unprojected publishes", stage: model.DocumentStageReady},
		{name: "empty stage publishes", stage: ""},
		{
			name: "needs review waits for a human", stage: model.DocumentStageNeedsReview,
			blocked: true, reason: model.PublishBlockedNeedsReview, overridable: true,
		},
		{
			name: "failed waits for a retry", stage: model.DocumentStageFailed,
			blocked: true, reason: model.PublishBlockedStageFailed,
		},
		{
			name: "parsing waits for the pipeline", stage: model.DocumentStageParsing,
			blocked: true, reason: model.PublishBlockedStageNotReady,
		},
		{
			// The reason `blocked` exists at all: the stage is done, the permission
			// proof is not. Approval cannot fix this, which is exactly why folding it
			// into `review` would send the operator to the wrong screen.
			name: "ready but inherited acl is stale", stage: model.DocumentStageReady,
			projection: &model.SourceACLProjection{Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusOutdated},
			engineDoc:  "engine-1", blocked: true, reason: model.PublishBlockedACLNotReady,
		},
		{
			name: "ready and inherited acl is active", stage: model.DocumentStageReady,
			projection: &model.SourceACLProjection{Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusActive},
			engineDoc:  "engine-1",
		},
		{
			// `public` and `restricted` do not need a fresh projection: public carries
			// evidence written at projection time, restricted is the membership default
			// that exists without a row.
			name: "ready and a stale public projection still publishes", stage: model.DocumentStageReady,
			projection: &model.SourceACLProjection{Mode: model.ACLModePublic, ACLStatus: model.ACLStatusOutdated},
			engineDoc:  "engine-1",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			version := &model.DocumentVersion{RAGFlowDocumentID: "engine-1", ProcessingStage: testCase.stage}
			projections := map[string]model.SourceACLProjection{}
			if testCase.projection != nil {
				projection := *testCase.projection
				projection.RAGFlowDocumentID = testCase.engineDoc
				projections[projection.RAGFlowDocumentID] = projection
			}
			verdict := publicationVerdictFor(version, publicationEvidence{ACL: projections})
			if verdict.Blocked != testCase.blocked {
				t.Fatalf("blocked = %t, want %t (%+v)", verdict.Blocked, testCase.blocked, verdict)
			}
			if verdict.Reason != testCase.reason {
				t.Fatalf("reason = %q, want %q", verdict.Reason, testCase.reason)
			}
			if verdict.Blocked && verdict.Detail == "" {
				t.Fatal("a refusal without a sentence tells the operator nothing")
			}
			if model.PublishBlockedReasonOverridable(verdict.Reason) != testCase.overridable {
				t.Fatalf("overridable(%q) = %t, want %t", verdict.Reason, !testCase.overridable, testCase.overridable)
			}
		})
	}
}

func TestBlockedPublishRecordsAnIntentAndLeavesTheRevisionAlone(t *testing.T) {
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)

	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "please publish the reviewed revision",
	})
	if err != nil {
		t.Fatalf("request publish: %v", err)
	}
	if outcome.Published != nil {
		t.Fatalf("a gated revision must not publish: %+v", outcome.Published)
	}
	if outcome.Intent == nil {
		t.Fatal("a gated revision must return the recorded intent")
	}
	intent := outcome.Intent
	if intent.State != model.VersionPublishBlocked || intent.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("unexpected intent: %+v", intent)
	}
	if intent.RequestedBy != "admin" || intent.BlockedDetail == "" {
		t.Fatalf("an intent must be attributable and explained: %+v", intent)
	}
	persisted, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if persisted.Status != model.DocumentVersionDraft {
		t.Fatalf("a refusal must not move the revision, got %q", persisted.Status)
	}

	// Repeating the same request returns the same row instead of a 409: the intent
	// is the document's open publish request, and asking twice is not a conflict.
	again, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "asking again",
	})
	if err != nil {
		t.Fatalf("repeat request: %v", err)
	}
	if again.Intent == nil || again.Intent.ID != intent.ID {
		t.Fatalf("repeat must be idempotent: %+v", again.Intent)
	}

	audits, _, err := svc.ListAudits(ctx, tenant.ID, 1, 20, repository.AuditFilter{Action: "document_version.publish.blocked"})
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("expected exactly one refusal audit, got %d", len(audits))
	}
	if audits[0].Result != "BLOCKED" {
		t.Fatalf("refusal audit result = %q, want BLOCKED", audits[0].Result)
	}
}

func TestStaleInheritedACLBlocksEvenWhenTheStageIsReady(t *testing.T) {
	svc, ctx, tenant, dataset, logical, version := publishGateFixture(t)
	if err := svc.Store.UpsertSourceACLProjection(ctx, &model.SourceACLProjection{
		ID: "acl-projection-1", TenantID: tenant.ID, DatasetID: dataset.ID,
		RAGFlowDocumentID: version.RAGFlowDocumentID, LogicalDocumentID: logical.ID,
		Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusUnavailable,
		ACLObservedAt: time.Now().UTC(), ACLProjectedAt: time.Now().UTC(), ACLEffectiveAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("write projection: %v", err)
	}
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "publish despite unprovable acl",
	})
	if err != nil {
		t.Fatalf("request publish: %v", err)
	}
	if outcome.Intent == nil || outcome.Intent.BlockedReason != model.PublishBlockedACLNotReady {
		t.Fatalf("stale inherited acl must block with acl_not_ready: %+v", outcome.Intent)
	}
}

func TestDecideRejectsReasonsApprovalCannotFix(t *testing.T) {
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageParsing)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "publish while parsing",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "looks fine to me",
	})
	if !hasCode(err, 41194) {
		t.Fatalf("approving a stage_not_ready intent must be 41194, got %v", err)
	}
	// Rejection is always allowed: it is the only way to clear a refusal nobody can
	// fix by approving, and leaving the row open forever is its own defect.
	decided, err := svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionReject, Reason: "withdraw the request",
	})
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if decided.Intent.State != model.VersionPublishFailed || decided.Intent.BlockedReason != "" {
		t.Fatalf("rejection must close the intent: %+v", decided.Intent)
	}
	if decided.Intent.DecidedBy != "admin" || decided.Intent.DecidedAt == nil {
		t.Fatalf("a decision must be attributable: %+v", decided.Intent)
	}
	open, err := svc.Store.GetOpenVersionPublishAttempt(ctx, tenant.ID, logical.ID)
	if err != nil {
		t.Fatalf("reload open attempt: %v", err)
	}
	if open != nil {
		t.Fatalf("a closed intent must not stay open: %+v", open)
	}
}

func TestDecideOnAClosedIntentSaysThereIsNothingToDecide(t *testing.T) {
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "needs a decision",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	if _, err := svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionReject, Reason: "first decision",
	}); err != nil {
		t.Fatalf("reject: %v", err)
	}
	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "second thoughts",
	})
	if !hasCode(err, 41195) {
		t.Fatalf("deciding a closed intent must be 41195, got %v", err)
	}
}

func TestApprovingAReviewBlockPublishesTheRevision(t *testing.T) {
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "needs a decision",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	decided, err := svc.DecidePublishIntent(ctx, tenant.ID, "reviewer", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "reviewed the diff",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decided.Published == nil {
		t.Fatal("approval must return the publish result")
	}
	if decided.Intent.DecidedBy != "reviewer" || decided.Intent.BlockedReason != "" {
		t.Fatalf("closed intent must name its decider and drop the reason: %+v", decided.Intent)
	}
	persisted, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if persisted.Status != model.DocumentVersionActive {
		t.Fatalf("approved revision status = %q, want active", persisted.Status)
	}
	// The evidence of who released it is written on the revision in the same update
	// the commit performs; a separate write could disagree after a crash.
	if persisted.ApprovalID != outcome.Intent.ID {
		t.Fatalf("revision approval id = %q, want the intent id %q", persisted.ApprovalID, outcome.Intent.ID)
	}
}

func TestApprovingAReviewBlockRefusesWhenTheACLWentStale(t *testing.T) {
	svc, ctx, tenant, dataset, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "needs a decision",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	// The queue row waits; meanwhile the binding's ACL read starts failing.
	if err := svc.Store.UpsertSourceACLProjection(ctx, &model.SourceACLProjection{
		ID: "acl-projection-2", TenantID: tenant.ID, DatasetID: dataset.ID,
		RAGFlowDocumentID: version.RAGFlowDocumentID, LogicalDocumentID: logical.ID,
		Mode: model.ACLModeInherit, ACLStatus: model.ACLStatusFailed,
		ACLObservedAt: time.Now().UTC(), ACLProjectedAt: time.Now().UTC(), ACLEffectiveAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("write projection: %v", err)
	}
	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "reviewer", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "reviewed the diff",
	})
	if !hasCode(err, 41194) {
		t.Fatalf("approval must re-run the gate and refuse a stale acl, got %v", err)
	}
	persisted, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if persisted.Status != model.DocumentVersionDraft {
		t.Fatalf("a refused approval must not publish, got %q", persisted.Status)
	}
}

func TestPublishQueueCountsBeforeFiltering(t *testing.T) {
	svc, ctx, tenant, dataset, logical, version := publishGateFixture(t)
	// Second revision for the same document: it is ready, so the queue has one
	// publishable row and one blocked row for the same logical document.
	ready, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create ready version: %v", err)
	}
	ready.ProcessingStage = model.DocumentStageReady
	ready.UpdatedAt = time.Now().UTC()
	if err := svc.Store.UpdateDocumentVersion(ctx, ready); err != nil {
		t.Fatalf("set ready stage: %v", err)
	}
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	if _, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "blocked on review",
	}); err != nil {
		t.Fatalf("request publish: %v", err)
	}

	queue, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 1, 50)
	if err != nil {
		t.Fatalf("list queue: %v", err)
	}
	if queue.Totals.Total != 2 || queue.Totals.Ready != 1 || queue.Totals.Blocked != 1 {
		t.Fatalf("unexpected totals: %+v", queue.Totals)
	}
	if queue.Totals.Decisions != 1 {
		t.Fatalf("decisions = %d, want 1 (needs_review is the only overridable reason)", queue.Totals.Decisions)
	}

	blockedOnly := true
	filtered, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Filter: PublishQueueFilter{Blocked: &blockedOnly}}, 1, 50)
	if err != nil {
		t.Fatalf("list filtered queue: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].ID != version.ID {
		t.Fatalf("unexpected filtered items: %+v", filtered.Items)
	}
	if filtered.Totals != queue.Totals {
		t.Fatalf("totals must not move with the filter: %+v vs %+v", filtered.Totals, queue.Totals)
	}
	if filtered.Items[0].CanDecide != true || filtered.Items[0].CanPublish {
		t.Fatalf("a needs_review row can be decided but not published: %+v", filtered.Items[0])
	}
	if filtered.Items[0].DocumentName != logical.Name {
		t.Fatalf("queue row must carry the document name, got %q", filtered.Items[0].DocumentName)
	}
	if filtered.Items[0].ProductStatus != model.ProductStatusBlocked {
		t.Fatalf("blocked row product status = %q", filtered.Items[0].ProductStatus)
	}

	stageFiltered, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{Filter: PublishQueueFilter{Stage: model.DocumentStageReady}}, 1, 50)
	if err != nil {
		t.Fatalf("list by stage: %v", err)
	}
	if len(stageFiltered.Items) != 1 || stageFiltered.Items[0].CanPublish != true {
		t.Fatalf("ready filter must keep only the publishable row: %+v", stageFiltered.Items)
	}
}

func TestQueuePagesWithoutChangingTheDenominator(t *testing.T) {
	svc, ctx, tenant, dataset, logical, _ := publishGateFixture(t)
	for index := 0; index < 3; index++ {
		hash := fmt.Sprintf("%064d", index+1)
		version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
			hash, time.Date(2026, 5, 1+index, 0, 0, 0, 0, time.UTC), nil,
		))
		if err != nil {
			t.Fatalf("create version %d: %v", index, err)
		}
		version.ProcessingStage = model.DocumentStageReady
		version.UpdatedAt = time.Now().UTC()
		if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
			t.Fatalf("stage version %d: %v", index, err)
		}
	}
	first, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 1, 2)
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(first.Items) != 2 {
		t.Fatalf("page 1 size = %d, want 2", len(first.Items))
	}
	second, err := svc.ListPublishQueue(ctx, tenant.ID, dataset.ID, PublishQueueQuery{}, 2, 2)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(second.Items) != 2 {
		t.Fatalf("page 2 size = %d, want 2", len(second.Items))
	}
	if first.Totals != second.Totals || first.Totals.Total != 4 {
		t.Fatalf("totals must be the queue's, not the page's: %+v vs %+v", first.Totals, second.Totals)
	}
	if first.Items[0].ID == second.Items[0].ID {
		t.Fatal("page 2 repeated page 1's first row")
	}
}

func TestPublishDecisionVocabularyIsClosed(t *testing.T) {
	if got := PublishDecisions(); len(got) != 2 || got[0] != PublishDecisionApprove || got[1] != PublishDecisionReject {
		t.Fatalf("unexpected decision set: %v", got)
	}
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "needs a decision",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: "maybe", Reason: "unsure",
	})
	if !hasCode(err, 40090) {
		t.Fatalf("an unknown decision must be a 400/40090, got %v", err)
	}
	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "admin", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "   ",
	})
	if !hasCode(err, 40090) {
		t.Fatalf("a decision without a reason must be a 400/40090, got %v", err)
	}
}

func hasCode(err error, code int) bool {
	var failure *httperr.Error
	if !errors.As(err, &failure) {
		return false
	}
	return failure.Code == code
}

func TestWorkerNeverClaimsABlockedIntent(t *testing.T) {
	svc, ctx, tenant, _, logical, version := publishGateFixture(t)
	setVersionStage(t, svc, ctx, version, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "blocked on review",
	})
	if err != nil || outcome.Intent == nil {
		t.Fatalf("expected a blocked intent: %+v err=%v", outcome.Intent, err)
	}
	// `blocked` is an open state (it holds the document's publish slot), but it is
	// not a claimable one: the worker would otherwise treat a refusal as work to do
	// and re-run the very publish the gate declined. The claim query is the only
	// place that distinction lives, so it is measured there.
	claimed, err := svc.Store.ClaimDueVersionPublishAttempts(ctx, 10, time.Now().UTC().Add(time.Minute), 0, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	for _, attempt := range claimed {
		if attempt.ID == outcome.Intent.ID {
			t.Fatal("the worker claimed a blocked intent")
		}
	}
	open, err := svc.Store.GetOpenVersionPublishAttempt(ctx, tenant.ID, logical.ID)
	if err != nil || open == nil || open.State != model.VersionPublishBlocked {
		t.Fatalf("the blocked intent must still be open: %+v err=%v", open, err)
	}
	if open.ClaimExpiresAt != nil {
		t.Fatalf("an unclaimed intent must not carry a lease: %+v", open.ClaimExpiresAt)
	}
}

// TestBlockedWordBelongsToTheRevisionTheIntentNames is B2 (doc/364 §8).
//
// The timeline used to project `blocked` from `blocked && status == draft`, i.e. from
// the *document* rather than from the revision the intent names. Two drafts therefore
// both read "blocked", and a refusal recorded against a `superseded` revision (the
// restore path) read as "superseded" with the refusal invisible. One predicate now
// decides it for both readers, and this test pins the two halves that used to be
// wrong: the unrelated draft, and the agreement between the timeline and the status
// page.
func TestBlockedWordBelongsToTheRevisionTheIntentNames(t *testing.T) {
	svc, ctx, tenant, _, logical, first := publishGateFixture(t)
	setVersionStage(t, svc, ctx, first, model.DocumentStageNeedsReview)
	outcome, err := svc.RequestDocumentVersionPublish(ctx, tenant.ID, "admin", logical.ID, SupersedeDocumentVersionInput{
		VersionID: first.ID, Reason: "waiting for the reviewer",
	})
	if err != nil {
		t.Fatalf("request publish: %v", err)
	}
	if outcome.Intent == nil || outcome.Intent.State != model.VersionPublishBlocked {
		t.Fatalf("the fixture must record a refusal: %+v", outcome)
	}

	// A second draft of the same document. Nothing is recorded against it, so nothing
	// may be projected onto it.
	second, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create the unrelated draft: %v", err)
	}

	items, _, err := svc.ListDocumentVersions(ctx, tenant.ID, logical.ID, 1, 10)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	blockedIDs := []string{}
	for index := range items {
		if items[index].ProductStatus != model.ProductStatusBlocked {
			continue
		}
		blockedIDs = append(blockedIDs, items[index].ID)
		if items[index].ID != first.ID || items[index].ProductBlockedReason != model.PublishBlockedNeedsReview {
			t.Fatalf("the word must carry the gate's own reason for the named revision: %+v", items[index])
		}
	}
	if len(blockedIDs) != 1 || blockedIDs[0] != first.ID {
		t.Fatalf("exactly the intent's revision may read `blocked` (got %v, second=%s): %+v", blockedIDs, second.ID, items)
	}

	// The status page is the other reader of the same fact. It answers the
	// document-level question ("is there a refusal?"), which must stay `blocked` even
	// though the refused revision is a draft the governance history excludes.
	status, err := svc.GetDocumentStatus(ctx, tenant.ID, logical.ID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Publication.ProductStatus != model.ProductStatusBlocked {
		t.Fatalf("the status page must project the recorded refusal: %+v", status.Publication)
	}
	if status.Publication.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("both readers must name the same reason: %+v", status.Publication)
	}

	// An intent that is open but *not* refused ("this publish is in flight") is not a
	// refusal either, and neither is a closed one. Both are rows in the same table, and
	// the only thing that separates them from a refusal is the state the derivation
	// reads — so both are checked here rather than trusted.
	intent := outcome.Intent
	intent.State = model.VersionPublishPreparing
	if err := svc.Store.UpdateVersionPublishAttempt(ctx, intent); err != nil {
		t.Fatalf("reopen the intent as in-flight: %v", err)
	}
	assertNoRevisionReadsBlocked(t, svc, ctx, tenant.ID, logical.ID, "an in-flight publish")
	intent.State = model.VersionPublishFailed
	intent.LastError = "the engine refused the enable"
	if err := svc.Store.UpdateVersionPublishAttempt(ctx, intent); err != nil {
		t.Fatalf("close the intent: %v", err)
	}
	assertNoRevisionReadsBlocked(t, svc, ctx, tenant.ID, logical.ID, "a closed publish")
}

func assertNoRevisionReadsBlocked(t *testing.T, svc *Service, ctx context.Context, tenantID, logicalDocumentID, what string) {
	t.Helper()
	items, _, err := svc.ListDocumentVersions(ctx, tenantID, logicalDocumentID, 1, 10)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	for index := range items {
		if items[index].ProductStatus == model.ProductStatusBlocked {
			t.Fatalf("%s must not project `blocked` (revision %s): %+v", what, items[index].ID, items[index])
		}
	}
}

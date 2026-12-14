package service

// doc/411 M1 N-02 through the publish path: a rollback puts a revision that was
// online once back online through the *same* gate, and refuses with a code that
// names the screen which can resolve it:
//
//  1. the retired revision comes back with its effective window rebound and its
//     `superseded_at` cleared — the two answers the timeline shows must not
//     contradict each other;
//  2. the citation confirmation is about a *number*: it is refused when it was
//     never given, and refused again when the count grew past what was confirmed;
//  3. a source a scan removed is refused under its own code, because the remedy is
//     the removed-sources panel and its observation window, not a checkbox;
//  4. the target has to be `superseded`: `active` is a no-op, `archived` and
//     `draft` never had (or no longer have) an engine document to serve.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// citeRevision writes one saved-answer citation against a revision's engine document,
// the way `recordCitationReferences` would have. The rollback gate reads rows that
// already exist, so writing them directly is the fixture this test needs.
func citeRevision(t *testing.T, svc *Service, ctx context.Context, tenant *model.Tenant, dataset *DatasetSummary, version *model.DocumentVersion, at time.Time) {
	t.Helper()
	if version.RAGFlowDocumentID == "" {
		t.Fatalf("revision %d has no engine document to cite", version.Version)
	}
	reference := &model.CitationReference{
		ID: id.New(), TenantID: tenant.ID, ChatID: id.New(), SessionID: id.New(),
		RequestID: id.New(), DatasetID: dataset.ID, DocumentID: version.RAGFlowDocumentID,
		ChunkID: id.New(), Revision: version.Version, RetrievedAt: at, CreatedAt: at,
	}
	if err := svc.Store.CreateCitationReference(ctx, reference); err != nil {
		t.Fatalf("create citation: %v", err)
	}
}

func rollbackCode(t *testing.T, err error) int {
	t.Helper()
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed refusal, got %T: %v", err, err)
	}
	return apiErr.Code
}

func TestRollbackDocumentVersionPutsTheRetiredRevisionBackOnline(t *testing.T) {
	svc, ctx, tenant, _, logical, retired, current := createSupersededDocumentVersionForRestore(t)

	outcome, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "the refreshed policy was published by mistake",
		Citations: 0, CitationsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if outcome.Intent != nil {
		t.Fatalf("rollback that passes the gate must publish, not open an intent: %+v", outcome.Intent)
	}
	if outcome.Published.PublishedVersion != 1 || outcome.Published.PreviousVersion == nil || *outcome.Published.PreviousVersion != 2 {
		t.Fatalf("unexpected rollback result: %+v", outcome.Published)
	}

	back, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, retired.ID)
	if err != nil {
		t.Fatalf("reload rolled-back revision: %v", err)
	}
	if back.Status != model.DocumentVersionActive || back.Version != 1 || back.ContentHash != retired.ContentHash {
		t.Fatalf("rolled-back revision identity/state changed: %+v", back)
	}
	// The effective window is rebound to *now* and `superseded_at` is cleared: leaving
	// either behind would make the timeline say "online" and "replaced on 2026-02-01"
	// in the same breath (doc/306 §8.6). Same 2s slack the restore test uses, because
	// the write truncates to the second.
	if back.SupersededAt != nil {
		t.Fatalf("rolled-back revision kept superseded_at = %v", back.SupersededAt)
	}
	if back.EffectiveFrom.Before(time.Now().UTC().Add(-2 * time.Second)) {
		t.Fatalf("rolled-back revision effective_from = %v, want it rebound to now", back.EffectiveFrom)
	}

	retiredNow, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, current.ID)
	if err != nil {
		t.Fatalf("reload the revision that went offline: %v", err)
	}
	if retiredNow.Status != model.DocumentVersionSuperseded {
		t.Fatalf("the active revision was not retired: %+v", retiredNow)
	}
	// The moment it went offline is `effective_to`, which the publish path already writes
	// for every supersede — a rollback must not invent a second, disagreeing stamp.
	if retiredNow.EffectiveTo == nil || !retiredNow.EffectiveTo.Equal(back.EffectiveFrom) {
		t.Fatalf("the two revisions disagree about when the change happened: %+v vs %+v", retiredNow, back)
	}

	attempts, _, err := svc.ListVersionPublishAttempts(ctx, tenant.ID, logical.ID, 1, 10)
	if err != nil || len(attempts) != 2 {
		t.Fatalf("publish attempts = %d err=%v", len(attempts), err)
	}
	if attempts[0].IntentKind() != model.VersionPublishKindRollback || attempts[0].State != model.VersionPublishCommitted {
		t.Fatalf("the rollback attempt does not say it was a rollback: %+v", attempts[0])
	}
	// The earlier attempt is a first publication. It has to keep saying so: the column
	// is additive with a default, and an old row silently re-labelled "rollback" would
	// turn the audit trail into fiction.
	if attempts[1].IntentKind() != model.VersionPublishKindPublish {
		t.Fatalf("the first publish attempt was relabelled %q", attempts[1].Kind)
	}

	logs, _, err := svc.ListAudits(ctx, tenant.ID, 1, 50, repository.AuditFilter{Action: "document_version."})
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	seen := map[string]bool{}
	for _, entry := range logs {
		seen[entry.Action] = true
	}
	if !seen["document_version.rollback"] || !seen["document_version.publish"] {
		t.Fatalf("audit verbs = %v, want one publish and one rollback", seen)
	}
}

func TestRollbackDocumentVersionRefusesAnUnconfirmedCitationCount(t *testing.T) {
	svc, ctx, tenant, dataset, logical, retired, current := createSupersededDocumentVersionForRestore(t)
	citeRevision(t, svc, ctx, tenant, dataset, current, time.Now().UTC())
	citeRevision(t, svc, ctx, tenant, dataset, current, time.Now().UTC())

	// Never confirmed: the number exists and nobody said they saw it.
	_, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "roll it back",
		Citations: 2, CitationsAcknowledged: false,
	})
	if code := rollbackCode(t, err); code != httperr.CodeDocumentRollbackCitationsUnacknowledged {
		t.Fatalf("unacknowledged refusal = %d, want %d", code, httperr.CodeDocumentRollbackCitationsUnacknowledged)
	}
	// Confirmed a number that is now stale — two more answers were saved since the
	// dialog was rendered, so the confirmation is about a moment, not an exemption.
	_, err = svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "roll it back", Citations: 1, CitationsAcknowledged: true,
	})
	if code := rollbackCode(t, err); code != httperr.CodeDocumentRollbackCitationsUnacknowledged {
		t.Fatalf("stale confirmation refusal = %d, want %d", code, httperr.CodeDocumentRollbackCitationsUnacknowledged)
	}
	// Neither refusal may have published anything.
	still, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, current.ID)
	if err != nil || still.Status != model.DocumentVersionActive {
		t.Fatalf("a refused rollback retired the active revision: %+v err=%v", still, err)
	}
	_, err = svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "roll it back", Citations: 2, CitationsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("confirming the current count must pass the gate: %v", err)
	}
}

func TestRollbackDocumentVersionRefusesASourceRemovedByScan(t *testing.T) {
	svc, ctx, tenant, dataset, logical, retired, _ := createSupersededDocumentVersionForRestore(t)
	purgeAfter := time.Now().UTC().Add(model.IncrementalTombstoneObservation)
	ledger := &model.IncrementalLedger{
		ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
		SourceKey: "connector:restore-policy", Revision: 2, Name: "restore-v1",
		ContentSHA256: strings.Repeat("c", 64), ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: retired.RAGFlowDocumentID,
		State: model.IncrementalStateTombstone, TombstonedAt: &purgeAfter, PurgeAfterAt: &purgeAfter,
	}
	if err := svc.Store.CreateIncrementalLedger(ctx, ledger); err != nil {
		t.Fatalf("create tombstoned ledger row: %v", err)
	}

	_, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "bring the old policy back",
		Citations: 0, CitationsAcknowledged: true,
	})
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed refusal, got %T: %v", err, err)
	}
	// Its own code, not the generic 40995: the remedy is a different screen with a
	// clock on it, and an operator sent to "transition the revision" would be stuck.
	if apiErr.Code != httperr.CodeDocumentRollbackSourceRemoved {
		t.Fatalf("removed-source refusal = %d, want %d", apiErr.Code, httperr.CodeDocumentRollbackSourceRemoved)
	}
	if !strings.Contains(apiErr.Message, "removed-sources") {
		t.Fatalf("the refusal must name the panel that can fix it, got %q", apiErr.Message)
	}
}

func TestRollbackDocumentVersionRefusesTargetsThatCannotComeBack(t *testing.T) {
	svc, ctx, tenant, _, logical, retired, current := createSupersededDocumentVersionForRestore(t)

	// Already active: nothing to bring back.
	if _, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: current.ID, Reason: "no-op", CitationsAcknowledged: true,
	}); rollbackCode(t, err) != 40995 {
		t.Fatalf("rolling back to the active revision was not refused with 40995")
	}
	// A revision of another document is not a target at all.
	if _, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: id.New(), Reason: "does not exist", CitationsAcknowledged: true,
	}); err == nil {
		t.Fatal("a version id outside the document was accepted")
	}
	// Archived: the engine document is gone, so "put it back online" would be a lie.
	if err := svc.TransitionDocumentVersion(ctx, tenant.ID, "admin", retired.ID, model.DocumentVersionArchived, "retention passed"); err != nil {
		t.Fatalf("archive the retired revision: %v", err)
	}
	_, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "resurrect", CitationsAcknowledged: true,
	})
	if code := rollbackCode(t, err); code != 40995 {
		t.Fatalf("archived target refusal = %d, want 40995", code)
	}
	// Empty reason is a request-shape refusal, not a lifecycle one.
	if _, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: current.ID, Reason: "   ",
	}); rollbackCode(t, err) != 40090 {
		t.Fatalf("empty reason was not refused with 40090")
	}
}

// TestRollbackApprovalRereadsTheCitationCount is the second call site of the same gate.
//
// A blocked rollback waits days for an approver, and saved answers keep being written
// while it waits. The confirmation was about a number that is no longer true, so the
// approval has to ask again rather than inherit the waiver — otherwise "I confirmed 0"
// becomes "retire this revision no matter how many people now quote it".
func TestRollbackApprovalRereadsTheCitationCount(t *testing.T) {
	svc, ctx, tenant, dataset, logical, retired, current := createSupersededDocumentVersionForRestore(t)
	// A superseded revision whose re-publish needs review is the ordinary way a rollback
	// ends up in the queue instead of publishing on the spot.
	staged, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, retired.ID)
	if err != nil {
		t.Fatalf("reload retired revision: %v", err)
	}
	staged.ProcessingStage = model.DocumentStageNeedsReview
	if err := svc.Store.UpdateDocumentVersion(ctx, staged); err != nil {
		t.Fatalf("stage the revision for review: %v", err)
	}
	outcome, err := svc.RollbackDocumentVersion(ctx, tenant.ID, "admin", logical.ID, RollbackDocumentVersionInput{
		VersionID: retired.ID, Reason: "the refreshed policy was published by mistake",
		Citations: 0, CitationsAcknowledged: true,
	})
	if err != nil {
		t.Fatalf("request rollback: %v", err)
	}
	if outcome.Intent == nil || outcome.Intent.State != model.VersionPublishBlocked {
		t.Fatalf("expected a blocked rollback intent, got %+v", outcome.Intent)
	}
	if outcome.Intent.IntentKind() != model.VersionPublishKindRollback {
		t.Fatalf("the queued intent was recorded as %q", outcome.Intent.Kind)
	}

	// Two answers start quoting the revision that is about to be retired.
	citeRevision(t, svc, ctx, tenant, dataset, current, time.Now().UTC())
	citeRevision(t, svc, ctx, tenant, dataset, current, time.Now().UTC())
	// The stage is cleared so the gate is no longer what refuses: the citation reading is.
	staged, err = svc.Store.GetDocumentVersion(ctx, tenant.ID, retired.ID)
	if err != nil {
		t.Fatalf("reload staged revision: %v", err)
	}
	staged.ProcessingStage = model.DocumentStageReady
	if err := svc.Store.UpdateDocumentVersion(ctx, staged); err != nil {
		t.Fatalf("clear the review stage: %v", err)
	}

	_, err = svc.DecidePublishIntent(ctx, tenant.ID, "approver", logical.ID, outcome.Intent.ID, PublishIntentDecisionInput{
		Decision: PublishDecisionApprove, Reason: "approved on the preview I read yesterday",
	})
	if code := rollbackCode(t, err); code != httperr.CodeDocumentRollbackCitationsUnacknowledged {
		t.Fatalf("approval refusal = %d, want %d", code, httperr.CodeDocumentRollbackCitationsUnacknowledged)
	}
	still, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, current.ID)
	if err != nil || still.Status != model.DocumentVersionActive {
		t.Fatalf("a refused approval retired the active revision: %+v err=%v", still, err)
	}
}

// TestRollbackCitationsAcknowledgedComparesTheNumberTheOperatorSaw pins the pure half of// the gate: fewer citations than were surveyed is fine (answers get deleted), more is
// stale (answers accumulated), and an unconfirmed count is never fine.
func TestRollbackCitationsAcknowledgedComparesTheNumberTheOperatorSaw(t *testing.T) {
	cases := []struct {
		name         string
		citations    int64
		surveyed     int64
		acknowledged bool
		want         bool
	}{
		{"no citations, nothing to confirm", 0, 0, false, true},
		{"citations confirmed", 3, 3, true, true},
		{"citations shrank since the dialog", 2, 3, true, true},
		{"citations grew since the dialog", 4, 3, true, false},
		{"citations never confirmed", 3, 3, false, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := citedRevisionRemovalAcknowledged(testCase.citations, testCase.surveyed, testCase.acknowledged); got != testCase.want {
				t.Fatalf("citedRevisionRemovalAcknowledged(%d, %d, %t) = %t, want %t",
					testCase.citations, testCase.surveyed, testCase.acknowledged, got, testCase.want)
			}
		})
	}
}

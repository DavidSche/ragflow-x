package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// This file pins the engine-phase half of P1b (doc/306 §11.4 line 1178).
//
// The coordinating record (`rgx_version_publish_attempt`) is the *only* place where
// "one publish at a time per document" is true in the database: the partial unique
// index covers `preparing` and `ragflow_updated`. Everything here is about not
// leaving that set while the engine still holds the new revision — and not staying
// in it after proving the engine was never touched.

// TestDocumentStatusReportsTheEnginePhaseItCanProve pins the read-side projection.
//
// The field used to be the constant `ragflow_updated`, so every open attempt —
// including a `blocked` intent that never called the engine and a `preparing`
// attempt that may have crashed mid-write — was reported as "the engine already
// holds this revision". A status page that always says that is not a status page.
func TestDocumentStatusReportsTheEnginePhaseItCanProve(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  string
	}{
		// A refusal writes the intent and nothing else, so "nothing was written" is
		// provable from the row itself.
		{"blocked intent", model.VersionPublishBlocked, model.VersionPublishEngineNotApplied},
		// The state is written only after every metadata replacement returned, so
		// "applied" is provable here too.
		{"metadata written", model.VersionPublishRAGFlowUpdate, model.VersionPublishEngineApplied},
		// The crash window between the first metadata write and the state update
		// leaves `preparing`, and it cannot be resolved by looking at the row.
		{"crash window", model.VersionPublishPreparing, model.VersionPublishEngineUnknown},
		{"manual review", model.VersionPublishManualReview, model.VersionPublishEngineUnknown},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := createVersionPublishReconcilerFixture(t, "Engine Phase "+tc.name)
			now := time.Now().UTC().Add(-2 * time.Minute)
			attempt := fixture.seedAttempt(t, tc.state, now)
			if tc.state == model.VersionPublishManualReview {
				// manual_review is outside the partial unique index but still an open
				// attempt, so the intent has to be written as-is.
				if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
					t.Fatalf("persist manual review attempt: %v", err)
				}
			}
			status, err := fixture.svc.GetDocumentStatus(fixture.ctx, fixture.tenant.ID, fixture.logical.ID)
			if err != nil {
				t.Fatalf("read document status: %v", err)
			}
			if status.Publication.OpenAttemptState != tc.state {
				t.Fatalf("open attempt state = %q, want %q", status.Publication.OpenAttemptState, tc.state)
			}
			if status.Publication.OpenAttemptEnginePhase != tc.want {
				t.Fatalf("engine phase for %q = %q, want %q", tc.state, status.Publication.OpenAttemptEnginePhase, tc.want)
			}
			seen[status.Publication.OpenAttemptEnginePhase] = true
		})
	}
	// Three distinct states must produce three distinct answers: a constant would
	// produce one, and the per-case assertions above would not notice a projection
	// that stopped reading the row at all.
	if len(seen) < 3 {
		t.Fatalf("the projection collapsed %d states into %d phase(s): %v", len(cases), len(seen), seen)
	}
}

// TestVersionPublishReconcilerWillNotInventASourceStatus pins the compensation path
// when the attempt row cannot say what the revision was before the publish.
//
// The engine is back on the rollback snapshot, so the safe action is to stop and ask
// a human. Writing `draft` — what the inference used to do when it found nothing —
// would mark a revision that started as `superseded` as never-published, and the
// next publish would then be allowed to supersede nothing.
func TestVersionPublishReconcilerWillNotInventASourceStatus(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Unknown Source Status")
	now := time.Now().UTC().Add(-2 * time.Minute)
	attempt := fixture.seedAttempt(t, model.VersionPublishRAGFlowUpdate, now)
	attempt.SourceStatus = ""
	attempt.PreviousVersionID = nil
	if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
		t.Fatalf("clear source status: %v", err)
	}
	// Save stamps `updated_at = now`, and the claim query only takes rows idle for a
	// minute; rewinding the timestamp through the store's own retry writer keeps the
	// row claimable without a sleep.
	if err := fixture.svc.Store.RetryVersionPublishAttempt(fixture.ctx, attempt.ID, attempt.Attempts, "", now); err != nil {
		t.Fatalf("rewind attempt timestamp: %v", err)
	}
	// The engine still holds the rollback snapshot (seedAttempt only wrote the
	// snapshots into the row), so reconciliation reaches the compensation branch.
	if err := fixture.svc.ProcessVersionPublishReconciler(fixture.ctx, 10); err != nil {
		t.Fatalf("reconcile unknown source status: %v", err)
	}
	reloaded, err := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, attempt.ID)
	if err != nil {
		t.Fatalf("reload attempt: %v", err)
	}
	if reloaded.State != model.VersionPublishManualReview {
		t.Fatalf("attempt state = %q, want %q: the recovery path may not guess a status", reloaded.State, model.VersionPublishManualReview)
	}
	if !strings.Contains(reloaded.LastError, "pre-publish status") {
		t.Fatalf("attempt error %q does not name the missing fact", reloaded.LastError)
	}
	version, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if version.Status != model.DocumentVersionPublishing {
		t.Fatalf("version status = %q, want %q: an unknown source status must not be written back", version.Status, model.DocumentVersionPublishing)
	}
}

// TestVersionPublishRetryBudgetKeepsTheSlotClosedWhenTheEngineHoldsTheNewVersion is
// the branch doc/306 line 1178 is about: the retry budget is spent and the engine
// already carries the desired metadata. Moving the attempt to `manual_review` would
// take it out of the partial unique index, and the slot — the only database-level
// guarantee that two publishes cannot overlap — would be free while RAGFlow still
// answers from the new document.
func TestVersionPublishRetryBudgetKeepsTheSlotClosedWhenTheEngineHoldsTheNewVersion(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Budget Spent Applied")
	now := time.Now().UTC().Add(-2 * time.Minute)
	attempt := fixture.seedAttempt(t, model.VersionPublishRAGFlowUpdate, now)
	attempt.Attempts = versionPublishMaxAttempts
	if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
		t.Fatalf("seed attempts: %v", err)
	}
	snapshot, err := decodeVersionPublishSnapshot(attempt)
	if err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	for documentID, metadata := range snapshot.Desired {
		if err := fixture.svc.RAGFlow.ReplaceDatasetDocumentMetadata(fixture.ctx, fixture.dataset.RAGFlowDatasetID, documentID, metadata); err != nil {
			t.Fatalf("write desired metadata %s: %v", documentID, err)
		}
	}
	if err := fixture.svc.retryVersionPublishAttempt(fixture.ctx, attempt, errors.New("provider kept failing"), now); err != nil {
		t.Fatalf("retry after budget: %v", err)
	}
	reloaded, err := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, attempt.ID)
	if err != nil {
		t.Fatalf("reload attempt: %v", err)
	}
	if reloaded.State != model.VersionPublishRAGFlowUpdate {
		t.Fatalf("attempt state = %q, want it held in %q", reloaded.State, model.VersionPublishRAGFlowUpdate)
	}
	if reloaded.Attempts != versionPublishMaxAttempts+1 {
		t.Fatalf("attempts = %d, want %d (budget spent, held)", reloaded.Attempts, versionPublishMaxAttempts+1)
	}
	if reloaded.BlockedReason != "" {
		// A non-empty blocked_reason would make ClaimDueVersionPublishAttempts skip the
		// row forever, freezing the recovery the alert asks for.
		t.Fatalf("held attempt carries blocked_reason %q; the reconciler would never see it again", reloaded.BlockedReason)
	}
	if reloaded.ClaimedAt != nil || reloaded.ClaimExpiresAt != nil {
		t.Fatalf("held attempt kept its claim: %+v", reloaded)
	}
	alerts, _, err := fixture.svc.ListAlerts(fixture.ctx, fixture.tenant.ID, false, 1, 10, repository.AlertFilter{
		Type: "document_version.publish.awaiting_reconcile",
	})
	if err != nil || len(alerts) != 1 {
		t.Fatalf("awaiting-reconcile alerts = %d err=%v", len(alerts), err)
	}
	// The slot is still closed for the next publish request.
	if _, err := fixture.svc.SupersedeDocumentVersion(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID, SupersedeDocumentVersionInput{
		VersionID: fixture.new.ID, Reason: "try again while held",
	}); err == nil {
		t.Fatal("a held attempt must keep the publish slot closed")
	}
}

// TestVersionPublishRetryBudgetReleasesTheSlotWhenTheEngineWasNeverTouched is the
// other half of the same guard: with the engine provably untouched, holding the slot
// open would block a document forever for a publish that never happened.
func TestVersionPublishRetryBudgetReleasesTheSlotWhenTheEngineWasNeverTouched(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Budget Spent Untouched")
	now := time.Now().UTC().Add(-2 * time.Minute)
	attempt := fixture.seedAttempt(t, model.VersionPublishPreparing, now)
	attempt.Attempts = versionPublishMaxAttempts
	if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
		t.Fatalf("seed attempts: %v", err)
	}
	if err := fixture.svc.retryVersionPublishAttempt(fixture.ctx, attempt, errors.New("provider kept failing"), now); err != nil {
		t.Fatalf("retry after budget: %v", err)
	}
	reloaded, err := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, attempt.ID)
	if err != nil {
		t.Fatalf("reload attempt: %v", err)
	}
	if reloaded.State != model.VersionPublishManualReview {
		t.Fatalf("attempt state = %q, want %q", reloaded.State, model.VersionPublishManualReview)
	}
}

// TestVersionPublishRetryBudgetHoldsWhenTheEngineCannotBeRead: an unreadable engine
// is `unknown`, never `not_applied`. "I could not look" is not evidence that nothing
// was written, so the slot stays closed.
func TestVersionPublishRetryBudgetHoldsWhenTheEngineCannotBeRead(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Budget Spent Unreadable")
	now := time.Now().UTC().Add(-2 * time.Minute)
	attempt := fixture.seedAttempt(t, model.VersionPublishRAGFlowUpdate, now)
	attempt.Attempts = versionPublishMaxAttempts
	if err := fixture.svc.Store.UpdateVersionPublishAttempt(fixture.ctx, attempt); err != nil {
		t.Fatalf("seed attempts: %v", err)
	}
	fixture.svc.RAGFlow = failingMetadataReadClient{Client: fixture.svc.RAGFlow}
	if err := fixture.svc.retryVersionPublishAttempt(fixture.ctx, attempt, errors.New("provider kept failing"), now); err != nil {
		t.Fatalf("retry after budget: %v", err)
	}
	reloaded, err := fixture.svc.Store.GetVersionPublishAttempt(fixture.ctx, fixture.tenant.ID, attempt.ID)
	if err != nil {
		t.Fatalf("reload attempt: %v", err)
	}
	if reloaded.State != model.VersionPublishRAGFlowUpdate {
		t.Fatalf("attempt state = %q, want it held open", reloaded.State)
	}
}

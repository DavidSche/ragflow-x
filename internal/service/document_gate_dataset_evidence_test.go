package service

// doc/384: the gate's two dataset-level rows through the paths that actually publish.
//
// The model tests pin the rules; these pin the *wiring*, which is the half a pure
// function cannot prove:
//
//  1. a dataset classified confidential refuses an automatic publish with
//     `needs_review` (and an approval can release it — the row is advisory, not a
//     hard block), because the classification this build does have is the one answer
//     delivery already honours;
//  2. the retrieval row is compared against the revision being judged, so the same
//     two runs read `skipped` for a revision created after them and `advisory` for one
//     created before them;
//  3. the queue and the approval path build the evidence the same way — the approval
//     re-derives the report, and the run it compares against is the one that is newest
//     at approval time.

import (
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// seedClassifiedDataset records a classification on the fixture's dataset. The
// upsert path does not carry `sensitivity` (it is a governance field, written by the
// governance endpoints), so the test writes the column directly and says so.
func seedClassifiedDataset(t *testing.T, fixture *versionPublishReconcilerFixture, level string) string {
	t.Helper()
	raw, ok := fixture.svc.Store.(repository.RawDBProvider)
	if !ok {
		t.Fatal("this test needs the gorm-backed store")
	}
	if _, err := raw.RawDB().Exec(
		`UPDATE rgx_dataset_link SET sensitivity = ? WHERE id = ?`, level, fixture.dataset.ID,
	); err != nil {
		t.Fatalf("store the classification: %v", err)
	}
	return level
}

// seedTrialRun records one completed retrieval-only run over the fixture's dataset
// with `judged` judgeable cases of which `hits` hit. The numbers are what the gate
// compares; everything else is the minimum a terminal run row needs to be readable.
func seedTrialRun(t *testing.T, fixture *versionPublishReconcilerFixture, id string, started time.Time, hits, judged int) {
	t.Helper()
	seedTrialRunFor(t, fixture, fixture.dataset.ID, id, started, hits, judged)
}

// seedTrialRunFor records a run over an arbitrary dataset, which is how a test puts a
// decoy in the table: a run of *another* dataset must never be the comparison.
func seedTrialRunFor(t *testing.T, fixture *versionPublishReconcilerFixture, datasetID, id string, started time.Time, hits, judged int) {
	t.Helper()
	runID := "run-" + id
	run := &model.TrialRun{
		ID: runID, TenantID: fixture.tenant.ID, IdempotencyKey: "idem-" + id,
		ScenarioTemplateID: "template-1", AssistantID: "assistant-1", AssistantKind: model.TrialAssistantKindChat,
		EvalSetID: "eval-set-1", EvalSetHash: "hash-1", PolicyHash: "policy-hash-1",
		Mode: model.TrialModeRetrievalOnly, ValidationScope: "retrieval_only",
		AuthoringSnapshot: "{}", DatasetIDs: `["` + datasetID + `"]`,
		Status: model.TrialRunCompleted, StartedAt: &started, CompletedAt: &started,
		CreatedAt: started, UpdatedAt: started, Actor: "admin",
	}
	if err := fixture.svc.Store.CreateTrialRun(fixture.ctx, run); err != nil {
		t.Fatalf("create trial run %s: %v", runID, err)
	}
	results := make([]model.TrialCaseResult, 0, judged)
	for index := 0; index < judged; index++ {
		hit := 0
		if index < hits {
			hit = 1
		}
		results = append(results, model.TrialCaseResult{
			ID: runID + "-case-" + decimalText(index), TenantID: fixture.tenant.ID, RunID: runID,
			CaseID:   "case-" + decimalText(index),
			Question: "does the retention period still read thirty days?",
			Returned: true, HitAtK: &hit, CreatedAt: started, UpdatedAt: started,
		})
	}
	if len(results) > 0 {
		if err := fixture.svc.Store.CreateTrialCaseResults(fixture.ctx, results); err != nil {
			t.Fatalf("create trial case results for %s: %v", runID, err)
		}
	}
}

// seedUnjudgeableTrialRun records a run whose golden questions carry no expected
// citation: every case has `hit_at_k = nil`, so the run has no rate at all. This is
// the shape the trial runner produces when the eval set has no expected documents.
func seedUnjudgeableTrialRun(t *testing.T, fixture *versionPublishReconcilerFixture, id string, started time.Time, cases int) {
	t.Helper()
	runID := "run-" + id
	run := &model.TrialRun{
		ID: runID, TenantID: fixture.tenant.ID, IdempotencyKey: "idem-" + id,
		ScenarioTemplateID: "template-1", AssistantID: "assistant-1", AssistantKind: model.TrialAssistantKindChat,
		EvalSetID: "eval-set-1", EvalSetHash: "hash-1", PolicyHash: "policy-hash-1",
		Mode: model.TrialModeRetrievalOnly, ValidationScope: "retrieval_only",
		AuthoringSnapshot: "{}", DatasetIDs: `["` + fixture.dataset.ID + `"]`,
		Status: model.TrialRunCompleted, StartedAt: &started, CompletedAt: &started,
		CreatedAt: started, UpdatedAt: started, Actor: "admin",
	}
	if err := fixture.svc.Store.CreateTrialRun(fixture.ctx, run); err != nil {
		t.Fatalf("create trial run %s: %v", runID, err)
	}
	results := make([]model.TrialCaseResult, 0, cases)
	for index := 0; index < cases; index++ {
		results = append(results, model.TrialCaseResult{
			ID: runID + "-case-" + decimalText(index), TenantID: fixture.tenant.ID, RunID: runID,
			CaseID:             "case-" + decimalText(index),
			Question:           "which policy applies?",
			Returned:           true,
			HitUndefinedReason: "no_expected_citations",
			CreatedAt:          started, UpdatedAt: started,
		})
	}
	if len(results) > 0 {
		if err := fixture.svc.Store.CreateTrialCaseResults(fixture.ctx, results); err != nil {
			t.Fatalf("create trial case results for %s: %v", runID, err)
		}
	}
}

func decimalText(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

// A dataset whose citations are already redacted at answer time must not grow
// automatically: the queue row asks a person, and the person's yes publishes.
func TestAClassifiedDatasetAsksForAPersonAndAnApprovalReleasesIt(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Confidential Dataset")
	seedClassifiedDataset(t, fixture, "confidential")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is sixty days.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)

	item := queueItemFor(t, fixture, fixture.new.ID)
	if item.Gate == nil {
		t.Fatal("the queue row carries no gate report")
	}
	sensitivity, ok := item.Gate.Check(model.DocumentGateSensitivity)
	if !ok || sensitivity.Status != model.DocumentGateAdvisory {
		t.Fatalf("a confidential dataset must raise an advisory sensitivity row, got %+v", sensitivity)
	}
	if item.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %q, want %q (an advisory is exactly 'a human is being asked')",
			item.BlockedReason, model.PublishBlockedNeedsReview)
	}
	outcome := requestPublish(t, fixture)
	if outcome.Intent == nil || outcome.Intent.State != model.VersionPublishBlocked {
		t.Fatalf("a confidential dataset published without a person: %+v", outcome)
	}
	if outcome.Intent.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %q, want needs_review", outcome.Intent.BlockedReason)
	}
	if !strings.Contains(outcome.Intent.BlockedDetail, model.DocumentGateSensitivity) {
		t.Fatalf("the refusal must name the check that raised it, got %q", outcome.Intent.BlockedDetail)
	}
	// `can_decide` is a reading about the *open intent*, not about the reason alone: it
	// only becomes true once the request exists and is blocked, which is what makes the
	// queue row offer the decision form. Asking for it before the request would be
	// asking the row to offer a decision on an intent nobody has filed.
	if blocked := queueItemFor(t, fixture, fixture.new.ID); !blocked.CanDecide {
		t.Fatal("a confidential dataset is a decision, not a wedge: the blocked row must offer the decision")
	}

	decision, err := fixture.svc.DecidePublishIntent(fixture.ctx, fixture.tenant.ID, "admin", fixture.logical.ID,
		outcome.Intent.ID, PublishIntentDecisionInput{Decision: PublishDecisionApprove, Reason: "the new retention period is the approved policy"})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decision.Published == nil {
		t.Fatal("the approval did not publish the revision")
	}
	// The report the approver was handed carries the same advisory row: the decision
	// was made against the classification, not in ignorance of it.
	if decision.Gate == nil {
		t.Fatal("the decision response carries no gate report")
	}
	if row, ok := decision.Gate.Check(model.DocumentGateSensitivity); !ok || row.Status != model.DocumentGateAdvisory {
		t.Fatalf("the approval report lost the sensitivity row: %+v", row)
	}
}

// The comparison is between the newest run and the revision under judgement. The same
// two runs answer differently for two revisions, which is the whole point of carrying
// the revision's creation time into the evidence rather than into the loader.
func TestTheRetrievalRowComparesTheRunWithTheRevisionItJudges(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Retrieval Runs")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is thirty days.", "Access requires owner approval.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)
	seedTrialRun(t, fixture, "older", time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC), 80, 100)
	seedTrialRun(t, fixture, "newer", time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC), 72, 100)
	// A decoy: another dataset's perfect run, started last. If the reader forgot to filter
	// by dataset, this row would become the "newer" side and the drop would read as a rise.
	seedTrialRunFor(t, fixture, "another-dataset", "decoy", time.Date(2026, 2, 9, 9, 0, 0, 0, time.UTC), 100, 100)

	// The fixture's revision is created "now", i.e. after both runs: neither run can
	// have retrieved it, so the row must not claim a regression.
	item := queueItemFor(t, fixture, fixture.new.ID)
	retrieval, ok := item.Gate.Check(model.DocumentGateRetrievalRegress)
	if !ok || retrieval.Status != model.DocumentGateSkipped {
		t.Fatalf("a run started before the revision must be skipped, got %+v", retrieval)
	}
	if !strings.Contains(retrieval.Detail, "run-newer") {
		t.Fatalf("the skip must name the run it refused to use, got %q", retrieval.Detail)
	}

	// Move the newest run past the revision's creation: the same two rates now describe
	// this revision, and an eight-point drop asks for a person.
	raw, ok := fixture.svc.Store.(repository.RawDBProvider)
	if !ok {
		t.Fatal("this test needs the gorm-backed store")
	}
	after := time.Now().UTC().Add(time.Hour)
	if _, err := raw.RawDB().Exec(
		`UPDATE rgx_trial_run SET started_at = ?, created_at = ? WHERE id = ?`, after, after, "run-newer",
	); err != nil {
		t.Fatalf("move the newest run: %v", err)
	}

	item = queueItemFor(t, fixture, fixture.new.ID)
	retrieval, ok = item.Gate.Check(model.DocumentGateRetrievalRegress)
	if !ok || retrieval.Status != model.DocumentGateAdvisory {
		t.Fatalf("an eight-point drop after the revision must be advisory, got %+v", retrieval)
	}
	for _, want := range []string{"run-newer", "run-older", "8.0 points"} {
		if !strings.Contains(retrieval.Detail, want) {
			t.Fatalf("detail %q is missing %q", retrieval.Detail, want)
		}
	}
	// The same pair, after the golden questions were edited between the two runs: the
	// rates still subtract, so the number would still look like a measurement. The eval
	// set hash is the only thing on the row that says the two runs answered two exams.
	if _, err := raw.RawDB().Exec("UPDATE rgx_trial_run SET eval_set_hash = ? WHERE id = ?", "hash-newer", "run-newer"); err != nil {
		t.Fatalf("rewrite the newer run's eval set hash: %v", err)
	}
	edited := queueItemFor(t, fixture, fixture.new.ID)
	editedRetrieval, ok := edited.Gate.Check(model.DocumentGateRetrievalRegress)
	if !ok || editedRetrieval.Status != model.DocumentGateSkipped {
		t.Fatalf("two runs of different eval sets must not be subtracted, got %+v", editedRetrieval)
	}
	if !strings.Contains(editedRetrieval.Detail, "hash-newer") || !strings.Contains(editedRetrieval.Detail, "hash-1") {
		t.Fatalf("the edited pair must print both hashes, got %q", editedRetrieval.Detail)
	}

	// Retrieval regression sits before the ACL row and after parse integrity in the
	// priority order, but the row it surfaces must be the *review* one: the operator's
	// next action is "read both runs and decide", not "fix the parser".
	if item.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %q, want %q", item.BlockedReason, model.PublishBlockedNeedsReview)
	}
	// The refusal a person can settle, not a hard block: an approval is the release a
	// retrieval regression asks for, which is why the row carries `needs_review` and not
	// a reason `PublishBlockedReasonOverridable` would reject.
	if !model.PublishBlockedReasonOverridable(item.BlockedReason) {
		t.Fatalf("reason %q must be overridable: reading both runs is a decision", item.BlockedReason)
	}
}

// A run whose golden questions carry no expected citation has no hit rate at all
// (`hit_at_k` is nil). It must not become the newer side of the comparison as a
// confident 0%, and it must not silently fall back to an older run either: the gate's
// answer is that there is no rate here.
func TestARunThatJudgedNothingIsNotAZeroPercent(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Gate Unjudgeable Run")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc, "Retention is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc, "Retention is sixty days.")
	setVersionStage(t, fixture.svc, fixture.ctx, fixture.new, model.DocumentStageReady)
	seedTrialRun(t, fixture, "older", time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC), 80, 100)
	// Ten cases, none of them judgeable: a run that returned evidence but whose golden
	// questions name no expected document.
	// Started *after* the revision, so the "a run from before this revision cannot judge
	// it" skip cannot be the reason this row is not an advisory. Ten cases, none of them
	// judgeable: the run returned evidence but its golden questions name no expected
	// document.
	seedUnjudgeableTrialRun(t, fixture, "newer", time.Now().UTC().Add(time.Hour), 10)

	item := queueItemFor(t, fixture, fixture.new.ID)
	retrieval, ok := item.Gate.Check(model.DocumentGateRetrievalRegress)
	if !ok || retrieval.Status != model.DocumentGateSkipped {
		t.Fatalf("a run with no judgeable case must not become the newer side of the comparison, got %+v", retrieval)
	}
	// The run that does have a rate is the one that was read, and it has nothing to be
	// compared against; the unjudgeable run is not silently entered as 0%.
	if !strings.Contains(retrieval.Detail, "run-older") {
		t.Fatalf("the readable run must be the one measured, got %q", retrieval.Detail)
	}
	// `80.0%` contains `0.0%` as a substring: the assertion has to name the position.
	if strings.Contains(retrieval.Detail, "run-newer") || strings.Contains(retrieval.Detail, "to 0.0%") || strings.Contains(retrieval.Detail, "(0.0%") {
		t.Fatalf("the unjudgeable run must not appear as a rate, got %q", retrieval.Detail)
	}
}

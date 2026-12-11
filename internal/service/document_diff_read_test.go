package service

// ScenarioID: SC-306-P1C
//
// M1 / N-01: the read path that answers "what changed between these two revisions".
// The four ways it could look right while being wrong:
//
//  1. it silently reports the stored preview (which compares a revision with whatever
//     was active at publish time, not with the revision the reader picked);
//  2. it writes the summary it computed into `diff_summary_json`, overwriting the
//     evidence an approver acted on;
//  3. it turns an unreadable engine into an empty comparison, which reads as "nothing
//     changed — safe to approve";
//  4. it lets a revision of another document into the comparison.

import (
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func TestInspectingTwoRevisionsComparesTheirCurrentChunkSetsWithoutStoringIt(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Inspect Diff")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc,
		"The retention period is thirty days.", "Access requires owner approval.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"The retention period is ninety days.", "Access requires owner approval.",
		"Audit logs are reviewed every quarter.")

	summary, err := fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.previous.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("inspect diff: %v", err)
	}
	if summary.Status != model.DocumentDiffComputed {
		t.Fatalf("diff status = %q (%s), want computed", summary.Status, summary.Reason)
	}
	if summary.PreviousVersionID != fixture.previous.ID || summary.NewVersionID != fixture.new.ID {
		t.Fatalf("diff names the wrong revisions: previous=%s new=%s", summary.PreviousVersionID, summary.NewVersionID)
	}
	chunks := summary.Chunks
	if chunks.Previous != 2 || chunks.Current != 3 {
		t.Fatalf("diff denominators = %d/%d, want 2/3", chunks.Previous, chunks.Current)
	}
	if chunks.Unchanged != 1 || chunks.Modified != 1 || chunks.Added != 1 || chunks.Removed != 0 {
		t.Fatalf("chunk classification = %+v, want 1 unchanged, 1 modified, 1 added", chunks)
	}

	// The read path must leave both rows exactly as it found them: `diff_summary_json`
	// belongs to the publish/approval path, and a page someone merely opened must not
	// rewrite the evidence that path recorded.
	for _, version := range []*model.DocumentVersion{fixture.previous, fixture.new} {
		stored, err := fixture.svc.Store.GetDocumentVersion(fixture.ctx, fixture.tenant.ID, version.ID)
		if err != nil {
			t.Fatalf("reload revision %s: %v", version.ID, err)
		}
		if stored.DiffSummaryJSON != "" {
			t.Fatalf("inspect stored a diff on revision %s: %q", version.ID, stored.DiffSummaryJSON)
		}
	}
}

func TestInspectingTheSamePairBackwardsSwapsAddedAndRemoved(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Inspect Diff Direction")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.previousDoc,
		"The retention period is thirty days.")
	seedDiffChunks(t, fixture.svc, fixture.dataset.RAGFlowDatasetID, fixture.newDoc,
		"The retention period is thirty days.", "Audit logs are reviewed every quarter.")

	forward, err := fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.previous.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("inspect forward diff: %v", err)
	}
	backward, err := fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.new.ID, fixture.previous.ID)
	if err != nil {
		t.Fatalf("inspect backward diff: %v", err)
	}
	// Direction is the caller's, and the answer has to follow it: a panel that always
	// reported the pair one way would label "removed" as "added" for half its readers.
	if forward.Chunks.Added != 1 || forward.Chunks.Removed != 0 {
		t.Fatalf("forward diff = +%d -%d, want +1 -0", forward.Chunks.Added, forward.Chunks.Removed)
	}
	if backward.Chunks.Added != 0 || backward.Chunks.Removed != 1 {
		t.Fatalf("backward diff = +%d -%d, want +0 -1", backward.Chunks.Added, backward.Chunks.Removed)
	}
}

func TestInspectingAnUnreadableEngineReportsUnavailableInsteadOfZero(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Inspect Diff Unavailable")
	fixture.svc.RAGFlow = failingChunksClient{Client: fixture.svc.RAGFlow}

	summary, err := fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.previous.ID, fixture.new.ID)
	if err != nil {
		t.Fatalf("an unreadable engine must not fail the read: %v", err)
	}
	if summary.Status != model.DocumentDiffUnavailable {
		t.Fatalf("diff status = %q, want unavailable", summary.Status)
	}
	if summary.Reason == "" {
		t.Fatal("an unavailable diff with no reason tells the operator nothing to fix")
	}
	// The counts must stay at zero *and* be labelled unavailable: printing them as a
	// computed 0/0 is the substitution this whole branch exists to prevent.
	if summary.Chunks.Added != 0 || summary.Chunks.Removed != 0 || summary.Chunks.Current != 0 {
		t.Fatalf("an unavailable diff carried counts: %+v", summary.Chunks)
	}
}

func TestInspectingRefusesARevisionAgainstItself(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Inspect Diff Self")
	_, err := fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, fixture.logical.ID, fixture.new.ID, fixture.new.ID)
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed error, got %T: %v", err, err)
	}
	if apiErr.Status != 400 || apiErr.Code != inspectDocumentDiffCode {
		t.Fatalf("error = %d/%d, want 400/%d", apiErr.Status, apiErr.Code, inspectDocumentDiffCode)
	}
}

func TestInspectingRefusesARevisionOfAnotherDocument(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "Inspect Diff Ownership")
	other, err := fixture.svc.CreateLogicalDocument(fixture.ctx, fixture.tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: fixture.dataset.ID, Name: "Inspect Diff Other", SourceURI: "connector:other",
	})
	if err != nil {
		t.Fatalf("create other logical document: %v", err)
	}
	// The revision exists and belongs to the same tenant, so a check that only asked
	// "is this a real revision" would happily compare two unrelated documents.
	_, err = fixture.svc.InspectDocumentVersionDiff(
		fixture.ctx, fixture.tenant.ID, other.ID, fixture.previous.ID, fixture.new.ID)
	var apiErr *httperr.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected a typed error, got %T: %v", err, err)
	}
	if apiErr.Status != 404 {
		t.Fatalf("error status = %d, want 404", apiErr.Status)
	}
}

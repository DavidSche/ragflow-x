package service

// ScenarioID: SC-306-P1A
//
// doc/306 §11.7: a source key maps to at most one logical document, and re-pointing
// it is a human decision. These cases pin the three ways that rule can be lost:
// re-registering silently re-points it, a `derived` guess starts routing on its own,
// or two datasets claim the same key.

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func seedLogicalDocument(t *testing.T, svc *Service, tenant, user, datasetID, name string) *model.LogicalDocument {
	t.Helper()
	document, err := svc.CreateLogicalDocument(context.Background(), tenant, user, LogicalDocumentInput{
		DatasetID: datasetID, Name: name,
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	return document
}

func TestSourceIdentityIsKeyedByHashAndNeverRePointsOnRetry(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	first := seedLogicalDocument(t, svc, tenant, user, datasetID, "Handbook A")
	second := seedLogicalDocument(t, svc, tenant, user, datasetID, "Handbook B")

	created, fresh, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetID, SourceIdentityInput{
		SourceKey: "s3:hr/handbook.docx", LogicalDocumentID: first.ID,
		Confidence: model.SourceIdentityConfidenceExact,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if !fresh || created.LogicalDocumentID != first.ID || created.Status != model.SourceIdentityActive {
		t.Fatalf("created mapping = %+v fresh=%v", created, fresh)
	}
	// Trailing whitespace is display noise, not a second key: the hash trims it, so a
	// scanner that pads the key cannot create a shadow mapping.
	again, fresh, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetID, SourceIdentityInput{
		SourceKey: " s3:hr/handbook.docx ", LogicalDocumentID: second.ID,
	})
	if err != nil {
		t.Fatalf("re-register: %v", err)
	}
	if fresh {
		t.Fatal("re-registering an existing key created a second row")
	}
	if again.ID != created.ID || again.LogicalDocumentID != first.ID {
		t.Fatalf("re-register re-pointed the key: %+v", again)
	}
	resolved, err := svc.ResolveSourceIdentity(ctx, tenant, datasetID, "s3:hr/handbook.docx")
	if err != nil || resolved == nil || resolved.LogicalDocumentID != first.ID {
		t.Fatalf("resolve = %+v err=%v", resolved, err)
	}
}

func TestSourceIdentityDerivedStartsPendingAndNeedsAConfirmation(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	target := seedLogicalDocument(t, svc, tenant, user, datasetID, "Handbook A")

	row, _, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetID, SourceIdentityInput{
		SourceKey: "drive:abc123", LogicalDocumentID: target.ID,
		Confidence: model.SourceIdentityConfidenceDerived, Reason: "filename matched",
	})
	if err != nil {
		t.Fatalf("register derived: %v", err)
	}
	if row.Status != model.SourceIdentityPending {
		t.Fatalf("derived mapping status = %q, want pending", row.Status)
	}
	// A pending mapping must not route: the whole point of `derived` is that it is a
	// guess, and a guess that answers a query is a corrupted answer.
	if resolved, err := svc.ResolveSourceIdentity(ctx, tenant, datasetID, "drive:abc123"); err != nil || resolved != nil {
		t.Fatalf("pending mapping routed: %+v err=%v", resolved, err)
	}
	confirmed, err := svc.ConfirmSourceIdentity(ctx, tenant, user, row.ID, SourceIdentityConfirmInput{
		LogicalDocumentID: target.ID, Reason: "checked the file id",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if confirmed.Status != model.SourceIdentityActive ||
		confirmed.Confidence != model.SourceIdentityConfidenceExact ||
		confirmed.ConfirmedBy != user {
		t.Fatalf("confirmed mapping = %+v", confirmed)
	}
	if resolved, err := svc.ResolveSourceIdentity(ctx, tenant, datasetID, "drive:abc123"); err != nil || resolved == nil {
		t.Fatalf("confirmed mapping did not route: %+v err=%v", resolved, err)
	}
}

func TestSourceIdentityCannotCrossDatasets(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetA := createKnowledgeStrategyDataset(t, svc, tenant, project)
	datasetB := createKnowledgeStrategyDatasetNamed(t, svc, tenant, project, "Handbook B")
	documentA := seedLogicalDocument(t, svc, tenant, user, datasetA, "A")
	documentB := seedLogicalDocument(t, svc, tenant, user, datasetB, "B")

	if _, _, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetA, SourceIdentityInput{
		SourceKey: "s3:a", LogicalDocumentID: documentB.ID,
	}); err == nil {
		t.Fatal("a mapping in dataset A was allowed to point at dataset B's document")
	}
	row, _, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetA, SourceIdentityInput{
		SourceKey: "s3:a", LogicalDocumentID: documentA.ID,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := svc.ConfirmSourceIdentity(ctx, tenant, user, row.ID, SourceIdentityConfirmInput{
		LogicalDocumentID: documentB.ID, Reason: "move it",
	}); err == nil {
		t.Fatal("confirmation moved the mapping across datasets")
	}
}

func TestSourceIdentityDisableKeepsTheFactAndStopsRouting(t *testing.T) {
	ctx := context.Background()
	svc := newToolRegistryService(t)
	tenant, user, project := id.New(), id.New(), id.New()
	datasetID := createKnowledgeStrategyDataset(t, svc, tenant, project)
	document := seedLogicalDocument(t, svc, tenant, user, datasetID, "Handbook A")
	row, _, err := svc.RegisterSourceIdentity(ctx, tenant, user, datasetID, SourceIdentityInput{
		SourceKey: "s3:hr/a.docx", LogicalDocumentID: document.ID,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	disabled, err := svc.DisableSourceIdentity(ctx, tenant, user, row.ID, SourceIdentityDisableInput{
		Reason: "source retired",
	})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if disabled.Status != model.SourceIdentityDisabled {
		t.Fatalf("status = %q", disabled.Status)
	}
	// The row survives (an audit needs it) but does not route.
	if resolved, err := svc.ResolveSourceIdentity(ctx, tenant, datasetID, "s3:hr/a.docx"); err != nil || resolved != nil {
		t.Fatalf("disabled mapping routed: %+v err=%v", resolved, err)
	}
	rows, total, err := svc.ListSourceIdentities(ctx, tenant, datasetID, repository.SourceIdentityFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].Status != model.SourceIdentityDisabled {
		t.Fatalf("list = %d rows total=%d", len(rows), total)
	}
}

// TestFailedRevisionCanBeRepublished: doc/306 §5.3 keeps `failed` as a lifecycle
// value, not a tombstone. A failed revision that can never leave `failed` can only be
// replaced by hand, which is how a document ends up with no revision at all.
func TestFailedRevisionCanBeRepublished(t *testing.T) {
	cases := []struct {
		from, to string
		want     bool
	}{
		{model.DocumentVersionFailed, model.DocumentVersionPublishing, true},
		{model.DocumentVersionFailed, model.DocumentVersionArchived, true},
		// The retry edge (doc/306 line 583): a failed revision has to become publishable
		// again without a second revision being created to replace it. It is not a
		// bypass — the publish request re-runs the gate, and a revision whose stage is
		// still `failed` is refused with a reason no approval can override.
		{model.DocumentVersionFailed, model.DocumentVersionDraft, true},
		{model.DocumentVersionFailed, model.DocumentVersionActive, false},
		{model.DocumentVersionDraft, model.DocumentVersionFailed, true},
		{model.DocumentVersionPublishing, model.DocumentVersionFailed, true},
		{model.DocumentVersionActive, model.DocumentVersionFailed, false},
	}
	for _, tc := range cases {
		if got := documentVersionTransitionAllowed(tc.from, tc.to); got != tc.want {
			t.Errorf("transition %s→%s = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

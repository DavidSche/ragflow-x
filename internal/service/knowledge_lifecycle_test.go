package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type failingListDocumentsClient struct {
	ragflow.Client
	failingDatasetID string
}

func (c *failingListDocumentsClient) ListDocuments(ctx context.Context, datasetID string) ([]ragflow.Document, error) {
	if datasetID == c.failingDatasetID {
		return nil, errors.New("engine unavailable")
	}
	return c.Client.ListDocuments(ctx, datasetID)
}

func TestKnowledgeLifecycleCaseFlowAndRetrievalControl(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "lifecycle-ds")
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.svc.Store.GetDatasetLink(ctx, f.tenantID, ds.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link missing: %v", err)
	}
	if _, err := f.svc.IndexAssetDependencies(ctx, f.tenantID); err != nil {
		t.Fatal(err)
	}
	created, err := f.svc.OpenKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		ChangeType: model.ChangeTypeUpdate, IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.State != model.CaseStateDetected || created.RowVersion != 1 || created.OpenMarker == nil {
		t.Fatalf("unexpected created case: %+v", created)
	}
	replay, err := f.svc.OpenKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		ChangeType: model.ChangeTypeUpdate, IdempotencyKey: "idem-1",
	})
	if err != nil || replay.ID != created.ID {
		t.Fatalf("idempotency replay failed: %+v %v", replay, err)
	}
	if _, err := f.svc.OpenKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		ChangeType: model.ChangeTypeUpdate,
	}); err == nil {
		t.Fatal("expected open case conflict")
	}
	analyzed, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, created.RowVersion)
	if err != nil {
		t.Fatal(err)
	}
	if analyzed.State != model.CaseStateImpactPending || analyzed.ImpactLevel == model.ImpactLevelUnknown {
		t.Fatalf("unexpected analyzed case: %+v", analyzed)
	}
	if _, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, created.RowVersion); err == nil {
		t.Fatal("expected stale row_version conflict")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41180 {
		t.Fatalf("expected 41180, got %v", err)
	}
	validated, err := f.svc.RequestKnowledgeValidationGate(ctx, f.tenantID, f.adminID, created.ID, analyzed.RowVersion, "pass", "")
	if err != nil {
		t.Fatal(err)
	}
	if validated.State != model.CaseStateApprovalPending || validated.ValidationCoverage != "no_eval_coverage" {
		t.Fatalf("unexpected validated case: %+v", validated)
	}
	cancelled, err := f.svc.CancelKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, validated.RowVersion, "withdrawn")
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State != model.CaseStateCancelled || cancelled.OpenMarker != nil || cancelled.CloseReason == nil {
		t.Fatalf("unexpected cancelled case: %+v", cancelled)
	}

	retire, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		SourceEventID: "retire-request",
	})
	if err != nil {
		t.Fatal(err)
	}
	if retire.State != model.CaseStateRetirementPending || retire.RetirementRequestID == "" {
		t.Fatalf("unexpected retirement case: %+v", retire)
	}
	if err := f.svc.EnforceRetrievalControls(ctx, f.tenantID, []string{ds.ID, link.RAGFlowDatasetID}); err == nil {
		t.Fatal("expected blocked dataset retrieval refusal")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 42263 {
		t.Fatalf("expected 42263, got %v", err)
	}
	if _, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, retire.RowVersion); err == nil {
		t.Fatal("expected cleanup verification prerequisite")
	}
	control, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || control == nil {
		t.Fatalf("retrieval control missing: %v", err)
	}
	if err := f.svc.Store.UpdateRetrievalControlCleanup(ctx, f.tenantID, control.ID, model.CleanupVerified, "", 1); err != nil {
		t.Fatal(err)
	}
	confirmed, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, retire.RowVersion)
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.State != model.CaseStateRetired || confirmed.CloseReason == nil || *confirmed.CloseReason != model.CaseCloseReasonCompleted {
		t.Fatalf("unexpected confirmed case: %+v", confirmed)
	}
	if err := f.svc.ReleaseKnowledgeRetrievalControl(ctx, f.tenantID, f.adminID, control.ID, control.ControlSeq); err != nil {
		t.Fatal(err)
	}
	restored, err := f.svc.RestoreKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if restored.ChangeType != model.ChangeTypeRestore || restored.State != model.CaseStateDetected {
		t.Fatalf("unexpected restore case: %+v", restored)
	}
	rows, total, err := f.svc.ListKnowledgeChangeCases(ctx, f.tenantID, repository.ChangeCaseFilter{AssetID: ds.ID, StateGroup: "terminal"})
	if err != nil || total < 2 || len(rows) < 2 {
		t.Fatalf("terminal list unexpected: rows=%d total=%d err=%v", len(rows), total, err)
	}
}

func TestKnowledgeLifecycleRestorePublishReleasesControlAfterProbe(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "restore-ds")
	if err != nil {
		t.Fatal(err)
	}
	retire, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, SourceEventID: "retire-before-restore",
	})
	if err != nil {
		t.Fatal(err)
	}
	control, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || control == nil {
		t.Fatalf("control missing: %v", err)
	}
	if err := f.svc.Store.UpdateRetrievalControlCleanup(ctx, f.tenantID, control.ID, model.CleanupVerified, "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, retire.RowVersion); err != nil {
		t.Fatal(err)
	}
	restore, err := f.svc.RestoreKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, SourceEventID: "restore-request",
	})
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := f.svc.AuthorizeRestoreVerificationRead(ctx, f.tenantID, restore.ID, ds.ID, nil)
	if err != nil {
		t.Fatalf("controlled verification should be scoped and allowed: %v", err)
	}
	if len(allowed) != 0 {
		t.Fatalf("dataset restore allowed documents = %v, want dataset-wide", allowed)
	}
	if _, err := f.svc.AuthorizeRestoreVerificationRead(ctx, f.tenantID, restore.ID, "other-dataset", nil); err == nil {
		t.Fatal("controlled verification must reject an out-of-scope dataset")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 42263 {
		t.Fatalf("expected 42263, got %v", err)
	}
	analyzed, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, restore.ID, restore.RowVersion)
	if err != nil {
		t.Fatal(err)
	}
	validated, err := f.svc.RequestKnowledgeValidationGate(ctx, f.tenantID, f.adminID, analyzed.ID, analyzed.RowVersion, "pass", "")
	if err != nil {
		t.Fatal(err)
	}
	ready, err := f.svc.DecideKnowledgeChangeApproval(ctx, f.tenantID, f.adminID, validated.ID, validated.RowVersion, model.CaseStatePublishPending, "")
	if err != nil {
		t.Fatal(err)
	}
	published, err := f.svc.ExecuteKnowledgeChangePublish(ctx, f.tenantID, f.adminID, ready.ID, ready.RowVersion, "restore approved")
	if err != nil {
		t.Fatalf("restore publish failed: %v", err)
	}
	if published.State != model.CaseStatePublished || published.CloseReason == nil || *published.CloseReason != model.CaseCloseReasonCompleted {
		t.Fatalf("unexpected restore publish case: %+v", published)
	}
	if err := f.svc.EnforceRetrievalControls(ctx, f.tenantID, []string{ds.ID}); err != nil {
		t.Fatalf("restored dataset should be retrievable after probe: %v", err)
	}
}

func TestKnowledgeLifecycleRestoreProbeFailureReblocksAsset(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "restore-probe-fail-ds")
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.svc.Store.GetDatasetLink(ctx, f.tenantID, ds.ID)
	if err != nil || link == nil || link.RAGFlowDatasetID == "" {
		t.Fatalf("dataset link missing: %v", err)
	}
	retire, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, SourceEventID: "probe-retire",
	})
	if err != nil {
		t.Fatal(err)
	}
	control, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || control == nil {
		t.Fatalf("control missing: %v", err)
	}
	if err := f.svc.Store.UpdateRetrievalControlCleanup(ctx, f.tenantID, control.ID, model.CleanupVerified, "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, retire.RowVersion); err != nil {
		t.Fatal(err)
	}
	restore, err := f.svc.RestoreKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, SourceEventID: "probe-restore",
	})
	if err != nil {
		t.Fatal(err)
	}
	analyzed, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, restore.ID, restore.RowVersion)
	if err != nil {
		t.Fatal(err)
	}
	validated, err := f.svc.RequestKnowledgeValidationGate(ctx, f.tenantID, f.adminID, analyzed.ID, analyzed.RowVersion, "pass", "")
	if err != nil {
		t.Fatal(err)
	}
	ready, err := f.svc.DecideKnowledgeChangeApproval(ctx, f.tenantID, f.adminID, validated.ID, validated.RowVersion, model.CaseStatePublishPending, "")
	if err != nil {
		t.Fatal(err)
	}
	f.svc.RAGFlow = &failingListDocumentsClient{Client: f.svc.RAGFlow, failingDatasetID: link.RAGFlowDatasetID}
	if _, err := f.svc.ExecuteKnowledgeChangePublish(ctx, f.tenantID, f.adminID, ready.ID, ready.RowVersion, "restore probe fail"); err == nil {
		t.Fatal("expected restore probe failure")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 42263 {
		t.Fatalf("expected 42263, got %v", err)
	}
	if err := f.svc.EnforceRetrievalControls(ctx, f.tenantID, []string{ds.ID}); err == nil {
		t.Fatal("failed probe must leave the dataset blocked")
	}
}

func TestKnowledgeLifecycleBlocksRetrievalTestAndReportFreeze(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "blocked-ds")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		SourceEventID: "blocked-retire",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.TestDatasetRetrieval(ctx, f.adminID, TenantScope{Kind: TenantScopeCurrent, ActorTenantID: f.tenantID, TargetTenantID: f.tenantID, AllowedTenantIDs: []string{f.tenantID}}, ds.ID, DatasetRetrievalTestInput{Question: "q"}); err == nil {
		t.Fatal("expected blocked retrieval test refusal")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 42263 {
		t.Fatalf("expected 42263, got %v", err)
	}
	if _, err := f.svc.freezeReportDatasets(ctx, f.tenantID, []CapabilityCheckDataset{{DatasetID: ds.ID, Role: "primary"}}); err == nil {
		t.Fatal("expected blocked report dataset freeze refusal")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 42263 {
		t.Fatalf("expected 42263, got %v", err)
	}
}

func TestAcceptKnowledgeChangeRisk(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "risk-ds")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(state, coverage string) *model.KnowledgeChangeCase {
		return seedLifecycleCase(t, f.svc, f.tenantID, model.LifecycleAssetTypeDataset, ds.ID+"-"+coverage+"-"+state,
			model.ChangeTypeUpdate, state, func(c *model.KnowledgeChangeCase) {
				c.ValidationCoverage = coverage
			})
	}

	base := seed(model.CaseStateValidationPending, "no_eval_coverage")
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.operator.ID, base.ID, base.RowVersion, "risk"); err == nil {
		t.Fatal("operator must not accept risk")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Status != 403 || hErr.Code != 40300 {
		t.Fatalf("expected 403/40300, got %v", err)
	}
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, base.ID, base.RowVersion, "   "); err == nil {
		t.Fatal("blank reason must be rejected")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 40090 {
		t.Fatalf("expected 40090, got %v", err)
	}
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, base.ID, base.RowVersion, strings.Repeat("险", 513)); err == nil {
		t.Fatal("overlong reason must be rejected")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 40090 {
		t.Fatalf("expected 40090, got %v", err)
	}
	accepted, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, base.ID, base.RowVersion, "  accepted risk  ")
	if err != nil {
		t.Fatal(err)
	}
	if accepted.State != model.CaseStateApprovalPending || accepted.RiskAcceptedBy == nil || *accepted.RiskAcceptedBy != f.adminID ||
		accepted.RiskAcceptedAt == nil || accepted.RiskAcceptanceReason == nil || *accepted.RiskAcceptanceReason != "accepted risk" ||
		accepted.RowVersion != base.RowVersion+1 {
		t.Fatalf("unexpected accepted case: %+v", accepted)
	}
	audits := governanceAuditsOf(t, f.svc, f.tenantID, "knowledge_change_case.risk_accept")
	if len(audits) != 1 || audits[0].ResourceID != base.ID || audits[0].Result != "SUCCESS" ||
		!strings.Contains(audits[0].DetailJSON, "accepted risk") || !strings.Contains(audits[0].DetailJSON, f.adminID) {
		t.Fatalf("unexpected risk audit: %+v", audits)
	}
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, base.ID, base.RowVersion, "stale"); err == nil {
		t.Fatal("stale version must be rejected")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41180 {
		t.Fatalf("expected 41180, got %v", err)
	}

	detected := seed(model.CaseStateDetected, "no_eval_coverage")
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, detected.ID, detected.RowVersion, "x"); err == nil {
		t.Fatal("detected state must reject risk acceptance")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41195 {
		t.Fatalf("expected 41195, got %v", err)
	}

	running := seed(model.CaseStateValidationPending, "evaluation_pending")
	kept, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, running.ID, running.RowVersion, "eval still running")
	if err != nil {
		t.Fatal(err)
	}
	if kept.State != model.CaseStateValidationPending || kept.RiskAcceptedBy == nil {
		t.Fatalf("in-flight evaluation must keep validation_pending: %+v", kept)
	}

	pending := seed(model.CaseStateApprovalPending, "evaluation_reference")
	still, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, pending.ID, pending.RowVersion, "approval blocked by newer precheck")
	if err != nil {
		t.Fatal(err)
	}
	if still.State != model.CaseStateApprovalPending || still.RiskAcceptedBy == nil {
		t.Fatalf("approval_pending should remain approval_pending: %+v", still)
	}
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, f.tenantID, f.adminID, "missing-case", 1, "x"); err == nil {
		t.Fatal("missing case must be rejected")
	}
	if _, err := f.svc.AcceptKnowledgeChangeRisk(ctx, "other-tenant", f.adminID, base.ID, accepted.RowVersion, "x"); err == nil {
		t.Fatal("cross-tenant case must not be found")
	}
}

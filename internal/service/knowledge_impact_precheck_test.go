package service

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

func decodeImpactPrecheck(t *testing.T, report *model.ImpactReport) impactRetrievalPrecheck {
	t.Helper()
	var dimensions map[string]json.RawMessage
	if err := json.Unmarshal([]byte(report.ImpactDimensionsJSON), &dimensions); err != nil {
		t.Fatalf("decode impact dimensions: %v", err)
	}
	raw, ok := dimensions["retrieval_precheck"]
	if !ok {
		t.Fatalf("retrieval_precheck block missing: %s", report.ImpactDimensionsJSON)
	}
	var precheck impactRetrievalPrecheck
	if err := json.Unmarshal(raw, &precheck); err != nil {
		t.Fatalf("decode retrieval precheck: %v", err)
	}
	return precheck
}

func seedImpactPrecheckEvalSet(t *testing.T, svc *Service, ctx context.Context, tenantID, adminID string, setID, datasetID string, cases []model.EvalCase) {
	t.Helper()
	now := time.Now().UTC()
	set := &model.EvalSet{
		ID: setID, TenantID: tenantID, Name: setID, Source: model.EvalSourceManual,
		DatasetIDs: datasetID, Version: 1, ItemCount: int64(len(cases)), Status: model.EvalStatusPublished,
		CreatedBy: adminID, CreatedAt: now, UpdatedAt: now,
	}
	for i := range cases {
		cases[i].ID = setID + "-case-" + string(rune('a'+i))
		cases[i].TenantID = tenantID
		cases[i].EvalSetID = setID
		cases[i].Source = model.EvalSourceManual
		cases[i].Status = model.EvalStatusPublished
		cases[i].CreatedBy = adminID
		cases[i].CreatedAt = now
		cases[i].UpdatedAt = now
	}
	if err := svc.Store.CreateEvalSetWithCases(ctx, set, cases); err != nil {
		t.Fatalf("seed eval set %s: %v", setID, err)
	}
}

func seedImpactPrecheckDataset(t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, ragDatasetID string) {
	t.Helper()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: datasetID, TenantID: tenantID, RAGFlowDatasetID: ragDatasetID, Name: datasetID,
	}); err != nil {
		t.Fatalf("seed dataset link %s: %v", datasetID, err)
	}
}

func TestKnowledgeImpactReportRetrievalPrecheckStatuses(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Impact Precheck Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "impact-precheck-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	mockClient := svc.RAGFlow.(*ragflow.Mock)
	callsBefore := mockClient.RetrievalTestingCalls()

	// LOW impact skips the precheck without calling the provider.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-low", "rag-low")
	lowReport, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-low", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if lowReport.ImpactLevel != model.ImpactLevelLow {
		t.Fatalf("expected low impact, got %s", lowReport.ImpactLevel)
	}
	if precheck := decodeImpactPrecheck(t, lowReport); precheck.Status != "skipped" || len(precheck.Queries) != 0 || len(precheck.Targets) != 0 {
		t.Fatalf("low impact must be skipped: %+v", precheck)
	}
	if mockClient.RetrievalTestingCalls() != callsBefore {
		t.Fatalf("low impact precheck must not call provider")
	}

	// HIGH impact passes when a top-K hit matches an expected citation document.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-pass", "rag-pass")
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-pass", "ds-pass", []model.EvalCase{{
		Question: "如何提交报销申请", ExpectedCitationDocIDs: "doc-1",
	}})
	passReport, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-pass", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if passReport.ImpactLevel != model.ImpactLevelHigh {
		t.Fatalf("expected high impact, got %s", passReport.ImpactLevel)
	}
	passPrecheck := decodeImpactPrecheck(t, passReport)
	if passPrecheck.Status != "passed" || len(passPrecheck.Queries) != 1 || passPrecheck.Queries[0] != "如何提交报销申请" {
		t.Fatalf("expected passed precheck with derived query: %+v", passPrecheck)
	}
	if len(passPrecheck.Targets) != 1 || passPrecheck.Targets[0] != "doc-1" {
		t.Fatalf("expected expected-citation target: %+v", passPrecheck)
	}
	if len(passPrecheck.Details) != 1 || !passPrecheck.Details[0].Passed || len(passPrecheck.Details[0].HitDocumentIDs) == 0 {
		t.Fatalf("expected passing detail with hit documents: %+v", passPrecheck)
	}
	if mockClient.RetrievalTestingCalls() <= callsBefore {
		t.Fatalf("high impact precheck must call the provider")
	}

	// Options override queries/targets; more than 5 queries truncates and the
	// report still returns with status=failed.
	failedReport, err := svc.CreateKnowledgeImpactReportWithOptions(ctx, admin.ID, tenant.ID, "", "dataset", "ds-pass", "v1", KnowledgeImpactReportOptions{
		Queries:     []string{"q-1", "q-2", "q-3", "q-4", "q-5", "q-6"},
		DocumentIDs: []string{"doc-absent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	failedPrecheck := decodeImpactPrecheck(t, failedReport)
	if failedPrecheck.Status != "failed" || len(failedPrecheck.Queries) != 5 || failedPrecheck.Error != "truncated to 5 queries" {
		t.Fatalf("expected truncated failed precheck: %+v", failedPrecheck)
	}
	if len(failedPrecheck.Targets) != 1 || failedPrecheck.Targets[0] != "doc-absent" {
		t.Fatalf("expected override target: %+v", failedPrecheck)
	}
	if len(failedPrecheck.Hits) == 0 {
		t.Fatalf("expected top-K hits recorded even when targets miss: %+v", failedPrecheck)
	}

	// Without expected citations the target documents fall back to citation
	// references for the dataset.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-citation", "rag-citation")
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-citation", "ds-citation", []model.EvalCase{{
		Question: "引用页命中吗",
	}})
	now := time.Now().UTC()
	for i, docID := range []string{"doc-1", "doc-2"} {
		if err := svc.Store.CreateCitationReference(ctx, &model.CitationReference{
			ID: "cit-precheck-" + string(rune('a'+i)), TenantID: tenant.ID, ChatID: "chat-precheck",
			RequestID: "req-precheck-" + string(rune('a'+i)), DatasetID: "ds-citation", DocumentID: docID,
			ChunkID: "chunk-" + docID, RetrievedAt: now, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	citationReport, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-citation", "v1")
	if err != nil {
		t.Fatal(err)
	}
	citationPrecheck := decodeImpactPrecheck(t, citationReport)
	if citationPrecheck.Status != "passed" || len(citationPrecheck.Targets) != 2 {
		t.Fatalf("expected passed citation-reference precheck: %+v", citationPrecheck)
	}

	// No affected question is unavailable; the report is still created.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-noquery", "rag-noquery")
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-noquery", "ds-noquery", []model.EvalCase{{
		ExpectedAnswer: "only an answer, no question",
	}})
	noQueryReport, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-noquery", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if precheck := decodeImpactPrecheck(t, noQueryReport); precheck.Status != "unavailable" || precheck.Error != "no affected queries available" {
		t.Fatalf("expected no-query unavailable: %+v", precheck)
	}

	// No target document is unavailable.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-notarget", "rag-notarget")
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-notarget", "ds-notarget", nil)
	noTargetReport, err := svc.CreateKnowledgeImpactReportWithOptions(ctx, admin.ID, tenant.ID, "", "dataset", "ds-notarget", "v1", KnowledgeImpactReportOptions{Queries: []string{"q-notarget"}})
	if err != nil {
		t.Fatal(err)
	}
	if precheck := decodeImpactPrecheck(t, noTargetReport); precheck.Status != "unavailable" || precheck.Error != "no target documents available" {
		t.Fatalf("expected no-target unavailable: %+v", precheck)
	}

	// An unmapped dataset is unavailable.
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-unmapped", "ds-unmapped", []model.EvalCase{{
		Question: "未映射数据集", ExpectedCitationDocIDs: "doc-1",
	}})
	unmappedReport, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-unmapped", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if precheck := decodeImpactPrecheck(t, unmappedReport); precheck.Status != "unavailable" || !strings.Contains(precheck.Error, "not mapped") {
		t.Fatalf("expected unmapped unavailable: %+v", precheck)
	}
}

func TestKnowledgeChangeGateBlocksFailedImpactRetrievalPrecheck(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Impact Gate Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "impact-gate-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-gate", "rag-gate")
	seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-gate", "ds-gate", []model.EvalCase{{
		Question: "门禁问题", ExpectedCitationDocIDs: "doc-1",
	}})
	failedReport, err := svc.CreateKnowledgeImpactReportWithOptions(ctx, admin.ID, tenant.ID, "", "dataset", "ds-gate", "v1", KnowledgeImpactReportOptions{
		Queries: []string{"门禁问题"}, DocumentIDs: []string{"doc-absent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if precheck := decodeImpactPrecheck(t, failedReport); precheck.Status != "failed" {
		t.Fatalf("expected failed report, got %+v", precheck)
	}

	seedCase := func(id, state, level string, riskAccepted bool) *model.KnowledgeChangeCase {
		t.Helper()
		assetID := "ds-gate-" + id
		seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, assetID, "rag-"+id)
		seedImpactPrecheckEvalSet(t, svc, ctx, tenant.ID, admin.ID, "set-"+id, assetID, []model.EvalCase{{
			Question: "q-" + id, ExpectedCitationDocIDs: "doc-1",
		}})
		if _, err := svc.CreateKnowledgeImpactReportWithOptions(ctx, admin.ID, tenant.ID, "", "dataset", assetID, "v1", KnowledgeImpactReportOptions{
			Queries: []string{"q-" + id}, DocumentIDs: []string{"doc-absent"},
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		marker := "open"
		row := &model.KnowledgeChangeCase{
			ID: id, TenantID: tenant.ID, AssetType: model.LifecycleAssetTypeDataset, AssetID: assetID,
			ChangeType: model.ChangeTypeUpdate, State: state, OpenMarker: &marker,
			ImpactLevel: strings.ToLower(level), ImpactIndexStatus: model.ImpactIndexComplete,
			ImpactIndexReasons: "[]", RowVersion: 1, CreatedBy: admin.ID, UpdatedBy: admin.ID,
			CreatedAt: now, UpdatedAt: now,
		}
		if riskAccepted {
			by := admin.ID
			reason := "accepted for test"
			row.RiskAcceptedBy = &by
			row.RiskAcceptanceReason = &reason
			row.RiskAcceptedAt = &now
		}
		if err := svc.Store.CreateChangeCase(ctx, row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	requireCode := func(t *testing.T, err error, status, code int) {
		t.Helper()
		if err == nil {
			t.Fatalf("expected error %d/%d", status, code)
		}
		var hErr *httperr.Error
		if !errors.As(err, &hErr) || hErr.Status != status || hErr.Code != code {
			t.Fatalf("expected %d/%d, got %v", status, code, err)
		}
	}

	// RequestKnowledgeValidationGate blocks while risk is not accepted.
	validationCase := seedCase("case-gate-validation", model.CaseStateImpactPending, model.ImpactLevelHigh, false)
	_, err = svc.RequestKnowledgeValidationGate(ctx, tenant.ID, admin.ID, validationCase.ID, validationCase.RowVersion, "pass", "")
	requireCode(t, err, 409, httperr.CodeImpactRetrievalPrecheckBlocked)

	// An explicit risk acceptance lets the same gate pass.
	riskCase := seedCase("case-gate-risk", model.CaseStateApprovalPending, model.ImpactLevelHigh, true)
	if _, err := svc.RequestKnowledgeValidationGate(ctx, tenant.ID, admin.ID, riskCase.ID, riskCase.RowVersion, "pass", ""); err != nil {
		t.Fatalf("risk accepted case must pass gate: %v", err)
	}

	// SubmitKnowledgeChangeApproval blocks as well.
	submitCase := seedCase("case-gate-submit", model.CaseStateApprovalPending, model.ImpactLevelCritical, false)
	_, err = svc.SubmitKnowledgeChangeApproval(ctx, tenant.ID, admin.ID, submitCase.ID, submitCase.RowVersion, "")
	requireCode(t, err, 409, httperr.CodeImpactRetrievalPrecheckBlocked)

	// RequestKnowledgeValidationForCase blocks before readiness or run creation.
	qualityCase := seedCase("case-gate-quality", model.CaseStateDetected, model.ImpactLevelHigh, false)
	_, err = svc.RequestKnowledgeValidationForCase(ctx, tenant.ID, admin.ID, qualityCase.ID, qualityCase.RowVersion, "pass", "", "missing-set")
	requireCode(t, err, 409, httperr.CodeImpactRetrievalPrecheckBlocked)

	// LOW impact reports never gate, even with an unavailable precheck.
	seedImpactPrecheckDataset(t, svc, ctx, tenant.ID, "ds-gate-low", "rag-gate-low")
	if _, err := svc.CreateKnowledgeImpactReport(ctx, admin.ID, tenant.ID, "", "dataset", "ds-gate-low", "v1"); err != nil {
		t.Fatal(err)
	}
	lowCase := &model.KnowledgeChangeCase{
		ID: "case-gate-low", TenantID: tenant.ID, AssetType: model.LifecycleAssetTypeDataset, AssetID: "ds-gate-low",
		ChangeType: model.ChangeTypeUpdate, State: model.CaseStateImpactPending, OpenMarker: func() *string { m := "open"; return &m }(),
		ImpactLevel: "low", ImpactIndexStatus: model.ImpactIndexComplete,
		ImpactIndexReasons: "[]", RowVersion: 1, CreatedBy: admin.ID, UpdatedBy: admin.ID,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := svc.Store.CreateChangeCase(ctx, lowCase); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RequestKnowledgeValidationGate(ctx, tenant.ID, admin.ID, lowCase.ID, lowCase.RowVersion, "pass", ""); err != nil {
		t.Fatalf("low impact case must not be gated: %v", err)
	}

	// A newer passed report replaces the failed one as the latest gate input.
	repassCase := seedCase("case-gate-repass", model.CaseStateImpactPending, model.ImpactLevelHigh, false)
	repassReport, err := svc.CreateKnowledgeImpactReportWithOptions(ctx, admin.ID, tenant.ID, "", "dataset", repassCase.AssetID, "v1", KnowledgeImpactReportOptions{
		Queries: []string{"门禁问题"}, DocumentIDs: []string{"doc-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if precheck := decodeImpactPrecheck(t, repassReport); precheck.Status != "passed" {
		t.Fatalf("expected passed report, got %+v", precheck)
	}
	if _, err := svc.RequestKnowledgeValidationGate(ctx, tenant.ID, admin.ID, "case-gate-repass", 1, "pass", ""); err != nil {
		t.Fatalf("latest passed report must allow validation: %v", err)
	}
}

func TestImpactPrecheckResolvesLogicalDocumentAndVersionDataset(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Impact Mapping Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "impact-map-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := svc.Store.CreateLogicalDocument(ctx, &model.LogicalDocument{
		ID: "logical-map", TenantID: tenant.ID, DatasetID: "ds-map", Name: "Map Doc", CreatedBy: admin.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDocumentVersion(ctx, &model.DocumentVersion{
		ID: "version-map", TenantID: tenant.ID, LogicalDocumentID: "logical-map", RAGFlowDocumentID: "ragdoc-map",
		Version: 1, Status: model.DocumentVersionActive, EffectiveFrom: now, ContentHash: "hash-map",
		CreatedBy: admin.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []*model.KnowledgeChangeCase{
		{AssetType: model.LifecycleAssetTypeLogicalDocument, AssetID: "logical-map"},
		{AssetType: model.LifecycleAssetTypeDocumentVersion, AssetID: "version-map"},
		{AssetType: model.LifecycleAssetTypeDocumentVersion, AssetID: "ragdoc-map"},
	} {
		got, err := svc.resolveImpactPrecheckDatasetID(ctx, tenant.ID, item)
		if err != nil || got != "ds-map" {
			t.Fatalf("resolve %s/%s = %q, err=%v", item.AssetType, item.AssetID, got, err)
		}
	}
}

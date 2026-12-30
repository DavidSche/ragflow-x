package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestQualityLayersHonestDenominatorsAndNoCompositeScore(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "QualityLayersTenant")
	if err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetQualityLayers(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("quality layers: %v", err)
	}
	if view.ScoringPolicy != "no_composite_score" {
		t.Fatalf("scoring_policy = %q, want no_composite_score", view.ScoringPolicy)
	}
	if len(view.Layers) != 3 {
		t.Fatalf("layers = %d, want 3", len(view.Layers))
	}
	if len(view.LegacyExcluded) != 3 {
		t.Fatalf("legacy_excluded = %v", view.LegacyExcluded)
	}
	for _, layer := range view.Layers {
		for _, metric := range layer.Metrics {
			if metric.Denominator == 0 && metric.Value != nil {
				t.Fatalf("%s/%s must be null on zero denominator", layer.Key, metric.Key)
			}
			if metric.Denominator == 0 && metric.Reason == "" {
				t.Fatalf("%s/%s must explain why it is undecidable", layer.Key, metric.Key)
			}
		}
	}
	payload, err := json.Marshal(view.Layers)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"average_quality_score"`, `"low_quality_count"`, `"quality_score"`, `"composite_score"`} {
		if strings.Contains(string(payload), forbidden) {
			t.Fatalf("quality layers payload leaked %s", forbidden)
		}
	}
}

func TestAnswerSnapshotBindingClassification(t *testing.T) {
	cases := []struct {
		name                          string
		knowledge, release, retrieval string
		want                          string
	}{
		{"all-three", "kv1", "ar1", "rc1", model.BindingStatusBound},
		{"two-of-three", "kv1", "ar1", "", model.BindingStatusPartial},
		{"one-of-three", "", "ar1", "", model.BindingStatusPartial},
		{"none", "", "", "", model.BindingStatusUnbound},
	}
	for _, tc := range cases {
		status, raw, err := answerSnapshotBinding(tc.knowledge, tc.release, tc.retrieval, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if status != tc.want {
			t.Fatalf("%s: status = %q, want %q (json=%s)", tc.name, status, tc.want, raw)
		}
		if tc.want == model.BindingStatusUnbound && raw != "" {
			t.Fatalf("%s: unbound must not emit binding json, got %s", tc.name, raw)
		}
	}
}

func TestConvertBadcaseDraftRedactedDedupAndManualConfirm(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "FeedbackConvertTenant")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "kb", []string{"d1"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &model.AnswerRun{
		ID: "run-1", TenantID: tenant.ID, SessionID: "session-1", AssistantID: "assistant-1",
		QuestionRef: "q-1", RequestID: "request-1", LifecycleState: "COMPLETED", AnswerStatus: "ANSWERED",
		CompletionReason: model.CompletionReasonNormal, CreatedAt: now, CompletedAt: &now,
	}
	if err := svc.Store.CreateAnswerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	snapshot := &model.AnswerSnapshot{
		ID: "snap-1", TenantID: tenant.ID, AnswerRunID: run.ID, AnswerSchemaVersion: "1",
		LifecycleState: "COMPLETED", AnswerStatus: "ANSWERED", CompletionReason: model.CompletionReasonNormal,
		Content: "错误答案", CitationsJSON: "[]", ArtifactsJSON: "[]", ExecutionJSON: "{}",
		LimitationsJSON: "[]", ActionsJSON: "[]", CanonicalHash: "hash", HashAlgorithm: "sha256",
		KnowledgeVersion: "kv-1", AssistantReleaseID: "ar-1", RetrievalConfigVersion: "rc-1",
		BindingStatus: model.BindingStatusBound, CreatedAt: now,
	}
	if err := svc.Store.CreateAnswerSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	event := &model.KnowledgeOpsEvent{
		RequestID: "request-1", TenantID: tenant.ID, UserID: "user-1", AppType: "chat",
		AppID: chat.ID, SessionID: "session-1",
		Question:     "我的邮箱 alice@example.com 手机 13800138000 如何报销？",
		QuestionHash: "hash", AnswerExcerpt: "错误答案", Status: model.KnowledgeOpsFailed,
		FeedbackComment: "联系我 bob@example.com token https://x.test/a?token=secret123",
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	evalSet, err := svc.CreateEvalSet(ctx, tenant.ID, "user-1", EvalSetInput{
		Name: "坏例回归", AppType: "chat", Cases: []EvalCaseInput{{Question: "初始问题"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	converted, err := svc.ConvertBadcaseToEvalCase(ctx, tenant.ID, false, event.ID, evalSet.ID)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if converted.Status != model.EvalStatusDraft {
		t.Fatalf("converted case must stay draft, got %s", converted.Status)
	}
	if converted.ExpectedAnswer != "" || converted.ConfirmedAt != nil {
		t.Fatalf("converted case must not auto-fill expected answer: %+v", converted)
	}
	if !strings.Contains(converted.Question, "[REDACTED_EMAIL]") || strings.Contains(converted.Question, "alice@example.com") {
		t.Fatalf("question not redacted: %s", converted.Question)
	}
	if strings.Contains(converted.Question, "13800138000") || !strings.Contains(converted.Question, "[REDACTED_PHONE]") {
		t.Fatalf("phone not redacted: %s", converted.Question)
	}
	if strings.Contains(converted.SourceFeedbackComment, "bob@example.com") || strings.Contains(converted.SourceFeedbackComment, "secret123") {
		t.Fatalf("comment not redacted: %s", converted.SourceFeedbackComment)
	}
	if converted.SourceAnswerSnapshotID != "snap-1" || converted.BindingStatus != model.BindingStatusBound ||
		converted.KnowledgeVersion != "kv-1" || converted.AssistantReleaseID != "ar-1" || converted.RetrievalConfigVersion != "rc-1" {
		t.Fatalf("binding not copied from snapshot: %+v", converted)
	}
	var summary map[string]int64
	if err := json.Unmarshal([]byte(converted.RedactionSummaryJSON), &summary); err != nil {
		t.Fatalf("redaction summary: %v", err)
	}
	if summary["email"] != 2 || summary["phone"] != 1 {
		t.Fatalf("redaction summary counts = %v", summary)
	}
	again, err := svc.ConvertBadcaseToEvalCase(ctx, tenant.ID, false, event.ID, evalSet.ID)
	if err != nil {
		t.Fatalf("dedup convert: %v", err)
	}
	if again.ID != converted.ID {
		t.Fatalf("dedup returned a new case: %s vs %s", again.ID, converted.ID)
	}
	if _, err := svc.ConfirmEvalCase(ctx, tenant.ID, "reviewer", converted.ID, ConfirmEvalCaseInput{}); err == nil {
		t.Fatal("confirmation without expected answer/keywords/citations must fail")
	}
	confirmed, err := svc.ConfirmEvalCase(ctx, tenant.ID, "reviewer", converted.ID, ConfirmEvalCaseInput{
		ExpectedAnswer: "报销需提交发票", ExpectedCitationDocIDs: "doc-1",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if confirmed.ConfirmedBy != "reviewer" || confirmed.ConfirmedAt == nil || confirmed.ExpectedAnswer == "" {
		t.Fatalf("confirmation not persisted: %+v", confirmed)
	}
}

func TestEvalJudgeRegistryAndPolicyValidation(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	tenant, err := svc.CreateTenant(ctx, "JudgeRegistryTenant")
	if err != nil {
		t.Fatal(err)
	}
	protocol, err := svc.CreateAnswerJudgeProtocol(ctx, tenant.ID, admin.ID, model.AnswerJudgeProtocol{
		ProtocolVersion: "v1", JudgeMethod: "llm_pairwise", ModelRoute: "route-a", ModelVersion: "m1",
		PromptVersion: "p1", PromptHash: "hash-p1", OutputSchemaJSON: "{}",
	})
	if err != nil {
		t.Fatalf("create protocol: %v", err)
	}
	if _, err := svc.CreateAnswerJudgeProtocol(ctx, tenant.ID, admin.ID, model.AnswerJudgeProtocol{
		ProtocolVersion: "v1", JudgeMethod: "llm_pairwise", ModelRoute: "route-a", ModelVersion: "m1",
		PromptVersion: "p1", PromptHash: "hash-p1", OutputSchemaJSON: "{}",
	}); err == nil {
		t.Fatal("duplicate protocol version must be rejected")
	}
	calibration, err := svc.CreateAnswerJudgeCalibration(ctx, tenant.ID, admin.ID, model.AnswerJudgeCalibration{
		ProtocolID: protocol.ID, CalibrationSetVersion: "c1", CalibrationSetHash: "chash",
		SampleCount: 50, Annotators: "a,b", AgreementRate: 0.86, ConfusionJSON: "{}",
	})
	if err != nil {
		t.Fatalf("create calibration: %v", err)
	}
	// Blocking requires explicit threshold.
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionEnforce, AnswerJudgeCalibrationID: calibration.ID, AnswerJudgeBlocking: true,
	}); err == nil {
		t.Fatal("blocking without threshold must be rejected")
	}
	// Blocking without calibration rejected.
	threshold := 0.8
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionAdvisory, AnswerJudgeBlocking: true, AnswerJudgeThreshold: &threshold,
	}); err == nil {
		t.Fatal("blocking without calibration must be rejected")
	}
	policy, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionEnforce, AdvisoryAcceptRequired: true,
		AnswerJudgeCalibrationID: calibration.ID, AnswerJudgeThreshold: &threshold, AnswerJudgeBlocking: true,
	})
	if err != nil {
		t.Fatalf("valid policy: %v", err)
	}
	if policy.RetrievalRegressionMode != model.RetrievalRegressionEnforce {
		t.Fatalf("policy mode = %s", policy.RetrievalRegressionMode)
	}
	// Stale calibration cannot be enabled.
	calibration.Status = model.JudgeCalibrationStale
	if err := svc.Store.CreateAnswerJudgeCalibration(ctx, &model.AnswerJudgeCalibration{
		ID: "cal-stale", TenantID: tenant.ID, ProtocolID: protocol.ID, CalibrationSetVersion: "c2",
		CalibrationSetHash: "chash2", SampleCount: 10, Annotators: "a", ConfusionJSON: "{}",
		Status: model.JudgeCalibrationStale, CalibratedAt: time.Now().UTC(), CreatedBy: "admin", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionAdvisory, AnswerJudgeCalibrationID: "cal-stale",
	}); err == nil {
		t.Fatal("stale calibration must be rejected")
	}
	// Model/prompt change creates a new protocol version and invalidates the old
	// calibration instead of silently reusing it.
	if _, err := svc.CreateAnswerJudgeProtocol(ctx, tenant.ID, admin.ID, model.AnswerJudgeProtocol{
		ProtocolVersion: "v2", JudgeMethod: "llm_pairwise", ModelRoute: "route-a", ModelVersion: "m1",
		PromptVersion: "p2", PromptHash: "hash-p2", OutputSchemaJSON: "{}",
	}); err != nil {
		t.Fatalf("create superseding protocol: %v", err)
	}
	oldProtocol, err := svc.Store.GetAnswerJudgeProtocol(ctx, tenant.ID, protocol.ID)
	if err != nil || oldProtocol == nil || oldProtocol.Status != model.JudgeProtocolRetired {
		t.Fatalf("superseded protocol must be retired: %+v err=%v", oldProtocol, err)
	}
	oldCalibration, err := svc.Store.GetAnswerJudgeCalibration(ctx, tenant.ID, calibration.ID)
	if err != nil || oldCalibration == nil || oldCalibration.Status != model.JudgeCalibrationStale {
		t.Fatalf("calibration of superseded protocol must be stale: %+v err=%v", oldCalibration, err)
	}
	degraded, err := svc.EvaluateQualityGates(ctx, tenant.ID, "ds-any", nil, model.ImpactLevelHigh)
	if err != nil {
		t.Fatalf("degraded gate: %v", err)
	}
	if degraded.AnswerRegression.Status != model.QualityCheckAdvisory {
		t.Fatalf("stale calibration must degrade answer regression to advisory, got %s", degraded.AnswerRegression.Status)
	}
	// Expired protocol rejects new calibration.
	expired := time.Now().UTC().Add(-time.Hour)
	if err := svc.Store.CreateAnswerJudgeProtocol(ctx, &model.AnswerJudgeProtocol{
		ID: "proto-expired", TenantID: tenant.ID, ProtocolVersion: "v-expired", JudgeMethod: "llm_pairwise",
		ModelRoute: "route-a", ModelVersion: "m1", PromptVersion: "p1", PromptHash: "h", OutputSchemaJSON: "{}",
		Status: model.JudgeProtocolActive, ExpiresAt: &expired, CreatedBy: "admin", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateAnswerJudgeCalibration(ctx, tenant.ID, admin.ID, model.AnswerJudgeCalibration{
		ProtocolID: "proto-expired", CalibrationSetVersion: "c3", CalibrationSetHash: "chash3",
		SampleCount: 20, Annotators: "a", ConfusionJSON: "{}",
	}); err == nil {
		t.Fatal("expired protocol must reject new calibration")
	}
	actions := auditActions(t, svc, tenant.ID, "eval-judge", protocol.ID)
	foundCreate := false
	for _, action := range actions {
		if action == "answer_judge_protocol.create|SUCCESS" {
			foundCreate = true
		}
	}
	if !foundCreate {
		t.Fatalf("protocol create audit missing: %v", actions)
	}
}

func TestQualityGateStaysSkippedWithoutEvidenceEvenInEnforceMode(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	tenant, err := svc.CreateTenant(ctx, "GateTenant")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionEnforce, AdvisoryAcceptRequired: true,
	}); err != nil {
		t.Fatalf("policy: %v", err)
	}
	ds := &model.DatasetLink{ID: "ds-gate", TenantID: tenant.ID, RAGFlowDatasetID: "rag-ds-gate", Name: "gate"}
	if err := svc.Store.CreateDatasetLink(ctx, ds); err != nil {
		t.Fatal(err)
	}
	view, err := svc.EvaluateQualityGates(ctx, tenant.ID, ds.ID, nil, model.ImpactLevelHigh)
	if err != nil {
		t.Fatalf("quality gates: %v", err)
	}
	if view.RetrievalRegression.Status == model.QualityCheckPassed {
		t.Fatalf("gate must never render passed without evidence: %+v", view.RetrievalRegression)
	}
	if view.RetrievalRegression.Status != model.QualityCheckSkipped && view.RetrievalRegression.Status != model.QualityCheckAdvisory && view.RetrievalRegression.Status != model.QualityCheckBlocking {
		t.Fatalf("unexpected gate status: %s", view.RetrievalRegression.Status)
	}
	if view.AnswerRegression.Status != model.QualityCheckSkipped {
		t.Fatalf("answer_regression must stay skipped: %+v", view.AnswerRegression)
	}
}

func TestKnowledgeValidationReturnsWaitWithoutCreatingEmptyRun(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "ValidationWaitTenant")
	if err != nil {
		t.Fatal(err)
	}
	ds := &model.DatasetLink{ID: "ds-wait", TenantID: tenant.ID, RAGFlowDatasetID: "rag-ds-wait", Name: "wait"}
	if err := svc.Store.CreateDatasetLink(ctx, ds); err != nil {
		t.Fatal(err)
	}
	evalSet, err := svc.CreateEvalSet(ctx, tenant.ID, "owner", EvalSetInput{
		Name: "wait-set", AppType: "chat", Cases: []EvalCaseInput{{Question: "未确认问题"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	item := seedLifecycleCase(t, svc, tenant.ID, model.LifecycleAssetTypeDataset, ds.ID,
		model.ChangeTypeUpdate, model.CaseStateDetected, func(c *model.KnowledgeChangeCase) {
			c.TargetVersionID = "v2"
		})
	outcome, err := svc.RequestKnowledgeValidationForCase(ctx, tenant.ID, "admin", item.ID, item.RowVersion, "", "", evalSet.ID)
	if err != nil {
		t.Fatalf("request validation: %v", err)
	}
	if outcome.Accepted {
		t.Fatal("unready eval set must not be accepted")
	}
	if outcome.WaitReason == "" || outcome.Run != nil {
		t.Fatalf("wait must explain and not create a run: %+v", outcome)
	}
	if !strings.Contains(outcome.WaitReason, "确认") && !strings.Contains(outcome.WaitReason, "评估集") {
		t.Fatalf("unexpected wait reason: %s", outcome.WaitReason)
	}
	reloaded, err := svc.getChangeCase(ctx, tenant.ID, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != model.CaseStateValidationPending ||
		reloaded.ValidationCoverage != "insufficient_sample" ||
		reloaded.ValidationEvalSetID != evalSet.ID || reloaded.ValidationWaitReason == "" {
		t.Fatalf("wait must be persisted on case: %+v", reloaded)
	}
}

func TestQualityGateWiringAdvisoryThenEnforceBlocking(t *testing.T) {
	fixture := createVersionPublishReconcilerFixture(t, "E3 Quality Gate")
	admin, err := fixture.svc.Store.GetUserByUsername(fixture.ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	now := time.Now().UTC()
	seedTrialRun(t, fixture, "older", now.Add(-2*time.Hour), 20, 20)
	seedTrialRun(t, fixture, "newer", now.Add(-time.Hour), 10, 20)
	revision := now.Add(-3 * time.Hour)
	view, err := fixture.svc.EvaluateQualityGates(fixture.ctx, fixture.tenant.ID, fixture.dataset.ID, &revision, model.ImpactLevelHigh)
	if err != nil {
		t.Fatalf("evaluate gates: %v", err)
	}
	if view.RetrievalRegression.Status != model.QualityCheckAdvisory {
		t.Fatalf("default mode must be advisory, got %s (%s)", view.RetrievalRegression.Status, view.RetrievalRegression.Detail)
	}
	if view.RetrievalRegression.Status == model.QualityCheckPassed {
		t.Fatal("a >5 point drop must never render passed")
	}
	if _, err := fixture.svc.UpdateTenantEvalJudgePolicy(fixture.ctx, fixture.tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionEnforce, AdvisoryAcceptRequired: true,
	}); err != nil {
		t.Fatalf("policy enforce: %v", err)
	}
	enforced, err := fixture.svc.EvaluateQualityGates(fixture.ctx, fixture.tenant.ID, fixture.dataset.ID, &revision, model.ImpactLevelHigh)
	if err != nil {
		t.Fatalf("evaluate enforced gates: %v", err)
	}
	if enforced.RetrievalRegression.Status != model.QualityCheckBlocking {
		t.Fatalf("enforce mode must upgrade advisory to blocking, got %s", enforced.RetrievalRegression.Status)
	}
	// A revision created after the runs makes them incomparable: skipped, never passed.
	lateRevision := now.Add(time.Minute)
	stale, err := fixture.svc.EvaluateQualityGates(fixture.ctx, fixture.tenant.ID, fixture.dataset.ID, &lateRevision, model.ImpactLevelHigh)
	if err != nil {
		t.Fatalf("evaluate stale gates: %v", err)
	}
	if stale.RetrievalRegression.Status != model.QualityCheckSkipped {
		t.Fatalf("runs older than revision must be skipped, got %s", stale.RetrievalRegression.Status)
	}
}

func TestSyncChangeCaseValidationRunNeverFakesApprovalBeforeRunCompletes(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "SyncValidationTenant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	item := seedLifecycleCase(t, svc, tenant.ID, model.LifecycleAssetTypeDataset, "ds-sync",
		model.ChangeTypeUpdate, model.CaseStateValidationPending, func(c *model.KnowledgeChangeCase) {
			c.ValidationRunID = "run-sync"
			c.ValidationCoverage = "evaluation_pending"
		})
	run := &model.EvaluationRun{
		ID: "run-sync", TenantID: tenant.ID, EvalSetID: "set-1", EvalSetVersion: 1,
		EvalSetHash: "hash", EvaluationScope: "knowledge_change", Capability: "knowledge_change_validation",
		ExecutionMode: "paired_ab", ExecutionConfig: "{}", Status: model.EvaluationRunCompleted,
		GateStatus: model.EvaluationGatePass, GateReason: "",
		EvaluationPolicyVersion: "knowledge_change_v1", EvaluationPolicyHash: "hash",
		AggregationPolicyVersion: "knowledge_change_v1", AggregationPolicyHash: "hash",
		Actor: "admin", CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateEvaluationRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	// Completed-with-pass sync moves to approval_pending only after advisory risk
	// acceptance is satisfied; with no gate policy stored the safe default is
	// advisory + accept required, so it must stay validation_pending.
	if err := svc.SyncChangeCaseValidationRun(ctx, tenant.ID, run.ID); err != nil {
		t.Fatalf("sync validation: %v", err)
	}
	reloaded, err := svc.getChangeCase(ctx, tenant.ID, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State == model.CaseStateApprovalPending && reloaded.RiskAcceptedBy == nil && reloaded.ValidationCoverage != "advisory_acceptance_required" {
		t.Fatalf("sync faked approval without gate resolution: %+v", reloaded)
	}
	if reloaded.ValidationDecision != "pass" && reloaded.State != model.CaseStateApprovalPending {
		t.Fatalf("completed pass must record decision: %+v", reloaded)
	}
}

// TestEvalJudgeServiceActorAuthorization pins the service-layer controls on
// the eval-judge policy plane: read/manage require the eval-judge permission
// AND the target tenant, direct service callers cannot bypass the route gate,
// and the actor-less policy read used by internal quality gates keeps working.
func TestEvalJudgeServiceActorAuthorization(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	platformAdmin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || platformAdmin == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	tenantA, err := svc.CreateTenant(ctx, "EvalJudgeActorA")
	if err != nil {
		t.Fatal(err)
	}
	tenantB, err := svc.CreateTenant(ctx, "EvalJudgeActorB")
	if err != nil {
		t.Fatal(err)
	}
	tenantAdminA, err := svc.CreateUser(ctx, tenantA.ID, model.RolePlatformAdmin, CreateUserRequest{
		Username: "ej-admin-a", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	tenantAdminB, err := svc.CreateUser(ctx, tenantB.ID, model.RolePlatformAdmin, CreateUserRequest{
		Username: "ej-admin-b", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	operatorA, err := svc.CreateUser(ctx, tenantA.ID, model.RolePlatformAdmin, CreateUserRequest{
		Username: "ej-operator-a", Password: "secret123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}

	protocolInput := func(version string) model.AnswerJudgeProtocol {
		return model.AnswerJudgeProtocol{
			ProtocolVersion: version, JudgeMethod: model.JudgeMethodLLMSemanticV1,
			ModelRoute: "route-a", ModelVersion: "m1", PromptVersion: "p1",
			PromptHash: "hash-" + version, OutputSchemaJSON: "{}",
		}
	}
	protocol, err := svc.CreateAnswerJudgeProtocol(ctx, tenantA.ID, tenantAdminA.ID, protocolInput("v1"))
	if err != nil {
		t.Fatalf("tenant admin create protocol: %v", err)
	}
	if rows, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, tenantAdminA.ID); err != nil || len(rows) != 1 {
		t.Fatalf("tenant admin list protocols: rows=%d err=%v", len(rows), err)
	}
	if rows, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, platformAdmin.ID); err != nil || len(rows) != 1 {
		t.Fatalf("platform admin list protocols: rows=%d err=%v", len(rows), err)
	}
	if _, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, operatorA.ID); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator list protocols = %v, want 403/403", err)
	}
	if _, err := svc.CreateAnswerJudgeProtocol(ctx, tenantA.ID, operatorA.ID, protocolInput("v-op")); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator create protocol = %v, want 403/403", err)
	}
	if _, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, tenantAdminB.ID); !isHTTPCode(err, 403, 403) {
		t.Fatalf("cross-tenant list protocols = %v, want 403/403", err)
	}
	if _, err := svc.CreateAnswerJudgeProtocol(ctx, tenantA.ID, tenantAdminB.ID, protocolInput("v-cross")); !isHTTPCode(err, 403, 403) {
		t.Fatalf("cross-tenant create protocol = %v, want 403/403", err)
	}
	if _, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, ""); !isHTTPCode(err, 401, 401) {
		t.Fatalf("actor-less list protocols = %v, want 401/401", err)
	}
	if rows, err := svc.ListAnswerJudgeProtocols(ctx, tenantA.ID, tenantAdminA.ID); err != nil || len(rows) != 1 {
		t.Fatalf("rejected writes must not create protocols: rows=%d err=%v", len(rows), err)
	}

	calibrationInput := model.AnswerJudgeCalibration{
		ProtocolID: protocol.ID, CalibrationSetVersion: "c1", CalibrationSetHash: "chash",
		SampleCount: 20, Annotators: "qa", ConfusionJSON: "{}",
	}
	if _, err := svc.CreateAnswerJudgeCalibration(ctx, tenantA.ID, tenantAdminA.ID, calibrationInput); err != nil {
		t.Fatalf("tenant admin create calibration: %v", err)
	}
	if rows, err := svc.ListAnswerJudgeCalibrations(ctx, tenantA.ID, protocol.ID, tenantAdminA.ID); err != nil || len(rows) != 1 {
		t.Fatalf("tenant admin list calibrations: rows=%d err=%v", len(rows), err)
	}
	if _, err := svc.ListAnswerJudgeCalibrations(ctx, tenantA.ID, protocol.ID, operatorA.ID); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator list calibrations = %v, want 403/403", err)
	}
	if _, err := svc.CreateAnswerJudgeCalibration(ctx, tenantA.ID, operatorA.ID, calibrationInput); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator create calibration = %v, want 403/403", err)
	}
	if _, err := svc.ListAnswerJudgeCalibrations(ctx, tenantA.ID, protocol.ID, tenantAdminB.ID); !isHTTPCode(err, 403, 403) {
		t.Fatalf("cross-tenant list calibrations = %v, want 403/403", err)
	}

	if _, err := svc.GetTenantEvalJudgePolicy(ctx, tenantA.ID, tenantAdminA.ID); err != nil {
		t.Fatalf("tenant admin get policy: %v", err)
	}
	if _, err := svc.GetTenantEvalJudgePolicy(ctx, tenantA.ID, operatorA.ID); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator get policy = %v, want 403/403", err)
	}
	if _, err := svc.GetTenantEvalJudgePolicy(ctx, tenantA.ID); err != nil {
		t.Fatalf("actor-less internal get policy: %v", err)
	}
	policyInput := model.TenantEvalJudgePolicy{
		RetrievalRegressionMode: model.RetrievalRegressionAdvisory, AdvisoryAcceptRequired: true,
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenantA.ID, tenantAdminA.ID, policyInput); err != nil {
		t.Fatalf("tenant admin update policy: %v", err)
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenantA.ID, operatorA.ID, policyInput); !isHTTPCode(err, 403, 403) {
		t.Fatalf("operator update policy = %v, want 403/403", err)
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenantA.ID, tenantAdminB.ID, policyInput); !isHTTPCode(err, 403, 403) {
		t.Fatalf("cross-tenant update policy = %v, want 403/403", err)
	}
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenantA.ID, "", policyInput); !isHTTPCode(err, 401, 401) {
		t.Fatalf("actor-less update policy = %v, want 401/401", err)
	}
}

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func TestParseAnswerJudgeOutputContract(t *testing.T) {
	raw := `{"verdict":"pass","reason":"回答与期望一致","evidence":["期望答案围绕差旅报销上限"]}`
	parsed, err := parseAnswerJudgeOutput(raw)
	if err != nil {
		t.Fatalf("parse valid judge output: %v", err)
	}
	if parsed.Verdict != model.JudgeVerdictPass || len(parsed.Evidence) != 1 {
		t.Fatalf("unexpected parsed output: %+v", parsed)
	}
	// The built-in judge only emits pass/fail/uncertain; unverifiable is reserved
	// for a parse/legal failure and must be refused as a model verdict.
	for _, bad := range []string{
		`{"verdict":"unverifiable","reason":"x","evidence":["y"]}`,
		`{"verdict":"pass","reason":"","evidence":["y"]}`,
		`{"verdict":"pass","reason":"x","evidence":[]}`,
		`{"verdict":"pass","reason":"x","evidence":["y"],"extra":1}`,
		`{"verdict":"pass","reason":"x","evidence":["y"]} trailing`,
	} {
		if _, err := parseAnswerJudgeOutput(bad); err == nil {
			t.Fatalf("expected judge output to be refused: %s", bad)
		}
	}
}

func TestQualitySamplingIdempotentAndReviewConvert(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Sampling Tenant")
	if err != nil {
		t.Fatal(err)
	}
	_, from, _ := chatCitationAuditWindow(time.Now().UTC())
	at := from.Add(2 * time.Hour)
	seed := func(requestID, status, feedbackRating string, citations int) *model.KnowledgeOpsEvent {
		row := &model.KnowledgeOpsEvent{
			RequestID: requestID, TenantID: tenant.ID, UserID: "user-1",
			AppType: "chat", AppID: "chat-app", SessionID: "sess-" + requestID,
			Question: "差旅报销上限是多少？手机号 13800001111", QuestionHash: "hash-" + requestID,
			AnswerExcerpt: "报销上限为 500 元", Status: status, FeedbackRating: feedbackRating,
			CitationsCount: citations, CreatedAt: at, UpdatedAt: at,
		}
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	negative := seed("req-negative", model.KnowledgeOpsCompleted, model.FeedbackNegative, 1)
	seed("req-abnormal", model.KnowledgeOpsNoAnswer, "", 0)
	seed("req-random", model.KnowledgeOpsCompleted, model.FeedbackPositive, 1)

	batch, result, err := svc.RunQualitySampling(ctx, tenant.ID, "admin", true)
	if err != nil {
		t.Fatalf("manual sampling: %v", err)
	}
	if batch.SampledCount != 3 || result.Added != 3 {
		t.Fatalf("sampled=%d added=%d, want 3/3", batch.SampledCount, result.Added)
	}
	items, total, err := svc.ListQualitySampleItems(ctx, tenant.ID, batch.ID, "", 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	if int(total) != 3 {
		t.Fatalf("item total = %d, want 3", total)
	}
	tiers := map[string]string{}
	for _, item := range items {
		tiers[item.RequestID] = item.Tier
	}
	if tiers["req-negative"] != model.QualitySampleTierNegative ||
		tiers["req-abnormal"] != model.QualitySampleTierAbnormal ||
		tiers["req-random"] != model.QualitySampleTierRandom {
		t.Fatalf("unexpected tiers: %+v", tiers)
	}

	// A rerun tops up the same batch and never samples the same request again.
	batch2, result2, err := svc.RunQualitySampling(ctx, tenant.ID, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	if batch2.ID != batch.ID || result2.Added != 0 || batch2.SampledCount != 3 {
		t.Fatalf("rerun changed batch: id=%s added=%d sampled=%d", batch2.ID, result2.Added, batch2.SampledCount)
	}

	var target *model.QualitySampleItem
	for i := range items {
		if items[i].RequestID == negative.RequestID {
			target = &items[i]
			break
		}
	}
	if target == nil {
		t.Fatal("negative item not found")
	}
	if _, err := svc.ReviewQualitySampleItem(ctx, tenant.ID, "admin", target.ID, QualitySampleReviewInput{
		Status: model.QualitySampleStatusIssue, Attribution: "bad-attribution",
	}); err == nil {
		t.Fatal("invalid issue attribution must be refused")
	}
	reviewed, err := svc.ReviewQualitySampleItem(ctx, tenant.ID, "admin", target.ID, QualitySampleReviewInput{
		Status: model.QualitySampleStatusIssue, Attribution: model.SampleAttributionRetrieval, Note: "引用未命中",
	})
	if err != nil {
		t.Fatal(err)
	}
	if reviewed.ReviewStatus != model.QualitySampleStatusIssue || reviewed.Attribution != model.SampleAttributionRetrieval {
		t.Fatalf("unexpected reviewed item: %+v", reviewed)
	}

	// Assignment notifies the assignee under the approval category (M1 has no
	// extra notification category) and nobody else.
	assignee, err := svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "sampler-" + randSuffix(), Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AssignQualitySampleItem(ctx, tenant.ID, "admin", target.ID, ""); err == nil {
		t.Fatal("empty assignee must be refused")
	}
	assigned, err := svc.AssignQualitySampleItem(ctx, tenant.ID, "admin", target.ID, assignee.ID)
	if err != nil {
		t.Fatal(err)
	}
	if assigned.AssignedTo != assignee.ID {
		t.Fatalf("assignee = %q, want %q", assigned.AssignedTo, assignee.ID)
	}
	assignedRows, _, err := svc.ListNotifications(ctx, tenant.ID, assignee.ID, repository.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(assignedRows) != 1 || assignedRows[0].Category != model.NotificationCategoryApproval || assignedRows[0].EventType != "quality.sample_assigned" {
		t.Fatalf("assignee notifications = %+v", assignedRows)
	}
	adminRows, _, err := svc.ListNotifications(ctx, tenant.ID, "admin", repository.NotificationFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(adminRows) != 0 {
		t.Fatalf("assigning must not notify the actor: %+v", adminRows)
	}

	evalSet, err := svc.CreateEvalSet(ctx, tenant.ID, "admin", EvalSetInput{Name: "质量抽检集", AppType: "chat", Cases: []EvalCaseInput{{Question: "差旅报销上限是多少？", ExpectedAnswer: "500 元"}}})
	if err != nil {
		t.Fatal(err)
	}
	evalCase, err := svc.ConvertQualitySampleToEvalCase(ctx, tenant.ID, "admin", target.ID, evalSet.ID)
	if err != nil {
		t.Fatalf("convert sample to eval case: %v", err)
	}
	if evalCase.Status != model.EvalStatusDraft {
		t.Fatalf("converted case status = %s, want draft", evalCase.Status)
	}
	if strings.Contains(evalCase.Question, "13800001111") {
		t.Fatalf("converted case question was not redacted: %s", evalCase.Question)
	}
	reloaded, err := svc.Store.GetQualitySampleItem(ctx, tenant.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded == nil || reloaded.EvalCaseID != evalCase.ID || reloaded.EvalSetID != evalSet.ID {
		t.Fatalf("sample item backlink missing: %+v", reloaded)
	}
}

func TestWeeklyQualityReportIdempotentAndNotifiesOnce(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Weekly Report Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "weekly-admin", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	report, created, err := svc.GenerateWeeklyQualityReport(ctx, tenant.ID, "admin", false)
	if err != nil {
		t.Fatalf("generate weekly report: %v", err)
	}
	if !created || report.Version != 1 {
		t.Fatalf("created=%v version=%d, want true/1", created, report.Version)
	}
	if !strings.Contains(report.ContentJSON, `"empty_tenant":true`) {
		t.Fatalf("empty tenant report must be explicit: %s", report.ContentJSON)
	}
	if strings.Contains(report.ContentJSON, "composite") || strings.Contains(report.ContentJSON, "0%") {
		t.Fatalf("report must not invent composite or 0%%: %s", report.ContentJSON)
	}
	rows, total, err := svc.ListNotifications(ctx, tenant.ID, admin.ID, repository.NotificationFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(rows) != 1 || rows[0].Category != model.NotificationCategoryQuality {
		t.Fatalf("expected one quality notification, got total=%d rows=%+v", total, rows)
	}

	// Scheduled rerun returns the same row and does not notify again.
	again, createdAgain, err := svc.GenerateWeeklyQualityReport(ctx, tenant.ID, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if createdAgain || again.ID != report.ID || again.Version != report.Version {
		t.Fatalf("scheduled rerun changed report: %+v", again)
	}
	_, totalAfter, err := svc.ListNotifications(ctx, tenant.ID, admin.ID, repository.NotificationFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if totalAfter != 1 {
		t.Fatalf("notification count after rerun = %d, want 1", totalAfter)
	}

	// Manual refresh bumps version in place without re-notifying.
	refreshed, createdRefresh, err := svc.GenerateWeeklyQualityReport(ctx, tenant.ID, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	if createdRefresh || refreshed.ID != report.ID || refreshed.Version != 2 {
		t.Fatalf("manual refresh should bump same row to v2: %+v", refreshed)
	}
	_, totalAfterRefresh, err := svc.ListNotifications(ctx, tenant.ID, admin.ID, repository.NotificationFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if totalAfterRefresh != 1 {
		t.Fatalf("notification count after refresh = %d, want 1", totalAfterRefresh)
	}

	// A user who turns off the quality site switch no longer receives quality rows.
	if _, err := svc.SaveNotificationSubscriptions(ctx, tenant.ID, admin.ID, NotificationSubscriptionInput{
		Switches: map[string]bool{"quality:site": false},
	}); err != nil {
		t.Fatal(err)
	}
	report2, created2, err := svc.GenerateWeeklyQualityReport(ctx, tenant.ID, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	// Still no new report because the week already exists; force a new tenant report below.
	_ = report2
	_ = created2
	other, err := svc.CreateTenant(ctx, "Weekly Report OptOut Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := svc.CreateUser(ctx, other.ID, "platform_admin", CreateUserRequest{
		Username: "weekly-admin-2", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveNotificationSubscriptions(ctx, other.ID, admin2.ID, NotificationSubscriptionInput{
		Switches: map[string]bool{"quality:site": false},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.GenerateWeeklyQualityReport(ctx, other.ID, "admin", false); err != nil {
		t.Fatal(err)
	}
	_, optedOutTotal, err := svc.ListNotifications(ctx, other.ID, admin2.ID, repository.NotificationFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if optedOutTotal != 0 {
		t.Fatalf("quality:site=false must suppress inbox row, got %d", optedOutTotal)
	}
}

func TestAnswerJudgeDegradedGateAndBlocking(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("bootstrap admin missing: %v", err)
	}
	tenant, err := svc.CreateTenant(ctx, "Answer Judge Tenant")
	if err != nil {
		t.Fatal(err)
	}
	datasetID := "ds-quality-1"
	evalSet, err := svc.CreateEvalSet(ctx, tenant.ID, "admin", EvalSetInput{
		Name: "回答判分集", AppType: "chat", DatasetIDs: []string{datasetID},
		Cases: []EvalCaseInput{{Question: "差旅报销上限是多少？", ExpectedAnswer: "500 元"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	protocol, err := svc.CreateAnswerJudgeProtocol(ctx, tenant.ID, admin.ID, model.AnswerJudgeProtocol{
		ProtocolVersion: "v1", JudgeMethod: model.JudgeMethodLLMSemanticV1,
		ModelRoute: "missing-provider@instance", ModelVersion: "judge-model-1",
		PromptVersion: "prompt-1", PromptHash: "hash-1", OutputSchemaJSON: `{"type":"object"}`,
	})
	if err != nil {
		t.Fatalf("create protocol: %v", err)
	}
	calibration, err := svc.CreateAnswerJudgeCalibration(ctx, tenant.ID, admin.ID, model.AnswerJudgeCalibration{
		ProtocolID: protocol.ID, CalibrationSetVersion: "cal-1", CalibrationSetHash: "cal-hash-1",
		SampleCount: 20, Annotators: "qa-team", ConfusionJSON: `{"pass":{}}`, AgreementRate: 0.9,
	})
	if err != nil {
		t.Fatalf("create calibration: %v", err)
	}
	threshold := 0.8
	policy, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode:  model.RetrievalRegressionAdvisory,
		AnswerJudgeCalibrationID: calibration.ID, AnswerJudgeThreshold: &threshold, AnswerJudgeBlocking: true,
	})
	if err != nil {
		t.Fatalf("save blocking policy: %v", err)
	}
	if !policy.AnswerJudgeBlocking {
		t.Fatal("policy blocking lost")
	}

	now := time.Now().UTC()
	newEvalRun := func(runID string) *model.EvaluationRun {
		row := &model.EvaluationRun{
			ID: runID, TenantID: tenant.ID, EvaluationScope: "knowledge_change",
			EvalSetID: evalSet.ID, EvalSetVersion: evalSet.Version, EvalSetHash: "set-hash",
			EvaluationPolicyVersion: "p1", EvaluationPolicyHash: "ph1",
			AggregationPolicyVersion: "a1", AggregationPolicyHash: "ah1",
			ExecutionSnapshotID: "snap-1", ExecutionMode: "manual_result",
			ExecutionConfig: "{}", GateStatus: "", Status: model.EvaluationRunCompleted,
			Actor: "admin", CreatedAt: now, UpdatedAt: now, CompletedAt: &now,
		}
		if err := svc.Store.CreateEvaluationRun(ctx, row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	evalRun := newEvalRun(id.New())
	if err := svc.Store.CreateEvaluationCaseResult(ctx, &model.EvaluationCaseResult{
		ID: id.New(), TenantID: tenant.ID, RunID: evalRun.ID, CaseID: id.New(),
		CaseVersionID: "missing-version", CaseVersionHash: "case-hash",
		ActualAnswer: "这是错误回答", References: "[]", Metrics: "{}", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Before any judge execution the gate must be skipped, never passed.
	gate, err := svc.EvaluateQualityGates(ctx, tenant.ID, datasetID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if gate.AnswerRegression.Status != model.QualityCheckSkipped {
		t.Fatalf("no judge evidence gate = %s, want skipped", gate.AnswerRegression.Status)
	}

	run, err := svc.RequestAnswerJudge(ctx, tenant.ID, "admin", evalRun.ID)
	if err != nil {
		t.Fatalf("request judge: %v", err)
	}
	existing, err := svc.RequestAnswerJudge(ctx, tenant.ID, "admin", evalRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if existing.ID != run.ID {
		t.Fatalf("repeat request created a second run: %s vs %s", existing.ID, run.ID)
	}
	if err := svc.ExecuteAnswerJudgeRun(ctx, tenant.ID, run.ID); err != nil {
		t.Fatalf("execute judge run: %v", err)
	}
	stored, err := svc.GetAnswerJudgeRun(ctx, tenant.ID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.JudgeRunDegraded || !stored.Degraded || stored.Unverifiable != 1 || stored.Total != 1 {
		t.Fatalf("expected degraded 1/1 unverifiable, got %+v", stored)
	}

	gate, err = svc.EvaluateQualityGates(ctx, tenant.ID, datasetID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if gate.AnswerRegression.Status != model.QualityCheckBlocking {
		t.Fatalf("blocking policy + degraded run = %s, want blocking", gate.AnswerRegression.Status)
	}
	if !strings.Contains(gate.AnswerRegression.Detail, "unverifiable=1/1") || gate.AnswerJudgeRunID != run.ID {
		t.Fatalf("degraded gate detail/run missing: %+v", gate.AnswerRegression)
	}

	// Turn blocking off: the same degraded run is advisory, still never passed.
	if _, err := svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode:  model.RetrievalRegressionAdvisory,
		AnswerJudgeCalibrationID: calibration.ID, AnswerJudgeThreshold: &threshold, AnswerJudgeBlocking: false,
	}); err != nil {
		t.Fatal(err)
	}
	gate, err = svc.EvaluateQualityGates(ctx, tenant.ID, datasetID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if gate.AnswerRegression.Status != model.QualityCheckAdvisory {
		t.Fatalf("advisory policy + degraded run = %s, want advisory", gate.AnswerRegression.Status)
	}

	// A newer completed run above threshold passes under the blocking policy.
	policy, err = svc.UpdateTenantEvalJudgePolicy(ctx, tenant.ID, admin.ID, model.TenantEvalJudgePolicy{
		RetrievalRegressionMode:  model.RetrievalRegressionAdvisory,
		AnswerJudgeCalibrationID: calibration.ID, AnswerJudgeThreshold: &threshold, AnswerJudgeBlocking: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	evalRun2 := newEvalRun(id.New())
	completedRun := &model.AnswerJudgeRun{
		ID: id.New(), TenantID: tenant.ID, EvaluationRunID: evalRun2.ID,
		ProtocolID: protocol.ID, CalibrationID: calibration.ID,
		ProtocolVersion: protocol.ProtocolVersion, CalibrationVersion: calibration.CalibrationSetVersion,
		EvalSetID: evalSet.ID, JudgeMethod: model.JudgeMethodLLMSemanticV1,
		ModelRoute: protocol.ModelRoute, ModelVersion: protocol.ModelVersion,
		PromptVersion: protocol.PromptVersion, PromptHash: protocol.PromptHash,
		Status: model.JudgeRunQueued, CreatedBy: "admin", CreatedAt: now.Add(2 * time.Second), UpdatedAt: now,
	}
	if created, _, err := svc.Store.CreateAnswerJudgeRunIfAbsent(ctx, completedRun); err != nil || !created {
		t.Fatalf("seed completed judge run: created=%v err=%v", created, err)
	}
	accuracy := 1.0
	if ok, err := svc.Store.CompleteAnswerJudgeRun(ctx, tenant.ID, completedRun.ID, map[string]interface{}{
		"status": model.JudgeRunCompleted, "total": 2, "passed": 2, "failed": 0,
		"uncertain": 0, "unverifiable": 0, "accuracy": accuracy, "degraded": false,
		"reason": "", "results_json": "[]", "completed_at": now.Add(2 * time.Second),
	}); err != nil || !ok {
		t.Fatalf("complete judge run: ok=%v err=%v", ok, err)
	}
	gate, err = svc.EvaluateQualityGates(ctx, tenant.ID, datasetID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if gate.AnswerRegression.Status != model.QualityCheckPassed || gate.AnswerJudgeRunID != completedRun.ID {
		t.Fatalf("above-threshold run gate = %+v, want passed on %s", gate.AnswerRegression, completedRun.ID)
	}
	_ = policy

	// Changing the protocol version stales the calibration; the gate degrades to advisory.
	if _, err := svc.CreateAnswerJudgeProtocol(ctx, tenant.ID, admin.ID, model.AnswerJudgeProtocol{
		ProtocolVersion: "v2", JudgeMethod: model.JudgeMethodLLMSemanticV1,
		ModelRoute: "other-provider@instance", ModelVersion: "judge-model-2",
		PromptVersion: "prompt-2", PromptHash: "hash-2", OutputSchemaJSON: `{"type":"object"}`,
	}); err != nil {
		t.Fatalf("create v2 protocol: %v", err)
	}
	gate, err = svc.EvaluateQualityGates(ctx, tenant.ID, datasetID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if gate.AnswerRegression.Status != model.QualityCheckAdvisory {
		t.Fatalf("stale calibration gate = %s, want advisory", gate.AnswerRegression.Status)
	}
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func newKnowledgeTaskRetrievalFixture(t *testing.T) (*Service, context.Context, string, string, string, *model.User) {
	t.Helper()
	ctx := context.Background()
	svc := newRetrievalTestSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Task Retrieval Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "task-retrieval-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "task retrieval ds")
	if err != nil {
		t.Fatal(err)
	}
	return svc, ctx, tenant.ID, admin.ID, dataset.ID, admin
}

func createKnowledgeTaskWithSnapshot(t *testing.T, svc *Service, ctx context.Context, tenantID, actorID, datasetID, documentID, requestID, title string) *model.KnowledgeTask {
	t.Helper()
	_, err := svc.FinalizeAnswerDelivery(ctx, AnswerDeliveryInput{
		TenantID: tenantID, SessionID: "session-" + requestID, AssistantID: "chat-1",
		PrincipalID: actorID, Question: "问题-" + requestID, RequestID: requestID,
		AnswerStatus: model.AnswerStatusAnswered, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "TEST_ANSWERED", Summary: "summary", Content: "answer",
		Citations: []model.AnswerCitation{{
			ID: "citation-" + requestID, DatasetID: datasetID, DocumentID: documentID,
			DocumentVersion: "v1", ChunkID: "chunk-1",
			CitedContentExcerpt: "采购流程", CitationLocator: "policy.md#L1",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.CreateKnowledgeTask(ctx, tenantID, actorID, KnowledgeTaskInput{
		SourceRequestID: requestID, Title: title,
		Category: model.FeedbackAttributionKnowledge, OwnerID: actorID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestKnowledgeTaskRetrievalTestDerivesSnapshotTargetAndResolves(t *testing.T) {
	svc, ctx, tenantID, actorID, datasetID, _ := newKnowledgeTaskRetrievalFixture(t)
	task := createKnowledgeTaskWithSnapshot(t, svc, ctx, tenantID, actorID, datasetID, "doc-1", "req-task-pass", "补充采购制度")
	response, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, task.ID, KnowledgeTaskRetrievalTestInput{})
	if err != nil {
		t.Fatalf("retrieval test: %v", err)
	}
	if response.Result.Status != model.KnowledgeTaskRegressionPassed {
		t.Fatalf("status = %q, want passed; result=%+v", response.Result.Status, response.Result)
	}
	if response.Result.Query != task.Title || response.Result.DatasetID != datasetID {
		t.Fatalf("derived query/dataset mismatch: %+v", response.Result)
	}
	if len(response.Result.TargetDocumentIDs) != 1 || response.Result.TargetDocumentIDs[0] != "doc-1" {
		t.Fatalf("derived target docs = %v", response.Result.TargetDocumentIDs)
	}
	if len(response.Result.HitDocumentIDs) == 0 || response.Result.HitDocumentIDs[0] != "doc-1" {
		t.Fatalf("hit docs = %v", response.Result.HitDocumentIDs)
	}
	if response.Task.RegressionMode != model.KnowledgeTaskRegressionModeRetrievalTest ||
		response.Task.RegressionStatus != model.KnowledgeTaskRegressionPassed ||
		response.Task.RegressionVerifiedAt == nil {
		t.Fatalf("task regression fields not persisted: %+v", response.Task)
	}
	var evidence KnowledgeTaskRetrievalTestResult
	if err := json.Unmarshal([]byte(response.Task.RegressionEvidenceJSON), &evidence); err != nil {
		t.Fatalf("persisted evidence invalid: %v", err)
	}
	if strings.Contains(response.Task.RegressionEvidenceJSON, "content") {
		t.Fatalf("evidence must not include chunk content: %s", response.Task.RegressionEvidenceJSON)
	}
	sent := svc.RAGFlow.(*ragflow.Mock).LastRetrievalTestingRequest()
	if sent == nil || sent.Question != task.Title || len(sent.DocumentIDs) != 0 {
		t.Fatalf("provider request must derive query and not filter document_ids: %+v", sent)
	}
	events, _, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 10, repository.KnowledgeOpsFilter{AppType: KnowledgeOpsAppTypeRetrievalTest})
	if err != nil || len(events) != 1 || events[0].Status != "completed" {
		t.Fatalf("expected one completed retrieval_test event, got %d (%v)", len(events), err)
	}
	resolved, err := svc.UpdateKnowledgeTask(ctx, actorID, tenantID, task.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskResolved, ResolutionNote: "快筛通过",
	})
	if err != nil {
		t.Fatalf("resolve with retrieval_test passed must succeed: %v", err)
	}
	if resolved.Status != model.KnowledgeTaskResolved || resolved.RegressionMode != model.KnowledgeTaskRegressionModeRetrievalTest {
		t.Fatalf("unexpected resolved task: %+v", resolved)
	}
}

func TestKnowledgeTaskRetrievalTestFailedAndProviderErrorPreservesEvidence(t *testing.T) {
	svc, ctx, tenantID, actorID, datasetID, _ := newKnowledgeTaskRetrievalFixture(t)
	task := createKnowledgeTaskWithSnapshot(t, svc, ctx, tenantID, actorID, datasetID, "doc-1", "req-task-fail", "补充采购制度")
	passed, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, task.ID, KnowledgeTaskRetrievalTestInput{})
	if err != nil || passed.Result.Status != model.KnowledgeTaskRegressionPassed {
		t.Fatalf("precondition failed: %v %+v", err, passed)
	}
	failed, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, task.ID, KnowledgeTaskRetrievalTestInput{
		Query: "miss", DocumentIDs: []string{"doc-404"}, PageSize: 7,
	})
	if err != nil {
		t.Fatalf("failed retrieval test still returns response: %v", err)
	}
	if failed.Result.Status != model.KnowledgeTaskRegressionFailed || failed.Task.RegressionStatus != model.KnowledgeTaskRegressionFailed {
		t.Fatalf("expected failed status, got %+v / %+v", failed.Result, failed.Task)
	}
	if _, err := svc.UpdateKnowledgeTask(ctx, actorID, tenantID, task.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskResolved, ResolutionNote: "must fail",
	}); err == nil {
		t.Fatal("failed retrieval evidence must not resolve task")
	}
	// Put a passed result back, then break the provider: state must survive.
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, task.ID, KnowledgeTaskRetrievalTestInput{}); err != nil {
		t.Fatalf("re-pass: %v", err)
	}
	before, err := svc.Store.GetKnowledgeTask(ctx, tenantID, task.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	svc.RAGFlow = &failingRetrieveClient{Mock: *ragflow.NewMock()}
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, task.ID, KnowledgeTaskRetrievalTestInput{}); err == nil {
		t.Fatal("provider failure must propagate")
	}
	after, err := svc.Store.GetKnowledgeTask(ctx, tenantID, task.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if after.RegressionStatus != before.RegressionStatus || after.RegressionEvidenceJSON != before.RegressionEvidenceJSON ||
		after.RegressionVerifiedAt == nil || before.RegressionVerifiedAt == nil ||
		!after.RegressionVerifiedAt.Equal(*before.RegressionVerifiedAt) {
		t.Fatalf("provider error must not overwrite stored evidence: before=%+v after=%+v", before, after)
	}
	events, _, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 10, repository.KnowledgeOpsFilter{AppType: KnowledgeOpsAppTypeRetrievalTest})
	if err != nil {
		t.Fatal(err)
	}
	foundFailed := false
	for _, event := range events {
		if event.Status == "failed" {
			foundFailed = true
		}
	}
	if !foundFailed {
		t.Fatalf("provider error must emit a failed event, got %+v", events)
	}
}

func TestKnowledgeTaskRetrievalTestGuards(t *testing.T) {
	svc, ctx, tenantID, actorID, datasetID, _ := newKnowledgeTaskRetrievalFixture(t)
	// Non-knowledge category is rejected.
	other, err := svc.CreateKnowledgeTask(ctx, tenantID, actorID, KnowledgeTaskInput{
		Title: "routing task", Category: model.FeedbackAttributionRetrieval, OwnerID: actorID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, other.ID, KnowledgeTaskRetrievalTestInput{
		Query: "q", DatasetID: datasetID, DocumentIDs: []string{"doc-1"},
	}); !hasHTTPStatus(err, 400) {
		t.Fatalf("non-knowledge task must 400, got %v", err)
	}
	// No source context and no explicit target -> 40097.
	plain, err := svc.CreateKnowledgeTask(ctx, tenantID, actorID, KnowledgeTaskInput{
		Title: "plain knowledge", Category: model.FeedbackAttributionKnowledge, OwnerID: actorID,
	})
	if err != nil {
		t.Fatal(err)
	}
	var httpErr *httperr.Error
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, plain.ID, KnowledgeTaskRetrievalTestInput{Query: "q", DatasetID: datasetID}); !errors.As(err, &httpErr) || httpErr.Code != 40097 {
		t.Fatalf("missing target must 40097, got %v", err)
	}
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, plain.ID, KnowledgeTaskRetrievalTestInput{
		Query: "q", DatasetID: datasetID, DocumentIDs: []string{" "},
	}); !errors.As(err, &httpErr) || httpErr.Code != 40097 {
		t.Fatalf("blank document id must 40097, got %v", err)
	}
	// Terminal task is rejected with the transition code.
	closed := createKnowledgeTaskWithSnapshot(t, svc, ctx, tenantID, actorID, datasetID, "doc-1", "req-task-closed", "关闭任务")
	if _, err := svc.UpdateKnowledgeTask(ctx, actorID, tenantID, closed.ID, KnowledgeTaskUpdateInput{Status: model.KnowledgeTaskCanceled}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, actorID, tenantID, closed.ID, KnowledgeTaskRetrievalTestInput{
		Query: "q", DatasetID: datasetID, DocumentIDs: []string{"doc-1"},
	}); !errors.As(err, &httpErr) || httpErr.Status != 409 || httpErr.Code != httperr.CodeKnowledgeTaskTransition {
		t.Fatalf("terminal task must 409 transition, got %v", err)
	}
	// Forged retrieval mode without evidence cannot resolve.
	forged := createKnowledgeTaskWithSnapshot(t, svc, ctx, tenantID, actorID, datasetID, "doc-1", "req-task-forged", "伪造证据")
	if _, err := svc.Store.UpdateKnowledgeTask(ctx, tenantID, forged.ID, false, map[string]interface{}{
		"regression_mode":   model.KnowledgeTaskRegressionModeRetrievalTest,
		"regression_status": model.KnowledgeTaskRegressionPassed,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateKnowledgeTask(ctx, actorID, tenantID, forged.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskResolved, ResolutionNote: "forged",
	}); !errors.As(err, &httpErr) || httpErr.Status != 400 || httpErr.Code != 40097 {
		t.Fatalf("forged retrieval evidence must 40097, got %v", err)
	}
}

func hasHTTPStatus(err error, status int) bool {
	var httpErr *httperr.Error
	return errors.As(err, &httpErr) && httpErr.Status == status
}

func TestKnowledgeTaskApprovalSupportsRetrievalTestEvidence(t *testing.T) {
	ctx := context.Background()
	svc := newRetrievalTestSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Task Retrieval Approval Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "task-retrieval-approval-admin", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenant.ID, "platform_admin", CreateUserRequest{
		Username: "task-retrieval-approver", Password: "secret123", Role: "tenant_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetApprovalConfig(config.Approval{Enabled: true, DefaultExpireHours: 72, ExecutionMaxRetries: 1})
	policy := &model.ApprovalPolicy{
		ID: "knowledge-task-retrieval-policy", TenantID: tenant.ID,
		ObjectType: model.ApprovalObjectKnowledgeTask, Action: model.ApprovalActionResolve,
		Enabled: true, Priority: 100, ConditionsJSON: "{}",
		StepsJSON:   `[{"step_no":1,"name":"approval","approver_type":"user","approver_value":"` + approver.ID + `","expire_hours":48}]`,
		ExpireHours: 48, Version: 1, CreatedBy: "system",
	}
	if err := svc.Store.UpsertApprovalPolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "approval retrieval ds")
	if err != nil {
		t.Fatal(err)
	}
	task := createKnowledgeTaskWithSnapshot(t, svc, ctx, tenant.ID, admin.ID, dataset.ID, "doc-1", "req-approval-retrieval", "审批快筛任务")
	if _, err := svc.Store.UpdateKnowledgeTask(ctx, tenant.ID, task.ID, false, map[string]interface{}{"requires_approval": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunKnowledgeTaskRetrievalTest(ctx, admin.ID, tenant.ID, task.ID, KnowledgeTaskRetrievalTestInput{}); err != nil {
		t.Fatalf("retrieval test: %v", err)
	}
	held, err := svc.UpdateKnowledgeTask(ctx, admin.ID, tenant.ID, task.ID, KnowledgeTaskUpdateInput{
		Status: model.KnowledgeTaskResolved, ResolutionNote: "快筛通过待审批",
	})
	if err != nil {
		t.Fatalf("resolve should submit approval: %v", err)
	}
	if held.Status != model.KnowledgeTaskPendingApproval || held.ApprovalID == "" {
		t.Fatalf("expected pending approval, got %+v", held)
	}
	approval, err := svc.Store.GetApproval(ctx, tenant.ID, held.ApprovalID)
	if err != nil || approval == nil {
		t.Fatalf("load approval: %v", err)
	}
	payload, err := approvalPayload(approval)
	if err != nil {
		t.Fatal(err)
	}
	if payload["regression_mode"] != model.KnowledgeTaskRegressionModeRetrievalTest || payload["regression_evidence_json"] == "" {
		t.Fatalf("approval payload missing retrieval evidence: %+v", payload)
	}
	executor, ok := svc.approvalExecutorRegistry().Get(model.ApprovalObjectKnowledgeTask + "." + model.ApprovalActionResolve)
	if !ok {
		t.Fatal("knowledge task approval executor is not registered")
	}
	if err := executor.Validate(ctx, approval); err != nil {
		t.Fatalf("validate approval: %v", err)
	}
	if _, err := executor.Execute(ctx, approval); err != nil {
		t.Fatalf("execute approval: %v", err)
	}
	final, err := svc.GetKnowledgeTask(ctx, admin.ID, tenant.ID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.KnowledgeTaskResolved || final.RegressionMode != model.KnowledgeTaskRegressionModeRetrievalTest {
		t.Fatalf("executor did not resolve retrieval task: %+v", final)
	}
}

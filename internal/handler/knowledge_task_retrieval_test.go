package handler

import (
	"net/http"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestRunKnowledgeTaskRetrievalTestEndpointPersistsEvidenceAndAudits(t *testing.T) {
	env := setupTestEnv(t)
	dataset, err := env.svc.CreateDataset(t.Context(), env.tenantID, "knowledge retrieval")
	if err != nil {
		t.Fatal(err)
	}
	task, err := env.svc.CreateKnowledgeTask(t.Context(), env.tenantID, env.adminID, service.KnowledgeTaskInput{
		Title: "如何申请休假", Category: model.FeedbackAttributionKnowledge, OwnerID: env.adminID, Priority: model.KnowledgeTaskPriorityHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	token := chunkWriteToken(t, env)

	res := env.doRequest(t, http.MethodPost,
		"/api/v1/knowledge-tasks/"+task.ID+"/retrieval-test",
		map[string]any{"query": "年假申请流程", "dataset_id": dataset.ID, "document_ids": []string{"doc-1"}},
		token,
	)
	if res.Code != http.StatusOK {
		t.Fatalf("retrieval-test status = %d, body = %s", res.Code, res.Body.String())
	}
	body := jsonResponse(t, res)
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("retrieval-test data missing: %v", body)
	}
	result, ok := data["result"].(map[string]any)
	if !ok || result["status"] != "passed" {
		t.Fatalf("result missing or not passed: %v", data)
	}
	taskPayload, ok := data["task"].(map[string]any)
	if !ok || taskPayload["regression_mode"] != model.KnowledgeTaskRegressionModeRetrievalTest ||
		taskPayload["regression_status"] != model.KnowledgeTaskRegressionPassed {
		t.Fatalf("task evidence not persisted: %v", taskPayload)
	}
	if result["dataset_id"] != dataset.ID {
		t.Fatalf("dataset_id = %v, want %s", result["dataset_id"], dataset.ID)
	}

	audits, _, err := env.svc.Store.ListAudits(t.Context(), env.tenantID, 1, 20, repository.AuditFilter{Action: "knowledge-task.retrieval-test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 1 || audits[0].ResourceID != task.ID {
		t.Fatalf("audit missing: %+v", audits)
	}
}

func TestRunKnowledgeTaskRetrievalTestEndpointGuardsPayloadPermissionAndMissingTask(t *testing.T) {
	env := setupTestEnv(t)
	dataset, err := env.svc.CreateDataset(t.Context(), env.tenantID, "knowledge retrieval")
	if err != nil {
		t.Fatal(err)
	}
	task, err := env.svc.CreateKnowledgeTask(t.Context(), env.tenantID, env.adminID, service.KnowledgeTaskInput{
		Title: "如何处理退款", Category: model.FeedbackAttributionKnowledge, OwnerID: env.adminID, Priority: model.KnowledgeTaskPriorityHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	token := chunkWriteToken(t, env)

	res := env.doRequest(t, http.MethodPost,
		"/api/v1/knowledge-tasks/"+task.ID+"/retrieval-test",
		map[string]any{"page_size": "not-a-number"}, token)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid payload status = %d, want 400, body = %s", res.Code, res.Body.String())
	}
	if body := jsonResponse(t, res); body["code"] != float64(40097) {
		t.Fatalf("invalid payload code = %v, want 40097", body["code"])
	}

	res = env.doRequest(t, http.MethodPost,
		"/api/v1/knowledge-tasks/does-not-exist/retrieval-test",
		map[string]any{"query": "q", "dataset_id": dataset.ID}, token)
	if res.Code != http.StatusNotFound {
		t.Fatalf("missing task status = %d, want 404, body = %s", res.Code, res.Body.String())
	}

	viewer, err := env.svc.CreateUser(t.Context(), env.tenantID, env.adminID, service.CreateUserRequest{
		Username: "viewer-" + task.ID[:8], Password: "password123", Role: model.RoleViewer,
	})
	if err != nil {
		t.Fatal(err)
	}
	viewerToken := env.tokenFor(t, viewer.ID, env.tenantID, model.RoleViewer)
	res = env.doRequest(t, http.MethodPost,
		"/api/v1/knowledge-tasks/"+task.ID+"/retrieval-test",
		map[string]any{"query": "q", "dataset_id": dataset.ID}, viewerToken)
	if res.Code != http.StatusForbidden {
		t.Fatalf("viewer status = %d, want 403, body = %s", res.Code, res.Body.String())
	}
}

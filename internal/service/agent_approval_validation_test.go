package service

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func requireHTTPErrorCode(t *testing.T, err error, status, code int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d/%d, got nil", status, code)
	}
	he, ok := err.(*httperr.Error)
	if !ok {
		t.Fatalf("expected *httperr.Error, got %T (%v)", err, err)
	}
	if he.Status != status || he.Code != code {
		t.Fatalf("expected %d/%d, got %d/%d (%s)", status, code, he.Status, he.Code, he.Message)
	}
}

// TestApprovalAgentCreateValidationCodes pins the gated create path to the
// same validation codes as CreateAgent so an empty DSL is rejected as
// 40088 before any approval policy is evaluated (A03 regression).
func TestApprovalAgentCreateValidationCodes(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	svc.SetApprovalConfig(config.Approval{Enabled: true})
	admin, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("load bootstrap admin: %v", err)
	}

	_, err = svc.SubmitApproval(ctx, admin.ID, ApprovalSubmitRequest{
		ObjectType: model.ApprovalObjectAgent, Action: model.ApprovalActionCreate,
		ObjectID: "new:empty-dsl", Payload: map[string]any{"title": "Empty DSL", "dsl": map[string]any{}},
		IdempotencyKey: "agent-approval-empty-dsl",
	})
	requireHTTPErrorCode(t, err, 400, 40088)

	_, err = svc.SubmitApproval(ctx, admin.ID, ApprovalSubmitRequest{
		ObjectType: model.ApprovalObjectAgent, Action: model.ApprovalActionCreate,
		ObjectID: "new:empty-title", Payload: map[string]any{"title": "  ", "dsl": map[string]any{"nodes": []any{}}},
		IdempotencyKey: "agent-approval-empty-title",
	})
	requireHTTPErrorCode(t, err, 400, 40087)

	err = validateApprovalAgentCreate(ctx, svc, &model.Approval{
		ObjectType:  model.ApprovalObjectAgent,
		PayloadJSON: `{"title":"Empty DSL","dsl":{}}`,
	})
	requireHTTPErrorCode(t, err, 400, 40088)

	err = validateApprovalAgentCreate(ctx, svc, &model.Approval{
		ObjectType:  model.ApprovalObjectAgent,
		PayloadJSON: `{"title":"","dsl":{"nodes":[1]}}`,
	})
	requireHTTPErrorCode(t, err, 400, 40087)

	if err := validateApprovalAgentCreate(ctx, svc, &model.Approval{
		ObjectType:  model.ApprovalObjectAgent,
		PayloadJSON: `{"title":"Valid Agent","dsl":{"nodes":[1]}}`,
	}); err != nil {
		t.Fatalf("valid agent payload must pass validation: %v", err)
	}
}

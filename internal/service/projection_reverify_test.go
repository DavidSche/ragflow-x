package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func seedLegacyAuthorizationProjection(t *testing.T, svc *Service, ctx context.Context, tenantID string, base *model.AuthorizationProjection, mutate func(*model.AuthorizationProjection)) *model.AuthorizationProjection {
	t.Helper()
	legacy := *base
	legacy.ID = id.New()
	if mutate != nil {
		mutate(&legacy)
	}
	time.Sleep(5 * time.Millisecond)
	legacy.CreatedAt = time.Now().UTC()
	if err := svc.Store.CreateAuthorizationProjection(ctx, &legacy); err != nil {
		t.Fatalf("seed projection: %v", err)
	}
	return &legacy
}

// TestAuditExportReverifiesLegacyAndTamperedAuthorizationProjection closes the
// C-13 read-side gap: a recorded authorization.v1 row or a v2 row whose summary
// hash no longer matches current inputs must never be exported as trusted
// evidence. The read path re-evaluates and appends a fresh v2 projection while
// keeping the old row immutable.
func TestAuditExportReverifiesLegacyAndTamperedAuthorizationProjection(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Audit Reverify Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "reverify-admin", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	answer := finalizeTestAnswer(t, svc, ctx, tenant.ID, admin.ID, "request-reverify-audit")
	if answer.Projection == nil || answer.Projection.PolicyVersion != model.AnswerPolicyVersion {
		t.Fatalf("baseline projection missing: %+v", answer.Projection)
	}

	// Legacy authorization.v1 row is newest but must not be trusted.
	legacy := seedLegacyAuthorizationProjection(t, svc, ctx, tenant.ID, answer.Projection, func(p *model.AuthorizationProjection) {
		p.PolicyVersion = "authorization.v1"
		p.PolicySchemaVersion = "authorization.v1"
		p.PolicyRevision = 0
		p.PolicyValidUntil = nil
		p.PolicyInputHash = "legacy-input"
		p.DecisionHash = "legacy-decision"
	})
	result, err := svc.CreateAuditExportForAnswer(ctx, admin.ID, tenant.ID, AuditExportInput{
		AnswerSnapshotID: answer.Snapshot.ID, IdempotencyKey: "reverify-legacy", TraceID: "trace-reverify-legacy",
	})
	if err != nil {
		t.Fatalf("audit export with legacy projection: %v", err)
	}
	payload, err := os.ReadFile(result.Artifact.FileRef)
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	if strings.Contains(text, `"policy_version":"authorization.v1"`) || strings.Contains(text, "legacy-decision") {
		t.Fatalf("legacy projection leaked into audit export: %s", text)
	}
	if !strings.Contains(text, `"policy_version":"authorization.v2"`) {
		t.Fatalf("audit export must carry re-verified v2 projection: %s", text)
	}
	newest, err := svc.Store.GetAuthorizationProjectionAny(ctx, tenant.ID, answer.Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newest == nil || newest.ID == legacy.ID || newest.PolicyVersion != model.AnswerPolicyVersion {
		t.Fatalf("newest projection was not replaced: newest=%+v legacy=%s", newest, legacy.ID)
	}

	// A v2 row with a tampered decision hash must also be recomputed.
	tampered := seedLegacyAuthorizationProjection(t, svc, ctx, tenant.ID, newest, func(p *model.AuthorizationProjection) {
		p.DecisionHash = "tampered-decision"
	})
	result, err = svc.CreateAuditExportForAnswer(ctx, admin.ID, tenant.ID, AuditExportInput{
		AnswerSnapshotID: answer.Snapshot.ID, IdempotencyKey: "reverify-tampered", TraceID: "trace-reverify-tampered",
	})
	if err != nil {
		t.Fatalf("audit export with tampered projection: %v", err)
	}
	payload, err = os.ReadFile(result.Artifact.FileRef)
	if err != nil {
		t.Fatal(err)
	}
	text = string(payload)
	if strings.Contains(text, "tampered-decision") {
		t.Fatalf("tampered projection summary leaked into audit export: %s", text)
	}
	newest, err = svc.Store.GetAuthorizationProjectionAny(ctx, tenant.ID, answer.Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newest == nil || newest.ID == tampered.ID || newest.DecisionHash != answer.Projection.DecisionHash {
		t.Fatalf("tampered projection was not replaced: newest=%+v tampered=%s", newest, tampered.ID)
	}
}

// TestFeedbackLocalizationReverifiesLegacyAuthorizationProjection verifies the
// same read-side re-verification on the badcase feedback drill-down.
func TestFeedbackLocalizationReverifiesLegacyAuthorizationProjection(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "Feedback Reverify Tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "feedback-reverify-admin", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	answer := finalizeTestAnswer(t, svc, ctx, tenant.ID, admin.ID, "request-reverify-feedback")
	event := &model.KnowledgeOpsEvent{
		RequestID: "request-reverify-feedback", TenantID: tenant.ID, UserID: admin.ID,
		AppType: "chat", AppID: "assistant-1", SessionID: "session-answer",
		Question: "What is retrieval ?", QuestionHash: "hash-reverify-feedback",
		Status: model.KnowledgeOpsCompleted,
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	legacy := seedLegacyAuthorizationProjection(t, svc, ctx, tenant.ID, answer.Projection, func(p *model.AuthorizationProjection) {
		p.PolicyVersion = "authorization.v1"
		p.PolicySchemaVersion = ""
		p.PolicyInputHash = "legacy-input"
		p.DecisionHash = "legacy-decision"
	})
	view, err := svc.FeedbackLocalization(ctx, tenant.ID, event.ID, false)
	if err != nil {
		t.Fatalf("feedback localization: %v", err)
	}
	if !view.Retrieval.ProjectionRecorded || view.Retrieval.Policy != model.AnswerPolicyVersion {
		t.Fatalf("feedback localization must expose re-verified projection: %+v", view.Retrieval)
	}
	newest, err := svc.Store.GetAuthorizationProjectionAny(ctx, tenant.ID, answer.Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newest == nil || newest.ID == legacy.ID || newest.PolicyVersion != model.AnswerPolicyVersion || newest.DecisionHash == "legacy-decision" {
		t.Fatalf("legacy projection was not replaced: newest=%+v legacy=%s", newest, legacy.ID)
	}
}

package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestKnowledgeOpsContentPermissionSplitHTTP guards C-08 (doc/develop/448 §2.4):
// aggregate knowledge-ops endpoints stay available to operators, but callers
// without knowledge-ops:read-content only get a redacted summary, and full-body
// operations (localization, review, conversion, sampled-item review) fail closed.
func TestKnowledgeOpsContentPermissionSplitHTTP(t *testing.T) {
	env := setupQOHandlerEnv(t)
	adminToken := env.token(t, env.adminID, model.RoleTenantAdmin)
	operatorToken := env.token(t, env.operatorID, model.RoleOperator)
	ctx := context.Background()

	now := time.Now().UTC()
	rawQuestion := "很长的敏感问题：" + strings.Repeat("机密正文", 20)
	rawAnswer := strings.Repeat("内部答案", 40)
	rawComment := strings.Repeat("内部反馈备注", 20)
	event := &model.KnowledgeOpsEvent{
		ID: id.New(), RequestID: "qo-content-req", TenantID: env.tenantID, UserID: env.bizID,
		AppType: "chat", AppID: "qo-chat-app", SessionID: "qo-session",
		Question: rawQuestion, QuestionHash: "qo-content-hash",
		AnswerExcerpt: rawAnswer, Status: model.KnowledgeOpsCompleted,
		FeedbackRating: model.FeedbackNegative, FeedbackComment: rawComment,
		CitationsCount: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := env.svc.Store.UpsertKnowledgeOpsEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	findEvent := func(token string) map[string]any {
		t.Helper()
		items, _ := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events", nil, token)))
		for _, item := range items {
			obj := qoObject(t, item)
			if qoString(t, obj, "id") == event.ID {
				return obj
			}
		}
		t.Fatalf("event %s missing from page", event.ID)
		return nil
	}

	// Tenant admin holds read-content: full question/answer, no redaction flag.
	adminEvent := findEvent(adminToken)
	if got := qoString(t, adminEvent, "question"); got != rawQuestion {
		t.Fatalf("admin question = %q, want raw question", got)
	}
	if redacted, _ := adminEvent["content_redacted"].(bool); redacted {
		t.Fatal("admin event must not be marked content_redacted")
	}
	qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/"+event.ID+"/localization", nil, adminToken))

	// Operator has knowledge-ops:read/manage but not read-content.
	operatorEvent := findEvent(operatorToken)
	if redacted, _ := operatorEvent["content_redacted"].(bool); !redacted {
		t.Fatalf("operator event must be marked content_redacted: %v", operatorEvent)
	}
	if got := qoString(t, operatorEvent, "question"); got == rawQuestion {
		t.Fatal("operator must not receive the raw question")
	}
	if got, _ := operatorEvent["answer_excerpt"].(string); got == rawAnswer {
		t.Fatal("operator must not receive the raw answer excerpt")
	}
	if got, _ := operatorEvent["feedback_comment"].(string); got == rawComment {
		t.Fatal("operator must not receive the raw feedback comment")
	}

	// Full-body operations fail closed for the operator.
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/"+event.ID+"/localization", nil, operatorToken),
		http.StatusForbidden, 403, "knowledge ops content permission required")
	// An event outside the caller's visible scope, or one that does not exist,
	// resolves to the not-found contract rather than a database server error.
	if err := env.svc.ReviewKnowledgeOpsEvent(ctx, env.tenantID, "does-not-exist", false,
		repository.KnowledgeOpsReview{Status: model.KnowledgeOpsReviewResolved}, env.adminID); err == nil ||
		!strings.Contains(err.Error(), "knowledge ops event not found") {
		t.Fatalf("missing knowledge-ops event review error = %v, want not-found contract", err)
	}
	if err := env.svc.ReviewKnowledgeOpsEvent(ctx, env.tenantID, event.ID, false,
		repository.KnowledgeOpsReview{Status: model.KnowledgeOpsReviewResolved}, env.operatorID); err == nil {
		t.Fatal("operator review of a knowledge-ops event must be refused")
	}
	if _, err := env.svc.ConvertBadcaseToEvalCase(ctx, env.tenantID, false, event.ID, "missing", env.operatorID); err == nil {
		t.Fatal("operator conversion of a knowledge-ops event must be refused")
	}

	// Sampling items duplicate the body; the list stays readable but redacted,
	// and operator review (which returns the full item) is refused.
	runResp := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/run", map[string]any{}, adminToken)))
	batchID := qoString(t, qoObject(t, runResp["batch"]), "id")
	adminItems, _ := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet,
		"/api/v1/knowledge-ops/samples/batches/"+batchID+"/items", nil, adminToken)))
	if len(adminItems) == 0 {
		t.Fatal("sampling created no items")
	}
	operatorItems, _ := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet,
		"/api/v1/knowledge-ops/samples/batches/"+batchID+"/items", nil, operatorToken)))
	if len(operatorItems) != len(adminItems) {
		t.Fatalf("operator sees %d items, admin sees %d", len(operatorItems), len(adminItems))
	}
	operatorItem := qoObject(t, operatorItems[0])
	if redacted, _ := operatorItem["content_redacted"].(bool); !redacted {
		t.Fatalf("operator sample item must be marked content_redacted: %v", operatorItem)
	}
	if got := qoString(t, operatorItem, "question"); got == rawQuestion {
		t.Fatal("operator sample item must not expose the raw question")
	}
	itemID := qoString(t, operatorItem, "id")
	qoExpectError(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/review",
		map[string]any{"status": "issue", "attribution": "knowledge", "note": "x"}, operatorToken),
		http.StatusForbidden, 403, "knowledge ops content permission required")
}

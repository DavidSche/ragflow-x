package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func newRiskAcceptanceRouter(env *kgTestEnv) *gin.Engine {
	h := New(env.svc)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("handler", h)
		c.Next()
	})
	r.Use(middleware.Auth(env.svc.JWT, env.svc))
	r.Use(middleware.RBAC(env.svc, []middleware.Rule{
		{Method: "POST", Path: "/api/v1/knowledge-ops/change-cases/:id/risk-acceptance", Action: "manage", Resource: "knowledge-lifecycle"},
	}))
	protected := r.Group("/api/v1")
	protected.POST("/knowledge-ops/change-cases/:id/risk-acceptance", acceptKnowledgeChangeRisk)
	return r
}

func seedRiskCase(t *testing.T, env *kgTestEnv, state, coverage string) *model.KnowledgeChangeCase {
	t.Helper()
	now := time.Now().UTC()
	open := "open"
	item := &model.KnowledgeChangeCase{
		ID: id.New(), TenantID: env.tenantA, AssetType: model.LifecycleAssetTypeDataset, AssetID: env.dsAdmin,
		ChangeType: model.ChangeTypeUpdate, State: state, ImpactLevel: "high",
		ImpactIndexStatus: model.ImpactIndexComplete, ImpactIndexReasons: "[]",
		ValidationCoverage: coverage, ValidationWaitReason: "missing coverage",
		CreatedBy: env.adminID, UpdatedBy: env.adminID, CreatedAt: now, UpdatedAt: now,
		RowVersion: 1, OpenMarker: &open,
	}
	if err := env.svc.Store.CreateChangeCase(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	return item
}

func riskRequest(t *testing.T, r *gin.Engine, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBuffer(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r.ServeHTTP(rec, req)
	return rec
}

func TestAcceptKnowledgeChangeRiskHTTP(t *testing.T) {
	env := setupKGHandlerEnv(t)
	r := newRiskAcceptanceRouter(env)
	adminToken := env.token(t, env.adminID, env.tenantA, "tenant_admin")
	operatorToken := env.token(t, env.operator, env.tenantA, "operator")
	bizToken := env.token(t, env.bizUser, env.tenantA, "business_user")
	platformAdmin, err := env.svc.CreateUser(context.Background(), model.PlatformTenantID, string(model.RolePlatformAdmin), service.CreateUserRequest{
		Username: "risk-platform", Password: "password123", Role: model.RolePlatformAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	platformToken := env.token(t, platformAdmin.ID, model.PlatformTenantID, "platform_admin")
	otherToken := env.token(t, env.tenantBAdmin, env.tenantB, "tenant_admin")
	item := seedRiskCase(t, env, model.CaseStateValidationPending, "no_eval_coverage")
	path := "/api/v1/knowledge-ops/change-cases/" + item.ID + "/risk-acceptance"

	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "x"}, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "x"}, bizToken); rec.Code != http.StatusForbidden {
		t.Fatalf("expected RBAC 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "x"}, operatorToken); rec.Code != http.StatusForbidden {
		t.Fatalf("operator must be rejected, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "x"}, platformToken); rec.Code != http.StatusForbidden {
		t.Fatalf("platform admin must be rejected by tenant_admin role check, got %d body=%s", rec.Code, rec.Body.String())
	} else if code, _, _ := kgEnvelope(t, rec); code != 40300 {
		t.Fatalf("expected 40300, got %d", code)
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "  "}, adminToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank reason must be 400, got %d body=%s", rec.Code, rec.Body.String())
	} else if code, _, _ := kgEnvelope(t, rec); code != 40090 {
		t.Fatalf("expected 40090, got %d", code)
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "x"}, otherToken); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant must be 404, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "tenant admin accepted risk"}, adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	code, data, _ := kgEnvelope(t, rec)
	if code != 0 || data["state"] != "approval_pending" || data["risk_accepted_by"] != env.adminID ||
		data["risk_acceptance_reason"] != "tenant admin accepted risk" || data["row_version"].(float64) != 2 {
		t.Fatalf("unexpected response: %v", data)
	}
	if rec := riskRequest(t, r, path, map[string]any{"expected_row_version": 1, "reason": "stale"}, adminToken); rec.Code != http.StatusConflict {
		t.Fatalf("stale version must be 409, got %d body=%s", rec.Code, rec.Body.String())
	} else if code, _, _ := kgEnvelope(t, rec); code != 41180 {
		t.Fatalf("expected 41180, got %d", code)
	}
}

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

type kgTestEnv struct {
	svc          *service.Service
	router       *gin.Engine
	jwtMgr       *jwt.Manager
	tenantA      string
	tenantB      string
	adminID      string
	operator     string
	bizUser      string
	teamID       string
	dsAdmin      string
	dsOp         string
	dsClaimOp    string
	dsB          string
	tenantBAdmin string
}

func kgDatasetResolve(svc *service.Service) middleware.ResolveContext {
	return func(c *gin.Context) (string, string, string, error) {
		tenantID := c.GetString(middleware.ContextTenantID)
		link, err := svc.Store.GetDatasetLink(c.Request.Context(), tenantID, c.Param("id"))
		if err != nil {
			return "", "", "", err
		}
		if link == nil {
			return tenantID, "", "", nil
		}
		return tenantID, link.ProjectID, "", nil
	}
}

func setupKGHandlerEnv(t *testing.T) *kgTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "kg_handler_test.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	jwtMgr := jwt.NewManager("test-jwt-secret-for-knowledge-governance-32b", 24)
	svc := service.New(repository.NewStore(gdb), ragflow.NewMock(), jwtMgr, "test-encrypt-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	h := New(svc)

	resolve := kgDatasetResolve(svc)
	rules := []middleware.Rule{
		{Method: "GET", Path: "/api/v1/knowledge-lifecycle/governance-defaults", Action: "read", Resource: "knowledge-lifecycle"},
		{Method: "PUT", Path: "/api/v1/knowledge-lifecycle/governance-defaults", Action: "manage", Resource: "knowledge-lifecycle"},
		{Method: "GET", Path: "/api/v1/knowledge-lifecycle/governance-todos", Action: "read", Resource: "knowledge-lifecycle"},
		{Method: "GET", Path: "/api/v1/datasets/:id/governance", Action: "read", Resource: "dataset", Resolve: resolve},
		{Method: "POST", Path: "/api/v1/datasets/:id/governance/confirm", Action: "confirm:own", Resource: "knowledge-lifecycle", Resolve: resolve},
		{Method: "POST", Path: "/api/v1/datasets/:id/governance/claim", Action: "confirm:own", Resource: "knowledge-lifecycle", Resolve: resolve},
		{Method: "GET", Path: "/api/v1/assets/:assetType/:assetId", Action: "read", Resource: "knowledge-lifecycle"},
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("handler", h)
		c.Next()
	})
	r.Use(middleware.Auth(svc.JWT, svc))
	r.Use(middleware.RBAC(svc, rules))
	protected := r.Group("/api/v1")
	{
		protected.GET("/knowledge-lifecycle/governance-defaults", getGovernanceDefaults)
		protected.PUT("/knowledge-lifecycle/governance-defaults", putGovernanceDefaults)
		protected.GET("/knowledge-lifecycle/governance-todos", listGovernanceTodos)
		protected.GET("/datasets/:id/governance", getDatasetGovernance)
		protected.POST("/datasets/:id/governance/confirm", confirmDatasetGovernance)
		protected.POST("/datasets/:id/governance/claim", claimDatasetGovernance)
		protected.GET("/assets/:assetType/:assetId", getAsset360)
	}

	ctx := context.Background()
	platformAdmin, err := svc.CreateUser(ctx, model.PlatformTenantID, string(model.RolePlatformAdmin), service.CreateUserRequest{
		Username: "kg-platform", Password: "password123", Role: model.RolePlatformAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	tenantA, err := svc.CreateTenant(ctx, "kg-tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	tenantB, err := svc.CreateTenant(ctx, "kg-tenant-b")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenantA.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "kg-admin", Password: "password123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := svc.CreateUser(ctx, tenantA.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "kg-operator", Password: "password123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	biz, err := svc.CreateUser(ctx, tenantA.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "kg-biz", Password: "password123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	tenantBAdmin, err := svc.CreateUser(ctx, tenantB.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "kg-admin-b", Password: "password123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, tenantA.ID, "kg-team", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AddUserToTeam(ctx, tenantA.ID, team.ID, operator.ID); err != nil {
		t.Fatal(err)
	}
	dsAdmin, err := svc.CreateDatasetWithActor(ctx, tenantA.ID, admin.ID, "kg-ds-admin")
	if err != nil {
		t.Fatal(err)
	}
	dsOp, err := svc.CreateDatasetWithActor(ctx, tenantA.ID, operator.ID, "kg-ds-op")
	if err != nil {
		t.Fatal(err)
	}
	dsClaimOp, err := svc.CreateDatasetWithActor(ctx, tenantA.ID, operator.ID, "kg-ds-claim-op")
	if err != nil {
		t.Fatal(err)
	}
	dsB, err := svc.CreateDatasetWithActor(ctx, tenantB.ID, tenantBAdmin.ID, "kg-ds-b")
	if err != nil {
		t.Fatal(err)
	}
	return &kgTestEnv{
		svc: svc, router: r, jwtMgr: jwtMgr, tenantA: tenantA.ID, tenantB: tenantB.ID,
		adminID: admin.ID, operator: operator.ID, bizUser: biz.ID, teamID: team.ID,
		dsAdmin: dsAdmin.ID, dsOp: dsOp.ID, dsClaimOp: dsClaimOp.ID, dsB: dsB.ID, tenantBAdmin: tenantBAdmin.ID,
	}
}

func (e *kgTestEnv) token(t *testing.T, userID, tenantID, role string) string {
	t.Helper()
	token, err := e.jwtMgr.Issue(userID, tenantID, "kg-user", role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (e *kgTestEnv) do(t *testing.T, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var req *http.Request
	if body != nil {
		raw, _ := json.Marshal(body)
		req = httptest.NewRequest(method, path, bytes.NewBuffer(raw))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	e.router.ServeHTTP(rec, req)
	return rec
}

func kgEnvelope(t *testing.T, rec *httptest.ResponseRecorder) (code int64, data map[string]any, raw map[string]any) {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v body=%s", err, rec.Body.String())
	}
	if c, ok := env["code"].(float64); ok {
		code = int64(c)
	}
	data, _ = env["data"].(map[string]any)
	return code, data, env
}

func (e *kgTestEnv) expectStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, code int64) map[string]any {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("expected HTTP %d, got %d body=%s", status, rec.Code, rec.Body.String())
	}
	got, data, _ := kgEnvelope(t, rec)
	if got != code {
		t.Fatalf("expected business code %d, got %d body=%s", code, got, rec.Body.String())
	}
	return data
}

func validDefaultsBody(version int) map[string]any {
	return map[string]any{
		"expected_policy_version":      version,
		"default_owner_team_id":        nil,
		"default_sensitivity":          "internal",
		"default_business_domain":      "知识工程",
		"default_validity_mode":        "indefinite",
		"default_validity_days":        nil,
		"default_review_interval_days": nil,
		"reason":                       "初始化默认策略",
	}
}

func TestKnowledgeGovernanceDefaultsHTTP(t *testing.T) {
	env := setupKGHandlerEnv(t)
	adminToken := env.token(t, env.adminID, env.tenantA, "tenant_admin")
	operatorToken := env.token(t, env.operator, env.tenantA, "operator")
	bizToken := env.token(t, env.bizUser, env.tenantA, "business_user")

	// No token → 401.
	if rec := env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-defaults", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	// business_user lacks read → 403 at RBAC.
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-defaults", nil, bizToken), 403, 403)
	// operator lacks manage → 403 at RBAC.
	env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", validDefaultsBody(0), operatorToken), 403, 403)

	// Empty defaults view.
	data := env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-defaults", nil, adminToken), 200, 0)
	if data["policy_version"].(float64) != 0 {
		t.Fatalf("empty defaults policy_version mismatch: %v", data)
	}
	for _, key := range []string{"default_owner_team_id", "default_sensitivity", "default_business_domain", "default_validity_mode", "default_validity_days", "default_review_interval_days"} {
		if _, ok := data[key]; !ok || data[key] != nil {
			t.Fatalf("default %s should be present and null (%v)", key, data)
		}
	}

	// Unknown top-level key → 400/40000.
	bad := validDefaultsBody(0)
	bad["unexpected"] = true
	env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", bad, adminToken), 400, 40000)
	// Missing required key → 400/40000.
	missing := validDefaultsBody(0)
	delete(missing, "reason")
	env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", missing, adminToken), 400, 40000)
	// Invalid enum → 400/40000.
	invalid := validDefaultsBody(0)
	invalid["default_sensitivity"] = "secret"
	env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", invalid, adminToken), 400, 40000)
	// Wrong expected version on empty row → 409/41180 with current view as data.
	conflict := env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", validDefaultsBody(7), adminToken), 409, 41180)
	if conflict == nil || conflict["policy_version"].(float64) != 0 {
		t.Fatalf("409 data should carry latest defaults view: %v", conflict)
	}

	// Create.
	created := env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", validDefaultsBody(0), adminToken), 200, 0)
	createdDefaults, _ := created["defaults"].(map[string]any)
	if createdDefaults == nil || createdDefaults["policy_version"].(float64) != 1 || created["refreshed_dataset_count"].(float64) != 0 || created["refreshed_field_count"].(float64) != 0 {
		t.Fatalf("defaults create response mismatch: %v", created)
	}

	// Wrong version after create → 409/41180 carrying latest view (policy_version=1).
	conflict = env.expectStatus(t, env.do(t, http.MethodPut, "/api/v1/knowledge-lifecycle/governance-defaults", validDefaultsBody(0), adminToken), 409, 41180)
	if conflict == nil || conflict["policy_version"].(float64) != 1 {
		t.Fatalf("409 data should carry policy_version=1: %v", conflict)
	}

	// GET reflects the stored defaults and writes no business mutation.
	data = env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-defaults", nil, adminToken), 200, 0)
	if data["default_sensitivity"] != "internal" || data["default_business_domain"] != "知识工程" || data["default_validity_mode"] != "indefinite" || data["default_review_interval_days"] != nil {
		t.Fatalf("stored defaults mismatch: %v", data)
	}
}

func TestKnowledgeGovernanceDatasetHTTP(t *testing.T) {
	env := setupKGHandlerEnv(t)
	adminToken := env.token(t, env.adminID, env.tenantA, "tenant_admin")
	operatorToken := env.token(t, env.operator, env.tenantA, "operator")
	bizToken := env.token(t, env.bizUser, env.tenantA, "business_user")
	tenantBToken := env.token(t, env.tenantBAdmin, env.tenantB, "tenant_admin")

	// Cross-tenant GET → 404 (tenant from token only).
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/datasets/"+env.dsAdmin+"/governance", nil, tenantBToken), 404, 404)

	// Read dataset governance view.
	view := env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/datasets/"+env.dsAdmin+"/governance", nil, adminToken), 200, 0)
	if view["governance_version"].(float64) != 1 || view["asset_type"] != "dataset" {
		t.Fatalf("dataset governance view mismatch: %v", view)
	}
	fields, _ := view["fields"].(map[string]any)
	if len(fields) != 5 {
		t.Fatalf("expected 5 governance fields, got %v", fields)
	}

	// business_user lacks confirm:own → 403 at RBAC.
	env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsOp+"/governance/claim", map[string]any{"expected_governance_version": 1}, bizToken), 403, 403)

	// Unknown key in confirm body → 400/40000.
	env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsOp+"/governance/confirm",
		map[string]any{"expected_governance_version": 1, "fields": map[string]any{"sensitivity": map[string]any{"value": "internal", "reason": "x", "extra": 1}}}, operatorToken), 400, 40000)
	// Unknown nested key in fields → 400/40000.
	env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsOp+"/governance/confirm",
		map[string]any{"expected_governance_version": 1, "fields": map[string]any{"bogus": map[string]any{}}}, operatorToken), 400, 40000)

	// Stale version on confirm → 409/41180 with latest DatasetGovernanceView as data.
	conflict := env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsOp+"/governance/confirm",
		map[string]any{"expected_governance_version": 9, "fields": map[string]any{"sensitivity": map[string]any{"value": "confidential", "reason": "复核"}}}, operatorToken), 409, 41180)
	if conflict == nil || conflict["governance_version"].(float64) != 1 {
		t.Fatalf("409 data should carry latest dataset view: %v", conflict)
	}

	// Valid confirm succeeds and bumps governance_version once.
	confirmed := env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsOp+"/governance/confirm",
		map[string]any{"expected_governance_version": 1, "fields": map[string]any{"sensitivity": map[string]any{"value": "confidential", "reason": "复核"}}}, operatorToken), 200, 0)
	if confirmed["governance_version"].(float64) != 2 {
		t.Fatalf("confirm should bump governance_version: %v", confirmed)
	}
	confirmedFields, _ := confirmed["fields"].(map[string]any)
	sens, _ := confirmedFields["sensitivity"].(map[string]any)
	if sens["state"] != "confirmed" || sens["source"] != "manual" {
		t.Fatalf("confirmed sensitivity field mismatch: %v", sens)
	}

	// Claim of other-owned dataset by operator → 403/403.
	env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsAdmin+"/governance/claim",
		map[string]any{"expected_governance_version": 1, "reason": "越权"}, operatorToken), 403, 403)

	// Claim own dataset with explicit null owner_team_id (optional omitted uses keep; explicit null clears).
	claimed := env.expectStatus(t, env.do(t, http.MethodPost, "/api/v1/datasets/"+env.dsClaimOp+"/governance/claim",
		map[string]any{"expected_governance_version": 1, "owner_team_id": nil, "reason": "认领"}, operatorToken), 200, 0)
	if claimed["governance_version"].(float64) != 2 {
		t.Fatalf("claim should bump governance_version: %v", claimed)
	}
	claimFields, _ := claimed["fields"].(map[string]any)
	claimOwner, _ := claimFields["owner"].(map[string]any)
	ownerVal, _ := claimOwner["value"].(map[string]any)
	if ownerVal["owner_id"] != env.operator || ownerVal["owner_team_id"] != nil || claimOwner["state"] != "confirmed" || claimOwner["source"] != "manual" {
		t.Fatalf("claimed owner field mismatch: %v", claimOwner)
	}
}

func TestKnowledgeGovernanceAsset360AndTodosHTTP(t *testing.T) {
	env := setupKGHandlerEnv(t)
	adminToken := env.token(t, env.adminID, env.tenantA, "tenant_admin")

	// Asset 360 for dataset.
	asset := env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/assets/dataset/"+env.dsAdmin, nil, adminToken), 200, 0)
	if asset["asset_type"] != "dataset" || asset["asset_id"] != env.dsAdmin {
		t.Fatalf("asset 360 identity mismatch: %v", asset)
	}
	sections, _ := asset["sections"].(map[string]any)
	if len(sections) != 6 {
		t.Fatalf("asset 360 should have 6 sections: %v", sections)
	}
	for _, key := range []string{"identity", "governance", "quality", "relations", "lifecycle", "audit"} {
		if sections[key] == nil {
			t.Fatalf("missing section %s: %v", key, sections)
		}
	}
	if sections["relations"].(map[string]any)["status"] != "not_verified" || sections["lifecycle"].(map[string]any)["status"] != "not_implemented" {
		t.Fatalf("constant section statuses mismatch: %v", sections)
	}

	// Missing asset → 404; unsupported asset type → 400.
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/assets/dataset/does-not-exist", nil, adminToken), 404, 404)
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/assets/assistant/"+env.dsAdmin, nil, adminToken), 400, 40000)

	// Governance todos: defaults + filters + validation.
	todos := env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-todos", nil, adminToken), 200, 0)
	if todos["page"].(float64) != 1 || todos["page_size"].(float64) != 20 || todos["total"].(float64) < 1 {
		t.Fatalf("todos page defaults mismatch: %v", todos)
	}
	items, _ := todos["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("expected at least one governance todo: %v", todos)
	}
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-todos?page_size=0", nil, adminToken), 400, 40000)
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-todos?todo_type=bogus", nil, adminToken), 400, 40000)
	env.expectStatus(t, env.do(t, http.MethodGet, "/api/v1/knowledge-lifecycle/governance-todos?priority=P9", nil, adminToken), 400, 40000)

	filtered := env.expectStatus(t, env.do(t, http.MethodGet,
		"/api/v1/knowledge-lifecycle/governance-todos?asset_id="+env.dsAdmin+"&field=sensitivity&todo_type=sensitivity_unclassified&priority=P0", nil, adminToken), 200, 0)
	if filtered["total"].(float64) != 1 {
		t.Fatalf("filtered todos expected 1 item: %v", filtered)
	}
}

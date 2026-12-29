package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func dataScopeCall(t *testing.T, h *Handler, method, target, body, userID, tenantID string, fn func(*gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, target, bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Idempotency-Key", "ds-handler-test-key")
	c.Set(middleware.ContextUserID, userID)
	c.Set(middleware.ContextTenantID, tenantID)
	fn(c)
	return rec
}

func TestDataScopeHandlersAuthorizationAndNoPolicy(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	business, err := env.svc.CreateUser(ctx, env.tenantID, "", service.CreateUserRequest{
		Username: "ds-handler-business", Password: "password123", Role: "business_user",
	})
	if err != nil {
		t.Fatal(err)
	}

	// A business user without data-scope:manage is refused before any policy lookup.
	rec := dataScopeCall(t, env.h, http.MethodPost, "/api/v1/data-scope/activation-requests",
		`{"reason":"test"}`, business.ID, env.tenantID, env.h.RequestDataScopeActivation)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("business user status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}

	// Tenant admin is authorized but no policy is configured: handler returns 400 40000.
	rec = dataScopeCall(t, env.h, http.MethodPost, "/api/v1/data-scope/activation-requests",
		`{"reason":"test"}`, env.adminID, env.tenantID, env.h.RequestDataScopeActivation)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no-policy status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 40000 {
		t.Fatalf("no-policy code = %d, want 40000", body.Code)
	}
}

func TestDataScopePolicyOpsHandlers(t *testing.T) {
	env := setupTestEnv(t)

	// A missing state row fails closed with the frozen 41301 error and never
	// silently initializes a policy version.
	rec := dataScopeCall(t, env.h, http.MethodPost, "/api/v1/data-scope/policy-input-changes",
		`{"reason":"upstream change"}`, env.adminID, env.tenantID, env.h.NotifyDataScopePolicyInputChanged)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unactivated policy input status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}

	// Purge succeeds with zero expired facts and returns the typed payload.
	rec = dataScopeCall(t, env.h, http.MethodPost, "/api/v1/data-scope/purge-expired",
		``, env.adminID, env.tenantID, env.h.PurgeExpiredDataScopeFacts)
	if rec.Code != http.StatusOK {
		t.Fatalf("purge status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			Purged int `json:"purged"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 0 || body.Data.Purged != 0 {
		t.Fatalf("purge body = %+v", body)
	}
}

func TestDataScopeUnresolvedAssistantsHandler(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	business, err := env.svc.CreateUser(ctx, env.tenantID, "", service.CreateUserRequest{
		Username: "ds-unresolved-business", Password: "password123", Role: "business_user",
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/unresolved-assistants",
		``, business.ID, env.tenantID, env.h.ListDataScopeUnresolvedAssistants)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("business unresolved status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	rec = dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/unresolved-assistants",
		``, env.adminID, env.tenantID, env.h.ListDataScopeUnresolvedAssistants)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin unresolved status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			TenantID          string `json:"tenant_id"`
			Count             int    `json:"count"`
			NoBusinessContent bool   `json:"no_business_content"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 0 || body.Data.TenantID != env.tenantID || body.Data.Count != 0 || !body.Data.NoBusinessContent {
		t.Fatalf("unresolved handler body = %+v", body)
	}
}

func TestDataScopeModeAndDiagnosticsHandlers(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	business, err := env.svc.CreateUser(ctx, env.tenantID, "", service.CreateUserRequest{
		Username: "ds-mode-business", Password: "password123", Role: "business_user",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Authorize before payload/policy lookup: business user is refused both routes.
	rec := dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"restricted","reason":"x"}`, business.ID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("business mode status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	rec = dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/diagnostics",
		``, business.ID, env.tenantID, env.h.GetDataScopeDiagnostics)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("business diagnostics status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}

	// Unactivated tenant diagnostics is explicitly pre_activation and never
	// silently creates a policy version.
	rec = dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/diagnostics",
		``, env.adminID, env.tenantID, env.h.GetDataScopeDiagnostics)
	if rec.Code != http.StatusOK {
		t.Fatalf("pre-activation diagnostics status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var modeResp struct {
		Code int `json:"code"`
		Data struct {
			EffectiveMode     string `json:"effective_mode"`
			PreActivation     bool   `json:"pre_activation"`
			NoBusinessContent bool   `json:"no_business_content"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &modeResp); err != nil {
		t.Fatal(err)
	}
	if modeResp.Code != 0 || modeResp.Data.EffectiveMode != "pre_activation" || !modeResp.Data.PreActivation || !modeResp.Data.NoBusinessContent {
		t.Fatalf("pre-activation diagnostics body = %+v", modeResp)
	}

	// Mode route fails closed without state and rejects direct emergency mode.
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"restricted","reason":"incident"}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unactivated mode status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if err := env.svc.Store.CreateDataScopeState(ctx, &model.DataScopeState{
		TenantID: env.tenantID, PolicyVersion: 1, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
	}); err != nil {
		t.Fatal(err)
	}
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"emergency_exception","reason":"incident"}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("direct emergency mode status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"restricted","reason":"incident","expected_policy_version":1}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusOK {
		t.Fatalf("enter restricted status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var stateResp struct {
		Code int `json:"code"`
		Data struct {
			Mode             string `json:"mode"`
			PolicyVersion    int64  `json:"policy_version"`
			RestrictedReason bool   `json:"restricted_reason_present"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stateResp); err != nil {
		t.Fatal(err)
	}
	if stateResp.Data.Mode != model.DataScopeModeRestricted || stateResp.Data.PolicyVersion != 2 || !stateResp.Data.RestrictedReason {
		t.Fatalf("enter restricted body = %+v", stateResp)
	}
	rec = dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/diagnostics",
		``, env.adminID, env.tenantID, env.h.GetDataScopeDiagnostics)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"effective_mode":"restricted"`)) {
		t.Fatalf("restricted diagnostics = %d %s", rec.Code, rec.Body.String())
	}
	// Stale version and missing precheck evidence are refused.
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"enforcing","reason":"restore","precheck_evidence":"precheck","expected_policy_version":1}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale exit status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"enforcing","reason":"restore","expected_policy_version":2}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("exit without evidence status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	rec = dataScopeCall(t, env.h, http.MethodPut, "/api/v1/data-scope/mode",
		`{"mode":"enforcing","reason":"restore","precheck_evidence":"precheck #1","expected_policy_version":2}`, env.adminID, env.tenantID, env.h.ChangeDataScopeMode)
	if rec.Code != http.StatusOK {
		t.Fatalf("exit restricted status = %d; body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stateResp); err != nil {
		t.Fatal(err)
	}
	if stateResp.Data.Mode != model.DataScopeModeEnforcing || stateResp.Data.PolicyVersion != 3 || stateResp.Data.RestrictedReason {
		t.Fatalf("exit restricted body = %+v", stateResp)
	}
}

// ScenarioID: SC-DS-15
// A platform governance role holding explicit governance.read and read:data-scope
// may read the metadata-only DataScope governance surface for a tenant, while a
// business read of that tenant's dataset is still independently refused by the
// DataScope layer (41316). Platform governance is not a DataScope bypass even
// when the role also holds the business RBAC permission read:chat.
func TestDataScopePlatformGovernanceRoleReadsGovernanceSurfaceButNotBusinessData(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	operator, err := env.svc.CreateUser(ctx, model.PlatformTenantID, model.RolePlatformAdmin, service.CreateUserRequest{
		Username: "ds15-governor", Password: "password123", Role: model.RolePlatformAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	role, err := env.svc.CreateRole(ctx, env.platformID, model.RolePlatformAdmin, service.CreateRoleRequest{
		Name: "data-scope governance reader", Scope: model.RoleScopePlatform,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SetRolePermissions(ctx, env.platformID, model.RolePlatformAdmin, role.ID, []service.PermissionSpec{
		{Action: "governance.read", Resource: "tenant", Effect: model.PermissionEffectAllow},
		{Action: "read", Resource: "data-scope", Effect: model.PermissionEffectAllow},
		{Action: "read", Resource: "chat", Effect: model.PermissionEffectAllow},
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Store.AssignUserRole(ctx, operator.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Store.RemoveUserRole(ctx, operator.ID, model.RolePlatformAdmin); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Store.CreateDataScopeState(ctx, &model.DataScopeState{
		TenantID: env.tenantID, PolicyVersion: 1, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "ds15-link", TenantID: env.tenantID, RAGFlowDatasetID: "rag-ds15", Name: "ds15-kb",
	}); err != nil {
		t.Fatal(err)
	}

	rec := dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/diagnostics",
		``, operator.ID, env.tenantID, env.h.GetDataScopeDiagnostics)
	if rec.Code != http.StatusOK {
		t.Fatalf("governance diagnostics status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var diag struct {
		Code int `json:"code"`
		Data struct {
			NoBusinessContent bool `json:"no_business_content"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Code != 0 || !diag.Data.NoBusinessContent {
		t.Fatalf("governance diagnostics = %+v", diag)
	}
	rec = dataScopeCall(t, env.h, http.MethodGet, "/api/v1/data-scope/unresolved-assistants",
		``, operator.ID, env.tenantID, env.h.ListDataScopeUnresolvedAssistants)
	if rec.Code != http.StatusOK {
		t.Fatalf("governance unresolved status = %d; body=%s", rec.Code, rec.Body.String())
	}

	rec = dataScopeCall(t, env.h, http.MethodGet,
		"/api/v1/chats/chunk?dataset=rag-ds15&doc=doc-1&chunk=chunk-1",
		``, operator.ID, env.tenantID, env.h.ChatChunk)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("business read status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	var businessBody struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &businessBody); err != nil {
		t.Fatal(err)
	}
	if businessBody.Code != 41316 {
		t.Fatalf("business read code = %d, want 41316; body=%s", businessBody.Code, rec.Body.String())
	}
}

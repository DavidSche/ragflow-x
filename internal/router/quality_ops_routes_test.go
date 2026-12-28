package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/handler"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/pkg/ratelimit"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func newQualityOpsRouterTestService(t *testing.T) (*service.Service, http.Handler) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "quality-ops-routes.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if raw, dbErr := gdb.DB(); dbErr == nil {
			_ = raw.Close()
		}
	})
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	svc := service.New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("quality-ops-routes-secret", 1), "quality-ops-routes-key")
	engine := New(config.Config{
		Server: config.Server{Mode: "test"},
	}, handler.New(svc), ratelimit.NewMemory())
	return svc, engine
}

// TestQualityOpsV222RouteTable pins every route added in migration v222 to an
// explicit RBAC rule. The handler tests prove what each handler answers, while
// this test proves the middleware layer maps each verb+path to the intended
// resource/action before the handler is reached.
func TestQualityOpsV222RouteTable(t *testing.T) {
	svc, engine := newQualityOpsRouterTestService(t)

	type routeExpectation struct {
		method   string
		path     string
		action   string
		resource string
	}
	expectations := []routeExpectation{
		{http.MethodGet, "/api/v1/quality/layers", "read", "knowledge-ops"},
		{http.MethodGet, "/api/v1/datasets/:id/quality-gates", "read", "knowledge-lifecycle"},
		{http.MethodGet, "/api/v1/eval-judge/protocols", "read", "eval-judge"},
		{http.MethodPost, "/api/v1/eval-judge/protocols", "manage", "eval-judge"},
		{http.MethodGet, "/api/v1/eval-judge/calibrations", "read", "eval-judge"},
		{http.MethodPost, "/api/v1/eval-judge/calibrations", "manage", "eval-judge"},
		{http.MethodGet, "/api/v1/eval-judge/policy", "read", "eval-judge"},
		{http.MethodPut, "/api/v1/eval-judge/policy", "manage", "eval-judge"},
		{http.MethodPost, "/api/v1/eval-judge/runs", "manage", "eval-judge"},
		{http.MethodGet, "/api/v1/eval-judge/runs", "read", "eval-judge"},
		{http.MethodGet, "/api/v1/eval-judge/runs/:runId", "read", "eval-judge"},
		{http.MethodPost, "/api/v1/eval-cases/:id/confirm", "manage", "eval-set"},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/run", "manage", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/samples/batches", "read", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/samples/batches/:batchId/items", "read", "knowledge-ops"},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/:itemId/review", "manage", "knowledge-ops"},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/:itemId/assign", "manage", "knowledge-ops"},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/:itemId/convert", "manage", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", "read", "knowledge-ops"},
		{http.MethodPost, "/api/v1/knowledge-ops/weekly-reports/generate", "manage", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/weekly-reports/:reportId", "read", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/events", "read", "knowledge-ops"},
		{http.MethodGet, "/api/v1/knowledge-ops/events/:id/localization", "read", "knowledge-ops"},
	}

	rules := map[string]struct {
		action   string
		resource string
		hasScope bool
	}{}
	for _, rule := range accessRules(svc) {
		rules[rule.Method+" "+rule.Path] = struct {
			action   string
			resource string
			hasScope bool
		}{rule.Action, rule.Resource, rule.Resolve != nil}
	}

	pathParams := strings.NewReplacer(
		":id", "missing", ":runId", "missing", ":batchId", "missing",
		":itemId", "missing", ":reportId", "missing",
	)
	for _, want := range expectations {
		key := want.method + " " + want.path
		rule, ok := rules[key]
		if !ok {
			t.Errorf("v222 route has no RBAC rule: %s", key)
			continue
		}
		if rule.action != want.action || rule.resource != want.resource {
			t.Errorf("%s maps to %s:%s, want %s:%s", key, rule.resource, rule.action, want.resource, want.action)
		}
		if want.path == "/api/v1/eval-cases/:id/confirm" && !rule.hasScope {
			t.Errorf("%s must resolve the eval-case scope", key)
		}
		// Without a token the route must exist under protected auth and answer
		// 401; a typo in the route table would surface as 404 here.
		req := httptest.NewRequest(want.method, pathParams.Replace(want.path), nil)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous status = %d, want 401", key, rec.Code)
		}
	}
}

// TestQualityOpsV222RoutePermissionsThroughMiddleware exercises the real auth +
// RBAC middleware stack: operator has knowledge-ops but not eval-judge; business
// user has neither.
func TestQualityOpsV222RoutePermissionsThroughMiddleware(t *testing.T) {
	svc, engine := newQualityOpsRouterTestService(t)

	ctx := context.Background()
	if err := svc.BootstrapAdmin(ctx, "qo-router-admin", "admin12345"); err != nil {
		t.Fatal(err)
	}
	platformAdmin, err := svc.Store.GetUserByUsername(ctx, "qo-router-admin")
	if err != nil || platformAdmin == nil {
		t.Fatalf("bootstrap admin lookup failed: %v", err)
	}
	tenant, err := svc.CreateTenant(ctx, "qo-router-tenant")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := svc.CreateUser(ctx, tenant.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "qo-router-op", Password: "password123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	biz, err := svc.CreateUser(ctx, tenant.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "qo-router-biz", Password: "password123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	operatorToken, err := svc.JWT.Issue(operator.ID, tenant.ID, operator.Username, string(model.RoleOperator))
	if err != nil {
		t.Fatal(err)
	}
	bizToken, err := svc.JWT.Issue(biz.ID, tenant.ID, biz.Username, string(model.RoleBusinessUser))
	if err != nil {
		t.Fatal(err)
	}

	call := func(method, path, token string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	if status := call(http.MethodGet, "/api/v1/knowledge-ops/samples/batches", operatorToken); status != http.StatusOK {
		t.Errorf("operator GET samples/batches status = %d, want 200", status)
	}
	// Weekly reports and citation audit aggregate across every app/dataset in
	// the tenant, so knowledge-ops read alone is not enough: they require
	// governance.read on the tenant.
	if status := call(http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", operatorToken); status != http.StatusForbidden {
		t.Errorf("operator GET weekly-reports status = %d, want 403", status)
	}
	if status := call(http.MethodGet, "/api/v1/knowledge-ops/citation-audit/runs", operatorToken); status != http.StatusForbidden {
		t.Errorf("operator GET citation-audit/runs status = %d, want 403", status)
	}
	if status := call(http.MethodGet, "/api/v1/eval-judge/runs", operatorToken); status != http.StatusForbidden {
		t.Errorf("operator GET eval-judge/runs status = %d, want 403", status)
	}
	if status := call(http.MethodGet, "/api/v1/eval-judge/protocols", operatorToken); status != http.StatusForbidden {
		t.Errorf("operator GET eval-judge/protocols status = %d, want 403", status)
	}
	if status := call(http.MethodGet, "/api/v1/knowledge-ops/events", bizToken); status != http.StatusForbidden {
		t.Errorf("business user GET knowledge-ops/events status = %d, want 403", status)
	}
	if status := call(http.MethodPost, "/api/v1/knowledge-ops/samples/run", bizToken); status != http.StatusForbidden {
		t.Errorf("business user POST samples/run status = %d, want 403", status)
	}
	if status := call(http.MethodGet, "/api/v1/eval-judge/runs", bizToken); status != http.StatusForbidden {
		t.Errorf("business user GET eval-judge/runs status = %d, want 403", status)
	}
}

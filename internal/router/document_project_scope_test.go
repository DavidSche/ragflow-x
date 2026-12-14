package router_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// TestDatasetDocumentSubtreeIsProjectScoped locks review F3. The dataset's own
// routes (`GET /datasets/:id`, config, graph, change-events, …) resolved the
// dataset's project through `resolveDatasetScope`, but every document route
// underneath it did not — 21 of 23 rules carried `document` permissions with no
// resolver, so the matrix's `（own）` column was enforced only on the dataset
// itself. A business user of another team could not see the dataset, and could
// still list its documents, read a preview, read chunks and trigger a parse.
func TestDatasetDocumentSubtreeIsProjectScoped(t *testing.T) {
	app := newTestApp(t)
	defer app.close()
	ctx := context.Background()

	tenant, err := app.svc.CreateTenant(ctx, "document-scope-demo")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := app.svc.CreateUser(ctx, tenant.ID, "", service.CreateUserRequest{
		Username: "doc_scope_admin", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) string {
		u, err := app.svc.CreateUser(ctx, tenant.ID, "", service.CreateUserRequest{
			Username: name, Password: "secret123", Role: model.RoleOperator,
		})
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	insiderID := mk("doc_scope_insider")
	_ = mk("doc_scope_outsider") // created for its login, not its id

	team, err := app.svc.CreateTeam(ctx, tenant.ID, "Doc Scope Team", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.svc.AddUserToTeam(ctx, tenant.ID, team.ID, insiderID); err != nil {
		t.Fatal(err)
	}
	project, err := app.svc.CreateProject(ctx, tenant.ID, admin.ID, "Doc Scope Project", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.svc.BindProjectTeams(ctx, tenant.ID, project.ID, []string{team.ID}); err != nil {
		t.Fatal(err)
	}
	link := &model.DatasetLink{
		ID: "ds-scope-link", TenantID: tenant.ID, RAGFlowDatasetID: "rf-ds-scope-link",
		Name: "Scoped Dataset", ProjectID: project.ID,
	}
	if err := app.svc.Store.CreateDatasetLink(ctx, link); err != nil {
		t.Fatal(err)
	}

	base := "/api/v1/datasets/" + link.ID
	paths := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, base + "/documents", ""},
		{http.MethodGet, base + "/incremental", ""},
		{http.MethodPost, base + "/incremental/scan", "{}"},
		{http.MethodPost, base + "/parse", `{"document_ids":["d1"]}`},
		{http.MethodGet, base + "/documents/d1/chunks", ""},
		{http.MethodGet, base + "/documents/d1/preview", ""},
		{http.MethodPut, base + "/documents/d1/chunks/c1", `{"content":"rewritten"}`},
	}

	insiderToken := app.loginAs(t, "doc_scope_insider", "secret123")
	outsiderToken := app.loginAs(t, "doc_scope_outsider", "secret123")

	for _, p := range paths {
		var body []byte
		if p.body != "" {
			body = []byte(p.body)
		}
		resp, raw := app.doAuth(t, p.method, p.path, outsiderToken, body)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s by a non-member = %d, want 403: %s", p.method, p.path, resp.StatusCode, raw)
		}
		// The same request from the project's team member must not be a 403: the
		// scope must narrow the answer, not disable the route for everybody.
		resp, raw = app.doAuth(t, p.method, p.path, insiderToken, body)
		if resp.StatusCode == http.StatusForbidden {
			t.Errorf("%s %s by a project member = 403, want allowed: %s", p.method, p.path, raw)
		}
	}
}

package router_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// TestLogicalDocumentListIsProjectScoped locks the list half of F3. `GET
// /logical-documents/{id}` resolved the document's dataset project, the list did
// not: it answered every row of the tenant, so a name, a source URI and a dataset
// id leaked out of every project the caller cannot enter.
//
// The list now answers what the detail gate answers — the caller's reachable
// projects plus datasets that carry no project (which the gate opens to the
// whole tenant) — and admins keep the tenant-wide view they administer.
func TestLogicalDocumentListIsProjectScoped(t *testing.T) {
	app := newTestApp(t)
	defer app.close()
	ctx := context.Background()

	tenant, err := app.svc.CreateTenant(ctx, "logical-list-scope-demo")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := app.svc.CreateUser(ctx, tenant.ID, "", service.CreateUserRequest{
		Username: "ld_list_admin", Password: "secret123", Role: model.RoleTenantAdmin,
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
	insiderID := mk("ld_list_insider")
	_ = mk("ld_list_outsider")

	team, err := app.svc.CreateTeam(ctx, tenant.ID, "LD List Team", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.svc.AddUserToTeam(ctx, tenant.ID, team.ID, insiderID); err != nil {
		t.Fatal(err)
	}
	project, err := app.svc.CreateProject(ctx, tenant.ID, admin.ID, "LD List Project", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.svc.BindProjectTeams(ctx, tenant.ID, project.ID, []string{team.ID}); err != nil {
		t.Fatal(err)
	}

	seedDataset := func(id, projectID string) {
		if err := app.svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
			ID: id, TenantID: tenant.ID, RAGFlowDatasetID: "rf-" + id, Name: id, ProjectID: projectID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedDataset("ds-ld-in-project", project.ID)
	seedDataset("ds-ld-unbound", "")

	seedDocument := func(id, datasetID string) {
		if err := app.svc.Store.CreateLogicalDocument(ctx, &model.LogicalDocument{
			ID: id, TenantID: tenant.ID, DatasetID: datasetID, Name: id,
			CreatedBy: admin.ID, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedDocument("ld-in-project", "ds-ld-in-project")
	seedDocument("ld-unbound", "ds-ld-unbound")

	listed := func(token string) map[string]bool {
		t.Helper()
		resp, raw := app.doAuth(t, http.MethodGet, "/api/v1/logical-documents", token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /logical-documents = %d: %s", resp.StatusCode, raw)
		}
		var payload struct {
			Data struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("list payload: %v: %s", err, raw)
		}
		out := map[string]bool{}
		for _, item := range payload.Data.Items {
			out[item.ID] = true
		}
		return out
	}

	insiderToken := app.loginAs(t, "ld_list_insider", "secret123")
	outsiderToken := app.loginAs(t, "ld_list_outsider", "secret123")
	adminToken := app.loginAs(t, "ld_list_admin", "secret123")

	insider := listed(insiderToken)
	if !insider["ld-in-project"] {
		t.Errorf("a project member lost their own project's document: %v", insider)
	}
	if !insider["ld-unbound"] {
		t.Errorf("a dataset with no project is tenant-level for every detail read, so the list must not hide it: %v", insider)
	}

	outsider := listed(outsiderToken)
	if outsider["ld-in-project"] {
		t.Errorf("a non-member sees a document from a project they cannot open: %v", outsider)
	}
	if !outsider["ld-unbound"] {
		t.Errorf("a non-member lost a document whose dataset is project-less: %v", outsider)
	}

	// The list and the detail gate must agree row by row — that agreement is the
	// invariant this test exists for, not the list's answer on its own.
	for _, c := range []struct {
		id    string
		token string
		want  int
	}{
		{"ld-in-project", outsiderToken, http.StatusForbidden},
		{"ld-in-project", insiderToken, http.StatusOK},
		{"ld-unbound", outsiderToken, http.StatusOK},
	} {
		resp, raw := app.doAuth(t, http.MethodGet, "/api/v1/logical-documents/"+c.id, c.token, nil)
		if resp.StatusCode != c.want {
			t.Errorf("detail read of %s = %d, want %d: %s", c.id, resp.StatusCode, c.want, raw)
		}
	}

	admins := listed(adminToken)
	for _, id := range []string{"ld-in-project", "ld-unbound"} {
		if !admins[id] {
			t.Errorf("tenant admin lost %s from the tenant-wide list: %v", id, admins)
		}
	}
}

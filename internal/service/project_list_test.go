package service

import (
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func TestProjectListMemberVisible(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	p1, err := svc.CreateProject(ctx, ta.ID, "", "P1", "domain one")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateProject(ctx, ta.ID, "", "P2", "domain two"); err != nil {
		t.Fatal(err)
	}

	admin, _ := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "ta1", Password: "secret123", Role: model.RoleTenantAdmin})
	member, _ := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "member", Password: "secret123", Role: model.RoleOperator})
	outsider, _ := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "outsider", Password: "secret123", Role: model.RoleOperator})
	if err := svc.AddProjectUser(ctx, ta.ID, p1.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	// tenant admin sees all tenant projects.
	all, err := svc.ListProjects(ctx, ta.ID, admin.ID, model.RoleTenantAdmin)
	if err != nil || len(all) != 2 {
		t.Fatalf("tenant admin should see all projects: n=%d err=%v", len(all), err)
	}

	// A member only sees the project they belong to.
	seen, err := svc.ListProjects(ctx, ta.ID, member.ID, model.RoleOperator)
	if err != nil || len(seen) != 1 || seen[0].ID != p1.ID {
		t.Fatalf("member should only see own project: %+v err=%v", seen, err)
	}

	// A non-member sees no projects at all.
	none, err := svc.ListProjects(ctx, ta.ID, outsider.ID, model.RoleOperator)
	if err != nil || len(none) != 0 {
		t.Fatalf("non-member should see no projects: %+v err=%v", none, err)
	}
}

// doc/414 §1/§6.1 (方案 A): a team administrator creates a project and must see
// it immediately. The list, the detail route (ABAC) and the write route
// (AuthorizeProject) have to agree, otherwise the product shows "created" and
// then "not found" for the same object.
func TestProjectCreatedByTeamAdminIsImmediatelyVisible(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	lead, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "teamlead", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	// Owning a team is what grants team_admin (no project binding involved).
	if _, err := svc.CreateTeam(ctx, ta.ID, "TeamA", lead.ID); err != nil {
		t.Fatal(err)
	}

	p, err := svc.CreateProject(ctx, ta.ID, lead.ID, "Verify Project", "created by a team admin")
	if err != nil {
		t.Fatalf("team admin should be able to create a project: %v", err)
	}
	if ok, err := svc.Store.IsProjectMember(ctx, lead.ID, p.ID); err != nil || !ok {
		t.Fatalf("creator must be a project member: ok=%v err=%v", ok, err)
	}

	seen, err := svc.ListProjects(ctx, ta.ID, lead.ID, model.RoleTeamAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].ID != p.ID {
		t.Fatalf("creator should see the project it just created: %+v", seen)
	}

	// GET /projects/:id is authorized by the middleware through AuthorizeABAC.
	if err := svc.AuthorizeABAC(ctx, lead.ID, "read", "project", ta.ID, p.ID, ""); err != nil {
		t.Fatalf("creator must read its own project: %v", err)
	}
	// PUT /projects/:id and the project sub-resources use AuthorizeProject.
	if err := svc.AuthorizeProject(ctx, lead.ID, "manage", "project", ta.ID, p.ID); err != nil {
		t.Fatalf("creator must be able to manage its own project: %v", err)
	}

	// The duplicate check is unaffected: the name really is taken.
	_, err = svc.CreateProject(ctx, ta.ID, lead.ID, "Verify Project", "")
	var he *httperr.Error
	if err == nil || !errors.As(err, &he) || he.Code != 40911 {
		t.Fatalf("duplicate project name must still be a 40911 conflict: %v", err)
	}
}

// Membership has to mean the same thing on every path. A team administrator who
// is added to a project as a direct member (a project bound to somebody else's
// team) must keep the access the list already granted it.
func TestProjectMemberSeesAndManagesRegardlessOfTeamAdminRole(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "ta1", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "other", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "teamlead", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateTeam(ctx, ta.ID, "TeamLead", lead.ID); err != nil {
		t.Fatal(err)
	}
	foreignTeam, err := svc.CreateTeam(ctx, ta.ID, "Foreign", other.ID)
	if err != nil {
		t.Fatal(err)
	}

	p, err := svc.CreateProject(ctx, ta.ID, admin.ID, "Shared Project", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.BindProjectTeams(ctx, ta.ID, p.ID, []string{foreignTeam.ID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddProjectUser(ctx, ta.ID, p.ID, lead.ID); err != nil {
		t.Fatal(err)
	}

	seen, err := svc.ListProjects(ctx, ta.ID, lead.ID, model.RoleTeamAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].ID != p.ID {
		t.Fatalf("direct member should see the project in the list: %+v", seen)
	}
	if err := svc.AuthorizeABAC(ctx, lead.ID, "read", "project", ta.ID, p.ID, ""); err != nil {
		t.Fatalf("a project member must not be locked out by its team_admin role: %v", err)
	}
	if err := svc.AuthorizeProject(ctx, lead.ID, "manage", "project", ta.ID, p.ID); err != nil {
		t.Fatalf("a project member must manage what it can see: %v", err)
	}
}

func TestProjectUpdate(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.CreateProject(ctx, ta.ID, "", "P1", "domain one")
	if err != nil {
		t.Fatal(err)
	}

	updated, err := svc.UpdateProject(ctx, ta.ID, p.ID, "P1 renamed", "domain two")
	if err != nil {
		t.Fatalf("update project: %v", err)
	}
	if updated.Name != "P1 renamed" || updated.Description != "domain two" {
		t.Fatalf("unexpected updated project: %+v", updated)
	}
	got, err := svc.GetProject(ctx, ta.ID, p.ID)
	if err != nil || got.Name != "P1 renamed" {
		t.Fatalf("get after update: %+v err=%v", got, err)
	}

	if _, err := svc.UpdateProject(ctx, ta.ID, p.ID, "  ", "x"); err == nil {
		t.Fatal("empty project name should be rejected")
	}
	if _, err := svc.UpdateProject(ctx, ta.ID, "missing", "P", "x"); err == nil {
		t.Fatal("updating a missing project should fail")
	}
	if _, err := svc.GetProject(ctx, ta.ID, "missing"); err == nil {
		t.Fatal("getting a missing project should fail")
	}

	// Tenant isolation: another tenant must not see or update this project.
	tb, err := svc.CreateTenant(ctx, "TenantB")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.GetProject(ctx, tb.ID, p.ID); err == nil || got != nil {
		t.Fatalf("tenant B must not read tenant A's project: got=%+v err=%v", got, err)
	}
	if _, err := svc.UpdateProject(ctx, tb.ID, p.ID, "stolen", "x"); err == nil {
		t.Fatal("tenant B must not update tenant A's project")
	}
}

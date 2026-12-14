package service

import (
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestTeamProjectBindingNeedsScopeOnTheProject locks review F4. Binding a team to
// a project hands that project's content to every member of the team — project
// scope is the union of direct membership, bound-team membership and bound-team
// ownership (abac.go). The door used to check only "I own this team", so any team
// owner could bind a project they could not even read and pull it into their own
// team, while the reverse door (PUT /projects/:id/teams) demanded `manage
// project` all along.
func TestTeamProjectBindingNeedsScopeOnTheProject(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	tenant, err := svc.CreateTenant(ctx, "bind-scope-tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "bind-scope-admin", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "bind-scope-team-owner", Password: "secret123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, tenant.ID, "Bind Scope Team", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	visible, err := svc.CreateProject(ctx, tenant.ID, admin.ID, "Visible Project", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := svc.CreateProject(ctx, tenant.ID, admin.ID, "Foreign Project", "")
	if err != nil {
		t.Fatal(err)
	}
	// The team already reaches one project, so its owner is scoped there.
	if err := svc.SetTeamProjects(ctx, tenant.ID, admin.ID, team.ID, []string{visible.ID}); err != nil {
		t.Fatalf("admin binds own project: %v", err)
	}

	// The escalation: pull in a project the team has no relationship with.
	err = svc.SetTeamProjects(ctx, tenant.ID, owner.ID, team.ID, []string{visible.ID, foreign.ID})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("team owner binding an unreachable project = %v, want ErrForbidden", err)
	}
	// Nothing changed: the refused call must not have partially applied.
	bound, err := svc.ListTeamProjects(ctx, tenant.ID, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound) != 1 || bound[0].ID != visible.ID {
		t.Fatalf("refused binding changed the team's projects: %+v", bound)
	}
	// Re-saving the binding it already has stays allowed.
	if err := svc.SetTeamProjects(ctx, tenant.ID, owner.ID, team.ID, []string{visible.ID}); err != nil {
		t.Fatalf("team owner re-saving its own binding: %v", err)
	}
	// The tenant admin may still bind anything in the tenant.
	if err := svc.SetTeamProjects(ctx, tenant.ID, admin.ID, team.ID, []string{visible.ID, foreign.ID}); err != nil {
		t.Fatalf("tenant admin binding: %v", err)
	}
}

// TestDatasetProjectClaimNeedsScopeOnBothProjects locks review F5. `PUT
// /datasets/:id/project` only demanded the tenant-level `dataset:manage`, which a
// team_admin holds with own scope — so a team admin could re-point a dataset out
// of a project they could not see (orphaning it for that project's members) or
// into their own project. Re-pointing moves who can read the documents, so both
// ends of the move need `manage project`, exactly like the reverse door.
func TestDatasetProjectClaimNeedsScopeOnBothProjects(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	tenant, err := svc.CreateTenant(ctx, "dataset-claim-tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "dataset-claim-admin", Password: "secret123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{
		Username: "dataset-claim-team-owner", Password: "secret123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, tenant.ID, "Dataset Claim Team", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	source, err := svc.CreateProject(ctx, tenant.ID, admin.ID, "Source Project", "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := svc.CreateProject(ctx, tenant.ID, admin.ID, "Target Project", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetTeamProjects(ctx, tenant.ID, admin.ID, team.ID, []string{target.ID}); err != nil {
		t.Fatal(err)
	}
	ds, err := svc.CreateDataset(ctx, tenant.ID, "claim-me")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.BindDatasetProject(ctx, tenant.ID, admin.ID, ds.ID, source.ID); err != nil {
		t.Fatal(err)
	}

	// Steal: move a dataset out of a project the caller cannot see.
	if err := svc.BindDatasetProject(ctx, tenant.ID, owner.ID, ds.ID, target.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-project claim = %v, want ErrForbidden", err)
	}
	// Orphan: unbind it from that project, equally out of reach.
	if err := svc.BindDatasetProject(ctx, tenant.ID, owner.ID, ds.ID, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-project unbind = %v, want ErrForbidden", err)
	}
	link, err := svc.Store.GetDatasetLink(ctx, tenant.ID, ds.ID)
	if err != nil {
		t.Fatal(err)
	}
	if link.ProjectID != source.ID {
		t.Fatalf("refused claim moved the dataset: project_id=%q want %q", link.ProjectID, source.ID)
	}

	// Once the dataset sits in a project the caller does manage, the same
	// request is a normal edit.
	if err := svc.BindDatasetProject(ctx, tenant.ID, admin.ID, ds.ID, target.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.BindDatasetProject(ctx, tenant.ID, owner.ID, ds.ID, ""); err != nil {
		t.Fatalf("unbinding a dataset inside a managed project: %v", err)
	}
}

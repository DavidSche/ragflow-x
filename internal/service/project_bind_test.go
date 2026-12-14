package service

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestProjectBindingManagement(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.CreateProject(ctx, ta.ID, "", "P1", "domain")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "bind-owner", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, ta.ID, "TeamA", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{ID: "ds-1", TenantID: ta.ID, RAGFlowDatasetID: "rf-1", Name: "KB"}); err != nil {
		t.Fatal(err)
	}

	// Initially nothing is bound.
	datasets, err := svc.ListProjectDatasets(ctx, ta.ID, p.ID)
	if err != nil || len(datasets) != 1 || datasets[0].Bound {
		t.Fatalf("dataset should be unbound: %+v err=%v", datasets, err)
	}
	teams, err := svc.ListProjectTeams(ctx, ta.ID, p.ID)
	if err != nil || len(teams) != 1 || teams[0].Bound {
		t.Fatalf("team should be unbound: %+v err=%v", teams, err)
	}

	// Bind a dataset and a team to the project.
	if err := svc.BindProjectDatasets(ctx, ta.ID, p.ID, []string{"ds-1"}); err != nil {
		t.Fatalf("bind dataset: %v", err)
	}
	if err := svc.BindProjectTeams(ctx, ta.ID, p.ID, []string{team.ID}); err != nil {
		t.Fatalf("bind team: %v", err)
	}

	datasets, _ = svc.ListProjectDatasets(ctx, ta.ID, p.ID)
	if len(datasets) != 1 || !datasets[0].Bound {
		t.Fatalf("dataset should now be bound: %+v", datasets)
	}
	teams, _ = svc.ListProjectTeams(ctx, ta.ID, p.ID)
	if len(teams) != 1 || !teams[0].Bound {
		t.Fatalf("team should now be bound: %+v", teams)
	}

	// Unbind by leaving the set empty.
	if err := svc.BindProjectDatasets(ctx, ta.ID, p.ID, nil); err != nil {
		t.Fatal(err)
	}
	datasets, _ = svc.ListProjectDatasets(ctx, ta.ID, p.ID)
	if len(datasets) != 1 || datasets[0].Bound {
		t.Fatalf("dataset should be unbound after empty set: %+v", datasets)
	}

	// Team-scoped member derivation: user in the bound team is a project member.
	member, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "member", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.BindProjectTeams(ctx, ta.ID, p.ID, []string{team.ID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddUserToTeam(ctx, ta.ID, team.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	members, err := svc.ListProjectUsers(ctx, ta.ID, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsUser(members, member.ID) {
		t.Fatalf("team member should be derived as project member: %+v", members)
	}

	// Cross-tenant isolation.
	tb, err := svc.CreateTenant(ctx, "TenantB")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListProjectDatasets(ctx, tb.ID, p.ID); err == nil {
		t.Fatal("tenant B must not read tenant A's project datasets")
	}
	if err := svc.BindProjectTeams(ctx, tb.ID, p.ID, []string{team.ID}); err == nil {
		t.Fatal("tenant B must not bind teams to tenant A's project")
	}
}

func containsUser(users []model.User, id string) bool {
	for _, u := range users {
		if u.ID == id {
			return true
		}
	}
	return false
}

// TestBindProjectDatasetsLeavesOtherProjectsAlone locks review F1: saving one
// project's selection used to write project_id="" on every tenant dataset the
// selection did not name, including datasets bound to a different project. One
// operator opening project P2 and pressing save unbound P1's whole library.
func TestBindProjectDatasetsLeavesOtherProjectsAlone(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	p1, err := svc.CreateProject(ctx, ta.ID, "", "P1", "")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := svc.CreateProject(ctx, ta.ID, "", "P2", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ds-1", "ds-2", "ds-3"} {
		if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
			ID: id, TenantID: ta.ID, RAGFlowDatasetID: "rf-" + id, Name: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.BindProjectDatasets(ctx, ta.ID, p1.ID, []string{"ds-1", "ds-2"}); err != nil {
		t.Fatal(err)
	}

	// P2 saves a selection that names only its own dataset.
	if err := svc.BindProjectDatasets(ctx, ta.ID, p2.ID, []string{"ds-3"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"ds-1": p1.ID, "ds-2": p1.ID, "ds-3": p2.ID} {
		link, err := svc.Store.GetDatasetLink(ctx, ta.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if link.ProjectID != want {
			t.Errorf("%s belongs to %q, got %q — saving another project must not move it", id, want, link.ProjectID)
		}
	}

	// P2 saves an empty selection: it may only drop its OWN dataset.
	if err := svc.BindProjectDatasets(ctx, ta.ID, p2.ID, nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"ds-1": p1.ID, "ds-2": p1.ID, "ds-3": ""} {
		link, err := svc.Store.GetDatasetLink(ctx, ta.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if link.ProjectID != want {
			t.Errorf("after P2 saved an empty selection, %s = %q, want %q", id, link.ProjectID, want)
		}
	}
}

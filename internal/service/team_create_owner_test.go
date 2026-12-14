package service

import (
	"context"
	"errors"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// doc/414 §5.3-1/§6.2: an ownerless team is invisible to every non-admin caller
// (ListTeams keeps only owned and joined teams), so the create call has to refuse
// the payload instead of writing a row nobody can reach afterwards.
func TestCreateTeamRequiresOwner(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.CreateTeam(ctx, ta.ID, "Ownerless", ""); err == nil {
		t.Fatal("creating a team without an owner must be rejected")
	} else {
		var he *httperr.Error
		if !errors.As(err, &he) || he.Status != 400 || he.Code != 40051 {
			t.Fatalf("ownerless team must be a 400/40051 business error: %v", err)
		}
	}
	if teams, err := svc.Store.ListTeams(ctx, ta.ID, repository.TeamFilter{}); err != nil {
		t.Fatal(err)
	} else if len(teams) != 0 {
		t.Fatalf("rejected create must not persist a team: %+v", teams)
	}

	owner, err := svc.CreateUser(ctx, ta.ID, "", CreateUserRequest{Username: "owner", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateTeam(ctx, ta.ID, "Owned", owner.ID); err != nil {
		t.Fatalf("creating a team with an owner must still work: %v", err)
	}
}

// A team owner is granted team_admin by CreateTeam, so an owner id from another
// tenant would escalate that user's role. The tenant boundary has to be checked
// before the role assignment, the same way AddUserToTeam and AddProjectUser
// check it.
func TestCreateTeamRejectsOwnerFromAnotherTenant(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	tb, err := svc.CreateTenant(ctx, "TenantB")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := svc.CreateUser(ctx, tb.ID, "", CreateUserRequest{Username: "tenant-b-user", Password: "secret123", Role: model.RoleOperator})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.CreateTeam(ctx, ta.ID, "Foreign Owned", outsider.ID); err == nil {
		t.Fatal("a team owner from another tenant must be rejected")
	} else {
		var he *httperr.Error
		if !errors.As(err, &he) || he.Status != 404 {
			t.Fatalf("foreign owner must be a 404 business error: %v", err)
		}
	}
	if teams, err := svc.Store.ListTeams(ctx, ta.ID, repository.TeamFilter{}); err != nil {
		t.Fatal(err)
	} else if len(teams) != 0 {
		t.Fatalf("rejected create must not persist a team: %+v", teams)
	}
	roles, err := svc.Store.ListRolesByUser(ctx, outsider.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hasRole(roles, model.RoleTeamAdmin) {
		t.Fatal("a rejected owner must not be granted team_admin")
	}
}

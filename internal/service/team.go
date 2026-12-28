package service

import (
	"context"
	"sort"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TeamView is a team enriched with its owning tenant name and leader name.
type TeamView struct {
	model.Team
	TenantName   string `json:"tenant_name,omitempty"`
	OwnerName    string `json:"owner_name,omitempty"`
	ProjectCount int64  `json:"projects_count"`
}

// CreateTeam creates a tenant-scoped team.
func (s *Service) CreateTeam(ctx context.Context, tenantID, name, ownerID string) (*model.Team, error) {
	return s.CreateTeamAs(ctx, "", tenantID, name, ownerID)
}

// CreateTeamAs is CreateTeam with the acting user captured in DataScope audit;
// creating a team also assigns team_admin to its owner, so the event records
// that role change for replay.
func (s *Service) CreateTeamAs(ctx context.Context, actorID, tenantID, name, ownerID string) (*model.Team, error) {
	name, err := normalizeDisplayName(name, "team name is required", 40050)
	if err != nil {
		return nil, err
	}
	// doc/414 §5.3-1: ListTeams keeps only owned and joined teams for non-admin
	// callers, so an ownerless team is created invisible to everyone and its name
	// blocks the tenant forever. Refuse the payload instead of writing that row.
	if ownerID == "" {
		return nil, httperr.BadRequest(40051, "team owner is required")
	}
	// The owner is granted team_admin below, so it must be a user of this tenant:
	// a foreign id would hand an outside user a role in this workspace.
	owner, err := s.Store.GetUser(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	if owner == nil || owner.TenantID != tenantID {
		return nil, httperr.NotFound("user not found")
	}
	existing, err := s.Store.GetTeamByName(ctx, tenantID, name, "")
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("team")
	}
	t := &model.Team{ID: id.New(), TenantID: tenantID, Name: name, OwnerID: ownerID}
	after := dataScopeTeamSnapshot{
		TenantID: tenantID, TeamID: t.ID, Name: t.Name, OwnerID: ownerID,
		RoleChanges: []dataScopeTeamRoleChange{{UserID: ownerID, RoleID: model.RoleTeamAdmin, Action: "assign"}},
	}
	// One transaction: a team row whose owner never got team_admin is a team
	// nobody can manage, and nothing in the UI repairs it.
	if err := s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_created", "team", t.ID, "team.create", "team created",
		map[string]any{}, after,
		func(tx repository.Store) error {
			return tx.CreateTeamWithOwnerRole(ctx, t, model.RoleTeamAdmin)
		},
	); err != nil {
		return nil, err
	}
	return t, nil
}

// ListTeams returns the tenant's teams with tenant/owner names attached.
// ListTeams returns the tenant's teams the caller may see. Non-admin callers
// only see the teams they own or are a member of.
func (s *Service) ListTeams(ctx context.Context, tenantID, userID, role string, filter repository.TeamFilter) ([]TeamView, error) {
	teams, err := s.Store.ListTeams(ctx, tenantID, filter)
	if err != nil {
		return nil, err
	}
	if role != model.RolePlatformAdmin && role != model.RoleTenantAdmin {
		mine := map[string]bool{}
		if owned, err := s.Store.ListTeamIDsOwnedBy(ctx, userID); err != nil {
			return nil, err
		} else {
			for _, id := range owned {
				mine[id] = true
			}
		}
		if member, err := s.Store.ListUserTeamIDs(ctx, userID); err != nil {
			return nil, err
		} else {
			for _, id := range member {
				mine[id] = true
			}
		}
		filtered := make([]model.Team, 0, len(teams))
		for _, t := range teams {
			if mine[t.ID] {
				filtered = append(filtered, t)
			}
		}
		teams = filtered
	}
	view, err := s.teamViews(ctx, teams)
	return view, err
}

// GetTeamView returns a single team with its tenant/owner names.
func (s *Service) GetTeamView(ctx context.Context, tenantID, id string) (*TeamView, error) {
	t, err := s.Store.GetTeam(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, httperr.NotFound("team not found")
	}
	views, err := s.teamViews(ctx, []model.Team{*t})
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

func (s *Service) teamViews(ctx context.Context, teams []model.Team) ([]TeamView, error) {
	tenantName := map[string]string{}
	if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
		for _, t := range tenants {
			tenantName[t.ID] = t.Name
		}
	}
	ownerName := map[string]string{}
	for _, t := range teams {
		if t.OwnerID == "" {
			continue
		}
		if u, err := s.Store.GetUser(ctx, t.OwnerID); err == nil && u != nil {
			ownerName[t.OwnerID] = u.Username
		}
	}
	teamIDs := make([]string, 0, len(teams))
	for _, t := range teams {
		teamIDs = append(teamIDs, t.ID)
	}
	projectCounts, _ := s.Store.TeamProjectCounts(ctx, teamIDs)
	out := make([]TeamView, 0, len(teams))
	for _, t := range teams {
		out = append(out, TeamView{Team: t, TenantName: tenantName[t.TenantID], OwnerName: ownerName[t.OwnerID], ProjectCount: projectCounts[t.ID]})
	}
	return out, nil
}

// UpdateTeam renames a tenant team or reassigns its owner.
func (s *Service) UpdateTeam(ctx context.Context, tenantID, id, name, ownerID string) (*model.Team, error) {
	return s.UpdateTeamAs(ctx, "", tenantID, id, name, ownerID)
}

// UpdateTeamAs is UpdateTeam with the acting user captured in DataScope audit;
// owner transfer also records the team_admin role assignment changes.
func (s *Service) UpdateTeamAs(ctx context.Context, actorID, tenantID, id, name, ownerID string) (*model.Team, error) {
	t, err := s.Store.GetTeam(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, httperr.NotFound("team not found")
	}
	oldName := t.Name
	if name != "" {
		name, err = normalizeDisplayName(name, "team name is required", 40050)
		if err != nil {
			return nil, err
		}
		existing, err := s.Store.GetTeamByName(ctx, tenantID, name, id)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, displayNameConflict("team")
		}
		t.Name = name
	}
	oldOwner := t.OwnerID
	if ownerID != "" {
		t.OwnerID = ownerID
	}
	members, err := dataScopeTeamMemberIDs(ctx, s.Store, tenantID, id)
	if err != nil {
		return nil, err
	}
	projects, err := dataScopeTeamProjectIDs(ctx, s.Store, tenantID, id)
	if err != nil {
		return nil, err
	}
	beforeTeam := dataScopeTeamSnapshot{TenantID: tenantID, TeamID: id, Name: oldName, OwnerID: oldOwner, Members: members, ProjectIDs: projects}
	var roleChanges []dataScopeTeamRoleChange
	if ownerID != "" && ownerID != oldOwner {
		roleChanges = append(roleChanges, dataScopeTeamRoleChange{UserID: ownerID, RoleID: model.RoleTeamAdmin, Action: "assign"})
	}
	if oldOwner != "" && oldOwner != t.OwnerID {
		roleChanges = append(roleChanges, dataScopeTeamRoleChange{UserID: oldOwner, RoleID: model.RoleTeamAdmin, Action: "revoke_if_unused"})
	}
	afterTeam := beforeTeam
	afterTeam.Name = t.Name
	afterTeam.OwnerID = t.OwnerID
	afterTeam.RoleChanges = roleChanges
	if err := s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_updated", "team", id, "team.update", "team updated",
		beforeTeam, afterTeam,
		func(tx repository.Store) error {
			if err := tx.UpdateTeam(ctx, t); err != nil {
				return err
			}
			if ownerID != "" && ownerID != oldOwner {
				if err := tx.AssignUserRole(ctx, ownerID, model.RoleTeamAdmin); err != nil {
					return err
				}
			}
			if oldOwner != "" && oldOwner != t.OwnerID {
				owned, err := tx.ListTeamIDsOwnedBy(ctx, oldOwner)
				if err != nil {
					return err
				}
				if len(owned) == 0 {
					if err := tx.RemoveUserRole(ctx, oldOwner, model.RoleTeamAdmin); err != nil {
						return err
					}
				}
			}
			return nil
		},
	); err != nil {
		return nil, err
	}
	return t, nil
}

// DeleteTeam removes a tenant team.
func (s *Service) DeleteTeam(ctx context.Context, tenantID, id string) error {
	return s.DeleteTeamAs(ctx, "", tenantID, id)
}

// DeleteTeamAs is DeleteTeam with the acting user captured in DataScope audit;
// the before snapshot preserves members and project bindings for replay.
func (s *Service) DeleteTeamAs(ctx context.Context, actorID, tenantID, id string) error {
	t, err := s.Store.GetTeam(ctx, tenantID, id)
	if err != nil {
		return err
	}
	before := dataScopeTeamSnapshot{TenantID: tenantID, TeamID: id}
	if t != nil {
		before.Name = t.Name
		before.OwnerID = t.OwnerID
	}
	if before.Members, err = dataScopeTeamMemberIDs(ctx, s.Store, tenantID, id); err != nil {
		return err
	}
	if before.ProjectIDs, err = dataScopeTeamProjectIDs(ctx, s.Store, tenantID, id); err != nil {
		return err
	}
	return s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_deleted", "team", id, "team.delete", "team deleted",
		before, map[string]any{},
		func(tx repository.Store) error {
			if err := tx.DeleteTeam(ctx, tenantID, id); err != nil {
				return err
			}
			return tx.DeleteTeamProjectsByTeam(ctx, id)
		},
	)
}

// AddUserToTeam binds a tenant user to a tenant team.
func (s *Service) AddUserToTeam(ctx context.Context, tenantID, teamID, userID string) error {
	return s.AddUserToTeamAs(ctx, "", tenantID, teamID, userID)
}

// AddUserToTeamAs is AddUserToTeam with the acting user captured in DataScope audit.
func (s *Service) AddUserToTeamAs(ctx context.Context, actorID, tenantID, teamID, userID string) error {
	t, err := s.Store.GetTeam(ctx, tenantID, teamID)
	if err != nil {
		return err
	}
	if t == nil {
		return httperr.NotFound("team not found")
	}
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if u == nil || u.TenantID != tenantID {
		return httperr.NotFound("user not found")
	}
	members, err := dataScopeTeamMemberIDs(ctx, s.Store, tenantID, teamID)
	if err != nil {
		return err
	}
	after := dataScopeTeamMemberSnapshot{TenantID: tenantID, TeamID: teamID, UserID: userID, Members: append(members, userID)}
	return s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_member_added", "team", teamID, "team.member.add", "team member added",
		dataScopeTeamMemberSnapshot{TenantID: tenantID, TeamID: teamID, UserID: userID, Members: members}, after,
		func(tx repository.Store) error {
			return tx.AddUserToTeam(ctx, &model.UserTeam{UserID: userID, TeamID: teamID})
		},
	)
}

// RemoveUserFromTeam unbinds a user from a tenant team.
func (s *Service) RemoveUserFromTeam(ctx context.Context, tenantID, teamID, userID string) error {
	return s.RemoveUserFromTeamAs(ctx, "", tenantID, teamID, userID)
}

// RemoveUserFromTeamAs is RemoveUserFromTeam with the acting user captured in
// DataScope audit.
func (s *Service) RemoveUserFromTeamAs(ctx context.Context, actorID, tenantID, teamID, userID string) error {
	t, err := s.Store.GetTeam(ctx, tenantID, teamID)
	if err != nil {
		return err
	}
	if t == nil {
		return httperr.NotFound("team not found")
	}
	members, err := dataScopeTeamMemberIDs(ctx, s.Store, tenantID, teamID)
	if err != nil {
		return err
	}
	remaining := make([]string, 0, len(members))
	for _, m := range members {
		if m != userID {
			remaining = append(remaining, m)
		}
	}
	before := dataScopeTeamMemberSnapshot{TenantID: tenantID, TeamID: teamID, UserID: userID, Members: members}
	after := dataScopeTeamMemberSnapshot{TenantID: tenantID, TeamID: teamID, UserID: userID, Members: remaining}
	return s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_member_removed", "team", teamID, "team.member.remove", "team member removed",
		before, after,
		func(tx repository.Store) error { return tx.RemoveUserFromTeam(ctx, teamID, userID) },
	)
}

// ListTeamUsers returns the members of a tenant team.
func (s *Service) ListTeamUsers(ctx context.Context, tenantID, teamID string) ([]model.User, error) {
	t, err := s.Store.GetTeam(ctx, tenantID, teamID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, httperr.NotFound("team not found")
	}
	return s.Store.ListTeamUsers(ctx, tenantID, teamID)
}

// ListTeamProjects returns the projects bound to a tenant team.
func (s *Service) ListTeamProjects(ctx context.Context, tenantID, teamID string) ([]model.Project, error) {
	if _, err := s.requireTeam(ctx, tenantID, teamID); err != nil {
		return nil, err
	}
	return s.Store.ListTeamProjects(ctx, tenantID, teamID)
}

// SetTeamProjects replaces a team's bound projects. Every project must belong
// to the same tenant before it can be authorized to a team, and the caller must
// hold `manage project` on every project the binding changes — the same ruler
// the reverse door (PUT /projects/:id/teams) already applies.
//
// Binding is a project grant, not a team detail: project scope (abac.go) is the
// union of direct membership, bound-team membership and bound-team ownership, so
// binding a project hands its content to every member of the team. Without the
// check a team owner could bind any project in the tenant — one they cannot even
// read — and then read/write it through their own team (review F4). Removal is
// checked too: unbinding a project the caller does not manage would revoke
// another team's access.
func (s *Service) SetTeamProjects(ctx context.Context, tenantID, actorID, teamID string, projectIDs []string) error {
	if _, err := s.requireTeam(ctx, tenantID, teamID); err != nil {
		return err
	}
	ids := uniqueStrings(projectIDs)
	if len(ids) > 0 {
		projects, err := s.Store.ListProjectsByIDs(ctx, tenantID, ids)
		if err != nil {
			return err
		}
		if len(projects) != len(ids) {
			return httperr.BadRequest(40060, "one or more projects not found in tenant")
		}
	}
	bound, err := s.Store.ListTeamProjects(ctx, tenantID, teamID)
	if err != nil {
		return err
	}
	touched := make([]string, 0, len(bound)+len(ids))
	for _, p := range bound {
		touched = append(touched, p.ID)
	}
	touched = append(touched, ids...)
	for _, projectID := range uniqueStrings(touched) {
		if err := s.AuthorizeProject(ctx, actorID, "manage", "project", tenantID, projectID); err != nil {
			return err
		}
	}
	beforeIDs := make([]string, 0, len(bound))
	for _, p := range bound {
		beforeIDs = append(beforeIDs, p.ID)
	}
	sort.Strings(beforeIDs)
	afterIDs := append([]string(nil), ids...)
	sort.Strings(afterIDs)
	before := dataScopeTeamProjectSnapshot{TenantID: tenantID, TeamID: teamID, ProjectIDs: beforeIDs}
	after := dataScopeTeamProjectSnapshot{TenantID: tenantID, TeamID: teamID, ProjectIDs: afterIDs}
	return s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.team_project_binding_changed", "team", teamID, "team.project.bind", "team project binding changed",
		before, after,
		func(tx repository.Store) error { return tx.SetTeamProjects(ctx, tenantID, teamID, ids) },
	)
}

func (s *Service) requireTeam(ctx context.Context, tenantID, teamID string) (*model.Team, error) {
	t, err := s.Store.GetTeam(ctx, tenantID, teamID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, httperr.NotFound("team not found")
	}
	return t, nil
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// AuthorizeTeamManage checks the caller may manage a team: it must hold the
// manage team permission and, unless a platform/tenant admin, must be the
// team owner (the team_admin boundary).
func (s *Service) AuthorizeTeamManage(ctx context.Context, actorID, tenantID, teamID string) error {
	if err := s.Authorize(ctx, actorID, "manage", "team"); err != nil {
		return err
	}
	ac, err := s.authz(ctx, actorID)
	if err != nil {
		return err
	}
	if ac.platform || ac.user.Role == model.RoleTenantAdmin {
		return nil
	}
	owned, err := s.Store.IsTeamOwner(ctx, actorID, teamID)
	if err != nil {
		return err
	}
	if !owned {
		return ErrForbidden
	}
	return nil
}

// AuthorizeTeamRead checks the caller may view a team: the caller must hold
// the read team permission and, unless a platform/tenant admin, must own the
// team or be a member of it.
func (s *Service) AuthorizeTeamRead(ctx context.Context, actorID, tenantID, teamID string) error {
	if err := s.Authorize(ctx, actorID, "read", "team"); err != nil {
		return err
	}
	ac, err := s.authz(ctx, actorID)
	if err != nil {
		return err
	}
	if ac.platform || ac.user.Role == model.RoleTenantAdmin {
		return nil
	}
	owned, err := s.Store.IsTeamOwner(ctx, actorID, teamID)
	if err != nil {
		return err
	}
	if owned {
		return nil
	}
	member, err := s.Store.ListUserTeamIDs(ctx, actorID)
	if err != nil {
		return err
	}
	for _, id := range member {
		if id == teamID {
			return nil
		}
	}
	return ErrForbidden
}

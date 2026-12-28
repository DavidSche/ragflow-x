package service

import (
	"context"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// CreateProject creates a tenant-scoped knowledge domain and binds the creator to
// it. The membership is part of creation on purpose: project visibility is
// "direct member, member of a bound team, or administrator of a bound team", so a
// project created without a membership row is invisible to the very user who
// created it (doc/414 §3, 方案 A). An empty creatorID means a system-created
// project, which stays visible to tenant administrators only.
func (s *Service) CreateProject(ctx context.Context, tenantID, creatorID, name, description string) (*model.Project, error) {
	name, err := normalizeDisplayName(name, "project name is required", 40070)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetProjectByName(ctx, tenantID, name, "")
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("project")
	}
	p := &model.Project{ID: id.New(), TenantID: tenantID, Name: name, Description: description}
	if creatorID == "" {
		if err := s.Store.CreateProject(ctx, p); err != nil {
			return nil, err
		}
		return p, nil
	}
	if err := s.Store.CreateProjectWithMember(ctx, p, creatorID); err != nil {
		return nil, err
	}
	return p, nil
}

// GetProject returns a single tenant project.
func (s *Service) GetProject(ctx context.Context, tenantID, id string) (*model.Project, error) {
	p, err := s.Store.GetProject(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httperr.NotFound("project not found")
	}
	return p, nil
}

// UpdateProject updates a tenant project's name and description.
func (s *Service) UpdateProject(ctx context.Context, tenantID, id, name, description string) (*model.Project, error) {
	name, err := normalizeDisplayName(name, "project name is required", 40070)
	if err != nil {
		return nil, err
	}
	p, err := s.Store.GetProject(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httperr.NotFound("project not found")
	}
	existing, err := s.Store.GetProjectByName(ctx, tenantID, name, id)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, displayNameConflict("project")
	}
	p.Name = name
	p.Description = description
	if err := s.Store.UpdateProject(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// ListProjects returns the tenant's projects. Non-admin callers only see the
// projects inside their project scope, so project metadata is not disclosed.
func (s *Service) ListProjects(ctx context.Context, tenantID, userID, role string) ([]model.Project, error) {
	if role == model.RolePlatformAdmin || role == model.RoleTenantAdmin {
		return s.Store.ListProjects(ctx, tenantID)
	}
	ids, err := s.projectScopeIDs(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []model.Project{}, nil
	}
	return s.Store.ListProjectsByIDs(ctx, tenantID, ids)
}

// DeleteProject removes a tenant project.
func (s *Service) DeleteProject(ctx context.Context, tenantID, id string) error {
	return s.DeleteProjectAs(ctx, "", tenantID, id)
}

// DeleteProjectAs is DeleteProject with the acting user captured in DataScope
// audit; removing a project also removes every team-project binding.
func (s *Service) DeleteProjectAs(ctx context.Context, actorID, tenantID, id string) error {
	p, err := s.Store.GetProject(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	teamIDs, err := s.Store.ListTeamIDsByProject(ctx, id)
	if err != nil {
		return err
	}
	sort.Strings(teamIDs)
	before := dataScopeProjectSnapshot{TenantID: tenantID, ProjectID: id, TeamIDs: teamIDs}
	return s.mutateWithDataScopeGovernance(ctx, tenantID, actorID,
		"data_scope.project_deleted", "project", id, "project.delete", "project deleted",
		before, map[string]any{},
		func(tx repository.Store) error {
			if err := tx.DeleteProject(ctx, tenantID, id); err != nil {
				return err
			}
			return tx.DeleteTeamProjectsByProject(ctx, id)
		},
	)
}

// AddProjectUser adds a tenant user to a project's membership (project ABAC).
func (s *Service) AddProjectUser(ctx context.Context, tenantID, projectID, userID string) error {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if u == nil || u.TenantID != tenantID {
		return httperr.NotFound("user not found")
	}
	return s.Store.AddProjectMember(ctx, userID, projectID)
}

// RemoveProjectUser removes a user from a project and fails their project
// shared memory participation closed: personal consents are withdrawn and
// active project policies bump their generation so accepted-but-not-admitted
// write operations block at admission (MEM-012 / MEM-008).
func (s *Service) RemoveProjectUser(ctx context.Context, tenantID, projectID, userID string) error {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	if err := s.Store.RemoveProjectMember(ctx, projectID, userID); err != nil {
		return err
	}
	// 137 §11.1: sample the member-exit revocation event; the pending
	// invalidation counters record the corresponding admission rejections.
	obs.Get().AddMemoryRevocationEvent("member_exit")
	if err := s.Store.RevokeProjectMemberMemoryConsent(
		ctx, tenantID, projectID, userID, time.Now().UTC(),
	); err != nil {
		return err
	}
	return nil
}

// ListProjectUsers returns project members.
func (s *Service) ListProjectUsers(ctx context.Context, tenantID, projectID string) ([]model.User, error) {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httperr.NotFound("project not found")
	}
	direct, err := s.Store.ListProjectUsers(ctx, projectID)
	if err != nil {
		return nil, err
	}
	viaTeams, err := s.Store.ListProjectUsersViaTeams(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return mergeUsers(direct, viaTeams), nil
}

// BindDatasetProject moves a dataset into a tenant project ("" unbinds it).
//
// The caller needs `manage project` on both ends of the move, not just the
// tenant-level `dataset:manage` the route already demands: re-pointing a dataset
// out of a project takes its documents away from that project's members, and
// re-pointing it into a project hands them over. Before this check a team_admin
// (who holds `dataset:manage` with own scope) could claim a dataset belonging to
// another project, or orphan it, with one request (review F5). The reverse door
// (PUT /projects/:id/datasets) has always demanded `manage project`.
//
// A dataset that belongs to no project may be claimed by any `dataset:manage`
// holder: nothing is taken from anyone, the move only narrows who can see it.
func (s *Service) BindDatasetProject(ctx context.Context, tenantID, actorID, datasetID, projectID string) error {
	link, err := s.Store.GetDatasetLink(ctx, tenantID, datasetID)
	if err != nil {
		return err
	}
	if link == nil {
		return httperr.NotFound("dataset not found")
	}
	if projectID != "" {
		p, err := s.Store.GetProject(ctx, tenantID, projectID)
		if err != nil {
			return err
		}
		if p == nil {
			return httperr.NotFound("project not found")
		}
	}
	for _, pid := range uniqueStrings([]string{link.ProjectID, projectID}) {
		if pid == link.ProjectID && pid == projectID {
			continue
		}
		if err := s.AuthorizeProject(ctx, actorID, "manage", "project", tenantID, pid); err != nil {
			return err
		}
	}
	return s.Store.SetDatasetProject(ctx, tenantID, datasetID, projectID)
}

// AuthorizeProject extends RBAC with project-level ABAC: the caller must hold
// the RBAC permission AND belong to the project (or the same tenant), unless a
// platform role is involved.
func (s *Service) AuthorizeProject(ctx context.Context, userID, action, resource, tenantID, projectID string) error {
	if err := s.Authorize(ctx, userID, action, resource); err != nil {
		return err
	}
	ac, err := s.authz(ctx, userID)
	if err != nil {
		return err
	}
	if ac.platform {
		return nil
	}
	if ac.user.TenantID != tenantID {
		return ErrForbidden
	}
	if projectID == "" {
		return nil
	}
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	// tenant admins manage all projects within their tenant
	if ac.user.Role == model.RoleTenantAdmin {
		return nil
	}
	accessible, err := s.projectAccessible(ctx, tenantID, userID, projectID)
	if err != nil {
		return err
	}
	if !accessible {
		return ErrForbidden
	}
	return nil
}

// projectScopeIDs returns every project id inside the caller's project scope:
// projects the caller is a direct member of, projects bound to a team the caller
// belongs to, and projects bound to a team the caller administers.
func (s *Service) projectScopeIDs(ctx context.Context, tenantID, userID string) ([]string, error) {
	direct, err := s.Store.ListProjectIDsByMember(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	bound, err := s.projectIDsBoundToTeamsOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	owned, err := s.projectIDsBoundToOwnedTeamsOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(direct)+len(bound)+len(owned))
	ids := make([]string, 0, len(direct)+len(bound)+len(owned))
	for _, part := range [][]string{direct, bound, owned} {
		for _, id := range part {
			if seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// projectAccessible is the boolean form of projectScopeIDs. It is the single
// definition of "this project is mine", shared by the list, the middleware's
// ABAC check on GET /projects/:id and the write routes, so a project can no
// longer be listed and then refused on open.
func (s *Service) projectAccessible(ctx context.Context, tenantID, userID, projectID string) (bool, error) {
	ids, err := s.projectScopeIDs(ctx, tenantID, userID)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if id == projectID {
			return true, nil
		}
	}
	return false, nil
}

// projectIDsBoundToTeamsOf returns the projects bound to any team the user is a
// member of.
func (s *Service) projectIDsBoundToTeamsOf(ctx context.Context, userID string) ([]string, error) {
	teamIDs, err := s.Store.ListUserTeamIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.Store.ListProjectIDsBoundToTeams(ctx, teamIDs)
}

// projectIDsBoundToOwnedTeamsOf returns the projects bound to any team the user
// administers (the owner boundary team_admin is scoped by).
func (s *Service) projectIDsBoundToOwnedTeamsOf(ctx context.Context, userID string) ([]string, error) {
	teamIDs, err := s.Store.ListTeamIDsOwnedBy(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.Store.ListProjectIDsBoundToTeams(ctx, teamIDs)
}

func mergeUsers(parts ...[]model.User) []model.User {
	seen := map[string]bool{}
	out := make([]model.User, 0)
	for _, part := range parts {
		for _, u := range part {
			if seen[u.ID] {
				continue
			}
			seen[u.ID] = true
			out = append(out, u)
		}
	}
	return out
}

// ProjectDatasetView is a tenant dataset link annotated with whether it is
// bound to the current project (drives the project's binding management page).
type ProjectDatasetView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ProjectID string `json:"project_id"`
	Bound     bool   `json:"bound"`
}

// ProjectTeamView is a tenant team annotated with its project binding state.
type ProjectTeamView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Bound bool   `json:"bound"`
}

// ListProjectDatasets returns all tenant datasets with their binding to the
// given project so the UI can render bound/unbound checkboxes.
func (s *Service) ListProjectDatasets(ctx context.Context, tenantID, projectID string) ([]ProjectDatasetView, error) {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httperr.NotFound("project not found")
	}
	links, err := s.Store.ListByTenant(ctx, tenantID, repository.DatasetFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]ProjectDatasetView, 0, len(links))
	for _, l := range links {
		out = append(out, ProjectDatasetView{ID: l.ID, Name: l.Name, ProjectID: l.ProjectID, Bound: l.ProjectID == projectID})
	}
	return out, nil
}

// BindProjectDatasets assigns the selected datasets to the project (a dataset
// belongs to at most one project) and unbinds those that were bound to this
// project but are no longer selected.
func (s *Service) BindProjectDatasets(ctx context.Context, tenantID, projectID string, datasetIDs []string) error {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	selected := map[string]bool{}
	for _, id := range datasetIDs {
		selected[id] = true
	}
	links, err := s.Store.ListByTenant(ctx, tenantID, repository.DatasetFilter{})
	if err != nil {
		return err
	}
	for _, l := range links {
		// Touch only what this save can decide: the datasets it selected, and the
		// ones already bound to this project that it no longer selects. A dataset
		// bound to ANOTHER project is outside this project's selection — clearing it
		// here would unbind a neighbour's dataset every time somebody saved this
		// project's page (review F1: one click emptied the whole tenant's bindings).
		if l.ProjectID != "" && l.ProjectID != projectID {
			continue
		}
		desired := ""
		if selected[l.ID] {
			desired = projectID
		}
		if l.ProjectID != desired {
			if err := s.Store.SetDatasetProject(ctx, tenantID, l.ID, desired); err != nil {
				return err
			}
		}
	}
	return nil
}

// ListProjectTeams returns all tenant teams annotated with their binding to
// the given project.
func (s *Service) ListProjectTeams(ctx context.Context, tenantID, projectID string) ([]ProjectTeamView, error) {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, httperr.NotFound("project not found")
	}
	teams, err := s.Store.ListTeams(ctx, tenantID, repository.TeamFilter{})
	if err != nil {
		return nil, err
	}
	boundIDs, err := s.Store.ListTeamIDsByProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	bound := map[string]bool{}
	for _, id := range boundIDs {
		bound[id] = true
	}
	out := make([]ProjectTeamView, 0, len(teams))
	for _, t := range teams {
		out = append(out, ProjectTeamView{ID: t.ID, Name: t.Name, Bound: bound[t.ID]})
	}
	return out, nil
}

// BindProjectTeams replaces the project's bound teams (authorization mirror of
// the team page's bindings).
func (s *Service) BindProjectTeams(ctx context.Context, tenantID, projectID string, teamIDs []string) error {
	p, err := s.Store.GetProject(ctx, tenantID, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return httperr.NotFound("project not found")
	}
	for _, tid := range teamIDs {
		t, err := s.Store.GetTeam(ctx, tenantID, tid)
		if err != nil {
			return err
		}
		if t == nil {
			return httperr.NotFound("team not found")
		}
	}
	return s.Store.SetProjectTeams(ctx, tenantID, projectID, teamIDs)
}

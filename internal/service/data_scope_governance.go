package service

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// DataScope governance audit snapshots (DS-31). Role, role-permission,
// membership and resource-binding changes are recorded as immutable versioned
// audit events with full before/after snapshots whenever the tenant has an
// activated DataScope policy state. Pre-activation tenants keep the existing
// compatibility mode and do not accumulate DataScope audit rows.

type dataScopeRolePermission struct {
	ID       string `json:"id,omitempty"`
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type dataScopeRoleSnapshot struct {
	ID          string                    `json:"id"`
	TenantID    string                    `json:"tenant_id,omitempty"`
	Name        string                    `json:"name,omitempty"`
	Scope       string                    `json:"scope,omitempty"`
	Description string                    `json:"description,omitempty"`
	ParentID    string                    `json:"parent_id,omitempty"`
	Status      string                    `json:"status,omitempty"`
	Permissions []dataScopeRolePermission `json:"permissions"`
}

type dataScopeRolePermissionsSnapshot struct {
	TenantID    string                    `json:"tenant_id,omitempty"`
	RoleID      string                    `json:"role_id"`
	Permissions []dataScopeRolePermission `json:"permissions"`
}

type dataScopeUserSnapshot struct {
	TenantID    string   `json:"tenant_id"`
	UserID      string   `json:"user_id"`
	Username    string   `json:"username,omitempty"`
	PrimaryRole string   `json:"primary_role,omitempty"`
	Roles       []string `json:"roles"`
	Status      string   `json:"status,omitempty"`
}

type dataScopeTeamMemberSnapshot struct {
	TenantID string   `json:"tenant_id"`
	TeamID   string   `json:"team_id"`
	UserID   string   `json:"user_id,omitempty"`
	Members  []string `json:"members,omitempty"`
}

type dataScopeTeamProjectSnapshot struct {
	TenantID   string   `json:"tenant_id"`
	TeamID     string   `json:"team_id"`
	ProjectIDs []string `json:"project_ids"`
}

type dataScopeProjectSnapshot struct {
	TenantID  string   `json:"tenant_id"`
	ProjectID string   `json:"project_id"`
	TeamIDs   []string `json:"team_ids"`
}

type dataScopeTeamRoleChange struct {
	UserID string `json:"user_id"`
	RoleID string `json:"role_id"`
	Action string `json:"action"`
}

type dataScopeTeamSnapshot struct {
	TenantID    string                    `json:"tenant_id"`
	TeamID      string                    `json:"team_id"`
	Name        string                    `json:"name,omitempty"`
	OwnerID     string                    `json:"owner_id,omitempty"`
	Members     []string                  `json:"members,omitempty"`
	ProjectIDs  []string                  `json:"project_ids,omitempty"`
	RoleChanges []dataScopeTeamRoleChange `json:"role_changes,omitempty"`
}

func dataScopeRoleFactSnapshot(r *model.Role, perms []model.Permission) dataScopeRoleSnapshot {
	snap := dataScopeRoleSnapshot{
		ID: r.ID, TenantID: r.TenantID, Name: r.Name, Scope: r.Scope,
		Description: r.Description, ParentID: r.ParentID, Status: r.Status,
		Permissions: make([]dataScopeRolePermission, 0, len(perms)),
	}
	for _, p := range perms {
		snap.Permissions = append(snap.Permissions, dataScopeRolePermission{
			ID: p.ID, Action: p.Action, Resource: p.Resource, Effect: p.Effect,
		})
	}
	sort.Slice(snap.Permissions, func(i, j int) bool {
		a, b := snap.Permissions[i], snap.Permissions[j]
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		if a.Action != b.Action {
			return a.Action < b.Action
		}
		if a.Effect != b.Effect {
			return a.Effect < b.Effect
		}
		return a.ID < b.ID
	})
	return snap
}

func dataScopeRolePermissionSnapshot(tenantID, roleID string, perms []model.Permission) dataScopeRolePermissionsSnapshot {
	snap := dataScopeRoleFactSnapshot(&model.Role{ID: roleID, TenantID: tenantID}, perms)
	return dataScopeRolePermissionsSnapshot{TenantID: tenantID, RoleID: roleID, Permissions: snap.Permissions}
}

func dataScopeUserRoleIDs(ctx context.Context, st repository.Store, userID string) ([]string, error) {
	roles, err := st.ListRolesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(roles))
	for _, r := range roles {
		if r.ID != "" {
			ids = append(ids, r.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func dataScopeUserFactSnapshot(ctx context.Context, st repository.Store, u *model.User) (dataScopeUserSnapshot, error) {
	roles, err := dataScopeUserRoleIDs(ctx, st, u.ID)
	if err != nil {
		return dataScopeUserSnapshot{}, err
	}
	return dataScopeUserSnapshot{
		TenantID: u.TenantID, UserID: u.ID, Username: u.Username,
		PrimaryRole: u.Role, Roles: roles, Status: u.Status,
	}, nil
}

func dataScopeTeamMemberIDs(ctx context.Context, st repository.Store, tenantID, teamID string) ([]string, error) {
	users, err := st.ListTeamUsers(ctx, tenantID, teamID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(users))
	for _, u := range users {
		if u.ID != "" {
			ids = append(ids, u.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func dataScopeTeamProjectIDs(ctx context.Context, st repository.Store, tenantID, teamID string) ([]string, error) {
	projects, err := st.ListTeamProjects(ctx, tenantID, teamID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		if p.ID != "" {
			ids = append(ids, p.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func isDataScopePolicyStaleErr(err error) bool {
	var he *httperr.Error
	if errors.As(err, &he) {
		return he.Status == 409 && he.Code == httperr.CodeDataScopePolicyStale
	}
	return false
}

// mutateWithDataScopeGovernance runs one RBAC/team mutation plus its DataScope
// version bump and immutable audit append in the same transaction. If the
// tenant is not DataScope-activated (no state row), only the mutation runs.
// Concurrent policy-version conflicts retry the whole transaction so the role
// write and the audit chain stay atomic.
func (s *Service) mutateWithDataScopeGovernance(
	ctx context.Context, tenantID, actorID string,
	eventType, aggregateType, aggregateID, source, reason string,
	before, after any,
	mutate func(tx repository.Store) error,
) error {
	if mutate == nil {
		return nil
	}
	if tenantID == "" {
		return s.Store.WithinTransaction(ctx, func(tx repository.Store) error { return mutate(tx) })
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		lastErr = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
			if err := mutate(tx); err != nil {
				return err
			}
			state, err := tx.GetDataScopeState(ctx, tenantID)
			if err != nil {
				return err
			}
			if state == nil {
				return nil
			}
			now := time.Now().UTC()
			if _, err := bumpDataScopeVersionTx(ctx, tx, tenantID, state.PolicyVersion, now, dataScopeAuditAppend{
				EventType: eventType, Aggregate: aggregateType, AggregateID: aggregateID,
				ActorID: actorID, Reason: reason, Before: before, After: after,
				RequestID: id.New(), Source: source,
			}); err != nil {
				return err
			}
			return nil
		})
		if lastErr == nil {
			return nil
		}
		if !isDataScopePolicyStaleErr(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

package service

import (
	"context"
	"sort"

	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// workspaceTargetSelector is the minimal shadow/catalog identity needed to
// evaluate DataScope visibility before the authoritative list query runs.
type workspaceTargetSelector struct {
	TenantID string
	ID       string
}

// visibleWorkspaceTargetIDs evaluates candidates with the same per-row
// DataScope decision as the previous post-query filter, so an active policy
// hides exactly the same assistants while letting the authoritative query
// apply IN filtering, COUNT and pagination on the visible set (C-22).
func (s *Service) visibleWorkspaceTargetIDs(ctx context.Context, actorID, resource string, candidates []workspaceTargetSelector) ([]string, error) {
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		visible, err := s.businessTargetVisibleToActor(ctx, candidate.TenantID, actorID, resource, candidate.ID)
		if err != nil {
			return nil, err
		}
		if visible {
			ids = append(ids, candidate.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *Service) restrictChatScopeFilterForActor(
	ctx context.Context, scope TenantScope, actorID string, filter repository.ChatFilter,
) (repository.ChatFilter, int64, error) {
	needsFilter, err := s.scopeRequiresActorFilter(ctx, scope)
	if err != nil {
		return filter, 0, err
	}
	if !needsFilter {
		return filter, 0, nil
	}
	rows, err := s.Store.ListChatShadowSelectorsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter)
	if err != nil {
		return filter, 0, err
	}
	candidates := make([]workspaceTargetSelector, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, workspaceTargetSelector{TenantID: row.TenantID, ID: row.ID})
	}
	ids, err := s.visibleWorkspaceTargetIDs(ctx, actorID, "chat", candidates)
	if err != nil {
		return filter, 0, err
	}
	filter.RestrictShadowIDs = true
	filter.ShadowIDs = ids
	return filter, int64(len(candidates)), nil
}

func (s *Service) restrictAgentScopeFilterForActor(
	ctx context.Context, scope TenantScope, actorID string, filter repository.AgentFilter,
) (repository.AgentFilter, int64, error) {
	needsFilter, err := s.scopeRequiresActorFilter(ctx, scope)
	if err != nil {
		return filter, 0, err
	}
	if !needsFilter {
		return filter, 0, nil
	}
	rows, err := s.Store.ListAgentShadowSelectorsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter)
	if err != nil {
		return filter, 0, err
	}
	candidates := make([]workspaceTargetSelector, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, workspaceTargetSelector{TenantID: row.TenantID, ID: row.ID})
	}
	ids, err := s.visibleWorkspaceTargetIDs(ctx, actorID, "agent", candidates)
	if err != nil {
		return filter, 0, err
	}
	filter.RestrictShadowIDs = true
	filter.ShadowIDs = ids
	return filter, int64(len(candidates)), nil
}

func (s *Service) restrictSearchAppScopeFilterForActor(
	ctx context.Context, scope TenantScope, actorID string, filter repository.SearchAppFilter,
) (repository.SearchAppFilter, int64, error) {
	needsFilter, err := s.scopeRequiresActorFilter(ctx, scope)
	if err != nil {
		return filter, 0, err
	}
	if !needsFilter {
		return filter, 0, nil
	}
	rows, err := s.Store.ListSearchAppShadowSelectorsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs(), filter)
	if err != nil {
		return filter, 0, err
	}
	candidates := make([]workspaceTargetSelector, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, workspaceTargetSelector{TenantID: row.TenantID, ID: row.ID})
	}
	ids, err := s.visibleWorkspaceTargetIDs(ctx, actorID, "search", candidates)
	if err != nil {
		return filter, 0, err
	}
	filter.RestrictShadowIDs = true
	filter.ShadowIDs = ids
	return filter, int64(len(candidates)), nil
}

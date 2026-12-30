package service

import (
	"context"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// datasetVisibilityCache memoizes per-tenant state and actor subjects while
// evaluating dataset rows, so one list query reads each tenant state once.
type datasetVisibilityCache struct {
	states   map[string]*model.DataScopeState
	subjects map[string][]DataScopeSubjectRef
}

func newDatasetVisibilityCache() *datasetVisibilityCache {
	return &datasetVisibilityCache{
		states:   map[string]*model.DataScopeState{},
		subjects: map[string][]DataScopeSubjectRef{},
	}
}

func (c *datasetVisibilityCache) datasetVisible(
	ctx context.Context, svc *Service, tenantID, actorID, datasetID, projectID string,
) (visible bool, active bool, err error) {
	state, ok := c.states[tenantID]
	if !ok {
		state, err = svc.dataScopeBusinessActive(ctx, tenantID)
		if err != nil {
			return false, false, err
		}
		c.states[tenantID] = state
	}
	if state == nil {
		return true, false, nil
	}
	subjects, ok := c.subjects[tenantID]
	if !ok {
		subjects, err = svc.dataScopeSubjects(ctx, tenantID, actorID)
		if err != nil {
			return false, false, err
		}
		c.subjects[tenantID] = subjects
	}
	selectors := map[string]string{model.DataScopeSelectorDataset: datasetID}
	if strings.TrimSpace(projectID) != "" {
		selectors[model.DataScopeSelectorProject] = projectID
	}
	err = svc.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
		model.DataScopeResourceDataset, datasetID, selectors, "", "")
	if err == nil {
		return true, true, nil
	}
	if dataScopeRefusalError(err) {
		return false, true, nil
	}
	return false, true, err
}

// visibleDatasetIDsForActor evaluates DataScope for the candidate dataset rows
// and returns the explicit visible id set. restricted reports whether any
// candidate tenant had an active DataScope state; false keeps compatibility
// mode (no state row) on the legacy tenant-wide query.
func (s *Service) visibleDatasetIDsForActor(
	ctx context.Context, actorID string, links []model.DatasetLink,
) (ids []string, restricted bool, err error) {
	cache := newDatasetVisibilityCache()
	ids = make([]string, 0, len(links))
	for index := range links {
		visible, active, evalErr := cache.datasetVisible(
			ctx, s, links[index].TenantID, actorID, links[index].ID, links[index].ProjectID,
		)
		if evalErr != nil {
			return nil, false, evalErr
		}
		if active {
			restricted = true
		}
		if visible {
			ids = append(ids, links[index].ID)
		}
	}
	sort.Strings(ids)
	return ids, restricted, nil
}

func (s *Service) restrictCurrentDatasetFilterForActor(
	ctx context.Context, tenantID, actorID string, filter repository.DatasetFilter,
) (repository.DatasetFilter, error) {
	if strings.TrimSpace(actorID) == "" {
		return filter, nil
	}
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil {
		return filter, err
	}
	if state == nil {
		return filter, nil
	}
	selectors, err := s.Store.ListDatasetLinkSelectorsForScope(ctx, false, []string{tenantID})
	if err != nil {
		return filter, err
	}
	ids, restricted, err := s.visibleDatasetIDsForActor(ctx, actorID, selectors)
	if err != nil {
		return filter, err
	}
	if restricted {
		filter.RestrictDatasetIDs = true
		filter.DatasetIDs = ids
	}
	return filter, nil
}

func (s *Service) restrictDatasetScopeFilterForActor(
	ctx context.Context, scope TenantScope, actorID string, filter repository.DatasetFilter,
) (repository.DatasetFilter, error) {
	if strings.TrimSpace(actorID) == "" {
		return filter, nil
	}
	requiresFilter, err := s.scopeRequiresActorFilter(ctx, scope)
	if err != nil {
		return filter, err
	}
	if !requiresFilter {
		return filter, nil
	}
	selectors, err := s.Store.ListDatasetLinkSelectorsForScope(ctx, scope.ScopeAll(), scope.RepositoryTenantIDs())
	if err != nil {
		return filter, err
	}
	ids, restricted, err := s.visibleDatasetIDsForActor(ctx, actorID, selectors)
	if err != nil {
		return filter, err
	}
	if restricted {
		filter.RestrictDatasetIDs = true
		filter.DatasetIDs = ids
	}
	return filter, nil
}

func (s *Service) restrictAllDatasetFilterForActor(
	ctx context.Context, actorID string, filter repository.DatasetFilter,
) (repository.DatasetFilter, error) {
	if strings.TrimSpace(actorID) == "" {
		return filter, nil
	}
	states, err := s.Store.ListDataScopeStates(ctx)
	if err != nil {
		return filter, err
	}
	if len(states) == 0 {
		return filter, nil
	}
	selectors, err := s.Store.ListAllDatasetLinkSelectors(ctx)
	if err != nil {
		return filter, err
	}
	ids, restricted, err := s.visibleDatasetIDsForActor(ctx, actorID, selectors)
	if err != nil {
		return filter, err
	}
	if restricted {
		filter.RestrictDatasetIDs = true
		filter.DatasetIDs = ids
	}
	return filter, nil
}

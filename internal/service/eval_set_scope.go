package service

import (
	"context"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func evalSetVisibilityMaps(scope *repository.KnowledgeOpsDataScope) (map[string]bool, map[string]map[string]bool) {
	datasets := make(map[string]bool, len(scope.DatasetIDs))
	for _, datasetID := range scope.DatasetIDs {
		datasets[datasetID] = true
	}
	apps := make(map[string]map[string]bool, len(scope.Apps))
	for kind, ids := range scope.Apps {
		if apps[kind] == nil {
			apps[kind] = map[string]bool{}
		}
		for _, appID := range ids {
			apps[kind][appID] = true
		}
	}
	return datasets, apps
}

// evalSetReadScope resolves the actor's DataScope for evaluation-set reads.
// A governance caller keeps the tenant-wide view, and compatibility mode (no
// state row) or an actorless internal call keeps the pre-activation contract.
func (s *Service) evalSetReadScope(ctx context.Context, tenantID, actorID string) (*repository.KnowledgeOpsDataScope, error) {
	if strings.TrimSpace(actorID) == "" || s.KnowledgeOpsScopeAll(ctx, actorID) {
		return nil, nil
	}
	return s.knowledgeOpsDataScopeForActorWithFlag(ctx, tenantID, actorID, false, true)
}

func (s *Service) visibleEvalSetIDsForScope(ctx context.Context, tenantID string, scope *repository.KnowledgeOpsDataScope) ([]string, error) {
	sets, err := s.Store.ListEvalSetsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	datasets, apps := evalSetVisibilityMaps(scope)
	ids := make([]string, 0, len(sets))
	for i := range sets {
		if evalSetVisibleToScope(&sets[i], datasets, apps) {
			ids = append(ids, sets[i].ID)
		}
	}
	return ids, nil
}

func enforceEvalSetReadableByScope(set *model.EvalSet, scope *repository.KnowledgeOpsDataScope) error {
	if set == nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "evaluation set cannot be resolved for data-scope verification")
	}
	datasets, apps := evalSetVisibilityMaps(scope)
	if !evalSetVisibleToScope(set, datasets, apps) {
		return httperr.New(403, httperr.CodeDataScopeAccessDenied, "data-scope policy denies evaluation set")
	}
	return nil
}

func (s *Service) enforceEvalSetReadableByActor(ctx context.Context, tenantID, actorID string, set *model.EvalSet) error {
	scope, err := s.evalSetReadScope(ctx, tenantID, actorID)
	if err != nil || scope == nil {
		return err
	}
	return enforceEvalSetReadableByScope(set, scope)
}

func (s *Service) enforceEvalSetIDReadableByActor(ctx context.Context, tenantID, actorID, evalSetID string) error {
	scope, err := s.evalSetReadScope(ctx, tenantID, actorID)
	if err != nil || scope == nil {
		return err
	}
	if strings.TrimSpace(evalSetID) == "" {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "evaluation set reference cannot be resolved for data-scope verification")
	}
	set, err := s.Store.GetEvalSet(ctx, tenantID, evalSetID)
	if err != nil {
		return err
	}
	return enforceEvalSetReadableByScope(set, scope)
}

// evalSetIDsForActor returns the eval-set restriction for list reads. The
// restricted flag distinguishes an unfiltered tenant view from an active
// DataScope view whose visible set may be empty (fail closed).
func (s *Service) evalSetIDsForActor(ctx context.Context, tenantID, actorID string) ([]string, bool, error) {
	scope, err := s.evalSetReadScope(ctx, tenantID, actorID)
	if err != nil {
		return nil, false, err
	}
	if scope == nil {
		return nil, false, nil
	}
	ids, err := s.visibleEvalSetIDsForScope(ctx, tenantID, scope)
	if err != nil {
		return nil, false, err
	}
	return ids, true, nil
}

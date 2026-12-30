package service

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// knowledgeOpsActorID reads the optional actor passed by handlers. Internal
// quality/report jobs omit it: they intentionally run on the tenant-scoped
// system path and keep the pre-DataScope behavior.
func knowledgeOpsActorID(actorIDs []string) string {
	if len(actorIDs) == 0 {
		return ""
	}
	return strings.TrimSpace(actorIDs[0])
}

func dataScopeRefusalError(err error) bool {
	if err == nil {
		return false
	}
	var ae *httperr.Error
	if errors.As(err, &ae) {
		return ae.Code >= 41300 && ae.Code <= 41399
	}
	return false
}

// knowledgeOpsDataScopeForActor computes the set of apps and datasets an actor
// may see in knowledge-ops. A governance caller with scopeAll keeps the
// tenant-wide view (governance scope is separate from business DataScope).
// Compatibility mode (no DataScope state row) or an internal call without an
// actor returns nil, preserving the pre-activation behavior.
func (s *Service) knowledgeOpsDataScopeForActor(
	ctx context.Context, tenantID, actorID string, scopeAll bool,
) (*repository.KnowledgeOpsDataScope, error) {
	return s.knowledgeOpsDataScopeForActorWithFlag(ctx, tenantID, actorID, scopeAll, false)
}

func (s *Service) knowledgeOpsDataScopeForActorWithFlag(
	ctx context.Context, tenantID, actorID string, scopeAll, requirePassthrough bool,
) (*repository.KnowledgeOpsDataScope, error) {
	if scopeAll || strings.TrimSpace(actorID) == "" {
		return nil, nil
	}
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return nil, err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	scope := &repository.KnowledgeOpsDataScope{Apps: map[string][]string{}}

	candidates, err := s.Store.ListDatasetLinkSelectorsForScope(ctx, false, []string{tenantID})
	if err != nil {
		return nil, err
	}
	allowedDatasets := make(map[string]bool, len(candidates))
	datasetIDs := make([]string, 0, len(candidates))
	for index := range candidates {
		link := &candidates[index]
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
			model.DataScopeResourceDataset, link.ID, selectors, "", "",
		); err != nil {
			if dataScopeRefusalError(err) {
				continue
			}
			return nil, err
		}
		allowedDatasets[link.ID] = true
		datasetIDs = append(datasetIDs, link.ID)
	}

	assistantIDs := make([]string, 0)
	addAssistant := func(kind, id string) {
		scope.Apps[kind] = append(scope.Apps[kind], id)
		assistantIDs = append(assistantIDs, id)
	}
	appAllowed := func(kind, targetID string) (bool, error) {
		target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, kind, targetID)
		if err != nil {
			if dataScopeRefusalError(err) {
				return false, nil
			}
			return false, err
		}
		links, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
		if err != nil {
			if dataScopeRefusalError(err) {
				return false, nil
			}
			return false, err
		}
		for _, link := range links {
			if !allowedDatasets[link.ID] {
				return false, nil
			}
		}
		if err := s.refreshBusinessTargetRelation(ctx, tenantID, actorID, target.ID, engineIDs, target.UpstreamRevision, false, false); err != nil {
			if dataScopeRefusalError(err) {
				return false, nil
			}
			return false, err
		}
		if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
			model.DataScopeResourceAssistant, target.ID,
			map[string]string{model.DataScopeSelectorAssistant: target.ID},
			target.ID, DataScopeRelationHash(engineIDs),
		); err != nil {
			if dataScopeRefusalError(err) {
				return false, nil
			}
			return false, err
		}
		if requirePassthrough {
			for _, link := range links {
				if _, err := s.DataScope().RequirePassthroughEligible(ctx, tenantID, link.ID, target.ID); err != nil {
					if dataScopeRefusalError(err) {
						return false, nil
					}
					return false, err
				}
			}
		}
		return true, nil
	}

	chats, err := s.Store.ListChatShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, chat := range chats {
		ok, err := appAllowed("chat", chat.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			addAssistant("chat", chat.ID)
		}
	}
	searches, err := s.Store.ListSearchAppShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, search := range searches {
		ok, err := appAllowed("search", search.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			addAssistant("search", search.ID)
		}
	}
	agents, err := s.Store.ListAgentShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, agent := range agents {
		ok, err := appAllowed("agent", agent.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			addAssistant("agent", agent.ID)
		}
	}
	// Retrieval-test events use the dataset link id as app_id.
	sort.Strings(datasetIDs)
	scope.Apps[KnowledgeOpsAppTypeRetrievalTest] = datasetIDs
	scope.DatasetIDs = datasetIDs
	sort.Strings(assistantIDs)
	scope.AssistantIDs = assistantIDs
	return scope, nil
}

func knowledgeOpsScopes(scope *repository.KnowledgeOpsDataScope) []repository.KnowledgeOpsDataScope {
	if scope == nil {
		return nil
	}
	return []repository.KnowledgeOpsDataScope{*scope}
}

// normalizeKnowledgeOpsDatasetFilter implements G4-02 / DS-13 for the
// x_dataset_id request filter: the dataset must resolve inside the tenant and,
// for business callers in an active tenant, be inside the actor's DataScope.
// An unauthorized value is refused instead of silently intersecting to empty.
func (s *Service) normalizeKnowledgeOpsDatasetFilter(
	ctx context.Context, tenantID, actorID string, scopeAll bool, raw string,
) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	link, err := s.resolveDataScopeDatasetLink(ctx, tenantID, raw)
	if err != nil {
		return "", err
	}
	if link == nil {
		return "", httperr.New(403, httperr.CodeDataScopeAccessDenied, "dataset filter is not accessible")
	}
	if scopeAll || strings.TrimSpace(actorID) == "" {
		return link.ID, nil
	}
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return link.ID, err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return "", err
	}
	selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
	if link.ProjectID != "" {
		selectors[model.DataScopeSelectorProject] = link.ProjectID
	}
	if err := s.evaluateDataScopeResource(ctx, tenantID, actorID, subjects,
		model.DataScopeResourceDataset, link.ID, selectors, "", "",
	); err != nil {
		return "", err
	}
	return link.ID, nil
}

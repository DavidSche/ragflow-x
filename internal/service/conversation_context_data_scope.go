package service

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// contextDecisionDataScopeInputs captures the DataScope policy version, schema
// version and a deterministic decision summary for one pre-model authorization
// (C-17 / DS-25). The summary is stored with the ContextDecision so replay can
// refuse a decision produced under an older policy instead of trusting it.
func (s *Service) contextDecisionDataScopeInputs(
	ctx context.Context, tenantID, actorID, targetKind, assistantID string,
) (map[string]string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return inactiveDecisionDataScopeInputs(), nil
	}
	inputs := map[string]string{}
	inputs["data_scope_policy_version"] = strconv.FormatInt(state.PolicyVersion, 10)
	inputs["data_scope_policy_schema_version"] = state.PolicySchemaVersion

	target, err := s.loadDataScopeBusinessTarget(ctx, tenantID, targetKind, assistantID)
	if err != nil {
		if dataScopeRefusalError(err) {
			inputs["data_scope_decision_summary"] = assistantID + ":unverifiable"
			return inputs, nil
		}
		return nil, err
	}
	links, engineIDs, err := s.resolveDataScopeTargetDatasets(ctx, tenantID, target)
	if err != nil {
		if dataScopeRefusalError(err) {
			inputs["data_scope_decision_summary"] = assistantID + ":unverifiable"
			return inputs, nil
		}
		return nil, err
	}
	subjects, err := s.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0, 1+len(links))
	preview := func(resource, resourceID string, selectors map[string]string, relationHash string) string {
		decision, evalErr := s.DataScope().previewDecision(ctx, DataScopeEvaluateRequest{
			TenantID: tenantID, ActorID: actorID, Subjects: subjects,
			ResourceType: resource, ResourceID: resourceID, Selectors: selectors,
			AssistantID: target.ID, ObservedRelationHash: relationHash, RequestID: id.New(),
		})
		if evalErr != nil {
			return resourceID + ":evaluate_error"
		}
		if decision.Allowed {
			return resourceID + ":allow"
		}
		return resourceID + ":deny:" + decision.ReasonCode
	}
	parts = append(parts, preview(
		model.DataScopeResourceAssistant, target.ID,
		map[string]string{model.DataScopeSelectorAssistant: target.ID},
		DataScopeRelationHash(engineIDs),
	))
	for _, link := range links {
		selectors := map[string]string{model.DataScopeSelectorDataset: link.ID}
		if link.ProjectID != "" {
			selectors[model.DataScopeSelectorProject] = link.ProjectID
		}
		parts = append(parts, preview(model.DataScopeResourceDataset, link.ID, selectors, ""))
	}
	sort.Strings(parts)
	inputs["data_scope_decision_summary"] = strings.Join(parts, ",")
	return inputs, nil
}

func inactiveDecisionDataScopeInputs() map[string]string {
	return map[string]string{
		"data_scope_policy_version":        "inactive",
		"data_scope_policy_schema_version": "",
		"data_scope_decision_summary":      "compatibility",
	}
}

// previewContextDecisionDataScopeInputs resolves the assistant target kind
// from the local shadow before capturing the same DataScope inputs the
// pre-model authorization records. The conversation-context preview endpoint
// only receives request_kind, so the target kind must be derived here.
func (s *Service) previewContextDecisionDataScopeInputs(
	ctx context.Context, tenantID, actorID, assistantID string,
) (map[string]string, error) {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return inactiveDecisionDataScopeInputs(), nil
	}
	targetKind, err := s.resolveAssistantTargetKind(ctx, tenantID, assistantID)
	if err != nil {
		return nil, err
	}
	return s.contextDecisionDataScopeInputs(ctx, tenantID, actorID, targetKind, assistantID)
}

// matchContextDecisionDataScope reports whether a stored decision's DataScope
// summary can still be reused. When the tenant is not active, legacy decisions
// remain compatible; once active, a decision with no DataScope inputs or with
// different version/schema/summary is stale and must be re-authorized.
func (s *Service) matchContextDecisionDataScope(
	ctx context.Context, detail map[string]interface{}, current map[string]string,
) bool {
	if current["data_scope_policy_version"] == "inactive" {
		return true
	}
	for key, want := range current {
		got, _ := detail[key].(string)
		if got != want {
			return false
		}
	}
	return true
}

// filterContextDecisionsByDataScope narrows a context-decision list to
// assistants the caller may currently access (C-17 / DS-25). Filtering happens
// before pagination so the reported total never counts hidden decisions.
func (s *Service) filterContextDecisionsByDataScope(
	ctx context.Context, tenantID, actorID string, filter *repository.ContextDecisionFilter,
) error {
	state, err := s.dataScopeBusinessActive(ctx, tenantID)
	if err != nil || state == nil {
		return err
	}
	assistantIDs, err := s.Store.ListContextDecisionAssistantIDs(ctx, tenantID, *filter)
	if err != nil {
		return err
	}
	allowed := make([]string, 0, len(assistantIDs))
	for _, assistantID := range assistantIDs {
		assistantID = strings.TrimSpace(assistantID)
		if assistantID == "" {
			continue
		}
		if err := s.enforceAssistantDataScopeByID(ctx, tenantID, actorID, assistantID); err != nil {
			if dataScopeRefusalError(err) {
				continue
			}
			return err
		}
		allowed = append(allowed, assistantID)
	}
	sort.Strings(allowed)
	filter.AssistantIDs = allowed
	return nil
}

package service

import (
	"context"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// connectorDatasetScopeForActor resolves the target-dataset restriction for a
// connector list read. A platform/governance caller, compatibility mode (no
// DataScope state row) and an actorless internal call keep the legacy
// tenant-wide query; an active tenant restricts the list to the actor's
// visible dataset links before pagination and COUNT.
func (s *Service) connectorDatasetScopeForActor(ctx context.Context, scopeAll bool, tenantIDs []string, actorID string) ([]string, bool, error) {
	if scopeAll || actorID == "" || s.KnowledgeOpsScopeAll(ctx, actorID) {
		return nil, false, nil
	}
	if len(tenantIDs) != 1 {
		return []string{}, true, nil
	}
	return s.visibleBusinessDatasetIDs(ctx, tenantIDs[0], actorID)
}

// enforceConnectorReadableByActor applies the dataset visibility check to a
// connector read. Connector rows carry one target dataset, so the business
// dataset rule is the complete visibility rule for the current tenant.
func (s *Service) enforceConnectorReadableByActor(ctx context.Context, connector *model.Connector, actorIDs ...string) error {
	if connector == nil {
		return nil
	}
	actorID := knowledgeOpsActorID(actorIDs)
	if actorID == "" || s.KnowledgeOpsScopeAll(ctx, actorID) {
		return nil
	}
	return s.enforceBusinessDatasetIDDataScope(ctx, connector.TenantID, actorID, connector.TargetDatasetID)
}

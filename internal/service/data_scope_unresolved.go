package service

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// DataScopeUnresolvedAssistant is one metadata-only entry of the governance
// view for assistants whose live relation cannot be resolved or proven. It
// deliberately carries identifiers and fixed reason codes only: no grant,
// exception, document, chunk or query text (DS-23, doc/448 §2.3).
type DataScopeUnresolvedAssistant struct {
	AssistantID           string   `json:"assistant_id"`
	AssistantKind         string   `json:"assistant_kind"`
	ReasonCode            string   `json:"reason_code"`
	RelationStatus        string   `json:"relation_status"`
	UnresolvedDatasetRefs []string `json:"unresolved_dataset_refs,omitempty"`
}

// DataScopeUnresolvedAssistantList is the response of the governance view that
// lists assistants with unresolved dataset references or unproven relations.
type DataScopeUnresolvedAssistantList struct {
	TenantID          string                         `json:"tenant_id"`
	Activated         bool                           `json:"activated"`
	PolicyVersion     int64                          `json:"policy_version"`
	Unresolved        []DataScopeUnresolvedAssistant `json:"unresolved"`
	Count             int                            `json:"count"`
	NoBusinessContent bool                           `json:"no_business_content"`
}

// ListDataScopeUnresolvedAssistants resolves every assistant of the tenant
// against live RAGFlow and returns the metadata-only unresolved list (DS-23).
// An assistant is unresolved when a live dataset reference is not registered in
// the tenant, when live upstream cannot be read or parsed, when its stored
// relation is missing/unverified/expired/schema-outdated, or when a stored
// relation has no ownership shadow. The endpoint never invents a verified
// relation from local shadow data.
func (s *Service) ListDataScopeUnresolvedAssistants(ctx context.Context, tenantID string) (*DataScopeUnresolvedAssistantList, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, httperr.BadRequest(40000, "tenant is required")
	}
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &DataScopeUnresolvedAssistantList{
		TenantID: tenantID, Activated: state != nil, Unresolved: []DataScopeUnresolvedAssistant{},
		NoBusinessContent: true,
	}
	if state != nil {
		out.PolicyVersion = state.PolicyVersion
	}
	now := s.DataScope().now()
	targets, err := s.dataScopeAssistantTargets(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		seen[target.id] = true
		relation, err := s.Store.GetDataScopeAssistantRelation(ctx, tenantID, target.id)
		if err != nil {
			return nil, err
		}
		relationStatus := dataScopeEffectiveRelationStatus(relation, now)
		liveTarget, loadErr := s.loadDataScopeBusinessTargetReadOnly(ctx, tenantID, target.kind, target.id)
		if loadErr != nil {
			if !dataScopeRefusalError(loadErr) {
				return nil, loadErr
			}
			out.Unresolved = append(out.Unresolved, DataScopeUnresolvedAssistant{
				AssistantID: target.id, AssistantKind: target.kind,
				ReasonCode: "relation_unavailable", RelationStatus: model.DataScopeRelationUnverifiable,
			})
			continue
		}
		unregistered, err := s.unregisteredDataScopeDatasetRefs(ctx, tenantID, liveTarget.DatasetRefs)
		if err != nil {
			return nil, err
		}
		if len(unregistered) > 0 {
			out.Unresolved = append(out.Unresolved, DataScopeUnresolvedAssistant{
				AssistantID: target.id, AssistantKind: target.kind,
				ReasonCode: "unregistered_dataset", RelationStatus: model.DataScopeRelationUnverifiable,
				UnresolvedDatasetRefs: unregistered,
			})
			continue
		}
		if relationStatus != model.DataScopeRelationVerified {
			out.Unresolved = append(out.Unresolved, DataScopeUnresolvedAssistant{
				AssistantID: target.id, AssistantKind: target.kind,
				ReasonCode: dataScopeUnresolvedRelationReason(relationStatus), RelationStatus: relationStatus,
			})
		}
	}
	relations, err := s.Store.ListDataScopeAssistantRelations(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, relation := range relations {
		if seen[relation.AssistantID] {
			continue
		}
		out.Unresolved = append(out.Unresolved, DataScopeUnresolvedAssistant{
			AssistantID: relation.AssistantID, AssistantKind: "unknown",
			ReasonCode:     "assistant_shadow_missing",
			RelationStatus: dataScopeEffectiveRelationStatus(&relation, now),
		})
	}
	sort.Slice(out.Unresolved, func(i, j int) bool {
		if out.Unresolved[i].AssistantKind != out.Unresolved[j].AssistantKind {
			return out.Unresolved[i].AssistantKind < out.Unresolved[j].AssistantKind
		}
		return out.Unresolved[i].AssistantID < out.Unresolved[j].AssistantID
	})
	out.Count = len(out.Unresolved)
	return out, nil
}

func (s *Service) dataScopeAssistantTargets(ctx context.Context, tenantID string) ([]dataScopeReconcileTarget, error) {
	targets := make(map[string]dataScopeReconcileTarget)
	chats, err := s.Store.ListChatShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, row := range chats {
		targets[row.ID] = dataScopeReconcileTarget{kind: "chat", id: row.ID}
	}
	searches, err := s.Store.ListSearchAppShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, row := range searches {
		targets[row.ID] = dataScopeReconcileTarget{kind: "search", id: row.ID}
	}
	agents, err := s.Store.ListAgentShadowsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, row := range agents {
		targets[row.ID] = dataScopeReconcileTarget{kind: "agent", id: row.ID}
	}
	ordered := make([]dataScopeReconcileTarget, 0, len(targets))
	for _, target := range targets {
		ordered = append(ordered, target)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].id < ordered[j].id })
	return ordered, nil
}

func (s *Service) unregisteredDataScopeDatasetRefs(ctx context.Context, tenantID string, refs []string) ([]string, error) {
	unregistered := make([]string, 0)
	for _, ref := range refs {
		link, err := s.resolveDataScopeDatasetLink(ctx, tenantID, ref)
		if err != nil {
			return nil, err
		}
		if link == nil {
			unregistered = append(unregistered, strings.TrimSpace(ref))
		}
	}
	sort.Strings(unregistered)
	return unregistered, nil
}

func dataScopeEffectiveRelationStatus(rel *model.DataScopeAssistantRelation, now time.Time) string {
	if rel == nil {
		return "missing"
	}
	if rel.RelationStatus != model.DataScopeRelationVerified {
		return rel.RelationStatus
	}
	if rel.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		return "schema_outdated"
	}
	if !rel.RelationValidUntil.After(now) {
		return "expired"
	}
	return model.DataScopeRelationVerified
}

func dataScopeUnresolvedRelationReason(status string) string {
	switch status {
	case "missing":
		return "relation_missing"
	case "expired":
		return "relation_expired"
	case "schema_outdated":
		return "relation_schema_outdated"
	default:
		return "relation_not_verified"
	}
}

package service

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func dataScopeTimeSnapshot(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func dataScopeTimePtrSnapshot(t *time.Time) string {
	if t == nil {
		return ""
	}
	return dataScopeTimeSnapshot(*t)
}

func dataScopeVersionSnapshot(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

// resolveDataScopeApprovalTarget validates the immutable binding of a DataScope
// approval before it enters the shared approval workflow. The snapshot is
// limited to fields that do not change while an approval is pending
// (policy_version is checked by the kernel at execution time).
func (s *Service) resolveDataScopeApprovalTarget(ctx context.Context, tenantID, actorID string, req ApprovalSubmitRequest) (*approvalTarget, map[string]any, map[string]any, error) {
	if err := s.Authorize(ctx, actorID, "manage", "data-scope"); err != nil {
		return nil, nil, nil, err
	}
	target := &approvalTarget{Snapshot: map[string]any{}}
	attrs := map[string]any{}
	switch req.ObjectType {
	case model.ApprovalObjectDataScopeGrant:
		return s.resolveDataScopeGrantApprovalTarget(ctx, tenantID, req, target, attrs)
	case model.ApprovalObjectDataScopePreActivation:
		return s.resolveDataScopePreActivationApprovalTarget(ctx, tenantID, req, target, attrs)
	case model.ApprovalObjectDataScopeCapability:
		if req.Action != model.ApprovalActionGrant {
			return nil, nil, nil, httperr.BadRequest(40000, "unsupported data-scope capability action")
		}
		var capability DataScopeCapabilityRequest
		if err := decodeApprovalPayload(req.Payload, &capability); err != nil {
			return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope capability approval payload")
		}
		if strings.TrimSpace(capability.DatasetID) == "" {
			return nil, nil, nil, httperr.BadRequest(40000, "dataset_id is required")
		}
		if req.ObjectID != DataScopeCapabilityApprovalObjectID(capability.DatasetID) {
			return nil, nil, nil, httperr.BadRequest(40000, "capability approval object id must equal dataset_id")
		}
		if err := (repositoryDataScopeBindings{store: s.Store}).VerifyTarget(ctx, tenantID, model.DataScopeSelectorDataset, capability.DatasetID); err != nil {
			return nil, nil, nil, err
		}
		target.Snapshot = map[string]any{
			"dataset_id": capability.DatasetID, "connector_id": capability.ConnectorID,
			"capability": capability.Capability, "evidence": capability.Evidence,
			"valid_until":             dataScopeTimeSnapshot(capability.ValidUntil),
			"expected_policy_version": dataScopeVersionSnapshot(capability.ExpectedPolicyVersion),
		}
		attrs["dataset_id"] = capability.DatasetID
		return target, attrs, target.Snapshot, nil
	case model.ApprovalObjectDataScopePassthroughException:
		if req.Action != model.ApprovalActionException {
			return nil, nil, nil, httperr.BadRequest(40000, "unsupported data-scope passthrough exception action")
		}
		var exception DataScopePassthroughExceptionRequest
		if err := decodeApprovalPayload(req.Payload, &exception); err != nil {
			return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope passthrough exception approval payload")
		}
		if strings.TrimSpace(exception.DatasetID) == "" {
			return nil, nil, nil, httperr.BadRequest(40000, "dataset_id is required")
		}
		if req.ObjectID != DataScopePassthroughExceptionObjectID(exception.DatasetID, exception.AssistantID) {
			return nil, nil, nil, httperr.BadRequest(40000, "passthrough exception approval object id must equal dataset|assistant")
		}
		bindings := repositoryDataScopeBindings{store: s.Store}
		if err := bindings.VerifyTarget(ctx, tenantID, model.DataScopeSelectorDataset, exception.DatasetID); err != nil {
			return nil, nil, nil, err
		}
		if strings.TrimSpace(exception.AssistantID) != "" {
			if err := bindings.VerifyTarget(ctx, tenantID, model.DataScopeSelectorAssistant, exception.AssistantID); err != nil {
				return nil, nil, nil, err
			}
		}
		target.Snapshot = map[string]any{
			"dataset_id": exception.DatasetID, "assistant_id": exception.AssistantID,
			"reason": exception.Reason, "residual_risk_notice": exception.ResidualRiskNotice,
			"expires_at":              dataScopeTimeSnapshot(exception.ExpiresAt),
			"expected_policy_version": dataScopeVersionSnapshot(exception.ExpectedPolicyVersion),
		}
		attrs["dataset_id"] = exception.DatasetID
		return target, attrs, target.Snapshot, nil
	case model.ApprovalObjectDataScopeEmergencyException:
		if req.Action != model.ApprovalActionException {
			return nil, nil, nil, httperr.BadRequest(40000, "unsupported data-scope emergency exception action")
		}
		var exception DataScopeEmergencyExceptionRequest
		if err := decodeApprovalPayload(req.Payload, &exception); err != nil {
			return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope emergency exception approval payload")
		}
		if strings.TrimSpace(exception.ScopeType) == "" || strings.TrimSpace(exception.ScopeID) == "" {
			return nil, nil, nil, httperr.BadRequest(40000, "scope_type and scope_id are required")
		}
		if req.ObjectID != DataScopeEmergencyExceptionObjectID(exception.ScopeType, exception.ScopeID) {
			return nil, nil, nil, httperr.BadRequest(40000, "emergency exception approval object id must equal scope_type|scope_id")
		}
		target.Snapshot = map[string]any{
			"scope_type": exception.ScopeType, "scope_id": exception.ScopeID,
			"reason": exception.Reason, "expires_at": dataScopeTimeSnapshot(exception.ExpiresAt),
			"expected_policy_version": dataScopeVersionSnapshot(exception.ExpectedPolicyVersion),
		}
		attrs["scope_type"] = exception.ScopeType
		return target, attrs, target.Snapshot, nil
	default:
		return nil, nil, nil, httperr.BadRequest(40094, "unsupported approval object")
	}
}

func (s *Service) resolveDataScopeGrantApprovalTarget(ctx context.Context, tenantID string, req ApprovalSubmitRequest, target *approvalTarget, attrs map[string]any) (*approvalTarget, map[string]any, map[string]any, error) {
	if req.Action == model.ApprovalActionGrant && strings.HasPrefix(req.ObjectID, "activate|") {
		if req.ObjectID != "activate|"+tenantID {
			return nil, nil, nil, httperr.BadRequest(40000, "activation approval must bind to activate|tenant")
		}
		target.Snapshot = map[string]any{"tenant_id": tenantID, "target": "activate"}
		attrs["scope_type"] = "activation"
		return target, attrs, target.Snapshot, nil
	}
	if req.Action != model.ApprovalActionGrant && req.Action != model.ApprovalActionRevoke {
		return nil, nil, nil, httperr.BadRequest(40000, "unsupported data-scope grant action")
	}
	if req.Action == model.ApprovalActionRevoke {
		var revoke DataScopeRevokeRequest
		if err := decodeApprovalPayload(req.Payload, &revoke); err != nil {
			return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope revoke approval payload")
		}
		if strings.TrimSpace(revoke.GrantID) == "" || revoke.GrantID != req.ObjectID {
			return nil, nil, nil, httperr.BadRequest(40000, "revoke approval object id must equal grant_id")
		}
		existing, err := s.Store.GetDataScopeGrantByID(ctx, tenantID, revoke.GrantID)
		if err != nil {
			return nil, nil, nil, err
		}
		if existing == nil {
			return nil, nil, nil, httperr.NotFound("data-scope grant not found")
		}
		target.Snapshot = map[string]any{
			"grant_id": existing.ID, "subject_type": existing.SubjectType, "subject_id": existing.SubjectID,
			"resource_type": existing.ResourceType, "selector_type": existing.SelectorType,
			"selector_id": existing.SelectorID, "effect": existing.Effect,
		}
		attrs["scope_type"] = "revoke"
		return target, attrs, target.Snapshot, nil
	}
	var grant DataScopeGrantRequest
	if err := decodeApprovalPayload(req.Payload, &grant); err != nil {
		return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope grant approval payload")
	}
	sel, err := normalizeDataScopeSelector(tenantID, grant.SelectorType, grant.SelectorID)
	if err != nil {
		return nil, nil, nil, err
	}
	keyID := DataScopeGrantKey(grant.SubjectType, grant.SubjectID, grant.ResourceType, grant.SelectorType, sel, grant.Effect)
	if strings.TrimSpace(req.ObjectID) == "" || req.ObjectID != keyID {
		return nil, nil, nil, httperr.BadRequest(40000, "grant approval object id must equal the grant key")
	}
	target.Snapshot = map[string]any{
		"subject_type": grant.SubjectType, "subject_id": grant.SubjectID,
		"resource_type": grant.ResourceType, "selector_type": grant.SelectorType,
		"selector_id": sel, "effect": grant.Effect, "reason": grant.Reason,
		"expires_at":              dataScopeTimePtrSnapshot(grant.ExpiresAt),
		"review_due_at":           dataScopeTimePtrSnapshot(grant.ReviewDueAt),
		"expected_policy_version": dataScopeVersionSnapshot(grant.ExpectedPolicyVersion),
	}
	attrs["scope_type"] = "grant"
	attrs["resource_type"] = grant.ResourceType
	return target, attrs, target.Snapshot, nil
}

package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// authorizationProjectionMaxTTL bounds how long a persisted projection may be
// trusted even when every participating fact has no earlier expiry (DS-29).
const authorizationProjectionMaxTTL = 5 * time.Minute

func projectionTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func projectionTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return projectionTime(*t)
}

func projectionBoundaryError(msg string) error {
	return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, msg)
}

// authorizationProjectionBoundary computes the DS-29 valid_until boundary from
// a complete read of every time-bearing fact that can participate in the
// projection: active data-scope grants, emergency/passthrough exceptions,
// source capability declarations, the assistant relation snapshot, and source
// ACL policies/projections. It also writes deterministic fingerprints of those
// facts into policyInput so a change invalidates policy_input_hash even when a
// writer forgot to bump the tenant policy version. Any unreadable or
// semantically unknown fact refuses to seal a projection (fail closed).
func (s *Service) authorizationProjectionBoundary(
	ctx context.Context,
	tenantID, principalID, assistantID string,
	datasetIDs []string,
	state *model.DataScopeState,
	subjects []DataScopeSubjectRef,
	now time.Time,
	policyInput map[string]string,
) (time.Time, error) {
	if state == nil {
		return now.Add(authorizationProjectionMaxTTL).UTC(), nil
	}
	if state.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		return time.Time{}, projectionBoundaryError("data-scope policy schema version is not supported for authorization projection")
	}
	if stateMode(state) == model.DataScopeModeRestricted {
		return time.Time{}, projectionBoundaryError("tenant DataScope is in restricted mode; authorization projections are not sealed")
	}
	until := now.Add(authorizationProjectionMaxTTL).UTC()
	policyInput["data_scope_mode"] = stateMode(state)
	clamp := func(t time.Time) {
		t = t.UTC()
		if t.Before(until) {
			until = t
		}
	}

	// Read every resource type: project/assistant selector grants participate in
	// the same decisions as dataset grants and carry their own expiry/review
	// bounds (DS-29).
	grants, err := s.Store.ListDataScopeGrants(ctx, tenantID, "")
	if err != nil {
		return time.Time{}, projectionBoundaryError("authorization projection grants cannot be read")
	}
	subjectSet := make(map[string]bool, len(subjects))
	for _, subject := range subjects {
		subjectSet[subject.Type+"|"+subject.ID] = true
	}
	grantParts := make([]string, 0, len(grants))
	for _, grant := range grants {
		if !subjectSet[grant.SubjectType+"|"+grant.SubjectID] {
			continue
		}
		status := "active"
		if grant.ExpiresAt != nil {
			if grant.ExpiresAt.After(now) {
				clamp(*grant.ExpiresAt)
			} else {
				status = "expired"
			}
		}
		if grant.ReviewDueAt != nil {
			if grant.ReviewDueAt.After(now) {
				clamp(*grant.ReviewDueAt)
			} else if status == "active" {
				status = "review_overdue"
			}
		}
		grantParts = append(grantParts, fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s:%s:%s:%s",
			grant.ID, grant.SubjectType, grant.SubjectID, grant.ResourceType, grant.SelectorType,
			grant.SelectorID, grant.Effect, status, projectionTimePtr(grant.ExpiresAt),
			projectionTimePtr(grant.ReviewDueAt), fmt.Sprintf("%d", grant.PolicyVersion)))
	}
	sort.Strings(grantParts)
	policyInput["data_scope_grant_summary"] = strings.Join(grantParts, ",")

	emergencies, err := s.Store.ListDataScopeEmergencyExceptions(ctx, tenantID)
	if err != nil {
		return time.Time{}, projectionBoundaryError("authorization projection emergency exceptions cannot be read")
	}
	emergencyParts := make([]string, 0, len(emergencies))
	for _, exception := range emergencies {
		status := "active"
		if exception.ExpiresAt.After(now) {
			if exception.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
				return time.Time{}, projectionBoundaryError("emergency exception policy schema version is not supported")
			}
			clamp(exception.ExpiresAt)
		} else {
			status = "expired"
		}
		emergencyParts = append(emergencyParts, fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s",
			exception.ID, exception.ScopeType, exception.ScopeID, status,
			projectionTime(exception.ExpiresAt), fmt.Sprintf("%d", exception.PolicyVersion),
			exception.PolicySchemaVersion, exception.ApprovalID))
	}
	sort.Strings(emergencyParts)
	policyInput["data_scope_emergency_summary"] = strings.Join(emergencyParts, ",")

	passthroughs, err := s.Store.ListDataScopePassthroughExceptions(ctx, tenantID)
	if err != nil {
		return time.Time{}, projectionBoundaryError("authorization projection passthrough exceptions cannot be read")
	}
	passthroughParts := make([]string, 0, len(passthroughs))
	for _, exception := range passthroughs {
		status := "active"
		if exception.ExpiresAt.After(now) {
			if exception.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
				return time.Time{}, projectionBoundaryError("passthrough exception policy schema version is not supported")
			}
			clamp(exception.ExpiresAt)
		} else {
			status = "expired"
		}
		passthroughParts = append(passthroughParts, fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s",
			exception.ID, exception.DatasetID, exception.AssistantID, status,
			projectionTime(exception.ExpiresAt), fmt.Sprintf("%d", exception.PolicyVersion),
			exception.PolicySchemaVersion, exception.ApprovalID))
	}
	sort.Strings(passthroughParts)
	policyInput["data_scope_passthrough_summary"] = strings.Join(passthroughParts, ",")

	capabilityParts := make([]string, 0, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		capability, err := s.Store.GetDataScopeCapability(ctx, tenantID, datasetID)
		if err != nil {
			return time.Time{}, projectionBoundaryError("authorization projection source capability cannot be read")
		}
		if capability == nil {
			continue
		}
		status := "active"
		if capability.ValidUntil.After(now) {
			if capability.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
				return time.Time{}, projectionBoundaryError("source capability policy schema version is not supported")
			}
			clamp(capability.ValidUntil)
		} else {
			status = "expired"
		}
		capabilityParts = append(capabilityParts, fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s:%s",
			capability.DatasetID, capability.ConnectorID, capability.Capability, status,
			projectionTime(capability.ValidUntil), fmt.Sprintf("%d", capability.Version),
			fmt.Sprintf("%d", capability.PolicyVersion), capability.PolicySchemaVersion, capability.ApprovalID))
	}
	sort.Strings(capabilityParts)
	policyInput["data_scope_capability_summary"] = strings.Join(capabilityParts, ",")

	if strings.TrimSpace(assistantID) != "" {
		relation, err := s.Store.GetDataScopeAssistantRelation(ctx, tenantID, assistantID)
		if err != nil {
			return time.Time{}, projectionBoundaryError("authorization projection assistant relation cannot be read")
		}
		if relation == nil {
			return time.Time{}, projectionBoundaryError("authorization projection assistant relation is missing")
		}
		if relation.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			return time.Time{}, projectionBoundaryError("assistant relation policy schema version is not supported")
		}
		if relation.RelationStatus != model.DataScopeRelationVerified || relation.RelationVerifiedAt == nil {
			return time.Time{}, projectionBoundaryError("assistant relation is not verified against live upstream")
		}
		verifyUntil := relation.RelationVerifiedAt.Add(s.dataScopeRelationMaxVerify())
		if !verifyUntil.After(now) {
			return time.Time{}, projectionBoundaryError("assistant relation verification interval has expired")
		}
		if !relation.RelationValidUntil.After(now) {
			return time.Time{}, projectionBoundaryError("assistant relation verification has expired")
		}
		clamp(relation.RelationValidUntil)
		clamp(verifyUntil)
		policyInput["assistant_relation_hash"] = relation.RelationHash
		policyInput["assistant_relation_source"] = relation.Source
		policyInput["assistant_relation_status"] = relation.RelationStatus
		policyInput["assistant_relation_verified_at"] = projectionTimePtr(relation.RelationVerifiedAt)
		policyInput["assistant_relation_upstream_revision"] = relation.UpstreamRevision
		policyInput["assistant_relation_valid_until"] = projectionTime(relation.RelationValidUntil)
		policyInput["assistant_relation_policy_version"] = fmt.Sprintf("%d", relation.PolicyVersion)
		policyInput["assistant_relation_policy_schema_version"] = relation.PolicySchemaVersion
	}

	aclParts := make([]string, 0, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		policies, err := s.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{datasetID})
		if err != nil {
			return time.Time{}, projectionBoundaryError("authorization projection ACL policy cannot be read")
		}
		strictestStale := time.Duration(aclDefaultMaxStaleSeconds) * time.Second
		policyHasDocumentACL := false
		for _, policy := range policies {
			mode := policy.EffectiveMode()
			if !model.IsACLMode(mode) {
				return time.Time{}, projectionBoundaryError("authorization projection ACL mode is unknown")
			}
			maxStale := policy.MaxStaleSeconds
			if maxStale <= 0 {
				maxStale = aclDefaultMaxStaleSeconds
			}
			window := time.Duration(maxStale) * time.Second
			if window < strictestStale {
				strictestStale = window
			}
			if mode != model.ACLModeRestricted {
				policyHasDocumentACL = true
			}
			aclParts = append(aclParts, fmt.Sprintf("policy:%s:%s:%d:%s:%d:%s:%s",
				datasetID, policy.ConnectorID, policy.PolicyVersion, mode, maxStale,
				policy.PublicEvidence, policy.UpdatedBy))
		}
		projections, err := s.Store.ListSourceACLProjections(ctx, tenantID, datasetID)
		if err != nil {
			return time.Time{}, projectionBoundaryError("authorization projection ACL projections cannot be read")
		}
		if policyHasDocumentACL && len(projections) == 0 {
			return time.Time{}, projectionBoundaryError("authorization projection ACL evidence is missing")
		}
		for _, projection := range projections {
			if projection.Mode == "" || !model.IsACLMode(projection.Mode) {
				return time.Time{}, projectionBoundaryError("authorization projection ACL projection mode is unknown")
			}
			switch projection.ACLStatus {
			case model.ACLStatusActive, model.ACLStatusOutdated:
			case model.ACLStatusUnavailable, model.ACLStatusFailed:
				return time.Time{}, projectionBoundaryError("authorization projection ACL status is unavailable")
			default:
				return time.Time{}, projectionBoundaryError("authorization projection ACL status is unknown")
			}
			if projection.ACLObservedAt.IsZero() {
				return time.Time{}, projectionBoundaryError("authorization projection ACL observation time is missing")
			}
			clamp(projection.ACLObservedAt.Add(strictestStale))
			aclParts = append(aclParts, fmt.Sprintf("projection:%s:%s:%s:%d:%s:%s:%s:%s:%s",
				datasetID, projection.RAGFlowDocumentID, projection.ACLHash, projection.PolicyVersion,
				projection.Mode, projection.ACLStatus, projection.AllowPrincipalsJSON,
				projection.DenyPrincipalsJSON, projection.PublicEvidence))
		}
	}
	sort.Strings(aclParts)
	policyInput["source_acl_summary"] = strings.Join(aclParts, ",")

	until = until.UTC()
	if !until.After(now) {
		return time.Time{}, projectionBoundaryError("authorization projection time boundary cannot be verified")
	}
	return until, nil
}

func authorizationProjectionReusable(
	existing, fresh *model.AuthorizationProjection, now time.Time,
) bool {
	if existing == nil || fresh == nil {
		return false
	}
	if existing.PolicyVersion != model.AnswerPolicyVersion ||
		fresh.PolicyVersion != model.AnswerPolicyVersion ||
		existing.PolicySchemaVersion != model.DataScopePolicySchemaVersion ||
		fresh.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		return false
	}
	if existing.PolicyRevision != fresh.PolicyRevision {
		return false
	}
	if existing.PolicyValidUntil == nil || !now.Before(*existing.PolicyValidUntil) {
		return false
	}
	if existing.PolicyInputHash != fresh.PolicyInputHash ||
		existing.DecisionHash != fresh.DecisionHash ||
		existing.CitationVisibility != fresh.CitationVisibility ||
		existing.RedactionReasonsJSON != fresh.RedactionReasonsJSON {
		return false
	}
	return true
}

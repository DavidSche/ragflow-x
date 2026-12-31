package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"gorm.io/gorm"
)

// DataScopeModeChangeRequest switches the tenant's post-activation runtime
// mode. Both directions require an explicit reason; leaving restricted mode
// also requires recovery precheck/security-test evidence (doc/448 §2.3).
type DataScopeModeChangeRequest struct {
	TenantID              string `json:"tenant_id,omitempty"`
	ActorID               string `json:"actor_id,omitempty"`
	Mode                  string `json:"mode,omitempty"`
	Reason                string `json:"reason"`
	PrecheckEvidence      string `json:"precheck_evidence,omitempty"`
	ExpectedPolicyVersion *int64 `json:"expected_policy_version,omitempty"`
}

// EnterRestrictedMode is rollback tier 2: affected business is refused while
// the diagnostic channel stays available without business content. Entering is
// idempotent and bumps policy_version so projections and turn evidence stop
// matching. Alerts are emitted after the transaction commits.
func (s *DataScopeService) EnterRestrictedMode(ctx context.Context, req DataScopeModeChangeRequest) (*model.DataScopeState, error) {
	reason := strings.TrimSpace(req.Reason)
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.ActorID) == "" {
		return nil, httperr.BadRequest(40000, "tenant and actor are required to enter restricted mode")
	}
	if reason == "" {
		return nil, httperr.BadRequest(40000, "reason is required to enter restricted mode")
	}
	if len(reason) > 512 {
		return nil, httperr.BadRequest(40000, "reason may not exceed 512 characters")
	}
	now := s.now()
	var updated *model.DataScopeState
	entered := false
	var requestID string
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if req.ExpectedPolicyVersion != nil && *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		if state.Mode == model.DataScopeModeRestricted {
			updated = state
			return nil
		}
		before := dataScopeModeSnapshot(state)
		restrictedAt := now
		newVer, err := tx.SetDataScopeMode(ctx, req.TenantID, state.PolicyVersion, model.DataScopeModeRestricted, reason, &restrictedAt)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
			}
			if errors.Is(err, gorm.ErrInvalidData) {
				return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
			}
			return err
		}
		requestID = id.New()
		if err := appendDataScopeAuditTx(ctx, tx, req.TenantID, dataScopeAuditAppend{
			EventType: "data_scope.restricted_mode_entered", Aggregate: "data_scope_state", AggregateID: req.TenantID,
			ActorID: req.ActorID, Reason: reason, Before: before,
			After: map[string]any{
				"tenant_id": req.TenantID, "policy_version": newVer,
				"mode": model.DataScopeModeRestricted, "restricted_reason": reason, "restricted_at": restrictedAt,
			},
			OldVersion: state.PolicyVersion, NewVersion: newVer, RequestID: requestID, Source: "data_scope.mode",
		}, now); err != nil {
			return err
		}
		cur, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		updated = cur
		entered = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if entered {
		emitDataScopeAlert(ctx, notify.Event{
			ID: id.New(), Title: "DataScope restricted mode entered", Severity: "critical",
			Type: "data_scope.restricted_mode.entered", TenantID: req.TenantID,
			Resource: "data-scope", ResourceID: req.TenantID, ObjectType: "data-scope",
			Action: "restricted", TraceID: requestID, OccurredAt: now,
			Detail: "Tenant DataScope enforcement switched to restricted mode; affected business reads are denied until recovery precheck evidence is recorded.",
			Fields: map[string]string{
				"policy_version": int64String(updated.PolicyVersion),
				"actor_id":       req.ActorID,
				"mode":           model.DataScopeModeRestricted,
			},
		})
	}
	return updated, nil
}

// ExitRestrictedMode is rollback tier 2 recovery. It requires an explicit
// reason and precheck evidence, bumps policy_version and audits the transition
// in the same transaction.
func (s *DataScopeService) ExitRestrictedMode(ctx context.Context, req DataScopeModeChangeRequest) (*model.DataScopeState, error) {
	reason := strings.TrimSpace(req.Reason)
	evidence := strings.TrimSpace(req.PrecheckEvidence)
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.ActorID) == "" {
		return nil, httperr.BadRequest(40000, "tenant and actor are required to leave restricted mode")
	}
	if reason == "" {
		return nil, httperr.BadRequest(40000, "reason is required to leave restricted mode")
	}
	if evidence == "" {
		return nil, httperr.BadRequest(40000, "recovery precheck evidence is required to leave restricted mode")
	}
	if len(reason) > 512 || len(evidence) > 1024 {
		return nil, httperr.BadRequest(40000, "reason or precheck evidence is too long")
	}
	now := s.now()
	var updated *model.DataScopeState
	exited := false
	var requestID string
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state == nil {
			return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
		}
		if req.ExpectedPolicyVersion != nil && *req.ExpectedPolicyVersion != state.PolicyVersion {
			return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
		}
		if state.Mode != model.DataScopeModeRestricted {
			updated = state
			return nil
		}
		before := dataScopeModeSnapshot(state)
		newVer, err := tx.SetDataScopeMode(ctx, req.TenantID, state.PolicyVersion, model.DataScopeModeEnforcing, "", nil)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
			}
			if errors.Is(err, gorm.ErrInvalidData) {
				return httperr.New(409, httperr.CodeDataScopePolicyStale, "policy version changed; refresh and retry")
			}
			return err
		}
		requestID = id.New()
		if err := appendDataScopeAuditTx(ctx, tx, req.TenantID, dataScopeAuditAppend{
			EventType: "data_scope.restricted_mode_exited", Aggregate: "data_scope_state", AggregateID: req.TenantID,
			ActorID: req.ActorID, Reason: reason, Before: before,
			After: map[string]any{
				"tenant_id": req.TenantID, "policy_version": newVer,
				"mode": model.DataScopeModeEnforcing, "restricted_reason": "", "restricted_at": nil,
				"precheck_evidence": evidence,
			},
			OldVersion: state.PolicyVersion, NewVersion: newVer, RequestID: requestID, Source: "data_scope.mode",
		}, now); err != nil {
			return err
		}
		cur, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		updated = cur
		exited = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if exited {
		emitDataScopeAlert(ctx, notify.Event{
			ID: id.New(), Title: "DataScope restricted mode exited", Severity: "info",
			Type: "data_scope.restricted_mode.exited", TenantID: req.TenantID,
			Resource: "data-scope", ResourceID: req.TenantID, ObjectType: "data-scope",
			Action: "restored", TraceID: requestID, OccurredAt: now,
			Detail: "Tenant DataScope enforcement restored to enforcing after recovery precheck evidence was recorded.",
			Fields: map[string]string{
				"policy_version":    int64String(updated.PolicyVersion),
				"actor_id":          req.ActorID,
				"mode":              model.DataScopeModeEnforcing,
				"precheck_evidence": evidence,
			},
		})
	}
	return updated, nil
}

func dataScopeModeSnapshot(state *model.DataScopeState) map[string]any {
	return map[string]any{
		"tenant_id": state.TenantID, "policy_version": state.PolicyVersion,
		"policy_schema_version": state.PolicySchemaVersion,
		"mode":                  stateMode(state), "restricted_reason": state.RestrictedReason,
		"restricted_at": state.RestrictedAt,
	}
}

func int64String(v int64) string { return strconv.FormatInt(v, 10) }

func stateMode(state *model.DataScopeState) string {
	if state == nil || strings.TrimSpace(state.Mode) == "" {
		return model.DataScopeModeEnforcing
	}
	return state.Mode
}

// DataScopeEmergencyScopeInfo exposes only identifiers/timing of an active
// emergency exception. Reasons and evidence stay out of the diagnostic channel.
type DataScopeEmergencyScopeInfo struct {
	ID         string    `json:"id"`
	ScopeType  string    `json:"scope_type"`
	ScopeID    string    `json:"scope_id"`
	ApprovalID string    `json:"approval_id"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// DataScopeRetentionInfo documents the retention windows exposed read-only.
type DataScopeRetentionInfo struct {
	AuditDays    int `json:"audit_days"`
	FactDays     int `json:"fact_cleanup_days"`
	DecisionDays int `json:"decision_days"`
}

// DataScopeDiagnostics is the restricted-mode/incident diagnostic channel. It
// deliberately contains only metadata: no grant reasons, exception reasons,
// recovery evidence, document/chunk text or query text (doc/448 §2.3).
// DataScopePassthroughScopeInfo exposes the active G1-05 passthrough exception
// scope and residual-risk statement for diagnostics / interface warnings. It
// never contains business content.
type DataScopePassthroughScopeInfo struct {
	ID                 string    `json:"id"`
	DatasetID          string    `json:"dataset_id"`
	AssistantID        string    `json:"assistant_id,omitempty"`
	ApprovalID         string    `json:"approval_id"`
	ResidualRiskNotice string    `json:"residual_risk_notice"`
	ExpiresAt          time.Time `json:"expires_at"`
	PolicyVersion      int64     `json:"policy_version"`
}

type DataScopeDiagnostics struct {
	TenantID                    string                          `json:"tenant_id"`
	Activated                   bool                            `json:"activated"`
	PreActivation               bool                            `json:"pre_activation"`
	PreActivationWarning        string                          `json:"pre_activation_warning,omitempty"`
	EffectiveMode               string                          `json:"effective_mode"`
	PersistedMode               string                          `json:"persisted_mode"`
	PolicyVersion               int64                           `json:"policy_version"`
	PolicySchemaVersion         string                          `json:"policy_schema_version"`
	Restricted                  bool                            `json:"restricted"`
	RestrictedAt                *time.Time                      `json:"restricted_at,omitempty"`
	RestrictedReasonPresent     bool                            `json:"restricted_reason_present"`
	ActiveEmergencyExceptions   []DataScopeEmergencyScopeInfo   `json:"active_emergency_exceptions,omitempty"`
	GrantCount                  int                             `json:"grant_count"`
	ActiveGrantCount            int                             `json:"active_grant_count"`
	PassthroughExceptionCount   int                             `json:"passthrough_exception_count"`
	ActivePassthroughException  int                             `json:"active_passthrough_exception_count"`
	ActivePassthroughExceptions []DataScopePassthroughScopeInfo `json:"active_passthrough_exceptions,omitempty"`
	AssistantRelationCount      int                             `json:"assistant_relation_count"`
	VerifiedAssistantRelation   int                             `json:"verified_assistant_relation_count"`
	LastAuditSeq                int64                           `json:"last_audit_seq"`
	LastAuditAt                 *time.Time                      `json:"last_audit_at,omitempty"`
	Retention                   DataScopeRetentionInfo          `json:"retention"`
	NoBusinessContent           bool                            `json:"no_business_content"`
}

// GetDiagnostics reports mode/version/count metadata for incident ops and
// release acceptance. Unactivated tenants are explicitly marked pre_activation
// so the compatibility window is visible and cannot be mistaken for enforcing.
func (s *DataScopeService) GetDiagnostics(ctx context.Context, tenantID string) (*DataScopeDiagnostics, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, httperr.BadRequest(40000, "tenant is required")
	}
	now := s.now()
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &DataScopeDiagnostics{
		TenantID: tenantID, NoBusinessContent: true,
		Retention: DataScopeRetentionInfo{
			AuditDays: model.DataScopeAuditRetentionDays, FactDays: model.DataScopeFactCleanupDays, DecisionDays: model.DataScopeDecisionRetentionDays,
		},
	}
	if state == nil {
		out.Activated = false
		out.PreActivation = true
		out.EffectiveMode = "pre_activation"
		out.PersistedMode = "pre_activation"
		out.PreActivationWarning = "tenant is not activated; DataScope compatibility mode applies and must be listed in release acceptance"
		return out, nil
	}
	out.Activated = true
	out.PolicyVersion = state.PolicyVersion
	out.PolicySchemaVersion = state.PolicySchemaVersion
	out.PersistedMode = stateMode(state)
	out.Restricted = state.Mode == model.DataScopeModeRestricted
	out.RestrictedAt = state.RestrictedAt
	out.RestrictedReasonPresent = strings.TrimSpace(state.RestrictedReason) != ""
	out.EffectiveMode = out.PersistedMode

	grants, err := s.Store.ListDataScopeGrants(ctx, tenantID, "")
	if err != nil {
		return nil, err
	}
	for _, g := range grants {
		out.GrantCount++
		if (g.ExpiresAt == nil || g.ExpiresAt.After(now)) && (g.ReviewDueAt == nil || g.ReviewDueAt.After(now)) {
			out.ActiveGrantCount++
		}
	}
	pass, err := s.Store.ListDataScopePassthroughExceptions(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, ex := range pass {
		out.PassthroughExceptionCount++
		if ex.ExpiresAt.After(now) && ex.PolicySchemaVersion == model.DataScopePolicySchemaVersion {
			out.ActivePassthroughException++
			out.ActivePassthroughExceptions = append(out.ActivePassthroughExceptions, DataScopePassthroughScopeInfo{
				ID: ex.ID, DatasetID: ex.DatasetID, AssistantID: ex.AssistantID,
				ApprovalID: ex.ApprovalID, ResidualRiskNotice: ex.ResidualRiskNotice,
				ExpiresAt: ex.ExpiresAt, PolicyVersion: ex.PolicyVersion,
			})
		}
	}
	relations, err := s.Store.ListDataScopeAssistantRelations(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, rel := range relations {
		out.AssistantRelationCount++
		if rel.RelationStatus == model.DataScopeRelationVerified && rel.PolicySchemaVersion == model.DataScopePolicySchemaVersion {
			out.VerifiedAssistantRelation++
		}
	}
	emergencies, err := s.activeEmergencyExceptions(ctx, tenantID, now, nil)
	if err != nil {
		return nil, err
	}
	for _, ex := range emergencies {
		out.ActiveEmergencyExceptions = append(out.ActiveEmergencyExceptions, DataScopeEmergencyScopeInfo{
			ID: ex.ID, ScopeType: ex.ScopeType, ScopeID: ex.ScopeID, ApprovalID: ex.ApprovalID, ExpiresAt: ex.ExpiresAt,
		})
	}
	if !out.Restricted && len(emergencies) > 0 {
		out.EffectiveMode = model.DataScopeModeEmergencyException
	}
	last, err := s.Store.LatestDataScopeAuditEvent(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if last != nil {
		out.LastAuditSeq = last.Seq
		at := last.CreatedAt
		out.LastAuditAt = &at
	}
	return out, nil
}

// activeEmergencyExceptions returns approved, unexpired, authorization.v2
// exception rows, optionally filtered to those covering req. If an approval
// row cannot be verified the exception is ignored (not allowed); only a store
// failure is returned, in which case evaluation fails closed.
func (s *DataScopeService) activeEmergencyExceptions(ctx context.Context, tenantID string, now time.Time, req *DataScopeEvaluateRequest) ([]model.DataScopeEmergencyException, error) {
	rows, err := s.Store.ListDataScopeEmergencyExceptions(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]model.DataScopeEmergencyException, 0, len(rows))
	for _, ex := range rows {
		if !ex.ExpiresAt.After(now) {
			continue
		}
		if ex.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			continue
		}
		if !model.IsDataScopeSelector(ex.ScopeType) || strings.TrimSpace(ex.ScopeID) == "" {
			continue
		}
		if ex.ScopeType == model.DataScopeSelectorTenant && ex.ScopeID != tenantID {
			continue
		}
		if req != nil && !emergencyScopeMatches(ex.ScopeType, ex.ScopeID, *req) {
			continue
		}
		a, _, err := s.verifyRuntimeApproval(ctx, s.Store, tenantID, ex.ApprovalID,
			model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException,
			DataScopeEmergencyExceptionObjectID(ex.ScopeType, ex.ScopeID))
		if err != nil {
			var ae *httperr.Error
			if errors.As(err, &ae) {
				continue
			}
			return nil, err
		}
		if !dataScopeApprovalSucceeded(a) || a.TenantID != tenantID {
			continue
		}
		if ex.RequestedBy == ex.ApprovedBy || (a.RequesterID != "" && a.RequesterID == ex.ApprovedBy) {
			continue
		}
		out = append(out, ex)
	}
	return out, nil
}

func emergencyScopeMatches(scopeType, scopeID string, req DataScopeEvaluateRequest) bool {
	switch scopeType {
	case model.DataScopeSelectorTenant:
		return scopeID == req.TenantID
	case model.DataScopeSelectorDataset:
		return (req.ResourceType == model.DataScopeResourceDataset && req.ResourceID == scopeID) ||
			(req.Selectors != nil && req.Selectors[model.DataScopeSelectorDataset] == scopeID)
	case model.DataScopeSelectorProject:
		return (req.ResourceType == model.DataScopeResourceProject && req.ResourceID == scopeID) ||
			(req.Selectors != nil && req.Selectors[model.DataScopeSelectorProject] == scopeID)
	case model.DataScopeSelectorAssistant:
		return req.AssistantID == scopeID ||
			(req.ResourceType == model.DataScopeResourceAssistant && req.ResourceID == scopeID) ||
			(req.Selectors != nil && req.Selectors[model.DataScopeSelectorAssistant] == scopeID)
	}
	return false
}

func emitDataScopeAlert(ctx context.Context, event notify.Event) {
	notify.Emit(ctx, event)
}

package service

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	dataScopePreActivationObjectPrefix = "pre_activation|"
	maxDataScopePreActivationOwnerLen  = 128
	maxDataScopePreActivationReasonLen = 1024
	maxDataScopePreActivationWindow    = 90 * 24 * time.Hour
)

// DataScopePreActivationWindowObjectID is the stable approval object binding
// for one tenant's pre-activation window.
func DataScopePreActivationWindowObjectID(tenantID string) string {
	return dataScopePreActivationObjectPrefix + strings.TrimSpace(tenantID)
}

// DataScopePreActivationWindowRequest is both the shared-approval payload and
// the approved window statement. It never grants or widens dataset access.
type DataScopePreActivationWindowRequest struct {
	TenantID string    `json:"tenant_id,omitempty"`
	Owner    string    `json:"owner"`
	Deadline time.Time `json:"deadline"`
	Reason   string    `json:"reason"`
}

type DataScopePreActivationWindowDeclareRequest struct {
	TenantID   string
	Owner      string
	Deadline   time.Time
	Reason     string
	ActorID    string
	ApprovalID string
}

func normalizeDataScopePreActivationWindow(owner string, deadline, now time.Time) (string, time.Time, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return "", time.Time{}, httperr.BadRequest(40000, "pre-activation owner is required")
	}
	if utf8.RuneCountInString(owner) > maxDataScopePreActivationOwnerLen {
		return "", time.Time{}, httperr.BadRequest(40000, "pre-activation owner is too long")
	}
	if deadline.IsZero() {
		return "", time.Time{}, httperr.BadRequest(40000, "pre-activation deadline is required")
	}
	deadline = deadline.UTC()
	if !deadline.After(now.UTC()) {
		return "", time.Time{}, httperr.BadRequest(40000, "pre-activation deadline must be in the future")
	}
	if deadline.After(now.UTC().Add(maxDataScopePreActivationWindow)) {
		return "", time.Time{}, httperr.BadRequest(40000, "pre-activation deadline must be within 90 days")
	}
	return owner, deadline, nil
}

func validateDataScopePreActivationReason(reason string) error {
	if utf8.RuneCountInString(reason) > maxDataScopePreActivationReasonLen {
		return httperr.BadRequest(40000, "pre-activation reason is too long")
	}
	return nil
}

func (s *Service) resolveDataScopePreActivationApprovalTarget(ctx context.Context, tenantID string, req ApprovalSubmitRequest, target *approvalTarget, attrs map[string]any) (*approvalTarget, map[string]any, map[string]any, error) {
	if req.Action != model.ApprovalActionException {
		return nil, nil, nil, httperr.BadRequest(40000, "unsupported data-scope pre-activation action")
	}
	var window DataScopePreActivationWindowRequest
	if err := decodeApprovalPayload(req.Payload, &window); err != nil {
		return nil, nil, nil, httperr.BadRequest(40000, "invalid data-scope pre-activation approval payload")
	}
	if window.TenantID != "" && window.TenantID != tenantID {
		return nil, nil, nil, httperr.BadRequest(40000, "pre-activation approval must bind to the target tenant")
	}
	if req.ObjectID != DataScopePreActivationWindowObjectID(tenantID) {
		return nil, nil, nil, httperr.BadRequest(40000, "pre-activation approval object id must equal pre_activation|tenant")
	}
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, nil, nil, err
	}
	if state != nil {
		return nil, nil, nil, httperr.New(409, httperr.CodeDataScopeGrantConflict, "tenant is already DataScope-activated")
	}
	now := s.DataScope().now()
	owner, deadline, err := normalizeDataScopePreActivationWindow(window.Owner, window.Deadline, now)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := validateDataScopePreActivationReason(window.Reason); err != nil {
		return nil, nil, nil, err
	}
	target.Snapshot = map[string]any{
		"tenant_id": tenantID, "owner": owner, "deadline": deadline.Format(time.RFC3339),
		"reason": window.Reason, "pre_activation": true,
	}
	attrs["scope_type"] = "pre_activation"
	attrs["tenant_id"] = tenantID
	return target, attrs, target.Snapshot, nil
}

func validateDataScopePreActivationApproval(ctx context.Context, svc *Service, approval *model.Approval) error {
	if approval.Action != model.ApprovalActionException {
		return httperr.BadRequest(40000, "unsupported data-scope pre-activation action")
	}
	req, err := approvalPayloadAs[DataScopePreActivationWindowRequest](approval)
	if err != nil {
		return err
	}
	if req.TenantID != "" && req.TenantID != approval.TenantID {
		return httperr.BadRequest(40000, "pre-activation approval must bind to the target tenant")
	}
	if approval.ObjectID != DataScopePreActivationWindowObjectID(approval.TenantID) {
		return httperr.BadRequest(40000, "pre-activation approval object id must equal pre_activation|tenant")
	}
	state, err := svc.Store.GetDataScopeState(ctx, approval.TenantID)
	if err != nil {
		return err
	}
	if state != nil {
		return httperr.New(409, httperr.CodeDataScopeGrantConflict, "tenant is already DataScope-activated")
	}
	if _, _, err := normalizeDataScopePreActivationWindow(req.Owner, req.Deadline, svc.DataScope().now()); err != nil {
		return err
	}
	return validateDataScopePreActivationReason(req.Reason)
}

func executeDataScopePreActivationApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	req, err := approvalPayloadAs[DataScopePreActivationWindowRequest](approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	window, err := svc.DataScope().DeclarePreActivationWindow(ctx, DataScopePreActivationWindowDeclareRequest{
		TenantID: req.TenantID, Owner: req.Owner, Deadline: req.Deadline, Reason: req.Reason,
		ActorID: approval.RequesterID, ApprovalID: approval.ID,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"tenant_id": window.TenantID, "owner": window.Owner,
		"deadline":    window.Deadline.UTC().Format(time.RFC3339),
		"approval_id": window.ApprovalID, "persisted": true,
	}, nil
}

// DeclarePreActivationWindow persists the approved DS-27 window for an
// unactivated tenant. The tenant remains pre_activation: this call never
// creates state or widens business access.
func (s *DataScopeService) DeclarePreActivationWindow(ctx context.Context, req DataScopePreActivationWindowDeclareRequest) (*model.DataScopePreActivationWindow, error) {
	now := s.now()
	if req.TenantID == "" || req.ActorID == "" || req.ApprovalID == "" {
		return nil, httperr.New(403, httperr.CodeDataScopeApprovalRequired, "an approved shared approval is required")
	}
	owner, deadline, err := normalizeDataScopePreActivationWindow(req.Owner, req.Deadline, now)
	if err != nil {
		return nil, err
	}
	if err := validateDataScopePreActivationReason(req.Reason); err != nil {
		return nil, err
	}
	var result *model.DataScopePreActivationWindow
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		approval, approverID, err := s.verifyApproval(ctx, tx, req.TenantID, req.ApprovalID,
			model.ApprovalObjectDataScopePreActivation, model.ApprovalActionException,
			DataScopePreActivationWindowObjectID(req.TenantID))
		if err != nil {
			return err
		}
		if approverID == "" || approverID == req.ActorID {
			return httperr.New(403, httperr.CodeDataScopeApprovalRequired, "approval requires a recorded approver distinct from the requester")
		}
		state, err := tx.GetDataScopeState(ctx, req.TenantID)
		if err != nil {
			return err
		}
		if state != nil {
			return httperr.New(409, httperr.CodeDataScopeGrantConflict, "tenant is already DataScope-activated")
		}
		existing, err := tx.GetDataScopePreActivationWindow(ctx, req.TenantID)
		if err != nil {
			return err
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = approval.Reason
		}
		window := &model.DataScopePreActivationWindow{
			TenantID: req.TenantID, Owner: owner, Deadline: deadline,
			ApprovalID: req.ApprovalID, Reason: reason,
			CreatedBy: req.ActorID, CreatedAt: now,
			UpdatedBy: req.ActorID, UpdatedAt: now,
		}
		if existing != nil {
			window.CreatedBy = existing.CreatedBy
			window.CreatedAt = existing.CreatedAt
		}
		if err := tx.UpsertDataScopePreActivationWindow(ctx, window); err != nil {
			return err
		}
		result = window
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

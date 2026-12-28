package service

import (
	"context"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func dataScopeApprovalApprover(ctx context.Context, svc *Service, approval *model.Approval) (string, error) {
	steps, err := svc.Store.ListApprovalSteps(ctx, approval.TenantID, approval.ID)
	if err != nil {
		return "", err
	}
	approverID := ""
	for _, step := range steps {
		if step.ActedBy != nil && *step.ActedBy != "" {
			approverID = *step.ActedBy
		}
	}
	if approverID == "" {
		return "", httperr.New(403, httperr.CodeDataScopeApprovalRequired, "approval has no recorded approver")
	}
	return approverID, nil
}

func approvalPayloadAs[T any](approval *model.Approval) (T, error) {
	var out T
	payload, err := approvalPayload(approval)
	if err != nil {
		return out, err
	}
	if err := decodeApprovalPayload(payload, &out); err != nil {
		return out, httperr.BadRequest(40000, "invalid data-scope approval payload")
	}
	return out, nil
}

func validateDataScopeGrantApproval(_ context.Context, _ *Service, approval *model.Approval) error {
	if strings.HasPrefix(approval.ObjectID, "activate|") {
		if approval.ObjectID != "activate|"+approval.TenantID {
			return httperr.BadRequest(40000, "activation approval must bind to activate|tenant")
		}
		return nil
	}
	if approval.Action == model.ApprovalActionRevoke {
		revoke, err := approvalPayloadAs[DataScopeRevokeRequest](approval)
		if err != nil {
			return err
		}
		if revoke.GrantID == "" || revoke.GrantID != approval.ObjectID {
			return httperr.BadRequest(40000, "revoke approval object id must equal grant_id")
		}
		return nil
	}
	req, err := approvalPayloadAs[DataScopeGrantRequest](approval)
	if err != nil {
		return err
	}
	expected, err := DataScopeGrantApprovalObjectID(approval.TenantID, req.SubjectType, req.SubjectID, req.ResourceType, req.SelectorType, req.SelectorID, req.Effect)
	if err != nil {
		return err
	}
	if expected != approval.ObjectID {
		return httperr.BadRequest(40000, "grant approval object id must equal the grant key")
	}
	return nil
}

func executeDataScopeGrantApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	if strings.HasPrefix(approval.ObjectID, "activate|") {
		approverID, err := dataScopeApprovalApprover(ctx, svc, approval)
		if err != nil {
			return nil, err
		}
		state, err := svc.DataScope().InitializeTenantPolicy(ctx, DataScopeInitRequest{
			TenantID: approval.TenantID, ActorID: approval.RequesterID, ApproverID: approverID, ApprovalID: approval.ID,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"tenant_id": state.TenantID, "policy_version": state.PolicyVersion, "activated": true}, nil
	}
	req, err := approvalPayloadAs[DataScopeGrantRequest](approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	req.ActorID = approval.RequesterID
	req.ApprovalID = approval.ID
	grant, err := svc.DataScope().GrantDataScope(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"grant_id": grant.ID, "policy_version": grant.PolicyVersion}, nil
}

func validateDataScopeRevokeApproval(ctx context.Context, svc *Service, approval *model.Approval) error {
	return validateDataScopeGrantApproval(ctx, svc, approval)
}

func executeDataScopeRevokeApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	req, err := approvalPayloadAs[DataScopeRevokeRequest](approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	req.ActorID = approval.RequesterID
	req.ApprovalID = approval.ID
	req.GrantID = approval.ObjectID
	if err := svc.DataScope().RevokeDataScopeGrant(ctx, req); err != nil {
		return nil, err
	}
	return map[string]any{"grant_id": approval.ObjectID, "revoked": true}, nil
}

func validateDataScopeCapabilityApproval(_ context.Context, _ *Service, approval *model.Approval) error {
	req, err := approvalPayloadAs[DataScopeCapabilityRequest](approval)
	if err != nil {
		return err
	}
	if req.DatasetID == "" || approval.ObjectID != DataScopeCapabilityApprovalObjectID(req.DatasetID) {
		return httperr.BadRequest(40000, "capability approval object id must equal dataset_id")
	}
	return nil
}

func executeDataScopeCapabilityApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	req, err := approvalPayloadAs[DataScopeCapabilityRequest](approval)
	if err != nil {
		return nil, err
	}
	approverID, err := dataScopeApprovalApprover(ctx, svc, approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	req.DeclaredBy = approval.RequesterID
	req.ApprovedBy = approverID
	req.ApprovalID = approval.ID
	decl, err := svc.DataScope().DeclareDataScopeCapability(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"dataset_id": decl.DatasetID, "capability": decl.Capability, "policy_version": decl.PolicyVersion}, nil
}

func validateDataScopePassthroughApproval(_ context.Context, _ *Service, approval *model.Approval) error {
	req, err := approvalPayloadAs[DataScopePassthroughExceptionRequest](approval)
	if err != nil {
		return err
	}
	if req.DatasetID == "" || approval.ObjectID != DataScopePassthroughExceptionObjectID(req.DatasetID, req.AssistantID) {
		return httperr.BadRequest(40000, "passthrough exception approval object id must equal dataset|assistant")
	}
	return nil
}

func executeDataScopePassthroughApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	req, err := approvalPayloadAs[DataScopePassthroughExceptionRequest](approval)
	if err != nil {
		return nil, err
	}
	approverID, err := dataScopeApprovalApprover(ctx, svc, approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	req.RequestedBy = approval.RequesterID
	req.ApprovedBy = approverID
	req.ApprovalID = approval.ID
	ex, err := svc.DataScope().CreatePassthroughException(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"exception_id": ex.ID, "policy_version": ex.PolicyVersion}, nil
}

func validateDataScopeEmergencyApproval(_ context.Context, _ *Service, approval *model.Approval) error {
	req, err := approvalPayloadAs[DataScopeEmergencyExceptionRequest](approval)
	if err != nil {
		return err
	}
	if req.ScopeType == "" || req.ScopeID == "" || approval.ObjectID != DataScopeEmergencyExceptionObjectID(req.ScopeType, req.ScopeID) {
		return httperr.BadRequest(40000, "emergency exception approval object id must equal scope_type|scope_id")
	}
	return nil
}

func executeDataScopeEmergencyApproval(ctx context.Context, svc *Service, approval *model.Approval) (map[string]any, error) {
	req, err := approvalPayloadAs[DataScopeEmergencyExceptionRequest](approval)
	if err != nil {
		return nil, err
	}
	approverID, err := dataScopeApprovalApprover(ctx, svc, approval)
	if err != nil {
		return nil, err
	}
	req.TenantID = approval.TenantID
	req.RequestedBy = approval.RequesterID
	req.ApprovedBy = approverID
	req.ApprovalID = approval.ID
	ex, err := svc.DataScope().CreateEmergencyException(ctx, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"exception_id": ex.ID, "policy_version": ex.PolicyVersion}, nil
}

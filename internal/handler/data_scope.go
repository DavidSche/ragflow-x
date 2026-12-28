package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func (h *Handler) dataScopeSubmitApproval(c *gin.Context, objectType, action, objectID, title, reason string, payloadRequest any) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "manage", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	payload, err := payloadFromRequest(payloadRequest)
	if err != nil {
		response.Err(c, err)
		return
	}
	submission := service.ApprovalSubmitRequest{
		TenantID:   c.GetString(middleware.ContextTenantID),
		ObjectType: objectType,
		Action:     action,
		ObjectID:   objectID,
		Title:      title,
		Reason:     reason,
		Payload:    payload,
	}
	if c.GetHeader("Idempotency-Key") != "" {
		submission.IdempotencyKey = c.GetHeader("Idempotency-Key")
	}
	approval, err := h.Service.SubmitApproval(c.Request.Context(), actorID, submission)
	if err != nil {
		response.Err(c, err)
		return
	}
	if approval == nil {
		response.Fail(c, 400, 40000, "no approval policy is configured for data-scope")
		return
	}
	approvalAccepted(c, approval)
}

func (h *Handler) RequestDataScopeActivation(c *gin.Context) {
	var req DataScopeActivationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope activation payload")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant,
		"activate|"+tenantID, "Activate tenant DataScope policy", req.Reason, req)
}

func (h *Handler) RequestDataScopeGrant(c *gin.Context) {
	var req service.DataScopeGrantRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope grant payload")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	objectID, err := service.DataScopeGrantApprovalObjectID(tenantID, req.SubjectType, req.SubjectID, req.ResourceType, req.SelectorType, req.SelectorID, req.Effect)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant,
		objectID, "Grant DataScope access", req.Reason, req)
}

func (h *Handler) RequestDataScopeRevoke(c *gin.Context) {
	var req service.DataScopeRevokeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope revoke payload")
		return
	}
	req.GrantID = c.Param("id")
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke,
		req.GrantID, "Revoke DataScope grant", req.Reason, req)
}

func (h *Handler) RequestDataScopeCapability(c *gin.Context) {
	var req service.DataScopeCapabilityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope capability payload")
		return
	}
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopeCapability, model.ApprovalActionGrant,
		service.DataScopeCapabilityApprovalObjectID(req.DatasetID), "Declare DataScope capability", req.Evidence, req)
}

func (h *Handler) RequestDataScopePassthroughException(c *gin.Context) {
	var req service.DataScopePassthroughExceptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope passthrough exception payload")
		return
	}
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException,
		service.DataScopePassthroughExceptionObjectID(req.DatasetID, req.AssistantID), "Create DataScope passthrough exception", req.Reason, req)
}

func (h *Handler) RequestDataScopeEmergencyException(c *gin.Context) {
	var req service.DataScopeEmergencyExceptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope emergency exception payload")
		return
	}
	h.dataScopeSubmitApproval(c, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException,
		service.DataScopeEmergencyExceptionObjectID(req.ScopeType, req.ScopeID), "Create DataScope emergency exception", req.Reason, req)
}

func (h *Handler) NotifyDataScopePolicyInputChanged(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "manage", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	var req DataScopePolicyInputChangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope policy input payload")
		return
	}
	version, err := h.Service.DataScope().NotifyPolicyInputChanged(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), actorID, req.Reason, "data_scope.policy_input")
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, DataScopePolicyVersionResponse{PolicyVersion: version})
}

func (h *Handler) PurgeExpiredDataScopeFacts(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "manage", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	purged, err := h.Service.DataScope().PurgeExpiredDataScopeFacts(c.Request.Context(), c.GetString(middleware.ContextTenantID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, DataScopePurgeResponse{Purged: purged})
}

// DataScopeModeRequest switches between enforcing and restricted mode. The
// emergency_exception mode is never set directly; it is derived from an
// approved data-scope-emergency-exception approval.
type DataScopeModeRequest struct {
	Mode                  string `json:"mode"`
	Reason                string `json:"reason"`
	PrecheckEvidence      string `json:"precheck_evidence,omitempty"`
	ExpectedPolicyVersion *int64 `json:"expected_policy_version,omitempty"`
}

type DataScopeModeResponse struct {
	Mode             string `json:"mode"`
	PolicyVersion    int64  `json:"policy_version"`
	RestrictedReason bool   `json:"restricted_reason_present"`
}

func (h *Handler) ChangeDataScopeMode(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "manage", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	var req DataScopeModeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid data-scope mode payload")
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	change := service.DataScopeModeChangeRequest{
		TenantID: tenantID, ActorID: actorID, Mode: req.Mode, Reason: req.Reason,
		PrecheckEvidence: req.PrecheckEvidence, ExpectedPolicyVersion: req.ExpectedPolicyVersion,
	}
	var err error
	switch req.Mode {
	case model.DataScopeModeRestricted:
		_, err = h.Service.DataScope().EnterRestrictedMode(c.Request.Context(), change)
	case model.DataScopeModeEnforcing:
		_, err = h.Service.DataScope().ExitRestrictedMode(c.Request.Context(), change)
	default:
		response.Fail(c, 400, 40000, "unsupported data-scope mode; use enforcing or restricted")
		return
	}
	if err != nil {
		response.Err(c, err)
		return
	}
	diag, err := h.Service.DataScope().GetDiagnostics(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, DataScopeModeResponse{
		Mode: diag.PersistedMode, PolicyVersion: diag.PolicyVersion, RestrictedReason: diag.RestrictedReasonPresent,
	})
}

// GetDataScopeDiagnostics exposes metadata-only incident diagnostics (mode,
// version, counts). It never returns business content, reasons or evidence.
func (h *Handler) GetDataScopeDiagnostics(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "read", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	diag, err := h.Service.DataScope().GetDiagnostics(c.Request.Context(), c.GetString(middleware.ContextTenantID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, diag)
}

// ListDataScopeUnresolvedAssistants exposes the metadata-only governance view
// of assistants whose dataset references or stored relation cannot be resolved
// (DS-23). It carries identifiers and fixed reason codes, never business text.
func (h *Handler) ListDataScopeUnresolvedAssistants(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "read", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	list, err := h.Service.ListDataScopeUnresolvedAssistants(c.Request.Context(), c.GetString(middleware.ContextTenantID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, list)
}

func (h *Handler) ExplainDataScopeDecision(c *gin.Context) {
	actorID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(c.Request.Context(), actorID, "read", "data-scope"); err != nil {
		response.Err(c, err)
		return
	}
	decision, err := h.Service.DataScope().ExplainDataScopeDecision(c.Request.Context(),
		c.GetString(middleware.ContextTenantID), c.Param("requestId"), true)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, decision)
}

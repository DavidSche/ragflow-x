package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

type lifecycleCaseWriteRequest struct {
	AssetType          string `json:"asset_type"`
	AssetID            string `json:"asset_id"`
	ChangeType         string `json:"change_type"`
	SourceEventID      string `json:"source_event_id"`
	SourceRevisionID   string `json:"source_revision_id"`
	TargetVersionID    string `json:"target_version_id"`
	TargetVersionLabel string `json:"target_version_label"`
	IdempotencyKey     string `json:"idempotency_key"`
	ExpectedRowVersion int64  `json:"expected_row_version"`
	Reason             string `json:"reason"`
	Decision           string `json:"decision"`
	RunID              string `json:"validation_run_id"`
	EvalSetID          string `json:"eval_set_id"`
	ApprovalID         string `json:"approval_id"`
}

func lifecycleCaseInput(body lifecycleCaseWriteRequest) service.KnowledgeLifecycleCaseInput {
	return service.KnowledgeLifecycleCaseInput{
		AssetType: body.AssetType, AssetID: body.AssetID, ChangeType: body.ChangeType,
		SourceEventID: body.SourceEventID, SourceRevisionID: body.SourceRevisionID,
		TargetVersionID: body.TargetVersionID, TargetVersionLabel: body.TargetVersionLabel,
		IdempotencyKey: body.IdempotencyKey, ExpectedRowVersion: body.ExpectedRowVersion,
		ValidationRunID: body.RunID, ApprovalID: body.ApprovalID,
	}
}

// GET /api/v1/knowledge-ops/change-cases
func listKnowledgeChangeCases(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	filter := service.ChangeCaseFilter{
		AssetType: c.Query("asset_type"), AssetID: c.Query("asset_id"),
		State: c.Query("state"), StateGroup: c.Query("state_group"), Page: page, PageSize: pageSize,
	}
	tenantID, _, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	rows, total, err := h.Service.ListKnowledgeChangeCases(c.Request.Context(), tenantID, filter)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, gin.H{"items": rows, "total": total, "page": page, "page_size": pageSize})
}

// POST /api/v1/knowledge-ops/change-cases
func createKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Err(c, httperr.BadRequest(40060, "invalid request body"))
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.OpenKnowledgeChangeCase(c.Request.Context(), tenantID, userID, lifecycleCaseInput(body))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// GET /api/v1/knowledge-ops/change-cases/:id
func getKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, _, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	detail, err := h.Service.GetKnowledgeChangeCaseDetail(c.Request.Context(), tenantID, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, detail)
}

// POST /api/v1/knowledge-ops/change-cases/:id/impact-analysis
func analyzeKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	item, err := h.Service.AnalyzeKnowledgeChangeCase(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// POST /api/v1/knowledge-ops/change-cases/:id/validation
func validateKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	if body.EvalSetID != "" {
		outcome, err := h.Service.RequestKnowledgeValidationForCase(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.Decision, body.RunID, body.EvalSetID)
		if err != nil {
			response.Err(c, err)
			return
		}
		if !outcome.Accepted {
			c.JSON(202, response.Body{Code: 0, Message: "validation waiting for eval set readiness", Data: outcome, TraceID: c.GetString("request_id")})
			return
		}
		response.OK(c, outcome)
		return
	}
	item, err := h.Service.RequestKnowledgeValidationGate(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.Decision, body.RunID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// POST /api/v1/knowledge-ops/change-cases/:id/risk-acceptance
func acceptKnowledgeChangeRisk(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Err(c, httperr.BadRequest(40060, "invalid request body"))
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	item, err := h.Service.AcceptKnowledgeChangeRisk(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.Reason)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// POST /api/v1/knowledge-ops/change-cases/:id/approval
func submitKnowledgeChangeApproval(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	item, err := h.Service.SubmitKnowledgeChangeApproval(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.ApprovalID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// POST /api/v1/knowledge-ops/change-cases/:id/publish
func publishKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "logical-document", "execute"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	item, err := h.Service.ExecuteKnowledgeChangePublish(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.Reason)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// POST /api/v1/knowledge-ops/change-cases/:id/cancel
func cancelKnowledgeChangeCase(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	item, err := h.Service.CancelKnowledgeChangeCase(c.Request.Context(), tenantID, userID, c.Param("id"), body.ExpectedRowVersion, body.Reason)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// GET /api/v1/knowledge-lifecycle/dependencies
func listKnowledgeLifecycleDependencies(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, _, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	rows, status, err := h.Service.ListLifecycleDependencies(c.Request.Context(), tenantID, c.Query("target_type"), c.Query("target_id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, gin.H{"items": rows, "relation_index_status": status})
}

// GET /api/v1/reports/citation-impact
func getReportCitationImpact(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "read"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, _, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.GetReportCitationImpact(c.Request.Context(), tenantID, c.Query("target_type"), c.Query("target_id"), c.Query("target_version"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// POST /api/v1/knowledge-lifecycle/retirements
func createKnowledgeRetirement(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Err(c, httperr.BadRequest(40060, "invalid request body"))
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.StartKnowledgeChangeRetirement(c.Request.Context(), tenantID, userID, lifecycleCaseInput(body))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// POST /api/v1/knowledge-lifecycle/retirements/:caseId/cleanup-retry
func retryKnowledgeRetirementCleanup(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	control, err := h.Service.RetryKnowledgeRetirementCleanup(c.Request.Context(), tenantID, userID, c.Param("caseId"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, control)
}

// POST /api/v1/knowledge-lifecycle/retirements/:caseId/confirm
func confirmKnowledgeRetirement(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "confirm:own"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	_ = c.ShouldBindJSON(&body)
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.ConfirmKnowledgeRetirement(c.Request.Context(), tenantID, userID, c.Param("caseId"), body.ExpectedRowVersion)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// POST /api/v1/knowledge-lifecycle/restorations
func createKnowledgeRestoration(c *gin.Context) {
	if err := authorizeResource(c, "knowledge-lifecycle", "manage"); err != nil {
		response.Err(c, err)
		return
	}
	var body lifecycleCaseWriteRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Err(c, httperr.BadRequest(40060, "invalid request body"))
		return
	}
	tenantID, userID, _ := governanceContext(c)
	h := c.MustGet("handler").(*Handler)
	out, err := h.Service.RestoreKnowledgeChangeCase(c.Request.Context(), tenantID, userID, lifecycleCaseInput(body))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

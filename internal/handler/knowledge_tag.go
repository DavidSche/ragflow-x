package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func knowledgeTagWriteTenant(c *gin.Context, h *Handler) (tenantID string, actorID string, ok bool) {
	scope, ok := h.resolveGovernanceWriteScope(c, "knowledge-tag")
	if !ok {
		return "", "", false
	}
	tenantID = scope.CurrentTenantID()
	if tenantID == "" {
		response.Fail(c, 400, 40000, "a single workspace is required")
		return "", "", false
	}
	return tenantID, c.GetString(middleware.ContextUserID), true
}

// ListKnowledgeTags lists the tenant tag catalogue with DataScope-filtered
// usage counts.
func (h *Handler) ListKnowledgeTags(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "knowledge-tag")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	if tenantID == "" {
		response.Fail(c, 400, 40000, "tenant_id is required when listing across workspaces")
		return
	}
	items, err := h.Service.ListKnowledgeTags(ctx, tenantID, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, items)
}

// CreateKnowledgeTag creates a tenant-level tag.
func (h *Handler) CreateKnowledgeTag(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	var req service.KnowledgeTagInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid tag payload")
		return
	}
	tenantID, actorID, ok := knowledgeTagWriteTenant(c, h)
	if !ok {
		return
	}
	item, err := h.Service.CreateKnowledgeTag(ctx, tenantID, req)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, knowledgeTagAudit(c, tenantID, actorID, "knowledge_tag.create", "knowledge-tag", item.ID))
	response.OK(c, item)
}

// UpdateKnowledgeTag updates a tenant-level tag.
func (h *Handler) UpdateKnowledgeTag(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	var req service.KnowledgeTagInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid tag payload")
		return
	}
	tenantID, actorID, ok := knowledgeTagWriteTenant(c, h)
	if !ok {
		return
	}
	item, err := h.Service.UpdateKnowledgeTag(ctx, tenantID, c.Param("id"), req)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, knowledgeTagAudit(c, tenantID, actorID, "knowledge_tag.update", "knowledge-tag", item.ID))
	response.OK(c, item)
}

// DeleteKnowledgeTag deletes a tenant-level tag and its associations.
func (h *Handler) DeleteKnowledgeTag(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := knowledgeTagWriteTenant(c, h)
	if !ok {
		return
	}
	tagID := c.Param("id")
	if err := h.Service.DeleteKnowledgeTag(ctx, tenantID, tagID); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, knowledgeTagAudit(c, tenantID, actorID, "knowledge_tag.delete", "knowledge-tag", tagID))
	response.OK(c, KnowledgeTagDeletedResponse{Deleted: true, ID: tagID})
}

// ListKnowledgeTagDatasets lists datasets carrying a tag within DataScope.
func (h *Handler) ListKnowledgeTagDatasets(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	if err := h.Service.Authorize(ctx, userID, "read", "dataset"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "knowledge-tag")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	if tenantID == "" {
		response.Fail(c, 400, 40000, "tenant_id is required when listing across workspaces")
		return
	}
	items, err := h.Service.ListKnowledgeTagDatasets(ctx, tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, items)
}

func datasetTagScope(c *gin.Context, h *Handler, resource string) (tenantID, actorID string, ok bool) {
	scope, ok := h.resolveGovernanceScope(c, resource)
	if !ok {
		return "", "", false
	}
	tenantID = scope.CurrentTenantID()
	if tenantID == "" {
		response.Fail(c, 400, 40000, "a single workspace is required")
		return "", "", false
	}
	if scope.Kind == service.TenantScopeCurrent {
		return tenantID, c.GetString(middleware.ContextUserID), true
	}
	return tenantID, "", true
}

// GetDatasetTags lists tags attached to a dataset.
func (h *Handler) GetDatasetTags(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := datasetTagScope(c, h, "dataset")
	if !ok {
		return
	}
	tags, err := h.Service.GetDatasetTags(ctx, tenantID, c.Param("id"), actorID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, tags)
}

// SetDatasetTags replaces the tag set of a dataset.
func (h *Handler) SetDatasetTags(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	var req KnowledgeTagAssignmentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid tag payload")
		return
	}
	tenantID, actorID, ok := datasetTagScope(c, h, "dataset")
	if !ok {
		return
	}
	tags, err := h.Service.SetDatasetTags(ctx, tenantID, c.Param("id"), actorID, req.TagIDs)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, knowledgeTagAudit(c, tenantID, actorID, "dataset.tags.update", "dataset", c.Param("id")))
	response.OK(c, tags)
}

// GetDocumentTags lists tags attached to a document.
func (h *Handler) GetDocumentTags(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, actorID, ok := datasetTagScope(c, h, "dataset")
	if !ok {
		return
	}
	tags, err := h.Service.GetDocumentTags(ctx, tenantID, c.Param("id"), c.Param("docId"), actorID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, tags)
}

// SetDocumentTags replaces the tag set of a document.
func (h *Handler) SetDocumentTags(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "knowledge-tag"); err != nil {
		response.Err(c, err)
		return
	}
	var req KnowledgeTagAssignmentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid tag payload")
		return
	}
	tenantID, actorID, ok := datasetTagScope(c, h, "dataset")
	if !ok {
		return
	}
	tags, err := h.Service.SetDocumentTags(ctx, tenantID, c.Param("id"), c.Param("docId"), actorID, req.TagIDs)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, knowledgeTagAudit(c, tenantID, actorID, "document.tags.update", "document", c.Param("docId")))
	response.OK(c, tags)
}

func knowledgeTagAudit(c *gin.Context, tenantID, userID, action, resource, resourceID string) *model.AuditLog {
	return &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: action, Resource: resource,
		ResourceID: resourceID, IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	}
}

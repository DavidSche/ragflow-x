package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
)

func conversationOpsFilterFromQuery(c *gin.Context) model.ConversationOpsFilter {
	return model.ConversationOpsFilter{
		DateFrom:  c.Query("date_from"),
		DateTo:    c.Query("date_to"),
		AppType:   c.Query("app_type"),
		AppID:     c.Query("app_id"),
		UserID:    c.Query("user_id"),
		Status:    c.Query("status"),
		DatasetID: c.Query("dataset_id"),
		Session:   c.Query("session"),
	}
}

// ConversationOpsSummary returns metadata-only conversation KPIs, trend and
// cited-dataset attribution.
func (h *Handler) ConversationOpsSummary(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "conversation-ops"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, scopeAll := knowledgeOpsScope(h, c)
	out, err := h.Service.ConversationOpsSummary(ctx, tenantID, scopeAll, conversationOpsFilterFromQuery(c), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// ConversationOpsSessions lists metadata-only sessions.
func (h *Handler) ConversationOpsSessions(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "conversation-ops"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, scopeAll := knowledgeOpsScope(h, c)
	page, pageSize := pageParams(c)
	rows, total, page, pageSize, err := h.Service.ConversationOpsSessions(
		ctx, tenantID, scopeAll, conversationOpsFilterFromQuery(c), page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, rows, total, page, pageSize)
}

// ConversationOpsExport streams metadata-only sessions as CSV and records an audit.
func (h *Handler) ConversationOpsExport(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "conversation-ops-export"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, scopeAll := knowledgeOpsScope(h, c)
	rows, data, err := h.Service.ExportConversationOpsSessions(
		ctx, tenantID, scopeAll, conversationOpsFilterFromQuery(c), userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "conversation_ops.export",
		Resource: "conversation-ops-export", ResourceID: "csv",
		DetailJSON: `{"rows":` + itoa(rows) + `,"metadata_only":true}`,
		IP:         c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", "attachment; filename=\"conversation-ops-sessions-"+time.Now().UTC().Format("20060102-150405")+".csv\"")
	c.Data(200, "text/csv; charset=utf-8", data)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits [20]byte
	pos := len(digits)
	for value > 0 {
		pos--
		digits[pos] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		pos--
		digits[pos] = '-'
	}
	return string(digits[pos:])
}

// ConversationOpsSessionDetail returns metadata-only turns of one session.
func (h *Handler) ConversationOpsSessionDetail(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "conversation-ops"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID, scopeAll := knowledgeOpsScope(h, c)
	out, err := h.Service.ConversationOpsSessionDetail(
		ctx, tenantID, scopeAll, c.Param("sessionId"), conversationOpsFilterFromQuery(c), userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

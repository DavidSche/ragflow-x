package handler

import (
	"io"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/ragflow-x/ragflow-x/internal/service"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
)

// UploadChatFile accepts a multipart chat attachment and uploads it to the
// engine as a temporary blob, returning its metadata for attaching to messages.
func (h *Handler) UploadChatFile(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "chat"); err != nil {
		response.Err(c, err)
		return
	}
	chatID := strings.TrimSpace(c.Query("chat_id"))
	sessionID := strings.TrimSpace(c.Query("session_id"))
	if err := h.Service.AuthorizeChatAttachmentUpload(ctx, tenantID, userID, chatID, sessionID); err != nil {
		response.Err(c, err)
		return
	}
	limitAttachmentUploadBody(c)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		response.Err(c, attachmentUploadReadError(err))
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size <= 0 {
		response.Fail(c, 400, httperr.CodeAttachmentFileEmpty, "file is empty")
		return
	}
	if header.Size > maxAttachmentUploadBytes {
		response.Fail(c, 400, httperr.CodeAttachmentTooLarge, "too_large: file too large (max 20MB)")
		return
	}
	data, err := io.ReadAll(file)
	if err != nil {
		response.Err(c, err)
		return
	}
	uploaded, err := h.Service.UploadChatFile(ctx, service.AttachmentUploadInput{
		TenantID: tenantID, ActorID: userID, ChatID: chatID, SessionID: sessionID,
		Filename: header.Filename, Content: data, RequestID: c.GetString("request_id"),
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "chat.upload", Resource: "chat",
		ResourceID: uploaded.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, uploaded)
}

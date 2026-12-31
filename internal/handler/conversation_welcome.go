package handler

import (
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
)

// ConversationWelcome returns the explicit mode catalog and the server-authored
// welcome copy for the conversation center.
func (h *Handler) ConversationWelcome(c *gin.Context) {
	ctx := c.Request.Context()
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "read", "assistant"); err != nil {
		response.Err(c, err)
		return
	}
	lang := strings.TrimSpace(c.Query("lang"))
	if lang == "" {
		header := strings.TrimSpace(c.GetHeader("Accept-Language"))
		if header != "" {
			if idx := strings.Index(header, ","); idx >= 0 {
				header = header[:idx]
			}
			lang = strings.TrimSpace(header)
		}
	}
	out, err := h.Service.ConversationWelcome(
		ctx, c.GetString(middleware.ContextTenantID), userID,
		c.Query("kind"), c.Query("target_id"), lang,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

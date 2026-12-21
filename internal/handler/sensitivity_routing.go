package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// Grading-driven routing policies (doc/develop/419 row 11, G8 in doc/412).
//
// Four routes: list, save (upsert by sensitivity), delete, and the egress
// classification of a model provider. The last one is here rather than on the
// model-provider handler because it is the only provider field that exists for
// this chain — folding it in keeps the whole feature in one reviewable surface.

// ListSensitivityRoutingPolicies returns the tenant's grading → routing rules.
func (h *Handler) ListSensitivityRoutingPolicies(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "sensitivity-routing"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	out, err := h.Service.ListSensitivityRoutingPolicies(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, out)
}

// SaveSensitivityRoutingPolicy writes one rule for one sensitivity level.
func (h *Handler) SaveSensitivityRoutingPolicy(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "sensitivity-routing"); err != nil {
		response.Err(c, err)
		return
	}
	var input service.SensitivityRoutingPolicyInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Err(c, httperr.BadRequest(httperr.CodeSensitivityRoutingPolicyInvalid,
			"sensitivity routing policy payload is invalid: "+err.Error()))
		return
	}
	row, err := h.Service.SaveSensitivityRoutingPolicy(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

// DeleteSensitivityRoutingPolicy removes one rule by its sensitivity level.
func (h *Handler) DeleteSensitivityRoutingPolicy(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "sensitivity-routing"); err != nil {
		response.Err(c, err)
		return
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.DeleteSensitivityRoutingPolicy(c.Request.Context(), tenantID, c.Param("sensitivity")); err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, map[string]bool{"deleted": true})
}

// SetModelProviderEgressClass declares whether a model provider stays inside
// the deployment boundary. It is a separate endpoint from the provider CRUD
// because the field is the grading chain's input, not a provider setting an
// operator changes while adding an API key.
func (h *Handler) SetModelProviderEgressClass(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "model-provider"); err != nil {
		response.Err(c, err)
		return
	}
	var body struct {
		EgressClass string `json:"egress_class"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.Err(c, httperr.BadRequest(40000, "egress_class payload is invalid"))
		return
	}
	provider, err := h.Service.SetModelProviderEgressClass(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.Param("id"), body.EgressClass,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, provider)
}

// --- user-level notification centre (doc/develop/419 row 6, G13 in doc/412) ---

// ListNotifications returns the caller's own inbox.
func (h *Handler) ListNotifications(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	page, pageSize := pageParams(c)
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	out, total, err := h.Service.ListNotifications(c.Request.Context(), tenantID, userID, repository.NotificationFilter{
		Category: c.Query("category"),
		Unread:   c.Query("unread") == "true" || c.Query("unread") == "1",
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, out, total, page, pageSize)
}

// UnreadNotificationCount returns the sidebar badge count.
func (h *Handler) UnreadNotificationCount(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	count, err := h.Service.CountUnreadNotifications(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, map[string]int64{"count": count})
}

// MarkNotificationRead marks one of the caller's notifications read.
func (h *Handler) MarkNotificationRead(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	found, err := h.Service.MarkNotificationRead(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), c.Param("id"),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	if !found {
		response.Err(c, httperr.NotFound("notification not found"))
		return
	}
	response.OK(c, map[string]bool{"read": true})
}

// MarkAllNotificationsRead marks every unread notification of the caller read.
func (h *Handler) MarkAllNotificationsRead(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	count, err := h.Service.MarkAllNotificationsRead(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, map[string]int64{"updated": count})
}

// GetNotificationSubscriptions returns the caller's eight switches with defaults applied.
func (h *Handler) GetNotificationSubscriptions(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "read", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	view, err := h.Service.NotificationSubscriptions(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

// SaveNotificationSubscriptions replaces the caller's eight switches.
func (h *Handler) SaveNotificationSubscriptions(c *gin.Context) {
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "manage", "notification"); err != nil {
		response.Err(c, err)
		return
	}
	var input service.NotificationSubscriptionInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Err(c, httperr.BadRequest(40000, "notification subscription payload is invalid: "+err.Error()))
		return
	}
	view, err := h.Service.SaveNotificationSubscriptions(
		c.Request.Context(), c.GetString(middleware.ContextTenantID), c.GetString(middleware.ContextUserID), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

// UnsubscribeNotifications consumes a one-click unsubscribe token from a digest
// email. It is the only notification route outside the authenticated group: the
// link has to work from a mail client that has never logged in.
func (h *Handler) UnsubscribeNotifications(c *gin.Context) {
	handled, err := h.Service.UnsubscribeNotifications(c.Request.Context(), c.Param("token"))
	if err != nil {
		c.String(500, "unsubscribe failed")
		return
	}
	if !handled {
		c.String(404, "unsubscribe link is not valid")
		return
	}
	c.String(200, "已退订该类邮件摘要。You will no longer receive this digest.")
}

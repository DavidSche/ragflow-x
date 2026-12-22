package handler

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// resolveGovernedReadOrCurrent keeps the zero-query read on the current tenant
// without a scope-resolution round trip. Requests that actually ask for
// cross-workspace scope still go through resolveGovernanceScope and its audit.
func (h *Handler) resolveGovernedReadOrCurrent(c *gin.Context, resource string) (service.TenantScope, bool) {
	if strings.TrimSpace(c.Query("scope")) == "" && strings.TrimSpace(c.Query("tenant_id")) == "" {
		tenantID := c.GetString(middleware.ContextTenantID)
		return service.TenantScope{
			Kind:             service.TenantScopeCurrent,
			ActorTenantID:    tenantID,
			TargetTenantID:   tenantID,
			AllowedTenantIDs: []string{tenantID},
		}, true
	}
	return h.resolveGovernanceScope(c, resource)
}

// resolveGovernedWriteOrCurrent keeps a current-tenant write on its existing path
// without a scope-resolution round trip. Requests that select another workspace
// for a write still go through resolveGovernanceWriteScope and its audit.
func (h *Handler) resolveGovernedWriteOrCurrent(c *gin.Context, resource string) (service.TenantScope, bool) {
	if strings.TrimSpace(c.Query("scope")) == "" && strings.TrimSpace(c.Query("tenant_id")) == "" {
		tenantID := c.GetString(middleware.ContextTenantID)
		return service.TenantScope{
			Kind:             service.TenantScopeCurrent,
			ActorTenantID:    tenantID,
			TargetTenantID:   tenantID,
			AllowedTenantIDs: []string{tenantID},
		}, true
	}
	return h.resolveGovernanceWriteScope(c, resource)
}

// resolveGovernanceScope turns raw query parameters into a server-authorized
// scope for governed resource reads.
func (h *Handler) resolveGovernanceScope(c *gin.Context, resource string) (service.TenantScope, bool) {
	if cached, ok := c.Get(middleware.ContextTenantScope); ok {
		if scope, valid := cached.(service.TenantScope); valid {
			return scope, true
		}
	}
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	// Pass the governance resource so a delegated platform capability (for
	// example tenant.audit.read) can authorize a cross-workspace read without
	// the broader governance.read permission (doc/248 / R-26).
	scope, err := h.Service.ResolveTenantScopeFor(c.Request.Context(), userID, tenantID, c.Query("scope"), c.Query("tenant_id"), resource)
	if err != nil {
		response.Err(c, err)
		return service.TenantScope{}, false
	}
	if scope.ScopeAll() || scope.Kind == service.TenantScopeSpecific {
		entry := &model.AuditLog{
			TenantID:   tenantID,
			UserID:     userID,
			Action:     resource + ".governance.read",
			Resource:   resource,
			ResourceID: c.Query("tenant_id"),
			DetailJSON: fmt.Sprintf("%q", scope.Kind),
			IP:         c.ClientIP(),
			TraceID:    c.GetString("request_id"),
		}
		entry.Scope = string(scope.Kind)
		entry.TargetTenantID = scope.TargetTenantID
		entry.AuthorizationPermission = "governance.read:tenant"
		if scope.PermittedBy != "" {
			// Name the permission that actually justified the access; the
			// fallback keeps older call paths unchanged (doc/248).
			entry.AuthorizationPermission = scope.PermittedBy
		}
		entry.AuthorizationPolicyVersion = "explicit-rbac-v1"
		if err := h.RequireAudit(c.Request.Context(), entry); err != nil {
			response.Err(c, err)
			return service.TenantScope{}, false
		}
	}
	return scope, true
}

func (h *Handler) requireSensitiveGovernanceRead(c *gin.Context, scope service.TenantScope) bool {
	if scope.Kind == service.TenantScopeCurrent {
		return true
	}
	if err := h.Service.Authorize(c.Request.Context(), c.GetString(middleware.ContextUserID), "governance.read_sensitive", "tenant"); err != nil {
		response.Err(c, err)
		return false
	}
	return true
}

// resolveGovernanceWriteScope turns raw write parameters into an exact target
// tenant. Cross-tenant platform operations must select a workspace; scope=all
// is deliberately never writable.
func (h *Handler) resolveGovernanceWriteScope(c *gin.Context, resource string) (service.TenantScope, bool) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	scope, err := h.Service.ResolveTenantScope(c.Request.Context(), userID, tenantID, c.Query("scope"), c.Query("tenant_id"))
	if err != nil {
		response.Err(c, err)
		return service.TenantScope{}, false
	}
	if scope.ScopeAll() {
		response.Fail(c, 400, 40000, "cross-tenant writes require one selected workspace")
		return service.TenantScope{}, false
	}
	targetTenantID := scope.CurrentTenantID()
	entry := &model.AuditLog{
		TenantID:   tenantID,
		UserID:     userID,
		Action:     resource + ".governance.write",
		Resource:   resource,
		ResourceID: targetTenantID,
		DetailJSON: fmt.Sprintf("%q", scope.Kind),
		IP:         c.ClientIP(),
		TraceID:    c.GetString("request_id"),
	}
	entry.Scope = string(scope.Kind)
	entry.TargetTenantID = targetTenantID
	entry.AuthorizationPermission = "governance.manage:tenant"
	entry.AuthorizationPolicyVersion = "explicit-rbac-v1"
	if err := h.RequireAudit(c.Request.Context(), entry); err != nil {
		response.Err(c, err)
		return service.TenantScope{}, false
	}
	return scope, true
}

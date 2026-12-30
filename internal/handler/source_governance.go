package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// Source identity and ACL admin surface (doc/306 §11.7/§11.8, P1a).
//
// Both are dataset/connector-scoped on purpose: the access table resolves the
// dataset once, so an operator cannot reach another workspace's projection by
// guessing an identity id. Every write names a `reason` — these two tables decide
// what a query may answer, and "who changed what a query returns" is the question
// an incident asks first.

func listSourceIdentities(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	filter := repository.SourceIdentityFilter{
		Status:            c.Query("status"),
		LogicalDocumentID: c.Query("logical_document_id"),
		Query:             c.Query("q"),
	}
	items, total, err := handlerFrom(c).Service.ListSourceIdentities(
		c.Request.Context(), tenantID, c.Param("id"), filter, page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

// lookupSourceIdentity answers "what does this source key point at right now?".
// A key that is pending, conflicted or disabled answers `identity: null` with 200:
// "this source needs a human" is a result, and a 404 would read as "no such key",
// which is a different fact and would send the operator looking in the wrong place.
func lookupSourceIdentity(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	row, err := handlerFrom(c).Service.ResolveSourceIdentity(
		c.Request.Context(), tenantID, c.Param("id"), c.Query("source_key"), userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, SourceIdentityLookup{Identity: row})
}

func registerSourceIdentity(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.SourceIdentityInput](c)
	if !ok {
		return
	}
	row, created, err := handlerFrom(c).Service.RegisterSourceIdentity(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	// `created=false` is the idempotent answer a retrying scanner needs; the payload
	// carries `created` so a caller can tell "I made this" from "it was already mine".
	response.OK(c, SourceIdentityRegistration{Created: created, Identity: row})
}

func confirmSourceIdentity(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.SourceIdentityConfirmInput](c)
	if !ok {
		return
	}
	row, err := handlerFrom(c).Service.ConfirmSourceIdentity(
		c.Request.Context(), tenantID, userID, c.Param("identityId"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func disableSourceIdentity(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.SourceIdentityDisableInput](c)
	if !ok {
		return
	}
	row, err := handlerFrom(c).Service.DisableSourceIdentity(
		c.Request.Context(), tenantID, userID, c.Param("identityId"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func getConnectorACLPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	row, err := handlerFrom(c).Service.GetConnectorACLPolicy(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func putConnectorACLPolicy(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.ACLPolicyInput](c)
	if !ok {
		return
	}
	row, err := handlerFrom(c).Service.PutConnectorACLPolicy(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func listSourceACLProjections(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	items, err := handlerFrom(c).Service.ListSourceACLProjections(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, SourceACLProjectionList{Items: items})
}

func putSourceACLProjection(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.ACLProjectionInput](c)
	if !ok {
		return
	}
	row, err := handlerFrom(c).Service.PutSourceACLProjection(
		c.Request.Context(), tenantID, userID, c.Param("id"), c.Param("documentId"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

func refreshSourceACLProjection(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bindOptional[service.ACLProjectionRefreshInput](c)
	if !ok {
		return
	}
	row, err := handlerFrom(c).Service.RefreshSourceACLProjection(
		c.Request.Context(), tenantID, userID, c.Param("id"), c.Param("documentId"), input.ACLStatus,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, row)
}

// SourceIdentityRegistration is the create answer: the row plus whether this call
// created it. A bare row would make "already registered" indistinguishable from
// "registered just now", and a scanner that cannot tell would log a false success.
// SourceIdentityLookup is the resolve answer. `identity` is null for an un-settled
// key, so the caller can distinguish "nothing has claimed this source" from "a human
// has to decide" by asking the list endpoint for the same key.
type SourceIdentityLookup struct {
	Identity *model.SourceIdentityMap `json:"identity"`
}

type SourceIdentityRegistration struct {
	Created  bool                     `json:"created"`
	Identity *model.SourceIdentityMap `json:"identity"`
}

func RegisterSourceIdentityRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/source-identities", listSourceIdentities)
	group.GET("/datasets/:id/source-identities/lookup", lookupSourceIdentity)
	group.POST("/datasets/:id/source-identities", registerSourceIdentity)
	group.POST("/datasets/:id/source-identities/:identityId/confirm", confirmSourceIdentity)
	group.POST("/datasets/:id/source-identities/:identityId/disable", disableSourceIdentity)
	group.GET("/connectors/:id/acl-policy", getConnectorACLPolicy)
	group.PUT("/connectors/:id/acl-policy", putConnectorACLPolicy)
	group.GET("/datasets/:id/acl-projections", listSourceACLProjections)
	group.PUT("/datasets/:id/acl-projections/:documentId", putSourceACLProjection)
	group.POST("/datasets/:id/acl-projections/:documentId/refresh", refreshSourceACLProjection)
}

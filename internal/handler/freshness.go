package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// doc/306 P0a's dataset-level and tenant-level projections, plus the policy that
// judges them (§11.5, G4). The three projections are pure reads: the freshness
// surface must stay readable while the publish pipeline is stuck, which is exactly
// when someone needs it. The policy endpoints are the only writes here, and they
// write a promise, never a state — no request can move a source's dimension.

func getDatasetFreshness(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.GetDatasetFreshness(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func listDatasetFreshnessSources(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	filter := service.FreshnessSourceFilter{
		SyncHealth:  c.Query("sync_health"),
		Publication: c.Query("publication"),
		Validity:    c.Query("validity"),
		Page:        page,
		PageSize:    pageSize,
	}
	items, total, err := handlerFrom(c).Service.ListDatasetFreshnessSources(
		c.Request.Context(), tenantID, c.Param("id"), filter, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

func getKnowledgeFreshnessOverview(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.GetKnowledgeFreshnessOverview(c.Request.Context(), tenantID, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// datasetFreshnessPolicyInput binds the four nullable thresholds. `null` means
// "inherit" on a dataset override and "not compared" on the workspace default, so
// the handler must pass pointers through untouched: defaulting a missing field to
// 0 here would turn "blank" into "zero minutes" (model.ValidateFreshnessThresholds
// refuses that, but the refusal has to be reached with the caller's real input).
func datasetFreshnessPolicyInput(c *gin.Context) (service.FreshnessPolicyInput, bool) {
	var input service.FreshnessPolicyInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Err(c, httperr.BadRequest(httperr.CodeFreshnessPolicyInvalid,
			"freshness policy payload is invalid: "+err.Error()))
		return input, false
	}
	return input, true
}

func getKnowledgeFreshnessPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	settings, err := handlerFrom(c).Service.GetFreshnessPolicySettings(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, settings)
}

func saveKnowledgeFreshnessPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	input, ok := datasetFreshnessPolicyInput(c)
	if !ok {
		return
	}
	settings, err := handlerFrom(c).Service.SaveTenantFreshnessPolicy(
		c.Request.Context(), tenantID, input, c.GetString(middleware.ContextUserID),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, settings)
}

func clearKnowledgeFreshnessPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	settings, err := handlerFrom(c).Service.ClearTenantFreshnessPolicy(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, settings)
}

func getDatasetFreshnessPolicy(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	view, err := handlerFrom(c).Service.GetDatasetFreshnessPolicy(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

func saveDatasetFreshnessPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	input, ok := datasetFreshnessPolicyInput(c)
	if !ok {
		return
	}
	view, err := handlerFrom(c).Service.SaveDatasetFreshnessPolicy(
		c.Request.Context(), tenantID, c.Param("id"), input, c.GetString(middleware.ContextUserID),
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

func clearDatasetFreshnessPolicy(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	view, err := handlerFrom(c).Service.ClearDatasetFreshnessPolicy(c.Request.Context(), tenantID, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, view)
}

func RegisterFreshnessRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/freshness", getDatasetFreshness)
	group.GET("/datasets/:id/freshness/sources", listDatasetFreshnessSources)
	group.GET("/knowledge-freshness/overview", getKnowledgeFreshnessOverview)
	// The promise itself. The workspace default is a tenant-admin surface; a dataset
	// override is `dataset:manage`, because it speaks for that one dataset only.
	group.GET("/knowledge-freshness/policy", getKnowledgeFreshnessPolicy)
	group.PUT("/knowledge-freshness/policy", saveKnowledgeFreshnessPolicy)
	group.DELETE("/knowledge-freshness/policy", clearKnowledgeFreshnessPolicy)
	group.GET("/datasets/:id/freshness/policy", getDatasetFreshnessPolicy)
	group.PUT("/datasets/:id/freshness/policy", saveDatasetFreshnessPolicy)
	group.DELETE("/datasets/:id/freshness/policy", clearDatasetFreshnessPolicy)
}

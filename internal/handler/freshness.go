package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// doc/306 P0a's dataset-level and tenant-level read-only projections. All three
// are GETs and all three are pure reads: the freshness surface must stay readable
// while the publish pipeline is stuck, which is exactly when someone needs it.

func getDatasetFreshness(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	item, err := handlerFrom(c).Service.GetDatasetFreshness(c.Request.Context(), tenantID, c.Param("id"))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func listDatasetFreshnessSources(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	page, pageSize := pageParams(c)
	filter := service.FreshnessSourceFilter{
		SyncHealth:  c.Query("sync_health"),
		Publication: c.Query("publication"),
		Validity:    c.Query("validity"),
		Page:        page,
		PageSize:    pageSize,
	}
	items, total, err := handlerFrom(c).Service.ListDatasetFreshnessSources(
		c.Request.Context(), tenantID, c.Param("id"), filter,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

func getKnowledgeFreshnessOverview(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	item, err := handlerFrom(c).Service.GetKnowledgeFreshnessOverview(c.Request.Context(), tenantID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func RegisterFreshnessRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/freshness", getDatasetFreshness)
	group.GET("/datasets/:id/freshness/sources", listDatasetFreshnessSources)
	group.GET("/knowledge-freshness/overview", getKnowledgeFreshnessOverview)
}

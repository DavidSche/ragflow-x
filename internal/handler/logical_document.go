package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func listLogicalDocuments(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	page, pageSize := pageParams(c)
	filter := repository.DocumentVersionFilter{DatasetID: c.Query("dataset_id")}
	items, total, err := handlerFrom(c).Service.ListLogicalDocuments(c.Request.Context(), tenantID, c.GetString(middleware.ContextUserID), filter, page, pageSize)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

func createLogicalDocument(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.LogicalDocumentInput](c)
	if !ok {
		return
	}
	item, err := handlerFrom(c).Service.CreateLogicalDocument(c.Request.Context(), tenantID, userID, input)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func getLogicalDocument(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.GetLogicalDocument(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func updateLogicalDocument(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.LogicalDocumentPatchInput](c)
	if !ok {
		return
	}
	item, err := handlerFrom(c).Service.UpdateLogicalDocument(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func deleteLogicalDocument(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	id := c.Param("id")
	if err := handlerFrom(c).Service.DeleteLogicalDocument(c.Request.Context(), tenantID, userID, id); err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, DeleteLogicalDocumentResponse{ID: id})
}

func listLogicalDocumentVersions(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	items, total, err := handlerFrom(c).Service.ListDocumentVersions(
		c.Request.Context(), tenantID, c.Param("id"), page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

func supersedeLogicalDocumentVersion(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.SupersedeDocumentVersionInput](c)
	if !ok {
		return
	}
	outcome, err := handlerFrom(c).Service.SupersedeDocumentVersion(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	// The gate's refusal is not an error: the request was understood and recorded.
	// 202 + the intent's own Location is what tells the caller "accepted, not done"
	// and where the decision lives (doc/360 §4). 200 still means "the revision is
	// online now", so a client can branch on the status code alone.
	if outcome.Intent != nil {
		response.AcceptedAt(c,
			"/api/v1/logical-documents/"+c.Param("id")+"/publish-intents/"+outcome.Intent.ID,
			*outcome.Intent,
		)
		return
	}
	response.OK(c, outcome.Published)
}

func restoreLogicalDocumentVersion(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.SupersedeDocumentVersionInput](c)
	if !ok {
		return
	}
	item, err := handlerFrom(c).Service.RestoreDocumentVersion(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// rollbackLogicalDocumentVersion is the timeline's door onto the publish path (M1 /
// N-02). It answers like `supersede`: 200 when the old revision is online again, 202 +
// the intent's own Location when the gate refused and the request is now waiting for a
// decision. The two refusals that are neither are 409/41201 (the citation reading is
// unconfirmed or stale) and 409/41202 (the revision's source was removed by a scan, so
// its door is the removed-sources panel).
func rollbackLogicalDocumentVersion(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.RollbackDocumentVersionInput](c)
	if !ok {
		return
	}
	outcome, err := handlerFrom(c).Service.RollbackDocumentVersion(
		c.Request.Context(), tenantID, userID, c.Param("id"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	if outcome.Intent != nil {
		response.AcceptedAt(c,
			"/api/v1/logical-documents/"+c.Param("id")+"/publish-intents/"+outcome.Intent.ID,
			*outcome.Intent,
		)
		return
	}
	response.OK(c, outcome.Published)
}

func listLogicalDocumentPublishAttempts(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	items, total, err := handlerFrom(c).Service.ListVersionPublishAttempts(
		c.Request.Context(), tenantID, c.Param("id"), page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

// getLogicalDocumentStatus serves doc/306 P0a's read-only projection. It is a
// GET on purpose: the projection writes nothing, so a caller that cannot publish
// can still see why nothing was published. The access rule reuses `read` on the
// logical document, which already resolves to the dataset scope.
func getLogicalDocumentStatus(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.GetDocumentStatus(c.Request.Context(), tenantID, c.Param("id"), userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// getLogicalDocumentCitationImpact serves doc/306 §8.7's citation question (doc/374):
// which saved answers cite this document, and how many of them cite a revision that is no
// longer the one online. Read-only, and `read` on the logical document is enough — the
// person deciding whether to publish is not necessarily the person who may write.
func getLogicalDocumentCitationImpact(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.InspectLogicalDocumentCitationImpact(
		c.Request.Context(), tenantID, c.Param("id"), userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// getLogicalDocumentVersionDiff answers "what changed between these two revisions"
// (M1 / N-01). It is the read side of `document_diff.go`: the stored summary compares a
// revision with the one it would replace, which cannot answer an audit question about an
// arbitrary pair, so this path recomputes and does not persist.
//
// An engine that cannot be read is a `200` with `status=unavailable` and a reason, not a
// 5xx: the caller's question has an answer, and an empty box would read as "nothing
// changed".
func getLogicalDocumentVersionDiff(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	item, err := handlerFrom(c).Service.InspectDocumentVersionDiff(
		c.Request.Context(), tenantID, c.Param("id"), c.Param("fromId"), c.Param("toId"), userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func RegisterLogicalDocumentRoutes(group *gin.RouterGroup) {
	group.GET("/logical-documents", listLogicalDocuments)
	group.POST("/logical-documents", createLogicalDocument)
	group.GET("/logical-documents/:id", getLogicalDocument)
	group.PUT("/logical-documents/:id", updateLogicalDocument)
	group.PATCH("/logical-documents/:id", updateLogicalDocument)
	group.DELETE("/logical-documents/:id", deleteLogicalDocument)
	group.GET("/logical-documents/:id/versions", listLogicalDocumentVersions)
	group.GET("/logical-documents/:id/versions/:fromId/diff/:toId", getLogicalDocumentVersionDiff)
	group.POST("/logical-documents/:id/supersede", supersedeLogicalDocumentVersion)
	group.POST("/logical-documents/:id/restore", restoreLogicalDocumentVersion)
	group.POST("/logical-documents/:id/rollback", rollbackLogicalDocumentVersion)
	group.GET("/logical-documents/:id/publish-attempts", listLogicalDocumentPublishAttempts)
	group.GET("/logical-documents/:id/status", getLogicalDocumentStatus)
	group.GET("/logical-documents/:id/citation-impact", getLogicalDocumentCitationImpact)
}

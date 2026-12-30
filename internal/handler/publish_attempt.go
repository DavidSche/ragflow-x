package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// D2: the evidence and the exit of a publish (doc/366).
//
//	GET  /datasets/:id/publish-attempts                what is waiting, and what it proves
//	POST /logical-documents/:id/publish-attempts/:attemptId/resolution   release one row
//
// The two routes mirror the publish-queue pair on purpose: evidence is dataset-scoped
// ("who in this dataset is stuck"), the release is document-scoped (the row belongs to
// one document, and the partial unique index that keeps it open is per document).
//
// There is no third route. A retry would be a second name for the reconciler's claim,
// and an "adopt" endpoint would let a caller move a revision the publish path did not
// commit. The release declares what the engine shows; everything else follows from the
// same proof the worker uses.

func listDatasetPublishAttempts(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	filter, ok := publishAttemptFilter(c)
	if !ok {
		return
	}
	list, err := handlerFrom(c).Service.ListDatasetPublishAttempts(
		c.Request.Context(), tenantID, c.Param("id"), filter, page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, list)
}

// publishAttemptFilter reads the two optional filters. `resolvable` is a tri-state
// parameter: absent means "every open row", and an unknown word is a 400 rather than
// an empty page — the same rule as the publish queue, for the same reason.
func publishAttemptFilter(c *gin.Context) (service.PublishAttemptFilter, bool) {
	filter := service.PublishAttemptFilter{}
	switch resolvable := c.Query("resolvable"); resolvable {
	case "":
	case "true":
		value := true
		filter.Resolvable = &value
	case "false":
		value := false
		filter.Resolvable = &value
	default:
		response.Fail(c, 400, 40090, "resolvable must be true or false")
		return filter, false
	}
	filter.State = c.Query("state")
	return filter, true
}

func resolveVersionPublishAttempt(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedWriteOrCurrent(c, "logical-document")
	if !ok {
		return
	}
	userID := c.GetString(middleware.ContextUserID)
	input, ok := bind[service.PublishAttemptResolutionInput](c)
	if !ok {
		return
	}
	resolution, err := handlerFrom(c).Service.ResolveVersionPublishAttempt(
		c.Request.Context(), scope.CurrentTenantID(), userID, c.Param("id"), c.Param("attemptId"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, resolution)
}

// RegisterPublishAttemptRoutes wires the D2 surface. It is registered next to the
// publish-intent routes (both are the publication gate's operator surface) but kept in
// its own function so the evidence read and the release are discoverable on their own.
func RegisterPublishAttemptRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/publish-attempts", listDatasetPublishAttempts)
	group.POST("/logical-documents/:id/publish-attempts/:attemptId/resolution", resolveVersionPublishAttempt)
}

package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// P1b: the staging queue and the decision on a refused publish intent (doc/360).
//
// Two routes, and they are deliberately not symmetric:
//
//	GET  /datasets/:id/publish-queue                       what is waiting
//	POST /logical-documents/:id/publish-intents/:intentId/decision   settle one refusal
//
// The queue is dataset-scoped because "what can I publish next" is asked per
// dataset; the decision is document-scoped because the intent belongs to one
// document and its open-uniqueness is per document. Creating an intent is not a
// third route: `POST /logical-documents/:id/supersede` already is the request,
// and it now answers 202 with the recorded intent when the gate refuses. A
// separate "create intent" endpoint would be a second name for the same write.

func listDocumentPublishQueue(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	page, pageSize := pageParams(c)
	query, ok := publishQueueQuery(c)
	if !ok {
		return
	}
	queue, err := handlerFrom(c).Service.ListPublishQueue(
		c.Request.Context(), tenantID, c.Param("id"), query, page, pageSize, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, queue)
}

// publishQueueQuery validates the read's filters and its order. An unknown stage,
// reason or order is a 400 rather than "no rows" or "the default order": silently
// answering an empty page would tell the operator the queue is empty, and silently
// ignoring `order` would tell them the screen is sorted when it is not.
func publishQueueQuery(c *gin.Context) (service.PublishQueueQuery, bool) {
	query := service.PublishQueueQuery{}
	filter, ok := publishQueueFilter(c)
	if !ok {
		return query, false
	}
	query.Filter = filter
	if order := c.Query("order"); order != "" {
		if !model.IsPublishQueueOrder(order) {
			response.Fail(c, 400, 40090, "unknown publish queue order: "+order)
			return query, false
		}
		query.Order = order
	}
	return query, true
}

// publishQueueFilter validates the three read filters. An unknown stage or reason
// is a 400 rather than "no rows": silently answering an empty page would tell the
// operator the queue is empty when the panel's own filter is the bug.
func publishQueueFilter(c *gin.Context) (service.PublishQueueFilter, bool) {
	filter := service.PublishQueueFilter{}
	switch blocked := c.Query("blocked"); blocked {
	case "":
	case "true":
		value := true
		filter.Blocked = &value
	case "false":
		value := false
		filter.Blocked = &value
	default:
		response.Fail(c, 400, 40090, "blocked must be true or false")
		return filter, false
	}
	if stage := c.Query("stage"); stage != "" {
		if !model.IsDocumentStage(stage) {
			response.Fail(c, 400, 40090, "unknown stage filter: "+stage)
			return filter, false
		}
		filter.Stage = stage
	}
	// `wait_on` is the "only show me what I can unblock" filter (doc/386). An
	// unknown value is a 400 for the same reason the other filters are: an empty
	// page would tell the operator there is nothing waiting on a blocker that does
	// not exist.
	if waitOn := c.Query("wait_on"); waitOn != "" {
		if !model.IsDocumentGateWait(waitOn) {
			response.Fail(c, 400, 40090, "unknown wait_on filter: "+waitOn)
			return filter, false
		}
		filter.WaitOn = waitOn
	}
	if reason := c.Query("reason"); reason != "" {
		known := false
		for _, candidate := range model.PublishBlockedReasons() {
			if candidate == reason {
				known = true
				break
			}
		}
		if !known {
			response.Fail(c, 400, 40090, "unknown blocked reason filter: "+reason)
			return filter, false
		}
		filter.Reason = reason
	}
	return filter, true
}

func decidePublishIntent(c *gin.Context) {
	tenantID, userID := releaseGovernanceContext(c)
	input, ok := bind[service.PublishIntentDecisionInput](c)
	if !ok {
		return
	}
	decision, err := handlerFrom(c).Service.DecidePublishIntent(
		c.Request.Context(), tenantID, userID, c.Param("id"), c.Param("intentId"), input,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, decision)
}

// RegisterPublishIntentRoutes wires the P1b surface. Kept out of
// RegisterLogicalDocumentRoutes so the two route sets stay independently
// discoverable: one is the document's own read/write surface, the other is the
// publication gate's queue and decision.
func RegisterPublishIntentRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/publish-queue", listDocumentPublishQueue)
	group.POST("/logical-documents/:id/publish-intents/:intentId/decision", decidePublishIntent)
}

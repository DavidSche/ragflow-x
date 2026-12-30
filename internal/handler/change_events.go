package handler

// The change-event queue's operator surface (doc/306 P0b, doc/develop/342).
//
// Three endpoints: reading the queue, handing one dead letter back, and closing one for
// good (doc/411 T28). The third is a *decision*, not a delete: it writes the queue's own
// terminal state (`ignored` + `ignored_reason = dismissed`), because a row that a person
// ended is evidence, and removing it would delete the record of what the source said. That
// is also why it carries the same required `reason` field as the requeue — a discard with no
// sentence would make the audit trail shorter than the intent.

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
)

// listDatasetChangeEvents answers "what is this dataset still working on, and what got
// stuck". It is a read, so it stays available exactly when the publish pipeline is not:
// a queue surface that needs a healthy Worker to be useful is useless.
//
// The status filter is passed through as text and validated in the service, not here:
// the closed set of statuses lives next to the model (model.ChangeEventStatuses), and a
// handler that re-listed them would be the second copy that drifts.
func listDatasetChangeEvents(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	// `limit`, not page/page_size: this is a newest-first window over a churning table, and
	// a page number would promise a stable ordering the queue does not have. The response
	// says `truncated` instead, so "there is more" is visible without a total count that
	// would be stale the moment it was computed.
	// A non-numeric or out-of-range `limit` is read as "no opinion" and clamped by the
	// service, the way pageParams already treats page_size on every other listing: the
	// answer says `truncated` when it cut the page, so the clamp is visible in the response
	// rather than hidden in a refusal the console would have to pre-empt.
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "0"))
	listing, err := handlerFrom(c).Service.ListDatasetChangeEvents(
		c.Request.Context(), tenantID, c.Param("id"), c.Query("status"), limit, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, listing)
}

// changeEventReasonRequest is the whole request of both queue verdicts: the sentence a
// person types before they restart a change, or before they close it for good.
//
// `binding:"required"` and the service's own trim-and-refuse are deliberately both here:
// the binding produces the 400 the console shows on an empty field, and the service check
// keeps the rule true for any other caller (the queue is also reachable from tests and
// scripts). A rule enforced only in a handler is a rule about one transport.
type changeEventReasonRequest struct {
	Reason string `json:"reason" binding:"required"`
}

// requeueDatasetChangeEvent is the first of the two verdicts: `failed → pending`.
//
// It answers 200 with the row as it now stands (`can_requeue: false`, `attempts: 0`)
// instead of 204, because the useful information after a requeue is what the queue looks
// like now, and a client that has to re-read to learn that is a client that will show the
// pre-requeue row for a moment.
func requeueDatasetChangeEvent(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	var payload changeEventReasonRequest
	if err := c.ShouldBindJSON(&payload); err != nil {
		response.Fail(c, 400, 40000, "invalid request body: reason is required")
		return
	}
	item, err := handlerFrom(c).Service.RequeueDatasetChangeEvent(
		c.Request.Context(), tenantID, c.Param("id"), userID, c.Param("event_id"), payload.Reason,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

// dismissDatasetChangeEvent is the second verdict: `failed → ignored` (doc/411 T28).
//
// It answers 200 with the row as it now stands (`status: ignored`,
// `ignored_reason: dismissed`, both `can_*` false) for the same reason the requeue does: the
// useful information after a verdict is what the row says now, and a client that has to
// re-read to learn that shows the pre-verdict row in the meantime.
func dismissDatasetChangeEvent(c *gin.Context) {
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	var payload changeEventReasonRequest
	if err := c.ShouldBindJSON(&payload); err != nil {
		response.Fail(c, 400, 40000, "invalid request body: reason is required")
		return
	}
	item, err := handlerFrom(c).Service.DismissDatasetChangeEvent(
		c.Request.Context(), tenantID, c.Param("id"), userID, c.Param("event_id"), payload.Reason,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, item)
}

func RegisterChangeEventRoutes(group *gin.RouterGroup) {
	group.GET("/datasets/:id/change-events", listDatasetChangeEvents)
	group.POST("/datasets/:id/change-events/:event_id/requeue", requeueDatasetChangeEvent)
	group.POST("/datasets/:id/change-events/:event_id/dismiss", dismissDatasetChangeEvent)
	// The workspace read is a separate path, not a `dataset_id`-less variant of the one
	// above: it answers a different question ("where is somebody waiting", doc/develop/344)
	// with a different default filter, and a shared path would have to decide which of the
	// two defaults it means by "no dataset". It is read-only on purpose — the requeue stays
	// on the dataset route, where the dataset scope is resolved and the event's membership
	// in it is checked.
	group.GET("/change-events", listTenantChangeEvents)
	// The reconciler's first reader (doc/develop/345). It sits under the same prefix because
	// it is the same table read the same way, and it is a GET for the reason the whole
	// reconciler is report-only: every repair below is a decision P0b has no Intent for, so
	// the honest endpoint is the one that cannot be talked into writing.
	group.GET("/change-events/orphans", listTenantChangeEventOrphans)
}

// listTenantChangeEvents answers "which dataset should I open".
//
// No dataset resolver: the tenant is the scope and every row already carries it, so
// another workspace's queue is unreachable by construction rather than by a check. The
// status filter has its own default here (`failed`, not `open`) and the service documents
// why; the handler's job is only to echo what it was given and pass the limit through
// unvalidated, the way every other listing treats page_size — the answer says `truncated`
// when it cut the page, so the clamp is visible in the response.
func listTenantChangeEvents(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "0"))
	feed, err := handlerFrom(c).Service.GetTenantChangeEventFeed(
		c.Request.Context(), tenantID, c.Query("status"), limit, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, feed)
}

// listTenantChangeEventOrphans answers "what does the queue claim that the rest of the
// schema does not corroborate".
//
// The `kind` filter is validated in the service (the closed set lives next to the reconciler
// that produces it), and `limit` is passed through unvalidated like every other listing: the
// response says which class got cut, so the clamp is visible in the answer.
func listTenantChangeEventOrphans(c *gin.Context) {
	scope, ok := handlerFrom(c).resolveGovernedReadOrCurrent(c, "dataset")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	userID := c.GetString(middleware.ContextUserID)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "0"))
	listing, err := handlerFrom(c).Service.GetTenantChangeEventOrphans(
		c.Request.Context(), tenantID, c.Query("kind"), limit, userID,
	)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, listing)
}

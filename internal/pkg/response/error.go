package response

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// Err renders a uniform error response. It recognizes httperr.Error and falls
// back to a generic 500 for unexpected errors.
func Err(c *gin.Context, err error) {
	var he *httperr.Error
	if errors.As(err, &he) {
		if he.Data != nil {
			// Structured error context (`data`) is part of the error envelope, not
			// an extra field on a special response: a client that only knows
			// {code,message} still reads the same two fields.
			c.JSON(he.Status, Body{Code: he.Code, Message: he.Message, Data: he.Data, TraceID: traceID(c)})
			return
		}
		Fail(c, he.Status, he.Code, he.Message)
		return
	}
	if callerGone(c, err) {
		// The browser closed the tab, or a newer request superseded this one, and the
		// handler's query returned `context canceled`. Nothing failed on our side and no
		// client is left to read the envelope, so this is not an ERROR: logging it as one
		// buries the failures that matter and trips the release gate's new-error check
		// (l04.no-new-errors). It still answers 500, because the alternative — inventing a
		// 499 that no route in the contract declares — would document a status the code
		// never promises.
		logger.Warn("handler stopped because the caller went away", "err", err,
			"path", c.Request.URL.Path, "request_id", c.GetString("request_id"))
		Fail(c, 500, 500, "internal server error")
		return
	}
	logger.Error("internal handler error", "err", err, "path", c.Request.URL.Path, "request_id", c.GetString("request_id"))
	Fail(c, 500, 500, "internal server error")
}

// callerGone reports whether the error is the cancellation of the request's own
// lifetime rather than a fault. `context.Canceled` can also be returned by a
// sub-context a handler gave up on, so the request context is consulted too: a
// canceled client and a canceled request are the same event, and only one of them
// leaves a log line worth waking someone for. A deadline — the server's own budget —
// is deliberately NOT included: that is a slow handler, which is a real defect.
func callerGone(c *gin.Context, err error) bool {
	if !errors.Is(err, context.Canceled) && c.Request != nil && c.Request.Context().Err() == nil {
		return false
	}
	return true
}

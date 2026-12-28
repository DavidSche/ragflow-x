package handler

import (
	"context"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/service"
)

const (
	dataScopeRiskHeader          = "X-DataScope-Risk"
	dataScopeRiskExceptionHeader = "X-DataScope-Risk-Exception"
	dataScopeRiskDatasetHeader   = "X-DataScope-Risk-Dataset"
	dataScopeResidualRiskHeader  = "X-DataScope-Residual-Risk"
	dataScopeRiskExpiresAtHeader = "X-DataScope-Risk-Expires-At"
	dataScopeRiskHeaderValue     = "passthrough-exception; document-level-filtering=not-provided"
)

// withDataScopeRiskCapture attaches a request-scoped collector that mirrors an
// active G1-05 passthrough exception into response headers as soon as DataScope
// enforcement proves it. Enforcement runs before the first response byte, so
// the headers are visible on both buffered and streaming responses.
func withDataScopeRiskCapture(c *gin.Context, ctx context.Context) context.Context {
	ctx, _ = service.WithDataScopeRiskCapture(ctx, func(markers []service.DataScopeRiskMarker) {
		setDataScopeRiskHeaders(c, markers)
	})
	return ctx
}

func setDataScopeRiskHeaders(c *gin.Context, markers []service.DataScopeRiskMarker) {
	if c == nil || len(markers) == 0 {
		return
	}
	exceptions := make([]string, 0, len(markers))
	datasets := make([]string, 0, len(markers))
	notices := make([]string, 0, len(markers))
	expires := make([]string, 0, len(markers))
	for _, marker := range markers {
		exceptions = append(exceptions, marker.ExceptionID)
		datasets = append(datasets, marker.DatasetID)
		if notice := strings.TrimSpace(marker.ResidualRiskNotice); notice != "" {
			notices = append(notices, notice)
		}
		if !marker.ExpiresAt.IsZero() {
			expires = append(expires, marker.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"))
		}
	}
	c.Header(dataScopeRiskHeader, dataScopeRiskHeaderValue)
	c.Header(dataScopeRiskExceptionHeader, strings.Join(exceptions, ","))
	c.Header(dataScopeRiskDatasetHeader, strings.Join(datasets, ","))
	if len(notices) > 0 {
		notice := url.QueryEscape(strings.Join(notices, " | "))
		if len(notice) > 1024 {
			notice = notice[:1024]
		}
		c.Header(dataScopeResidualRiskHeader, notice)
	}
	if len(expires) > 0 {
		c.Header(dataScopeRiskExpiresAtHeader, strings.Join(expires, ","))
	}
}

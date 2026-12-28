package service

import (
	"context"
	"sync"
	"time"
)

// DataScopeRiskMarker describes one active G1-05 passthrough exception that
// covers the current request. It is attached to the HTTP response so callers
// and the interface can show that the passthrough path does not provide
// document-level filtering and that an approved residual risk applies.
type DataScopeRiskMarker struct {
	DatasetID          string    `json:"dataset_id"`
	ExceptionID        string    `json:"exception_id"`
	ResidualRiskNotice string    `json:"residual_risk_notice"`
	ExpiresAt          time.Time `json:"expires_at,omitempty"`
}

type dataScopeRiskCaptureKey struct{}

// DataScopeRiskCapture collects passthrough risk markers during one request.
// The update callback is invoked synchronously from enforcement, before the
// handler writes a response or the first stream byte.
type DataScopeRiskCapture struct {
	mu       sync.Mutex
	markers  []DataScopeRiskMarker
	seen     map[string]bool
	onUpdate func([]DataScopeRiskMarker)
}

// WithDataScopeRiskCapture installs a collector in the context. Handlers pass
// onUpdate to mirror the markers into response headers.
func WithDataScopeRiskCapture(ctx context.Context, onUpdate func([]DataScopeRiskMarker)) (context.Context, *DataScopeRiskCapture) {
	capture := &DataScopeRiskCapture{seen: map[string]bool{}, onUpdate: onUpdate}
	return context.WithValue(ctx, dataScopeRiskCaptureKey{}, capture), capture
}

func dataScopeRiskCaptureFrom(ctx context.Context) *DataScopeRiskCapture {
	if ctx == nil {
		return nil
	}
	capture, _ := ctx.Value(dataScopeRiskCaptureKey{}).(*DataScopeRiskCapture)
	return capture
}

func (c *DataScopeRiskCapture) add(marker DataScopeRiskMarker) {
	if c == nil {
		return
	}
	c.mu.Lock()
	key := marker.DatasetID + "\x00" + marker.ExceptionID
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	if !c.seen[key] {
		c.seen[key] = true
		c.markers = append(c.markers, marker)
	}
	snapshot := append([]DataScopeRiskMarker(nil), c.markers...)
	cb := c.onUpdate
	c.mu.Unlock()
	if cb != nil {
		cb(snapshot)
	}
}

// Markers returns a copy of the markers collected so far.
func (c *DataScopeRiskCapture) Markers() []DataScopeRiskMarker {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]DataScopeRiskMarker(nil), c.markers...)
}

func (s *Service) markDataScopeRisk(ctx context.Context, tenantID, datasetID, assistantID, exceptionID, knownLimitation string) {
	capture := dataScopeRiskCaptureFrom(ctx)
	if capture == nil || exceptionID == "" {
		return
	}
	marker := DataScopeRiskMarker{
		DatasetID: datasetID, ExceptionID: exceptionID, ResidualRiskNotice: knownLimitation,
	}
	if ex, err := s.Store.GetDataScopePassthroughException(ctx, tenantID, datasetID, assistantID); err == nil && ex != nil {
		marker.ExpiresAt = ex.ExpiresAt
		if marker.ResidualRiskNotice == "" {
			marker.ResidualRiskNotice = ex.ResidualRiskNotice
		}
	}
	capture.add(marker)
}

package service

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

const (
	dataScopeFactCleanupKeyPrefix       = "data-scope-fact-cleanup-"
	dataScopeFactCleanupIntervalDefault = time.Hour
)

// DataScopeFactCleanupSummary is the observable outcome of one expired-grant
// cleanup pass. Purged rows are removed in the same transaction as their
// immutable `data_scope.expired_purged` audit event and tenant policy version
// bump (doc/450 §2.1). Tenants without an active DataScope state are skipped.
type DataScopeFactCleanupSummary struct {
	Enabled     bool   `json:"enabled"`
	Tenants     int64  `json:"tenants"`
	Active      int64  `json:"active"`
	Skipped     int64  `json:"skipped"`
	Purged      int64  `json:"purged"`
	Failed      int64  `json:"failed"`
	FirstFailed string `json:"first_failed,omitempty"`
}

// SetupDataScopeFactCleanup stores the DataScope policy and registers the
// recurring expired-grant cleanup worker. The caller should schedule the first
// run once the runner is ready.
func (s *Service) SetupDataScopeFactCleanup(cfg config.DataScope) {
	s.SetDataScopePolicy(cfg)
	if s.Runner != nil {
		s.Runner.Register(&dataScopeFactCleanupWorker{svc: s})
	}
}

func (s *Service) dataScopeFactCleanupInterval() time.Duration {
	cfg := s.dataScopePolicySnapshot()
	if cfg.FactCleanupIntervalSec > 0 {
		return time.Duration(cfg.FactCleanupIntervalSec) * time.Second
	}
	return dataScopeFactCleanupIntervalDefault
}

// ScheduleDataScopeFactCleanup arms the recurring cleanup job. It is
// platform-wide, single-flight via the durable job table, and self-reschedules
// so a crash resumes the cadence. Disabled cleanup is a no-op.
func (s *Service) ScheduleDataScopeFactCleanup(ctx context.Context, excludeID string) (bool, error) {
	cfg := s.dataScopePolicySnapshot()
	if !cfg.FactCleanupEnabled {
		return false, nil
	}
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindDataScopeFactCleanup, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	key := dataScopeFactCleanupKeyPrefix + time.Now().UTC().Format("20060102T150405Z")
	runAfter := time.Now().UTC().Add(s.dataScopeFactCleanupInterval())
	return s.Runner.Enqueue(ctx, model.JobKindDataScopeFactCleanup, key, SystemTenantID, "", runAfter, 0)
}

type dataScopeFactCleanupWorker struct {
	svc *Service
}

func (w *dataScopeFactCleanupWorker) Kind() string {
	return model.JobKindDataScopeFactCleanup
}

func (w *dataScopeFactCleanupWorker) Run(ctx context.Context, job *model.Job) error {
	summary, err := w.svc.RunDataScopeFactCleanup(ctx)
	if err != nil {
		logger.Warn("data-scope fact cleanup failed", "job_id", job.ID, "error", err)
		return err
	}
	if summary.Enabled {
		if _, err := w.svc.ScheduleDataScopeFactCleanup(ctx, job.ID); err != nil {
			logger.Warn("data-scope fact cleanup reschedule failed", "job_id", job.ID, "error", err)
			return err
		}
	}
	logger.Info("data-scope fact cleanup complete",
		"tenants", summary.Tenants, "active", summary.Active,
		"skipped", summary.Skipped, "purged", summary.Purged, "failed", summary.Failed)
	return nil
}

// RunDataScopeFactCleanup purges expired grants for every tenant with an
// active DataScope state. A per-tenant failure is recorded and does not stop
// other tenants; evaluation already rejects expired grants before cleanup, so
// failures cannot extend validity. Cleanup is bounded to expired facts and
// never deletes immutable audit events or decision explanations (doc/450).
func (s *Service) RunDataScopeFactCleanup(ctx context.Context) (*DataScopeFactCleanupSummary, error) {
	cfg := s.dataScopePolicySnapshot()
	summary := &DataScopeFactCleanupSummary{Enabled: cfg.FactCleanupEnabled}
	if !cfg.FactCleanupEnabled {
		return summary, nil
	}
	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return nil, err
	}
	summary.Tenants = int64(len(tenants))
	ds := s.DataScope()
	for _, tenant := range tenants {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		state, err := s.Store.GetDataScopeState(ctx, tenant.ID)
		if err != nil {
			return summary, err
		}
		if state == nil {
			summary.Skipped++
			continue
		}
		summary.Active++
		purged, perr := ds.PurgeExpiredDataScopeFacts(ctx, tenant.ID)
		if perr != nil {
			summary.Failed++
			if summary.FirstFailed == "" {
				summary.FirstFailed = tenant.ID + ": " + perr.Error()
			}
			logger.Warn("data-scope fact cleanup tenant failed", "tenant_id", tenant.ID, "error", perr)
			continue
		}
		summary.Purged += int64(purged)
	}
	if summary.Purged > 0 {
		obs.Get().IncRetentionPurged("data_scope_fact", summary.Purged)
	}
	return summary, nil
}

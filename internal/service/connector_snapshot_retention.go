package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// ScheduleConnectorSnapshotRetention arms the platform-wide daily purge of
// `rgx_source_snapshot` (doc/409 T26). It is a sibling of
// ScheduleConnectorRetention rather than a second step of it: `rgx_connector_run`
// keeps a human-readable run history, `rgx_source_snapshot` keeps the completeness
// proof the deletion gate reads, and the two have different keep rules and
// different failure meanings. One job purging both would let a failure in either
// silence the other.
func (s *Service) ScheduleConnectorSnapshotRetention(ctx context.Context, excludeID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindConnectorSnapshotRetention, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	now := time.Now().UTC()
	return s.Runner.Enqueue(ctx, model.JobKindConnectorSnapshotRetention,
		snapshotRetentionJobKey(now), SystemTenantID, "", now.Add(24*time.Hour), 0)
}

// snapshotRetentionJobKey names the day a run is *for*, not the day it was armed.
// `rgx_job.key` is globally unique and a finished job keeps its key, so a worker
// that re-armed "today" from inside its own run would be swallowed by the dedupe
// and the daily cycle would stop after one pass.
func snapshotRetentionJobKey(now time.Time) string {
	return "connector_snapshot_retention:" + now.UTC().Add(24*time.Hour).Format("20060102")
}

// connectorSnapshotRetentionWorker is the JobKindConnectorSnapshotRetention
// consumer: it bounds the evidence table and re-arms the daily cycle.
type connectorSnapshotRetentionWorker struct {
	svc *Service
}

// Kind implements Worker.
func (w *connectorSnapshotRetentionWorker) Kind() string {
	return model.JobKindConnectorSnapshotRetention
}

// Run implements Worker.
func (w *connectorSnapshotRetentionWorker) Run(ctx context.Context, job *model.Job) error {
	cfg, _ := w.svc.connectorSettings()
	days := cfg.SnapshotRetentionDays
	if days <= 0 {
		days = model.ConnectorSnapshotRetentionDefaultDays
	}
	keep := cfg.SnapshotRetentionKeep
	if keep <= 0 {
		keep = model.ConnectorSnapshotRetentionDefaultKeep
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)

	counts, err := w.svc.Store.PruneSourceSnapshots(ctx, cutoff, keep)
	if err != nil {
		return err
	}

	var total int64
	for tenantID, deleted := range counts {
		if deleted <= 0 {
			continue
		}
		total += deleted
		// Deleting out of the evidence table is exactly the kind of thing that must
		// be answerable later: which tenant, how old, how many rows survived as the
		// newest-per-table floor. The record is written per tenant because the audit
		// chain is per tenant (same shape as the A5 retention janitor).
		detail, merr := json.Marshal(map[string]any{
			"deleted": deleted,
			"keep":    keep,
			"days":    days,
			"cutoff":  cutoff.Format(time.RFC3339),
		})
		if merr != nil {
			continue
		}
		if aerr := w.svc.RecordAudit(ctx, &model.AuditLog{
			TenantID:   tenantID,
			Action:     "source_snapshot.prune",
			Resource:   "source_snapshot",
			ResourceID: "retention",
			DetailJSON: string(detail),
		}); aerr != nil {
			// The rows are already gone; failing the job would only retry a purge that
			// has nothing left to delete and still no audit row.
			slog.Warn("source snapshot retention audit write failed", "tenant_id", tenantID, "error", aerr)
		}
	}
	obs.Get().AddConnectorSnapshotsPruned(total)
	slog.Info("source snapshot retention purge",
		"deleted", total, "by_tenant", counts, "keep_per_table", keep,
		"cutoff", cutoff.Format(time.RFC3339))

	if _, rerr := w.svc.ScheduleConnectorSnapshotRetention(ctx, job.ID); rerr != nil {
		return rerr
	}
	return nil
}

package service

// The refresher behind doc/306 P0a's "指标：Sync/Publication/Validity 三组指标 + 看板" and
// P0b's queue readings (doc/develop/347).
//
// Two rules shape this file, and both come from defects earlier slices paid for:
//
//  1. **The freshness gauges reuse the overview's derivation.** They are the overview's
//     totals, not a second set of SQL aggregates that happen to agree today. A metric that
//     re-derives "what counts as failed sync" is a second opinion, and the day someone fixes
//     one of them the dashboard and the page will disagree while each is internally
//     consistent — the exact failure doc/345 §2 was written to prevent, one layer down.
//  2. **A failed read publishes nothing.** Every `Replace...` call deletes series that are
//     missing from the picture, so handing over a half-read picture would turn "the database
//     blipped" into "this tenant has no queue and no sources". On error the refresher leaves
//     the last published numbers alone and returns the error for the loop to log; a stale
//     reading is visibly stale (its age is what the liveness alert watches), while a deleted
//     one reads as healthy.

import (
	"context"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// OperationalMetricsReport is what one refresh did, for the log line. Counts only: the
// numbers themselves are on /metrics, and copying them into the log would create a second,
// unordered copy of the same reading.
type OperationalMetricsReport struct {
	Tenants         int
	QueueSeries     int
	FreshnessSeries int
	SnapshotSeries  int
	Truncated       bool
}

// RefreshOperationalMetrics recomputes the DB-derived gauges once and publishes them.
//
// It is safe to run on a ticker and safe to run twice: gauges are absolute values, so a
// second call with the same database state publishes the same picture (the only difference
// is the age in `oldest_waiting_seconds`, which is a function of `now`, not of history).
func (s *Service) RefreshOperationalMetrics(ctx context.Context, now time.Time) (OperationalMetricsReport, error) {
	report := OperationalMetricsReport{}
	now = now.UTC()

	tenants, err := s.Store.ListAllTenants(ctx)
	if err != nil {
		return report, fmt.Errorf("list tenants for metrics: %w", err)
	}
	report.Tenants = len(tenants)

	// The queue is one query for the whole instance: grouping by (tenant, status) is
	// bounded by tenants × 5, not by the number of events.
	snapshot, err := s.Store.ChangeEventQueueSnapshot(ctx, nil)
	if err != nil {
		return report, fmt.Errorf("change event queue snapshot: %w", err)
	}

	depth, waiting := buildQueueReadings(tenants, snapshot, now)
	obs.Get().ReplaceChangeEventQueue(depth, waiting)
	report.QueueSeries = len(depth)

	sources, coverage, truncated, err := s.freshnessReadings(ctx, tenants)
	if err != nil {
		// The queue readings above are already published and stay valid; the freshness
		// picture is not, so it keeps its previous values rather than being emptied.
		return report, err
	}
	obs.Get().ReplaceFreshness(sources, coverage, truncated)
	report.FreshnessSeries = len(sources)
	report.Truncated = truncated

	// Third section, third replacement: the two pictures above are already published and
	// stay valid when this read fails, so the snapshot family keeps its previous values
	// instead of being emptied by a half-read tick.
	snapshots, err := s.sourceSnapshotReadings(ctx, now)
	if err != nil {
		return report, err
	}
	obs.Get().ReplaceSourceSnapshotReadings(snapshots, model.SnapshotStatuses())
	report.SnapshotSeries = len(snapshots)
	return report, nil
}

// buildQueueReadings turns the raw snapshot into the two complete pictures the gauges need.
//
// Both are **complete**: every tenant gets all five status depths (zero included) and one
// age. A tenant whose queue drained must land on 0, because the alternative — the series
// simply disappearing — makes a dashboard's `sum(queue_depth{status="failed"})` unable to
// tell "the dead letter was requeued" from "the process restarted and has not looked yet".
// Zero is a reading; absence is a question.
func buildQueueReadings(tenants []model.Tenant, snapshot []repository.ChangeEventTenantCount, now time.Time) ([]obs.ChangeEventQueueReading, []obs.ChangeEventWaitingReading) {
	statuses := model.ChangeEventStatuses()
	counts := make(map[[2]string]int, len(snapshot))
	oldest := make(map[string]time.Time, len(snapshot))
	open := make(map[string]bool, len(statuses))
	for _, status := range model.ChangeEventOpenStatuses() {
		open[status] = true
	}
	for _, row := range snapshot {
		counts[[2]string{row.TenantID, row.Status}] = row.Count
		if row.OldestObservedAt == nil || !open[row.Status] {
			continue
		}
		// The oldest *open* event per tenant: `failed` counts, `published` does not. A
		// dead letter from last week is still waiting for a person, which is precisely
		// the event the age gauge exists for.
		if current, ok := oldest[row.TenantID]; !ok || row.OldestObservedAt.Before(current) {
			oldest[row.TenantID] = *row.OldestObservedAt
		}
	}

	depth := make([]obs.ChangeEventQueueReading, 0, len(tenants)*len(statuses))
	waiting := make([]obs.ChangeEventWaitingReading, 0, len(tenants))
	for _, tenant := range tenants {
		for _, status := range statuses {
			depth = append(depth, obs.ChangeEventQueueReading{
				TenantID: tenant.ID,
				Status:   status,
				Count:    int64(counts[[2]string{tenant.ID, status}]),
			})
		}
		seconds := 0.0
		if since, ok := oldest[tenant.ID]; ok {
			// Server-side arithmetic with a floor at zero: a clock that skews forward
			// would otherwise publish a negative age, and `-3` on a graph next to a
			// threshold reads as "very fresh" rather than as "wrong clock" (doc/344).
			if age := now.Sub(since); age > 0 {
				seconds = age.Seconds()
			}
		}
		waiting = append(waiting, obs.ChangeEventWaitingReading{TenantID: tenant.ID, Seconds: seconds})
	}
	return depth, waiting
}

// freshnessReadings walks each tenant's overview and returns the sources/coverage pictures.
//
// It returns an error rather than a partial picture: see the file comment. The truncation
// flag is an OR across tenants because the gauge is instance-wide — one tenant hitting the
// dataset cap makes every count below a floor, and a per-tenant flag would need a label no
// alert would aggregate on.
func (s *Service) freshnessReadings(ctx context.Context, tenants []model.Tenant) ([]obs.FreshnessSourceReading, []obs.FreshnessCoverageReading, bool, error) {
	sources := make([]obs.FreshnessSourceReading, 0, len(tenants)*12)
	coverage := make([]obs.FreshnessCoverageReading, 0, len(tenants)*3)
	truncated := false
	for _, tenant := range tenants {
		overview, err := s.GetKnowledgeFreshnessOverview(ctx, tenant.ID)
		if err != nil {
			return nil, nil, false, fmt.Errorf("freshness overview for tenant %s: %w", tenant.ID, err)
		}
		if overview.Totals.Truncated {
			truncated = true
		}
		sources = append(sources, dimensionReadings(tenant.ID, "sync_health", model.SyncHealthStates(), map[string]int{
			model.SyncHealthHealthy: overview.Totals.SyncHealth.Healthy,
			model.SyncHealthDelayed: overview.Totals.SyncHealth.Delayed,
			model.SyncHealthFailed:  overview.Totals.SyncHealth.Failed,
			model.SyncHealthUnknown: overview.Totals.SyncHealth.Unknown,
		})...)
		sources = append(sources, dimensionReadings(tenant.ID, "publication", model.PublicationFreshnessStates(), map[string]int{
			model.PublicationFreshnessUpToDate: overview.Totals.Publication.UpToDate,
			model.PublicationFreshnessPending:  overview.Totals.Publication.Pending,
			model.PublicationFreshnessBlocked:  overview.Totals.Publication.Blocked,
			model.PublicationFreshnessFailed:   overview.Totals.Publication.Failed,
			model.PublicationFreshnessUnknown:  overview.Totals.Publication.Unknown,
		})...)
		sources = append(sources, dimensionReadings(tenant.ID, "validity", model.ContentValidityStates(), map[string]int{
			model.ContentValidityValid:     overview.Totals.Validity.Valid,
			model.ContentValidityReviewDue: overview.Totals.Validity.ReviewDue,
			model.ContentValidityExpired:   overview.Totals.Validity.Expired,
			model.ContentValidityUnknown:   overview.Totals.Validity.Unknown,
		})...)
		coverage = append(coverage,
			obs.FreshnessCoverageReading{TenantID: tenant.ID, Dimension: "sync_health", Ratio: freshnessRatio(overview.Totals.SyncHealth.Observed, overview.Totals.SyncHealth.Total)},
			obs.FreshnessCoverageReading{TenantID: tenant.ID, Dimension: "publication", Ratio: freshnessRatio(overview.Totals.Publication.Observed, overview.Totals.Publication.Total)},
			obs.FreshnessCoverageReading{TenantID: tenant.ID, Dimension: "validity", Ratio: freshnessRatio(overview.Totals.Validity.Observed, overview.Totals.Validity.Total)},
		)
	}
	return sources, coverage, truncated, nil
}

// dimensionReadings emits the dimension's whole closed state set for one tenant, zeros
// included. A state that is temporarily empty (no `failed` sources this hour) must read as
// 0 rather than absent, or "the failures cleared" and "the label disappeared" look alike.
func dimensionReadings(tenantID, dimension string, states []string, counts map[string]int) []obs.FreshnessSourceReading {
	out := make([]obs.FreshnessSourceReading, 0, len(states))
	for _, state := range states {
		out = append(out, obs.FreshnessSourceReading{
			TenantID:  tenantID,
			Dimension: dimension,
			State:     state,
			Sources:   counts[state],
		})
	}
	return out
}

// freshnessRatio is the same number `coveragePct` shows, as a fraction: the API publishes a
// percentage for people, the metric a ratio for thresholds. Total 0 means "nothing scanned",
// which is 0 coverage, not full coverage — dividing by zero and calling the result 1 would
// paint an empty tenant as perfectly healthy.
func freshnessRatio(observed, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(observed) / float64(total)
}

package service

// The doc/409 T12 readings: where each binding's last scan landed, and how old the newest
// *complete* snapshot proof is.
//
// It hangs off `RefreshOperationalMetrics` rather than owning a ticker because it answers the
// same kind of question as the queue and freshness gauges — "what does the database say right
// now" — and every additional loop is another clock to explain during an incident.
//
// Two things make this reading different from the freshness family it sits next to:
//
//   - The anchor is the newest *complete* snapshot, not the newest row. A run that aborted
//     writes a row a second ago and proves nothing; measuring from it would paint a source
//     that can never finish a scan as perfectly fresh — exactly the state this reading
//     exists to surface (doc/409 T12, `.thinkrail/context/TASK-snapshot-metrics.md`).
//   - A binding with no complete proof publishes no lag at all, and one enabled binding
//     publishes nothing until it has opened its first snapshot. A brand-new binding has no
//     reading, which is honest: it has not been asked to prove anything yet.

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
)

// sourceSnapshotReadings builds the picture for every enabled binding that has ever opened a
// snapshot.
//
// Enabled is the admission rule, not a filter on convenience: `enabled=false` is an operator
// saying "do not run this", so a growing lag there is the intended state and publishing it
// would aim an alert at a deliberate decision. It also keeps a disabled source from
// competing for attention with one that is genuinely stuck.
func (s *Service) sourceSnapshotReadings(ctx context.Context, now time.Time) ([]obs.SourceSnapshotReading, error) {
	health, err := s.Store.SourceSnapshotHealth(ctx)
	if err != nil {
		return nil, fmt.Errorf("source snapshot health: %w", err)
	}
	if len(health) == 0 {
		// An empty picture still replaces: every lag series from a binding that was deleted
		// or disabled since the last tick must go, and "there are no snapshots" is the
		// cleanest possible reason to publish nothing.
		return nil, nil
	}
	schedules, err := s.Store.ListEnabledConnectorSchedules(ctx)
	if err != nil {
		return nil, fmt.Errorf("enabled connector schedules: %w", err)
	}
	type bindingKey struct{ tenant, binding string }
	byBinding := make(map[bindingKey]obs.SourceSnapshotReading, len(schedules))
	for _, schedule := range schedules {
		kind := schedule.ScheduleKind
		if kind == "" {
			// CreateConnector stores `manual` explicitly; an empty kind here is a legacy row,
			// and reading it as manual is the same reading `validateConnectorSchedule` gives.
			kind = model.ConnectorScheduleManual
		}
		cadence, _ := model.ConnectorScheduleCadence(kind, schedule.ScheduleValue)
		byBinding[bindingKey{schedule.TenantID, schedule.ID}] = obs.SourceSnapshotReading{
			TenantID:  schedule.TenantID,
			BindingID: schedule.ID,
			Schedule:  kind,
			Cadence:   cadence.Seconds(),
		}
	}

	out := make([]obs.SourceSnapshotReading, 0, len(health))
	for _, row := range health {
		reading, enabled := byBinding[bindingKey{row.TenantID, row.BindingID}]
		if !enabled {
			continue
		}
		reading.Status = row.Status
		if row.LastComplete != nil {
			reading.LastComplete = true
			// A floor at zero, for the same reason the queue age has one: a clock that skews
			// forward must not publish a negative lag, because `-40` beside a threshold reads
			// as very fresh rather than as a wrong clock.
			if age := now.Sub(*row.LastComplete); age > 0 {
				reading.LagSeconds = age.Seconds()
			}
		}
		out = append(out, reading)
	}
	// Stable order so two refreshes over the same state publish the same sequence: the
	// gauges are a map underneath, but the tests and a diff of two log lines are not.
	sort.Slice(out, func(i, j int) bool {
		if out[i].TenantID != out[j].TenantID {
			return out[i].TenantID < out[j].TenantID
		}
		return out[i].BindingID < out[j].BindingID
	})
	return out, nil
}

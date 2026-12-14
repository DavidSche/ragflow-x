package service

// doc/409 T12's reading, at the level where the join and the anchor live.
//
// The three things pinned here are the ones a green suite would otherwise hide:
//
//   - the lag is measured from the newest **complete** proof, not from the newest row. A source
//     that keeps aborting writes a row every run and proves nothing; measuring from the newest
//     row would call it fresh, which is the failure this whole reading exists to expose.
//   - only **enabled** bindings are published, and a snapshot with no binding behind it is
//     dropped. `enabled=false` is an operator decision, not a fault, and an alert on it would
//     teach people to silence the alert.
//   - a clock that skews forward publishes 0, never a negative age (the same rule the queue age
//     follows; `-40` next to a threshold reads as "very fresh").

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type snapshotMetricsFixture struct {
	svc *Service
	gdb *gorm.DB
}

func newSnapshotMetricsFixture(t *testing.T) *snapshotMetricsFixture {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "source-snapshot-metrics.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "source-snapshot-metrics-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return &snapshotMetricsFixture{svc: svc, gdb: gdb}
}

// binding seeds one connector row. `enabled` is the admission rule under test, so it stays a
// parameter instead of a separate helper.
func (f *snapshotMetricsFixture) binding(t *testing.T, tenantID, id, kind string, value int, enabled bool) {
	t.Helper()
	c := &model.Connector{
		ID:                 id,
		TenantID:           tenantID,
		Name:               id,
		Provider:           model.ConnectorProviderLocalFolder,
		AdapterKind:        model.ConnectorAdapterNative,
		SourceOwnershipKey: "src:metrics:" + id,
		TargetDatasetID:    "ds-" + id,
		SpecJSON:           `{"root":"/tmp/src"}`,
		CursorJSON:         "{}",
		ScheduleKind:       kind,
		ScheduleValue:      value,
		Enabled:            enabled,
		Status:             model.ConnectorStatusIdle,
	}
	if err := f.svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector %s: %v", id, err)
	}
}

func (f *snapshotMetricsFixture) snapshot(t *testing.T, tenantID, bindingID, status string, started, finished time.Time) {
	t.Helper()
	snap := &model.SourceSnapshot{
		ID:         tenantID + "-" + bindingID + "-" + started.Format("20060102T150405.000000000"),
		TenantID:   tenantID,
		BindingID:  bindingID,
		DatasetID:  "ds-" + bindingID,
		ObjectName: "orders",
		Mode:       model.SnapshotModeFull,
		Status:     status,
		StartedAt:  started,
		ScopeHash:  "scope-orders",
	}
	if !finished.IsZero() {
		at := finished
		snap.FinishedAt = &at
	}
	if err := f.svc.Store.CreateSourceSnapshot(context.Background(), snap); err != nil {
		t.Fatalf("seed snapshot %s/%s: %v", tenantID, bindingID, err)
	}
}

func TestSourceSnapshotReadingsMeasureLagFromTheNewestCompleteProof(t *testing.T) {
	f := newSnapshotMetricsFixture(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// interval/5m, and the newest run aborted 10 minutes ago. The proof it still holds is 30
	// minutes old, so the lag is 1800s and the ratio 6 — an alert — even though a row was
	// written ten minutes ago.
	f.binding(t, "tenant-a", "conn-interval", model.ConnectorScheduleInterval, 5, true)
	f.snapshot(t, "tenant-a", "conn-interval", model.SnapshotStatusAborted, now.Add(-10*time.Minute), now.Add(-9*time.Minute))
	f.snapshot(t, "tenant-a", "conn-interval", model.SnapshotStatusComplete, now.Add(-31*time.Minute), now.Add(-30*time.Minute))

	// daily, never completed: opened a scan four hours ago and it never finished.
	f.binding(t, "tenant-a", "conn-daily", model.ConnectorScheduleDaily, 0, true)
	f.snapshot(t, "tenant-a", "conn-daily", model.SnapshotStatusRunning, now.Add(-4*time.Hour), time.Time{})

	// manual, completed: no cadence, so a lag but no ratio.
	f.binding(t, "tenant-a", "conn-manual", model.ConnectorScheduleManual, 0, true)
	f.snapshot(t, "tenant-a", "conn-manual", model.SnapshotStatusComplete, now.Add(-2*time.Hour), now.Add(-2*time.Hour+time.Minute))

	// disabled, completed long ago: not published at all.
	f.binding(t, "tenant-a", "conn-off", model.ConnectorScheduleInterval, 5, false)
	f.snapshot(t, "tenant-a", "conn-off", model.SnapshotStatusComplete, now.Add(-72*time.Hour), now.Add(-71*time.Hour))

	// a snapshot whose binding no longer exists (deleted mid-flight): dropped.
	f.snapshot(t, "tenant-a", "conn-gone", model.SnapshotStatusComplete, now.Add(-time.Hour), now.Add(-time.Hour))

	// a clock that ran forward: clamped to 0 rather than publishing a negative lag.
	f.binding(t, "tenant-a", "conn-skew", model.ConnectorScheduleInterval, 5, true)
	f.snapshot(t, "tenant-a", "conn-skew", model.SnapshotStatusComplete, now.Add(10*time.Minute), now.Add(11*time.Minute))

	readings, err := f.svc.sourceSnapshotReadings(context.Background(), now)
	if err != nil {
		t.Fatalf("readings: %v", err)
	}
	byBinding := make(map[string]obs.SourceSnapshotReading, len(readings))
	for _, r := range readings {
		byBinding[r.BindingID] = r
	}
	if len(byBinding) != 4 {
		t.Fatalf("readings = %+v, want the four enabled bindings that opened a scan", readings)
	}
	if _, published := byBinding["conn-off"]; published {
		t.Fatal("a disabled binding must not publish: its lag growing is the intended state")
	}
	if _, published := byBinding["conn-gone"]; published {
		t.Fatal("a snapshot with no live binding must not publish")
	}

	interval := byBinding["conn-interval"]
	if interval.Status != model.SnapshotStatusAborted {
		t.Fatalf("conn-interval status = %q, want the newest row's aborted", interval.Status)
	}
	if !interval.LastComplete {
		t.Fatal("conn-interval has a complete proof")
	}
	if interval.LagSeconds != (30 * time.Minute).Seconds() {
		t.Fatalf("conn-interval lag = %v, want 1800 (the newest complete proof, not the aborted row)", interval.LagSeconds)
	}
	if interval.Cadence != (5*time.Minute).Seconds() || interval.Schedule != model.ConnectorScheduleInterval {
		t.Fatalf("conn-interval = %+v, want its own 5m cadence", interval)
	}

	daily := byBinding["conn-daily"]
	if daily.LastComplete || daily.LagSeconds != 0 {
		t.Fatalf("conn-daily = %+v, want no completion and no lag", daily)
	}
	if daily.Cadence != (24 * time.Hour).Seconds() {
		t.Fatalf("conn-daily cadence = %v, want 24h for a daily binding", daily.Cadence)
	}

	manual := byBinding["conn-manual"]
	if manual.Cadence != 0 || !manual.LastComplete {
		t.Fatalf("conn-manual = %+v, want a lag with no cadence", manual)
	}

	skew := byBinding["conn-skew"]
	if skew.LagSeconds != 0 {
		t.Fatalf("a forward clock produced lag %v, want a clamped 0", skew.LagSeconds)
	}
}

func TestRefreshOperationalMetricsPublishesSnapshotReadings(t *testing.T) {
	instance := withTestMetrics(t)
	f := newSnapshotMetricsFixture(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if err := f.svc.Store.CreateTenant(context.Background(), &model.Tenant{
		ID: "tenant-a", Name: "workspace-409", Type: model.TenantTypeWorkspace, Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	f.binding(t, "tenant-a", "conn-interval", model.ConnectorScheduleInterval, 5, true)
	f.snapshot(t, "tenant-a", "conn-interval", model.SnapshotStatusComplete, now.Add(-11*time.Minute), now.Add(-10*time.Minute))
	f.binding(t, "tenant-a", "conn-daily", model.ConnectorScheduleDaily, 0, true)
	f.snapshot(t, "tenant-a", "conn-daily", model.SnapshotStatusRunning, now.Add(-time.Hour), time.Time{})

	report, err := f.svc.RefreshOperationalMetrics(context.Background(), now)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if report.SnapshotSeries != 2 {
		t.Fatalf("report.SnapshotSeries = %d, want 2", report.SnapshotSeries)
	}
	body := scrapeMetrics(t, instance)
	for _, want := range []string{
		`testsvc347_source_snapshot_status{binding_id="conn-interval",status="complete",tenant_id="tenant-a"} 1`,
		`testsvc347_source_snapshot_status{binding_id="conn-interval",status="aborted",tenant_id="tenant-a"} 0`,
		`testsvc347_source_snapshot_lag_seconds{binding_id="conn-interval",schedule="interval",tenant_id="tenant-a"} 600`,
		`testsvc347_source_snapshot_lag_ratio{binding_id="conn-interval",schedule="interval",tenant_id="tenant-a"} 2`,
		`testsvc347_source_snapshot_never_complete{binding_id="conn-daily",schedule="daily",tenant_id="tenant-a"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `source_snapshot_lag_seconds{binding_id="conn-daily"`) {
		t.Fatalf("a binding with no proof must not publish a lag:\n%s", body)
	}

	// The operator disables the binding. The next refresh must delete its series rather than
	// freeze the last lag, or the alert keeps firing on a source nobody intends to run.
	if _, err := f.svc.Store.SetConnectorEnabled(context.Background(), "tenant-a", "conn-interval", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := f.svc.RefreshOperationalMetrics(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	after := scrapeMetrics(t, instance)
	if strings.Contains(after, `binding_id="conn-interval"`) {
		t.Fatalf("a disabled binding kept its series after the refresh:\n%s", after)
	}
	if !strings.Contains(after, `testsvc347_source_snapshot_never_complete{binding_id="conn-daily"`) {
		t.Fatalf("the binding that stayed enabled lost its reading:\n%s", after)
	}

	// The read itself fails (a migration mid-flight, a revoked grant). The last picture must
	// survive: `Replace...` deletes absent series, so a half-read tick would turn a transient
	// error into "every binding vanished", which is indistinguishable from "all cleared".
	if err := f.gdb.Exec("DROP TABLE " + "rgx_source_snapshot").Error; err != nil {
		t.Fatalf("drop snapshot table: %v", err)
	}
	if _, err := f.svc.RefreshOperationalMetrics(context.Background(), now.Add(2*time.Minute)); err == nil {
		t.Fatal("refresh without a snapshot table returned no error")
	}
	failed := scrapeMetrics(t, instance)
	if !strings.Contains(failed, `testsvc347_source_snapshot_never_complete{binding_id="conn-daily"`) {
		t.Fatalf("a failed snapshot read emptied the family instead of keeping the last picture:\n%s", failed)
	}
}

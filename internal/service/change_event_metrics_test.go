package service

// doc/develop/347: the readings that make doc/306 P0a/P0b visible.
//
// The tests split along the same line as the code. `buildQueueReadings` is a pure function,
// so its guards are exact numbers: which statuses the age is taken over, what a drained
// status looks like, and what a clock that skews forward produces. The refresher itself is
// tested end-to-end against a real SQLite database and a real scrape, because the failure it
// has to avoid is not "wrong arithmetic" but "published a partial picture" — and that can
// only be seen by publishing twice.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// withTestMetrics installs a scrape-able registry as the process-wide instance and restores
// the no-op default afterwards. The cleaners matter: `obs` is a singleton, and a leaked
// registry would let one test's series satisfy another test's assertion.
func withTestMetrics(t *testing.T) *obs.Observability {
	t.Helper()
	gin.SetMode(gin.TestMode)
	instance := obs.New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testsvc347"})
	obs.Set(instance)
	t.Cleanup(func() { obs.Set(obs.New(config.Observability{})) })
	return instance
}

// tenant makes the fixture's workspace visible to `ListAllTenants`.
//
// The queue readings are published per *tenant*, so a fixture that seeds only dataset links
// and queue rows publishes nothing at all: the roster is where the zeroes come from, and a
// test that skipped this step would pass against `ReplaceChangeEventQueue` while proving
// nothing about the refresher.
func (f *feedFixture) tenant(t *testing.T) {
	t.Helper()
	if err := f.svc.Store.CreateTenant(context.Background(), &model.Tenant{
		ID: feedTenant, Name: "workspace-347", Type: model.TenantTypeWorkspace, Status: model.TenantStatusActive,
	}); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
}

func scrapeMetrics(t *testing.T, instance *obs.Observability) string {
	t.Helper()
	r := gin.New()
	r.GET("/metrics", instance.MetricsHandler())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from /metrics, got %d", w.Code)
	}
	return w.Body.String()
}

// TestBuildQueueReadingsCoversEveryTenantAndStatus pins the two properties the dashboard
// depends on and neither of which is arithmetic:
//
//  1. every tenant gets all five statuses, zero included — a drained status that vanishes
//     makes `sum(queue_depth{status="failed"})` unable to tell "requeued" from "not looked
//     at yet";
//  2. the age is taken over the *open* statuses only. A tenant whose newest publish was a
//     week ago and whose queue is empty is not waiting a week; counting `published` here
//     would make every healthy tenant look like a backlog.
func TestBuildQueueReadingsCoversEveryTenantAndStatus(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	oldest := func(d time.Duration) *time.Time {
		at := now.Add(-d)
		return &at
	}
	tenants := []model.Tenant{{ID: "tenant-a"}, {ID: "tenant-b"}, {ID: "tenant-c"}}
	snapshot := []repository.ChangeEventTenantCount{
		{TenantID: "tenant-a", Status: model.ChangeEventPending, Count: 3, OldestObservedAt: oldest(2 * time.Hour)},
		{TenantID: "tenant-a", Status: model.ChangeEventFailed, Count: 1, OldestObservedAt: oldest(5 * time.Hour)},
		// The oldest row of the tenant is a *published* one. It must not become the age.
		{TenantID: "tenant-a", Status: model.ChangeEventPublished, Count: 40, OldestObservedAt: oldest(100 * time.Hour)},
		{TenantID: "tenant-b", Status: model.ChangeEventStaged, Count: 1, OldestObservedAt: oldest(30 * time.Second)},
	}

	depth, waiting := buildQueueReadings(tenants, snapshot, now)
	if len(depth) != len(tenants)*len(model.ChangeEventStatuses()) {
		t.Fatalf("depth readings = %d, want %d (every tenant × every status)",
			len(depth), len(tenants)*len(model.ChangeEventStatuses()))
	}
	byKey := map[[2]string]int64{}
	for _, reading := range depth {
		byKey[[2]string{reading.TenantID, reading.Status}] = reading.Count
	}
	for _, want := range []struct {
		tenant string
		status string
		count  int64
	}{
		{"tenant-a", model.ChangeEventPending, 3},
		{"tenant-a", model.ChangeEventFailed, 1},
		{"tenant-a", model.ChangeEventPublished, 40},
		{"tenant-a", model.ChangeEventStaged, 0},
		{"tenant-b", model.ChangeEventStaged, 1},
		{"tenant-c", model.ChangeEventPending, 0},
	} {
		if got := byKey[[2]string{want.tenant, want.status}]; got != want.count {
			t.Fatalf("depth[%s/%s] = %d, want %d", want.tenant, want.status, got, want.count)
		}
	}

	ages := map[string]float64{}
	for _, reading := range waiting {
		ages[reading.TenantID] = reading.Seconds
	}
	if got := ages["tenant-a"]; got != (5 * time.Hour).Seconds() {
		t.Fatalf("tenant-a age = %v, want the oldest open event (5h), not the oldest published one (100h)", got)
	}
	if got := ages["tenant-b"]; got != 30 {
		t.Fatalf("tenant-b age = %v, want 30", got)
	}
	if got, ok := ages["tenant-c"]; !ok || got != 0 {
		t.Fatalf("tenant-c age = %v (present=%v), want a published 0", got, ok)
	}

	// A clock that skews forward must not publish a negative age: `-3` beside a threshold
	// reads as "very fresh", which is the opposite of what a skewed clock means.
	future := now.Add(10 * time.Minute)
	_, skewed := buildQueueReadings([]model.Tenant{{ID: "tenant-a"}}, []repository.ChangeEventTenantCount{
		{TenantID: "tenant-a", Status: model.ChangeEventPending, Count: 1, OldestObservedAt: &future},
	}, now)
	if len(skewed) != 1 || skewed[0].Seconds != 0 {
		t.Fatalf("skewed clock produced %+v, want a clamped 0", skewed)
	}
}

// TestRefreshOperationalMetricsPublishesBothPictures is the wiring guard: a report that is
// never published, or a publish that reads the wrong field, is invisible in the pure test.
func TestRefreshOperationalMetricsPublishesBothPictures(t *testing.T) {
	instance := withTestMetrics(t)
	f := newFeedFixture(t)
	f.tenant(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-a", "/docs/pending.txt", model.ChangeEventPending, now.Add(-90*time.Minute))
	f.event(t, "ds-a", "/docs/failed.txt", model.ChangeEventFailed, now.Add(-3*time.Hour))

	// The freshness overview walks the tenant's datasets, which the feed fixture seeded;
	// the ledger is empty, so every source is `unknown` — precisely the state that must be
	// counted rather than dropped.
	report, err := f.svc.RefreshOperationalMetrics(context.Background(), now)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	// The migration seeds a default workspace, so the roster is this fixture's tenant plus
	// that one; the assertion is that both pictures were produced for the roster, and that
	// each tenant got all five statuses (2 × 5) rather than only the tenants with rows.
	if report.Tenants < 1 || report.QueueSeries != report.Tenants*len(model.ChangeEventStatuses()) || report.FreshnessSeries == 0 {
		t.Fatalf("report = %+v, want %d statuses per tenant and a freshness picture", report, len(model.ChangeEventStatuses()))
	}

	body := scrapeMetrics(t, instance)
	for _, want := range []string{
		`testsvc347_change_event_queue_depth{status="pending",tenant_id="` + feedTenant + `"} 1`,
		`testsvc347_change_event_queue_depth{status="failed",tenant_id="` + feedTenant + `"} 1`,
		`testsvc347_change_event_queue_depth{status="published",tenant_id="` + feedTenant + `"} 0`,
		`testsvc347_freshness_coverage_ratio{dimension="sync_health",tenant_id="` + feedTenant + `"} 0`,
		`testsvc347_freshness_sources{dimension="sync_health",state="unknown",tenant_id="` + feedTenant + `"}`,
		`testsvc347_freshness_overview_truncated{scope="datasets"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	// 3h is the oldest *open* event; the pending row is newer.
	if !strings.Contains(body, `testsvc347_change_event_oldest_waiting_seconds{tenant_id="`+feedTenant+`"} 10800`) {
		t.Fatalf("oldest waiting is not the 3h dead letter:\n%s", body)
	}
}

// TestRefreshOperationalMetricsLeavesTheLastPictureOnFailure is the guard for the rule that
// cost the most to get right (see the file comment in change_event_metrics.go): a refresh
// that could not read the database publishes nothing at all.
//
// `Replace...` deletes series missing from the picture, so a half-read picture would turn a
// transient read error into "this tenant has no queue and no sources". The assertion is
// therefore the *old value surviving*, not the absence of an error.
func TestRefreshOperationalMetricsLeavesTheLastPictureOnFailure(t *testing.T) {
	instance := withTestMetrics(t)
	f := newFeedFixture(t)
	f.tenant(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.event(t, "ds-a", "/docs/failed.txt", model.ChangeEventFailed, now.Add(-time.Hour))

	if _, err := f.svc.RefreshOperationalMetrics(context.Background(), now); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	before := scrapeMetrics(t, instance)
	if !strings.Contains(before, `testsvc347_change_event_queue_depth{status="failed",tenant_id="`+feedTenant+`"} 1`) {
		t.Fatalf("first refresh did not publish the dead letter:\n%s", before)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.svc.RefreshOperationalMetrics(cancelled, now.Add(time.Hour)); err == nil {
		t.Fatal("refresh over a cancelled context returned no error: the read failure went unnoticed")
	}

	after := scrapeMetrics(t, instance)
	if !strings.Contains(after, `testsvc347_change_event_queue_depth{status="failed",tenant_id="`+feedTenant+`"} 1`) {
		t.Fatalf("a failed refresh emptied the queue picture instead of keeping the last one:\n%s", after)
	}
	if !strings.Contains(after, `testsvc347_change_event_oldest_waiting_seconds{tenant_id="`+feedTenant+`"} 3600`) {
		t.Fatalf("a failed refresh rewrote the age it could not recompute:\n%s", after)
	}
	if !strings.Contains(after, `testsvc347_freshness_coverage_ratio{dimension="sync_health",tenant_id="`+feedTenant+`"} 0`) {
		t.Fatalf("a failed refresh dropped the freshness series:\n%s", after)
	}

	// The same rule one step later: the roster read succeeded and the *queue* read is what
	// fails (`relation does not exist` while a migration is mid-flight, or a revoked grant).
	// Nothing may be published in that window either — the queue picture is the half that
	// would otherwise be deleted while the freshness half is recomputed from stale data.
	if err := f.gdb.Exec("DROP TABLE " + "rgx_change_event").Error; err != nil {
		t.Fatalf("drop queue table: %v", err)
	}
	if _, err := f.svc.RefreshOperationalMetrics(context.Background(), now.Add(2*time.Hour)); err == nil {
		t.Fatal("refresh without a queue table returned no error")
	}
	withoutTable := scrapeMetrics(t, instance)
	if !strings.Contains(withoutTable, `testsvc347_change_event_queue_depth{status="failed",tenant_id="`+feedTenant+`"} 1`) {
		t.Fatalf("a failed queue read emptied the picture:\n%s", withoutTable)
	}
}

// TestWorkerAndReconcileReportsReachTheMetrics pins the two wirings that a `Report` struct
// makes easy to lose: the pass counters (which are what says the loop is alive) and the
// per-kind orphan counters (which are the only place the sweep's finding is summarised).
//
// The error cases are the point of the two halves. A failed pass still counts the outcomes
// it produced but withholds the liveness timestamp; a failed sweep publishes no orphan count
// at all, because a half-scanned tenant makes the number a lower bound nobody can act on.
func TestWorkerAndReconcileReportsReachTheMetrics(t *testing.T) {
	instance := withTestMetrics(t)
	svc := &Service{}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	svc.publishChangeEventWorkerReport(ChangeEventWorkerReport{
		Claimed: 4, Published: 2, Superseded: 1, LeaseLost: 2,
	}, nil, at)
	svc.publishChangeEventWorkerReport(ChangeEventWorkerReport{
		Claimed: 2, Retried: 1, DeadLettered: 1,
	}, context.DeadlineExceeded, at.Add(time.Minute))

	svc.publishReconcileReport(ChangeEventReconcileReport{
		Orphans: []ChangeEventOrphan{
			{Kind: ChangeOrphanPublishedWithoutRevision},
			{Kind: ChangeOrphanPublishedWithoutRevision},
			{Kind: ChangeOrphanOpenWithoutHead},
		},
	}, nil)
	svc.publishReconcileReport(ChangeEventReconcileReport{
		Orphans: []ChangeEventOrphan{{Kind: ChangeOrphanOpenWithoutHead}},
	}, context.DeadlineExceeded)

	body := scrapeMetrics(t, instance)
	for _, want := range []string{
		`testsvc347_change_event_settled_total{result="published"} 2`,
		`testsvc347_change_event_settled_total{result="superseded"} 1`,
		`testsvc347_change_event_settled_total{result="retried"} 1`,
		`testsvc347_change_event_settled_total{result="dead_lettered"} 1`,
		`testsvc347_change_event_lease_lost_total 2`,
		`testsvc347_change_event_worker_passes_total{result="ok"} 1`,
		`testsvc347_change_event_worker_passes_total{result="error"} 1`,
		`testsvc347_change_event_reconcile_orphans_total{kind="published_without_active_revision"} 2`,
		// The failed sweep's single orphan is *not* added: 1, not 2.
		`testsvc347_change_event_reconcile_orphans_total{kind="open_without_head"} 1`,
		`testsvc347_change_event_reconcile_runs_total{result="ok"} 1`,
		`testsvc347_change_event_reconcile_runs_total{result="error"} 1`,
		// The exact instant of the *successful* pass, not the failed one a minute later:
		// the liveness reading is the one thing a failed pass must not refresh, because
		// its staleness is what the alert watches.
		`testsvc347_change_event_worker_last_success_timestamp_seconds 1.7961192e+09`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
}

package obs

// The gauges below are the ones that can lie in a way a counter cannot: a counter that is
// never incremented reads as zero (wrong, but quiet), while a gauge whose series was left
// behind keeps reporting a number nobody has re-read. So the tests here are about
// *replacement*, not about "the value arrived":
//
//   - a tenant that leaves the roster loses its series (otherwise the gap alert pages on
//     history, which is the exact defect doc/304 E148 fixed for the metering gauge);
//   - a status that drains to zero keeps its series at 0 (a deleted series and a zero series
//     answer different questions, and "the queue is empty" is the first one);
//   - truncation is published as a number, so a floored count is never mistaken for a total.

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

func TestReplaceChangeEventQueueKeepsZerosAndDropsVanishedTenants(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs347a"})

	o.ReplaceChangeEventQueue(
		[]ChangeEventQueueReading{
			{TenantID: "tenant-a", Status: "pending", Count: 3},
			{TenantID: "tenant-a", Status: "failed", Count: 1},
			{TenantID: "tenant-b", Status: "pending", Count: 2},
		},
		[]ChangeEventWaitingReading{
			{TenantID: "tenant-a", Seconds: 4200},
			{TenantID: "tenant-b", Seconds: 12},
		},
	)
	body := o.scrape(t)
	for _, want := range []string{
		`testobs347a_change_event_queue_depth{status="pending",tenant_id="tenant-a"} 3`,
		`testobs347a_change_event_queue_depth{status="failed",tenant_id="tenant-a"} 1`,
		`testobs347a_change_event_queue_depth{status="pending",tenant_id="tenant-b"} 2`,
		`testobs347a_change_event_oldest_waiting_seconds{tenant_id="tenant-a"} 4200`,
		`testobs347a_change_event_oldest_waiting_seconds{tenant_id="tenant-b"} 12`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}

	// tenant-a's dead letter was requeued and its queue drained; tenant-b was deleted.
	// The drained status must read 0 rather than disappear, and the vanished tenant must
	// disappear rather than keep 2.
	o.ReplaceChangeEventQueue(
		[]ChangeEventQueueReading{
			{TenantID: "tenant-a", Status: "pending", Count: 0},
			{TenantID: "tenant-a", Status: "failed", Count: 0},
		},
		[]ChangeEventWaitingReading{{TenantID: "tenant-a", Seconds: 0}},
	)
	body = o.scrape(t)
	if !strings.Contains(body, `testobs347a_change_event_queue_depth{status="failed",tenant_id="tenant-a"} 0`) {
		t.Fatalf("a drained status lost its series instead of reporting 0:\n%s", body)
	}
	if strings.Contains(body, `tenant_id="tenant-b"`) {
		t.Fatalf("a tenant that left the roster kept its series:\n%s", body)
	}
	if !strings.Contains(body, `testobs347a_change_event_oldest_waiting_seconds{tenant_id="tenant-a"} 0`) {
		t.Fatalf("the drained tenant's age did not return to 0:\n%s", body)
	}
}

func TestReplaceFreshnessPublishesEveryDimensionSeparately(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs347b"})

	o.ReplaceFreshness(
		[]FreshnessSourceReading{
			{TenantID: "tenant-a", Dimension: "sync_health", State: "healthy", Sources: 7},
			{TenantID: "tenant-a", Dimension: "sync_health", State: "failed", Sources: 1},
			// Publication is entirely unknown: the pipeline works, nothing is published.
			// Its newest state must be visible at 8 rather than the dimension vanishing.
			{TenantID: "tenant-a", Dimension: "publication", State: "unknown", Sources: 8},
		},
		[]FreshnessCoverageReading{
			{TenantID: "tenant-a", Dimension: "sync_health", Ratio: 1},
			{TenantID: "tenant-a", Dimension: "publication", Ratio: 0},
		},
		true,
	)
	body := o.scrape(t)
	for _, want := range []string{
		`testobs347b_freshness_sources{dimension="sync_health",state="healthy",tenant_id="tenant-a"} 7`,
		`testobs347b_freshness_sources{dimension="sync_health",state="failed",tenant_id="tenant-a"} 1`,
		`testobs347b_freshness_sources{dimension="publication",state="unknown",tenant_id="tenant-a"} 8`,
		`testobs347b_freshness_coverage_ratio{dimension="sync_health",tenant_id="tenant-a"} 1`,
		`testobs347b_freshness_coverage_ratio{dimension="publication",tenant_id="tenant-a"} 0`,
		`testobs347b_freshness_overview_truncated{scope="datasets"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	// The two dimensions are separate series on purpose: an aggregate that averaged them
	// would report 0.5 here and lose the fact that publication is unmeasured, not half-bad.
	if strings.Contains(body, `dimension="publication",state="failed"`) {
		t.Fatalf("publication invented a failed state from nothing:\n%s", body)
	}

	// A clean refresh clears the truncation flag rather than leaving it at 1, because the
	// flag describes the last refresh.
	o.ReplaceFreshness(
		[]FreshnessSourceReading{{TenantID: "tenant-a", Dimension: "sync_health", State: "healthy", Sources: 8}},
		[]FreshnessCoverageReading{{TenantID: "tenant-a", Dimension: "sync_health", Ratio: 1}},
		false,
	)
	body = o.scrape(t)
	if !strings.Contains(body, `testobs347b_freshness_overview_truncated{scope="datasets"} 0`) {
		t.Fatalf("the truncation flag stayed raised after a complete refresh:\n%s", body)
	}
	if strings.Contains(body, `testobs347b_freshness_sources{dimension="publication"`) {
		t.Fatalf("a dimension absent from the new picture kept a stale series:\n%s", body)
	}
}

func TestChangeEventCountersCountOutcomesNotPasses(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs347c"})

	o.AddChangeEventSettled("published", 2)
	o.AddChangeEventSettled("dead_lettered", 1)
	// A zero count must not create a series: `settled_total{result="superseded"} 0` would
	// make "no event was superseded" indistinguishable from a series that was never wired.
	o.AddChangeEventSettled("superseded", 0)
	o.AddChangeEventLeaseLost(2)
	o.AddChangeEventWorkerPass("ok")
	o.AddChangeEventWorkerPass("error")
	o.SetChangeEventWorkerLastSuccess(1700000000)
	o.AddChangeEventOrphans(ChangeOrphanKindForTest, 3)
	o.AddChangeEventReconcile("ok")

	body := o.scrape(t)
	for _, want := range []string{
		`testobs347c_change_event_settled_total{result="published"} 2`,
		`testobs347c_change_event_settled_total{result="dead_lettered"} 1`,
		`testobs347c_change_event_lease_lost_total 2`,
		`testobs347c_change_event_worker_passes_total{result="ok"} 1`,
		`testobs347c_change_event_worker_passes_total{result="error"} 1`,
		`testobs347c_change_event_worker_last_success_timestamp_seconds 1.7e+09`,
		`testobs347c_change_event_reconcile_orphans_total{kind="open_without_head"} 3`,
		`testobs347c_change_event_reconcile_runs_total{result="ok"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `result="superseded"`) {
		t.Fatalf("a zero count created a series:\n%s", body)
	}
}

// ChangeOrphanKindForTest is a literal from the service's closed set, repeated here because
// `obs` must not import `service` (the dependency runs the other way). The value is the
// contract, and the service test asserts the same string.
const ChangeOrphanKindForTest = "open_without_head"

func TestFreshnessMetricsAreSafeWithoutAMetricsInstance(t *testing.T) {
	// Metrics disabled: the family is nil, and every publisher must be a no-op rather than
	// a nil dereference. `obs.Get()` also defaults to a no-op instance, so this is the path
	// a process with `metrics_enabled: false` takes on every refresh tick.
	quiet := New(config.Observability{MetricsEnabled: false})
	quiet.ReplaceChangeEventQueue([]ChangeEventQueueReading{{TenantID: "t", Status: "pending", Count: 1}},
		[]ChangeEventWaitingReading{{TenantID: "t", Seconds: 1}})
	quiet.ReplaceFreshness([]FreshnessSourceReading{{TenantID: "t", Dimension: "validity", State: "valid", Sources: 1}},
		[]FreshnessCoverageReading{{TenantID: "t", Dimension: "validity", Ratio: 1}}, true)
	quiet.AddChangeEventWorkerPass("ok")
	quiet.AddChangeEventSettled("published", 1)
	quiet.AddChangeEventLeaseLost(1)
	quiet.SetChangeEventWorkerLastSuccess(1)
	quiet.AddChangeEventReconcile("ok")
	quiet.AddChangeEventOrphans("open_without_head", 1)
	quiet.SetChangeEventReconcileLastSuccess(1)
}

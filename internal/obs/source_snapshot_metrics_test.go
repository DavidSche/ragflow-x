package obs

// doc/409 T12's family is a gauge family, so the tests are about *replacement* rather than
// about "the number arrived": a lag series left behind after its binding was disabled keeps
// reporting an age that will never grow again, and an alert on it pages forever on a source
// an operator deliberately stopped. Three behaviours are pinned here:
//
//   - a binding that gains its first complete proof loses `never_complete` and gains a lag in
//     the same publish (otherwise a healed source keeps its critical alert);
//   - a disabled/deleted binding's series disappear, all of them, per family;
//   - every closed status is published with zeros, so "nothing aborted" and "the aborted
//     label vanished" stay distinguishable.

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

func TestReplaceSourceSnapshotReadingsPublishesTheClosedStatusSet(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409a"})
	statuses := []string{"running", "complete", "failed", "aborted"}
	o.ReplaceSourceSnapshotReadings([]SourceSnapshotReading{
		{TenantID: "tenant-a", BindingID: "conn-1", Schedule: "interval", Status: "complete", LagSeconds: 90, LastComplete: true, Cadence: 300},
	}, statuses)

	body := o.scrape(t)
	for _, want := range []string{
		`testobs409a_source_snapshot_status{binding_id="conn-1",status="complete",tenant_id="tenant-a"} 1`,
		`testobs409a_source_snapshot_status{binding_id="conn-1",status="aborted",tenant_id="tenant-a"} 0`,
		`testobs409a_source_snapshot_status{binding_id="conn-1",status="running",tenant_id="tenant-a"} 0`,
		`testobs409a_source_snapshot_lag_seconds{binding_id="conn-1",schedule="interval",tenant_id="tenant-a"} 90`,
		`testobs409a_source_snapshot_lag_ratio{binding_id="conn-1",schedule="interval",tenant_id="tenant-a"} 0.3`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "never_complete") {
		t.Fatalf("a binding with a complete proof must not publish never_complete:\n%s", body)
	}
}

func TestReplaceSourceSnapshotReadingsDropsVanishedBindings(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409b"})
	statuses := []string{"running", "complete", "failed", "aborted"}
	o.ReplaceSourceSnapshotReadings([]SourceSnapshotReading{
		{TenantID: "tenant-a", BindingID: "conn-1", Schedule: "interval", Status: "aborted", LagSeconds: 900, LastComplete: true, Cadence: 60},
		{TenantID: "tenant-a", BindingID: "conn-2", Schedule: "interval", Status: "running", Cadence: 60},
	}, statuses)

	// conn-2 finished its first scan successfully; conn-1 was disabled (or deleted), so it
	// leaves the picture entirely rather than freezing at its last age.
	o.ReplaceSourceSnapshotReadings([]SourceSnapshotReading{
		{TenantID: "tenant-a", BindingID: "conn-2", Schedule: "interval", Status: "complete", LagSeconds: 5, LastComplete: true, Cadence: 60},
	}, statuses)

	body := o.scrape(t)
	if strings.Contains(body, `binding_id="conn-1"`) {
		t.Fatalf("a binding that left the picture kept a series:\n%s", body)
	}
	if !strings.Contains(body, `testobs409b_source_snapshot_status{binding_id="conn-2",status="running",tenant_id="tenant-a"} 0`) {
		t.Fatalf("the surviving binding lost its zero-valued status:\n%s", body)
	}
	if !strings.Contains(body, `testobs409b_source_snapshot_lag_seconds{binding_id="conn-2",schedule="interval",tenant_id="tenant-a"} 5`) {
		t.Fatalf("the surviving binding's lag did not move:\n%s", body)
	}
	if strings.Contains(body, "never_complete") {
		t.Fatalf("conn-2 completed, so never_complete must be gone:\n%s", body)
	}
}

func TestReplaceSourceSnapshotReadingsNeverCompleteIsItsOwnSeries(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409c"})
	statuses := []string{"running", "complete", "failed", "aborted"}
	o.ReplaceSourceSnapshotReadings([]SourceSnapshotReading{
		// Opened a scan, never finished one: a large lag would be a lie ("no proof" is not
		// "a very old proof"), so absence of the lag series is the reading.
		{TenantID: "tenant-a", BindingID: "conn-1", Schedule: "daily", Status: "running", LastComplete: false, Cadence: 86400},
	}, statuses)

	body := o.scrape(t)
	if !strings.Contains(body, `testobs409c_source_snapshot_never_complete{binding_id="conn-1",schedule="daily",tenant_id="tenant-a"} 1`) {
		t.Fatalf("a binding that never completed must publish never_complete:\n%s", body)
	}
	if strings.Contains(body, "source_snapshot_lag_seconds") || strings.Contains(body, "source_snapshot_lag_ratio") {
		t.Fatalf("a binding with no proof must not publish a lag:\n%s", body)
	}
	// manual has no cadence to be late against, so it publishes a lag but never a ratio.
	o.ReplaceSourceSnapshotReadings([]SourceSnapshotReading{
		{TenantID: "tenant-a", BindingID: "conn-2", Schedule: "manual", Status: "complete", LagSeconds: 604800, LastComplete: true},
	}, statuses)
	body = o.scrape(t)
	if !strings.Contains(body, `testobs409c_source_snapshot_lag_seconds{binding_id="conn-2",schedule="manual",tenant_id="tenant-a"} 604800`) {
		t.Fatalf("a manual binding must still publish its lag for humans:\n%s", body)
	}
	if strings.Contains(body, `binding_id="conn-2",schedule="manual"`) && strings.Contains(body, `testobs409c_source_snapshot_lag_ratio{binding_id="conn-2"`) {
		t.Fatalf("a manual binding has no cadence and must not publish a ratio:\n%s", body)
	}
}

package obs

// doc/409 T25's gauge is published by replacement, and the interesting cases are the two
// ways a stale number can lie:
//
//   - a kind whose job returned must lose its series, or the alert keeps paging for a pass
//     that already finished;
//   - the reading is the *longest* running job of the kind, so one stuck pass among many
//     fast ones still reaches the threshold (a mean would hide it, a count would not say how
//     far past the line it is).

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/config"
)

func TestReplaceJobRunningSecondsPublishesPerKind(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409t25a"})
	o.ReplaceJobRunningSeconds(map[string]float64{"document_sync": 91.5, "connector_snapshot_retention": 3})

	body := o.scrape(t)
	for _, want := range []string{
		`testobs409t25a_worker_job_running_seconds{kind="document_sync"} 91.5`,
		`testobs409t25a_worker_job_running_seconds{kind="connector_snapshot_retention"} 3`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	// No tenant dimension: the alert is about a kind, and a tenant label would fan one
	// series out per customer.
	if strings.Contains(body, "tenant_id") {
		t.Fatalf("the running-seconds gauge must not carry a tenant label:\n%s", body)
	}
}

func TestReplaceJobRunningSecondsDropsAKindThatReturned(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409t25b"})
	o.ReplaceJobRunningSeconds(map[string]float64{"document_sync": 950, "resource_reconciliation": 5})
	// The converge pass returned; only the reconciliation job is still running.
	o.ReplaceJobRunningSeconds(map[string]float64{"resource_reconciliation": 5})

	body := o.scrape(t)
	if strings.Contains(body, `kind="document_sync"`) {
		t.Fatalf("a kind with no running job kept a series and would keep alerting:\n%s", body)
	}
	if !strings.Contains(body, `testobs409t25b_worker_job_running_seconds{kind="resource_reconciliation"} 5`) {
		t.Fatalf("the surviving kind lost its reading:\n%s", body)
	}
}

func TestReplaceJobRunningSecondsWithNothingRunningPublishesNoFamily(t *testing.T) {
	o := New(config.Observability{MetricsEnabled: true, MetricsNamespace: "testobs409t25c"})
	o.ReplaceJobRunningSeconds(map[string]float64{"document_sync": 42})
	o.ReplaceJobRunningSeconds(map[string]float64{})

	body := o.scrape(t)
	if strings.Contains(body, "testobs409t25c_worker_job_running_seconds{") {
		t.Fatalf("an empty picture must publish no series at all:\n%s", body)
	}
}

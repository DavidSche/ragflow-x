package obs

// doc/409 T25's third decision: a converge pass that never returns is invisible from
// outside. The queue depth says "1 running" whether that pass started a second ago or
// yesterday, `job_processed_total` only counts finishes, and the pass's own log lines stop
// being written by the very thing that is stuck. The one number that answers "has this been
// running too long" is the age of the claim, and it lives in `rgx_job.started_at`.
//
// One gauge, one label:
//
//   - **`kind`, not `tenant_id`.** A tenant label would grow with the customer count and let
//     one noisy tenant fan out thousands of series. The alert is "a pass of this kind is
//     stuck", which is a property of the kind; *which* tenant's pass is stuck is a console
//     question answered by `/tasks/sync` (it now reports `running_since`) and by the job list,
//     not by an alert label.
//   - **the longest-running job of that kind, not the count or the mean.** One stuck pass
//     among fifty fast ones must still page; averaging would hide it, and a count of
//     long-running jobs only says "some" without saying how far past the line it is. Max is
//     the reading that matches the question "how long has the worst one been running".
//   - **published only for kinds that are running.** A kind with no running job has no age to
//     report: leaving the last value behind would keep an alert firing on a pass that already
//     returned, so the series is deleted instead (same replacement discipline as
//     `source_snapshot_*`). Nothing is published at all when the read fails.
//
// The gauge is written only from the runner's refresh loop (`Runner.refreshQueueMetrics`,
// which the requeue ticker already drives once a minute) rather than from the claim path, so
// the reading stays one round trip per minute no matter how many jobs move.

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

type jobRunningMetrics struct {
	seconds *prometheus.GaugeVec // kind

	mu sync.Mutex
	// published holds the label sets currently exposed, so a kind whose job returned is
	// deleted rather than frozen at its last age.
	published map[string][]string
}

func newJobRunningMetrics(registry *prometheus.Registry, namespace string) *jobRunningMetrics {
	m := &jobRunningMetrics{
		seconds: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "worker",
			Name: "job_running_seconds",
			Help: "Seconds the longest-running async job of this kind has been running (doc/409 T25); absent when the kind has no running job.",
		}, []string{"kind"}),
		published: map[string][]string{},
	}
	registry.MustRegister(m.seconds)
	return m
}

// ReplaceJobRunningSeconds publishes the longest-running job age per kind, and deletes the
// series of every kind that no longer has a running job.
func (o *Observability) ReplaceJobRunningSeconds(readings map[string]float64) {
	if o == nil || o.jobRunning == nil {
		return
	}
	m := o.jobRunning
	next := make(map[string][]string, len(readings))
	for kind := range readings {
		next[kind] = []string{kind}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	replaceGaugeSeries(m.seconds, m.published, next, readings)
}

package obs

// The readings doc/409 T12 asked for: where each binding's last scan landed, and how old
// the newest *complete* snapshot proof is.
//
// A snapshot row is the completeness proof a deletion needs (doc/306 §8.6), so its age is
// not a housekeeping number — it is the age of the only evidence that says "the source was
// fully read". Nothing in memory knows that age, which puts it in the same family as the
// queue and freshness gauges: published by *replacement* from one refresh loop, never set
// from the code path that happens to touch it.
//
// Why these four shapes and not one:
//
//   - `status` carries the closed four-state set with zeros, because "this binding's last
//     scan was `aborted`" and "nothing was aborted this minute" must be distinguishable by
//     `sum by (status)` without the reader knowing how many bindings exist.
//   - `lag_seconds` is the human reading and is **absent** when a binding has never
//     completed: absence says "no proof yet", which is a different claim from a huge lag.
//   - `lag_ratio` is the alerting operand — lag over the binding's own cadence — because no
//     fixed threshold fits every cadence at once (a 5-minute source and a daily source
//     cannot share a number). `manual` bindings publish no ratio: they have no heartbeat to
//     be late against.
//   - `never_complete` exists because PromQL cannot ask "is this series missing" without a
//     recording rule, and a critical alert needs a series it can compare with `== 1`.
//
// Deliberate omissions:
//
//   - **no per-table (`object_name`) label.** Same rule as the queue gauges: a label that
//     grows with the tenant's content lets one source's table churn rewrite thousands of
//     time series. A binding is a configuration; "which table" is a console question, not an
//     alert's.
//   - **no `max_watermark` gauge.** That column has no producer (it is always empty), so a
//     gauge reading it would publish a constant. The lag is measured from the proof's own
//     `finished_at` instead — doc/409 T12's decision, recorded with its trade-off in
//     `.thinkrail/context/TASK-snapshot-metrics.md`.
//
// Every family is registered with the shared registry and only ever written through
// `ReplaceSourceSnapshotReadings`, so a series that stops existing is *deleted* rather than
// frozen at its last value.

import (
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// sourceSnapshotKeySep joins label values into a map key. A NUL cannot appear in a tenant
// id, a binding id, a status or a schedule kind, so two different label sets never collide.
const sourceSnapshotKeySep = "\x00"

// SourceSnapshotReading is one enabled binding's picture. `LastComplete` false means the
// binding has never produced a complete proof; `Cadence` 0 means it has no schedule to be
// late against (manual).
type SourceSnapshotReading struct {
	TenantID     string
	BindingID    string
	Schedule     string
	Status       string
	LagSeconds   float64
	LastComplete bool
	Cadence      float64
}

type sourceSnapshotMetrics struct {
	status        *prometheus.GaugeVec // tenant_id, binding_id, status
	lag           *prometheus.GaugeVec // tenant_id, binding_id, schedule
	lagRatio      *prometheus.GaugeVec // tenant_id, binding_id, schedule
	neverComplete *prometheus.GaugeVec // tenant_id, binding_id, schedule

	mu sync.Mutex
	// published holds the label sets currently exposed per family, so a picture that
	// shrinks deletes instead of freezing at its last number.
	publishedStatus        map[string][]string
	publishedLag           map[string][]string
	publishedRatio         map[string][]string
	publishedNeverComplete map[string][]string
}

func newSourceSnapshotMetrics(registry *prometheus.Registry, namespace string) *sourceSnapshotMetrics {
	m := &sourceSnapshotMetrics{
		status: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "source_snapshot",
			Name: "status",
			Help: "1 for the status the binding's newest scan landed in, 0 for the other four (doc/409 T12).",
		}, []string{"tenant_id", "binding_id", "status"}),
		lag: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "source_snapshot",
			Name: "lag_seconds",
			Help: "Seconds since the binding's newest complete snapshot finished; absent when it never completed.",
		}, []string{"tenant_id", "binding_id", "schedule"}),
		lagRatio: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "source_snapshot",
			Name: "lag_ratio",
			Help: "lag_seconds divided by the binding's own schedule cadence; the alerting operand. Never published for manual bindings.",
		}, []string{"tenant_id", "binding_id", "schedule"}),
		neverComplete: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "source_snapshot",
			Name: "never_complete",
			Help: "1 when the binding has opened snapshots but never finished one as complete. Published only when true.",
		}, []string{"tenant_id", "binding_id", "schedule"}),
		publishedStatus:        map[string][]string{},
		publishedLag:           map[string][]string{},
		publishedRatio:         map[string][]string{},
		publishedNeverComplete: map[string][]string{},
	}
	registry.MustRegister(m.status, m.lag, m.lagRatio, m.neverComplete)
	return m
}

// ReplaceSourceSnapshotReadings publishes the whole picture.
//
// Replacement is per family rather than per binding because absence is meaningful per
// family: a binding that gained its first complete proof must lose its `never_complete`
// series and gain a `lag_seconds` one in the same call, or an alert would keep firing on a
// source that just healed.
func (o *Observability) ReplaceSourceSnapshotReadings(readings []SourceSnapshotReading, statuses []string) {
	if o == nil || o.sourceSnapshot == nil {
		return
	}
	m := o.sourceSnapshot
	statusLabels := make(map[string][]string, len(readings)*len(statuses))
	statusValues := make(map[string]float64, len(readings)*len(statuses))
	lagLabels := make(map[string][]string, len(readings))
	lagValues := make(map[string]float64, len(readings))
	ratioLabels := make(map[string][]string, len(readings))
	ratioValues := make(map[string]float64, len(readings))
	neverLabels := make(map[string][]string, len(readings))
	neverValues := make(map[string]float64, len(readings))
	for _, r := range readings {
		for _, status := range statuses {
			labels := []string{r.TenantID, r.BindingID, status}
			key := strings.Join(labels, sourceSnapshotKeySep)
			statusLabels[key] = labels
			if status == r.Status {
				statusValues[key] = 1
			} else {
				statusValues[key] = 0
			}
		}
		base := []string{r.TenantID, r.BindingID, r.Schedule}
		key := strings.Join(base, sourceSnapshotKeySep)
		if !r.LastComplete {
			neverLabels[key] = base
			neverValues[key] = 1
			continue
		}
		lagLabels[key] = base
		lagValues[key] = r.LagSeconds
		if r.Cadence > 0 {
			ratioLabels[key] = base
			ratioValues[key] = r.LagSeconds / r.Cadence
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	replaceGaugeSeries(m.status, m.publishedStatus, statusLabels, statusValues)
	replaceGaugeSeries(m.lag, m.publishedLag, lagLabels, lagValues)
	replaceGaugeSeries(m.lagRatio, m.publishedRatio, ratioLabels, ratioValues)
	replaceGaugeSeries(m.neverComplete, m.publishedNeverComplete, neverLabels, neverValues)
}

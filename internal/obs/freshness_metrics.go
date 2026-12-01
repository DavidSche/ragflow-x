package obs

// The readings doc/306 P0a promised ("指标：Sync/Publication/Validity 三组指标 + 看板")
// and the ones P0b's queue needs to stop being invisible.
//
// Two shapes live here on purpose, and the difference is the whole design:
//
//   - **counters** are events the process itself witnesses (a pass ran, an event was
//     dead-lettered, a sweep found an orphan). They are incremented where the event
//     happens, so the number cannot drift from the log line next to it.
//   - **gauges** are states the process must go and ask the database about (how deep is
//     the queue, how old is the oldest waiting event, how much of the picture is
//     measured). Nothing in memory knows these, and a gauge that is only set when
//     something happens goes stale exactly when nothing happens — which is when it
//     matters.
//
// The gauges are therefore published by *replacement*: the caller hands over the whole
// picture, and a series that was published last round and is absent now is deleted. The
// alternative — set what you see, leave the rest — turns "this tenant's queue is empty"
// into "this tenant still has 40 events", because the last number never gets updated. The
// bookkeeping of what was published lives here, in one place, next to the vectors it
// describes, rather than in each caller's struct.
//
// Deliberate omissions, so the next reader does not add them by reflex:
//
//   - **no orphan gauge.** Orphans are derived by the reconciler (doc/345: one derivation,
//     not a second query that agrees with itself). Republishing that derivation from a
//     metrics loop would create the second implementation the last three slices spent
//     their effort avoiding. The sweep's counter and its liveness gauge carry the reading
//     instead, and the runbook sends the operator to the orphan endpoint for the list.
//   - **no per-dataset labels.** The queue is read per dataset by the API (doc/343/344),
//     but a gauge per dataset would grow with the tenant's content and would let one
//     dataset's churn rewrite thousands of time series. Per tenant is the aggregation an
//     alert can act on ("whose pipeline is stuck"); the console answers "which dataset".

import (
	"sort"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// freshnessMetrics is the DB-derived half of the observability surface. It is a nested
// struct rather than a dozen more fields on Observability for one reason: registration and
// the published-series bookkeeping are a single unit, and keeping them adjacent is what
// makes "who deletes a stale series" answerable by reading one file.
type freshnessMetrics struct {
	queueDepth          *prometheus.GaugeVec // tenant_id, status
	oldestWaiting       *prometheus.GaugeVec // tenant_id
	freshnessSources    *prometheus.GaugeVec // tenant_id, dimension, state
	freshnessCoverage   *prometheus.GaugeVec // tenant_id, dimension
	overviewTruncated   *prometheus.GaugeVec // scope
	workerPasses        *prometheus.CounterVec
	settled             *prometheus.CounterVec // result
	leaseLost           prometheus.Counter
	workerLastSuccess   prometheus.Gauge
	reconcileRuns       *prometheus.CounterVec // result
	reconcileOrphans    *prometheus.CounterVec // kind
	reconcileLastSweept prometheus.Gauge

	mu sync.Mutex
	// published holds the label sets currently exposed per gauge family, so a picture
	// that shrinks deletes instead of freezing. Keys are the label values joined by
	// \x00 (a byte no status, dimension or tenant id can contain).
	publishedQueueDepth map[string][]string
	publishedOldest     map[string][]string
	publishedSources    map[string][]string
	publishedCoverage   map[string][]string
	publishedTruncation map[string][]string
}

// newFreshnessMetrics builds (and registers) the family. Registration is in this function
// so `New` stays a list of assignments plus one call.
func newFreshnessMetrics(registry *prometheus.Registry, namespace string) *freshnessMetrics {
	m := &freshnessMetrics{
		queueDepth: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "queue_depth",
			Help: "Change events per tenant and status after the last refresh (doc/306 P0b). " +
				"`status` is the model's closed set; `failed` is the dead letter. Read as a state, not as a rate: " +
				"a flat non-zero `failed` means nobody has requeued it, which is exactly what the alert fires on.",
		}, []string{"tenant_id", "status"}),
		oldestWaiting: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "oldest_waiting_seconds",
			Help: "Age of the oldest *open* change event per tenant (pending/staged/failed), computed server-side " +
				"from `observed_at` (doc/344: the same field the console shows, negative skew clamped to 0). " +
				"This is the reading queue depth cannot give: ten events queued a second ago and ten queued since yesterday are the same depth.",
		}, []string{"tenant_id"}),
		freshnessSources: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "freshness",
			Name: "sources",
			Help: "Sources per tenant, dimension and state (doc/306 P0a: Sync Health / Publication Freshness / " +
				"Content Validity, counted separately and never collapsed into one score). The numbers come from the " +
				"same derivation that backs GET /knowledge-freshness/overview, so a dashboard and the page cannot disagree.",
		}, []string{"tenant_id", "dimension", "state"}),
		freshnessCoverage: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "freshness",
			Name: "coverage_ratio",
			Help: "Observed ÷ total sources per tenant and dimension, 0..1 (the API reports the same number as a " +
				"percentage; the ratio is what a threshold is written against). A low ratio means the dimension is " +
				"unmeasured, not healthy — a page of `unknown` is zero coverage, not zero failures.",
		}, []string{"tenant_id", "dimension"}),
		overviewTruncated: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "freshness",
			Name: "overview_truncated",
			Help: "1 when the last refresh hit the overview's dataset cap for some tenant, so `sources` and " +
				"`coverage_ratio` are a floor rather than a total. Published as a number because a truncated " +
				"count and a complete count are indistinguishable on a dashboard otherwise (doc/344's lesson, at the metric layer).",
		}, []string{"scope"}),
		workerPasses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "worker_passes_total",
			Help: "Settling passes by result (doc/306 S28). An `error` result means the pass stopped early: the " +
				"rows it did not reach stay leased until the lease expires, so this is a delay, not a loss.",
		}, []string{"result"}),
		settled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "settled_total",
			Help: "Claimed events by terminal outcome: published / superseded / retried / dead_lettered. Four series " +
				"rather than one `processed` count, because \"the queue moved 4 events and put 1 in the dead letter\" " +
				"is not the same sentence as \"5 processed\".",
		}, []string{"result"}),
		leaseLost: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "lease_lost_total",
			Help: "Claims that lost their lease before writing (another Worker or the scan's revert path closed the " +
				"row first). Expected during a deploy; a steady rate means passes are slower than the lease.",
		}),
		workerLastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "worker_last_success_timestamp_seconds",
			Help: "Unix time of the last settling pass that completed, whether or not it had anything to do. Its " +
				"staleness is the reading `queue_depth == 0` cannot give: not running is not the same as nothing queued.",
		}),
		reconcileRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "reconcile_runs_total",
			Help: "Read-only orphan sweeps by result (doc/306 §1473: the sweep reports and never repairs).",
		}, []string{"result"}),
		reconcileOrphans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "reconcile_orphans_total",
			Help: "Orphans found by the sweeps, by kind (published_without_active_revision / open_without_head). " +
				"A counter, not a gauge: the sweep is the only thing that knows, and publishing its finding as a " +
				"level would claim a freshness the sweep does not have between runs.",
		}, []string{"kind"}),
		reconcileLastSweept: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "change_event",
			Name: "reconcile_last_success_timestamp_seconds",
			Help: "Unix time of the last sweep that completed. `reconcile_orphans_total == 0` next to a stale value " +
				"here means nobody looked, which reads identically to a clean sweep without it.",
		}),
		publishedQueueDepth: map[string][]string{},
		publishedOldest:     map[string][]string{},
		publishedSources:    map[string][]string{},
		publishedCoverage:   map[string][]string{},
		publishedTruncation: map[string][]string{},
	}
	registry.MustRegister(m.queueDepth, m.oldestWaiting, m.freshnessSources, m.freshnessCoverage,
		m.overviewTruncated, m.workerPasses, m.settled, m.leaseLost, m.workerLastSuccess,
		m.reconcileRuns, m.reconcileOrphans, m.reconcileLastSweept)
	return m
}

// ChangeEventQueueReading is one (tenant, status) count from the queue snapshot.
type ChangeEventQueueReading struct {
	TenantID string
	Status   string
	Count    int64
}

// ChangeEventWaitingReading is one tenant's oldest open-event age, in seconds.
type ChangeEventWaitingReading struct {
	TenantID string
	Seconds  float64
}

// ReplaceChangeEventQueue publishes queue depth and oldest-waiting for the whole instance.
//
// Callers pass everything they know; a series that existed last round and is missing now is
// deleted, and a tenant that reports nothing at all keeps no series (it has no events, which
// a dashboard should read as zero *because the series is absent and the query sums*, not
// because someone remembered to publish a 0). `tenants` is the roster the caller used: a
// tenant in the roster with no readings still has its five status series set to 0 by the
// caller's snapshot rows, so a queue draining to empty lands on 0 rather than vanishing.
func (o *Observability) ReplaceChangeEventQueue(depth []ChangeEventQueueReading, waiting []ChangeEventWaitingReading) {
	if o == nil || o.freshness == nil {
		return
	}
	m := o.freshness
	nextDepth := make(map[string][]string, len(depth))
	nextValues := make(map[string]float64, len(depth))
	for _, row := range depth {
		labels := []string{row.TenantID, row.Status}
		key := strings.Join(labels, "\x00")
		nextDepth[key] = labels
		nextValues[key] = float64(row.Count)
	}
	nextWaiting := make(map[string][]string, len(waiting))
	waitingValues := make(map[string]float64, len(waiting))
	for _, row := range waiting {
		labels := []string{row.TenantID}
		key := strings.Join(labels, "\x00")
		nextWaiting[key] = labels
		waitingValues[key] = row.Seconds
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	replaceGaugeSeries(m.queueDepth, m.publishedQueueDepth, nextDepth, nextValues)
	replaceGaugeSeries(m.oldestWaiting, m.publishedOldest, nextWaiting, waitingValues)
}

// FreshnessSourceReading is one (tenant, dimension, state) count.
type FreshnessSourceReading struct {
	TenantID  string
	Dimension string
	State     string
	Sources   int
}

// FreshnessCoverageReading is one (tenant, dimension) coverage ratio in 0..1.
type FreshnessCoverageReading struct {
	TenantID  string
	Dimension string
	Ratio     float64
}

// ReplaceFreshness publishes the three dimensions, their coverage and the truncation flag.
//
// `truncated` is a single boolean for the instance, published as `{scope="datasets"}`: the
// overview caps how many datasets it walks, and once that cap is hit every count below it is
// a floor. It is a gauge rather than a counter because it describes the last refresh, not
// history — and it is not folded into the coverage ratio, because "half the sources are
// unmeasured" and "we stopped looking" are different problems with different fixes.
func (o *Observability) ReplaceFreshness(sources []FreshnessSourceReading, coverage []FreshnessCoverageReading, truncated bool) {
	if o == nil || o.freshness == nil {
		return
	}
	m := o.freshness
	nextSources := make(map[string][]string, len(sources))
	sourceValues := make(map[string]float64, len(sources))
	for _, row := range sources {
		labels := []string{row.TenantID, row.Dimension, row.State}
		key := strings.Join(labels, "\x00")
		nextSources[key] = labels
		sourceValues[key] = float64(row.Sources)
	}
	nextCoverage := make(map[string][]string, len(coverage))
	coverageValues := make(map[string]float64, len(coverage))
	for _, row := range coverage {
		labels := []string{row.TenantID, row.Dimension}
		key := strings.Join(labels, "\x00")
		nextCoverage[key] = labels
		coverageValues[key] = row.Ratio
	}
	nextTruncation := map[string][]string{"datasets": {"datasets"}}
	truncationValues := map[string]float64{"datasets": 0}
	if truncated {
		truncationValues["datasets"] = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	replaceGaugeSeries(m.freshnessSources, m.publishedSources, nextSources, sourceValues)
	replaceGaugeSeries(m.freshnessCoverage, m.publishedCoverage, nextCoverage, coverageValues)
	replaceGaugeSeries(m.overviewTruncated, m.publishedTruncation, nextTruncation, truncationValues)
}

// AddChangeEventWorkerPass records one settling pass. `result` is "ok" or "error".
func (o *Observability) AddChangeEventWorkerPass(result string) {
	if o == nil || o.freshness == nil {
		return
	}
	o.freshness.workerPasses.WithLabelValues(result).Inc()
}

// AddChangeEventSettled records terminal outcomes of one pass. `result` is one of
// published / superseded / retried / dead_lettered — the same words the pass logs.
func (o *Observability) AddChangeEventSettled(result string, count int) {
	if o == nil || o.freshness == nil || count <= 0 {
		return
	}
	o.freshness.settled.WithLabelValues(result).Add(float64(count))
}

// AddChangeEventLeaseLost records claims another writer closed first.
func (o *Observability) AddChangeEventLeaseLost(count int) {
	if o == nil || o.freshness == nil || count <= 0 {
		return
	}
	o.freshness.leaseLost.Add(float64(count))
}

// SetChangeEventWorkerLastSuccess marks a completed pass at unix time `at`.
func (o *Observability) SetChangeEventWorkerLastSuccess(at float64) {
	if o == nil || o.freshness == nil {
		return
	}
	o.freshness.workerLastSuccess.Set(at)
}

// AddChangeEventReconcile records one sweep. `result` is "ok" or "error".
func (o *Observability) AddChangeEventReconcile(result string) {
	if o == nil || o.freshness == nil {
		return
	}
	o.freshness.reconcileRuns.WithLabelValues(result).Inc()
}

// AddChangeEventOrphans records findings by kind. Called once per sweep with the number
// found in that sweep, so `increase()` over a window is "orphans observed", not "orphans
// outstanding" — the outstanding list is the orphan endpoint's answer (doc/345).
func (o *Observability) AddChangeEventOrphans(kind string, count int) {
	if o == nil || o.freshness == nil || count <= 0 {
		return
	}
	o.freshness.reconcileOrphans.WithLabelValues(kind).Add(float64(count))
}

// SetChangeEventReconcileLastSuccess marks a completed sweep at unix time `at`.
func (o *Observability) SetChangeEventReconcileLastSuccess(at float64) {
	if o == nil || o.freshness == nil {
		return
	}
	o.freshness.reconcileLastSweept.Set(at)
}

// replaceGaugeSeries sets every series in `next` and deletes the ones published last round
// that are gone. Callers hold the mutex.
//
// Deletion is the point: `GaugeVec` has no "unsets itself", so a tenant whose queue drained
// would keep reporting its last non-zero depth until the process restarted. Deleting is also
// why this takes the whole picture — a partial update cannot tell "absent" from "not
// observed this round", and guessing wrong there is how a stale 40 survives a fix.
func replaceGaugeSeries(vec *prometheus.GaugeVec, published map[string][]string, next map[string][]string, values map[string]float64) {
	for key, labels := range next {
		vec.WithLabelValues(labels...).Set(values[key])
	}
	stale := make([]string, 0, len(published))
	for key := range published {
		if _, keep := next[key]; !keep {
			stale = append(stale, key)
		}
	}
	// Sorted so two runs with the same inputs delete in the same order (a test can then
	// assert on the sequence, and a diff of two logs is readable).
	sort.Strings(stale)
	for _, key := range stale {
		vec.DeleteLabelValues(published[key]...)
		delete(published, key)
	}
	for key, labels := range next {
		published[key] = labels
	}
}

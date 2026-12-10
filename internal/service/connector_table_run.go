package service

// Running a multi-table scan, serially or a few tables at a time (doc/410 §5.2,
// §5.6, §5.7).
//
// The run is a loop over the plan with two guards in front of every table — is it
// still in the source, has the upload budget been spent — and one worker per table
// that owns its own provider instance, its own completeness proof and its own
// slice of the cursor. Nothing here decides what a table *concludes*; each table
// reaches its own verdict exactly as it did when the loop ran one at a time, which
// is why widening the loop changes the wall clock and not the readings (doc/410
// §5.7 was written before the proofs became per-table; with `Object=schema.table`
// there is no longer one proof a parallel run could fragment).
//
// The cursor is the one piece of state two tables can touch at the same time, and
// it is shared under a lock rather than partitioned: `CommitScanBatch` writes the
// whole key set in one transaction with the page's events, so a per-table map would
// need a read-modify-write merge on every page. Locking gives every page the same
// guarantee it has today — the cursor on disk contains every key any table has
// committed — and costs one copy of a map that is a few thousand keys.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/strutil"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// connectorMaxParallelTables bounds how many tables one run may scan at once,
// whatever the config says. Past a handful, the limit that decides a run's wall
// clock is the source's connection pool or the parse queue, and a number above it
// would only be a promise the deployment cannot keep.
const connectorMaxParallelTables = 8

// connectorClampParallelTables reads "1" for every unset, zero and negative value:
// one table at a time is not a degenerate case to be upgraded silently, it is the
// behavior every earlier release was verified with.
func connectorClampParallelTables(n int) int {
	if n <= 1 {
		return 1
	}
	if n > connectorMaxParallelTables {
		return connectorMaxParallelTables
	}
	return n
}

// connectorTableParallelism is the run's width, read at the start of every run so a
// changed config applies to the next run rather than to the next process.
func (s *Service) connectorTableParallelism() int {
	cfg, _ := s.connectorSettings()
	return connectorClampParallelTables(cfg.MaxParallelTables)
}

// connectorCursors is the run's cursor behind a lock: the commit path hands the
// database a whole key set, so every write is a deep copy taken under the same lock
// that guards the page-level `cursor[key] = revision`.
type connectorCursors struct {
	mu     sync.Mutex
	values map[string]string
}

func newConnectorCursors(values map[string]string) *connectorCursors {
	if values == nil {
		// A connector that never ran has no cursor; writing into a nil map would panic
		// on the first page and read as a crash rather than a first run.
		values = map[string]string{}
	}
	return &connectorCursors{values: values}
}

// sliceOf is one table's chunk of the key set, sorted: it is the deletion gate's
// "before" picture and the completeness proof's declared size.
func (cc *connectorCursors) sliceOf(prefix string) []string {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cursorSliceOf(cc.values, prefix)
}

// get answers the revision this key had on disk (or from an earlier page of this
// run), which is what makes "unchanged" a comparison rather than a guess.
func (cc *connectorCursors) get(key string) (string, bool) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	revision, ok := cc.values[key]
	return revision, ok
}

// getRevision is the revision recorded for a key, empty when the key is unknown:
// the deletion path names the revision a tombstone retires, and an unknown key has
// to read as "no revision" rather than as an error.
func (cc *connectorCursors) getRevision(key string) string {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.values[key]
}

func (cc *connectorCursors) set(key, revision string) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	cc.values[key] = revision
}

func (cc *connectorCursors) remove(key string) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	delete(cc.values, key)
}

// snapshot is the key set to persist. A copy, not the map itself: the commit path
// marshals it while other tables keep writing, and a shared map would be read and
// written at once.
func (cc *connectorCursors) snapshot() map[string]string {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	out := make(map[string]string, len(cc.values))
	for key, revision := range cc.values {
		out[key] = revision
	}
	return out
}

// connectorTableOutcome is one worker's report, sent back to the single goroutine
// that folds totals so no counter is written from two places.
type connectorTableOutcome struct {
	index int
	row   connectorTableRunStats
	one   *connectorRunStats
	err   error
}

// scanConnectorTables runs the plan and folds every table's accounting into
// `stats`. It returns an error only for the run-level failures the serial loop has
// always returned: a cancelled run, and the aggregate refusal when no table could
// be read at all. Per-table failures are `partial`, not an error (doc/410 §5.4).
func (s *Service) scanConnectorTables(
	ctx context.Context, c *model.Connector, p connectorpkg.Provider, plan []connectorTableRun,
	present map[string]struct{}, cred map[string]string, cursors *connectorCursors,
	budget int, perTableInstances bool, stats *connectorRunStats,
) error {
	rows := make([]connectorTableRunStats, len(plan))
	outcomes := make([]*connectorTableOutcome, len(plan))
	width := s.connectorTableParallelism()
	if width > len(plan) {
		width = len(plan)
	}
	// The width actually used, not the configured one: a two-table binding on a
	// deployment capped at eight runs two tables at once, and a reading that said
	// eight would describe a promise instead of the run.
	stats.ParallelTables = width
	results := make(chan connectorTableOutcome, len(plan))
	// published counts what this run has handed to the dataset so far. Each worker
	// adds its own table once it is done, so the budget is read from facts rather
	// than from a reservation that a failed table would have to give back.
	var published atomic.Int64
	inflight := 0

	// collect drains one finished worker. Called from the dispatch loop (which is
	// the only reader) rather than from the workers, so `stats` and the row slice
	// are only ever written by one goroutine.
	collect := func() {
		out := <-results
		inflight--
		outcomes[out.index] = &out
		if out.one != nil {
			published.Add(int64(out.one.Added + out.one.Changed))
		}
	}

	for i, run := range plan {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		for inflight >= width {
			collect()
		}
		rows[i] = connectorTableRunStats{Table: run.Table, Status: connectorTableOK}
		if present != nil {
			if _, found := present[run.Table]; !found {
				// doc/410 §3.4: a table the source no longer has freezes. Its documents
				// stay, nothing is scanned, and no deletion is inferred from silence.
				rows[i].Status = connectorTableMissing
				continue
			}
		}
		// The budget is checked after the `missing` verdict on purpose: a gone table
		// costs nothing, and reporting it as `deferred` would hide that it needs
		// attention rather than a bigger budget. With more than one worker in flight
		// the check is the last observed total rather than the final one, so a run may
		// overshoot the budget by at most the tables already started — the table
		// boundary stays the only place a run stops (doc/410 §5.6).
		if published.Load() >= int64(budget) {
			rows[i].Status = connectorTableDeferred
			continue
		}
		inflight++
		go s.scanConnectorTableAsync(ctx, c, p, run, cred, cursors, perTableInstances, i, results)
	}
	for inflight > 0 {
		collect()
	}

	// Fold in plan order, not in completion order: the detail's `tables[]` is the
	// schedule's order (doc/410 §4.7) and a run that reported its tables in whatever
	// order they finished would make two identical runs look different.
	okTables := 0
	var failures []string
	var causes []error
	for i := range plan {
		row := rows[i]
		if out := outcomes[i]; out != nil {
			row = out.row
			foldConnectorTableStats(stats, out.one, &row)
			if out.err != nil {
				row.Status = connectorTableFailed
				row.Error = strutil.Truncate(out.err.Error(), 300)
				failures = append(failures, row.Table+": "+out.err.Error())
				causes = append(causes, out.err)
			}
		}
		if row.Status == connectorTableOK {
			okTables++
		}
		stats.Tables = append(stats.Tables, row)
	}

	if stats.Rekey != nil {
		// Every upload a re-key run makes lands under a new key: the old ones left the
		// cursor before the scan, so nothing this run publishes can be a re-publish of a
		// retired document. Filled here — before the aggregate verdict below — so a
		// partial or refused run still reports what it actually put in the dataset.
		stats.Rekey.Published = stats.Added + stats.Changed
	}
	if remaining := len(plan) - okTables; remaining > 0 {
		if okTables == 0 {
			// Nothing succeeded: this is a failed run, and the aggregate error is what
			// the operator reads on the run row.
			if len(failures) == 0 {
				missing := connectorTablesWithStatus(stats.Tables, connectorTableMissing)
				deferred := connectorTablesWithStatus(stats.Tables, connectorTableDeferred)
				return fmt.Errorf("%s: %d of %d tables missing from the source, %d left for the next run (%d documents of budget)",
					errConnectorNothingRead, missing, len(plan), deferred, budget)
			}
			// The summary is the sentence; the causes stay unwrappable behind it. A
			// cancelled or timed-out single-table run used to return the driver's error
			// itself, and callers classify on it — flattening it into a string would make
			// "the run was cancelled" and "the run failed" indistinguishable.
			return &connectorTableErrors{summary: strings.Join(failures, "; "), causes: causes}
		}
		// Some tables are healthy and some are not. `failed` would paint a working
		// database red because one table lost a grant (doc/410 §4.8); `succeeded`
		// would be a lie. `partial` is the honest third answer, and the per-table list
		// in detail_json is where the operator finds the one that broke.
		stats.Partial = true
		for _, msg := range failures {
			if len(stats.Failures) < connectorFailureDetailLimit {
				stats.Failures = append(stats.Failures, msg)
			}
		}
	}
	return nil
}

// connectorTableErrors is the run-level failure of a plan in which no table could
// be read: one sentence for the run row, and the underlying errors behind it so
// `errors.Is(err, context.Canceled)` keeps answering the way it did when the loop
// was serial.
type connectorTableErrors struct {
	summary string
	causes  []error
}

func (e *connectorTableErrors) Error() string { return e.summary }

// Unwrap exposes every cause, not only the first: two tables failing for two
// different reasons are both part of why the run failed.
func (e *connectorTableErrors) Unwrap() []error { return e.causes }

// scanConnectorTableAsync is one table's goroutine. It owns the provider instance
// it scans with and the stats it reports, and sends exactly one outcome.
func (s *Service) scanConnectorTableAsync(
	ctx context.Context, c *model.Connector, p connectorpkg.Provider, run connectorTableRun,
	cred map[string]string, cursors *connectorCursors, perTableInstances bool, index int,
	results chan<- connectorTableOutcome,
) {
	row := connectorTableRunStats{Table: run.Table, Status: connectorTableOK}
	one := &connectorRunStats{}
	// One provider instance per table. The scan body reads the *instance's* own
	// accounting — pages, rows, and the primary-key set that proves coverage — and a
	// fresh instance is exactly what a single-table run has always had. Sharing one
	// across tables would carry the first table's keys into the second table's
	// completeness proof, abort it as a key-count mismatch, and withhold that table's
	// deletions with nothing in the log explaining why (doc/410 §4.5).
	tableP := p
	if perTableInstances {
		tableP = s.connectorProviders().New(c.Provider)
		if tableP == nil {
			row.Status = connectorTableFailed
			row.Error = errConnectorProviderUnsup
			results <- connectorTableOutcome{index: index, row: row, one: one, err: errors.New(errConnectorProviderUnsup)}
			return
		}
	}
	terr := s.scanConnectorTable(ctx, c, tableP, run, cred, cursors, one)
	// The row's pages/rows are this table's accounting either way: a v1 run scans on
	// the run's own instance, and a detail row that reported zero pages for a scan
	// that read every page would be the one number an operator checks first.
	one.Scan = connectorpkg.ScanStatsOf(tableP)
	if perTableInstances {
		connectorpkg.CloseProvider(tableP)
	}
	results <- connectorTableOutcome{index: index, row: row, one: one, err: terr}
}

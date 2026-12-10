package service

// Tests for the run's width (doc/410 §5.7, §12 P6). The width is a wall-clock
// decision and must not change a single reading: every table keeps its own
// provider instance, its own completeness proof, its own cursor slice and its own
// row in the detail, and the budget still stops the run at a table boundary.
//
// The one thing parallel tables *can* touch at the same time is the cursor, which
// is why the lock lives there and the tests below check the persisted key set
// rather than the in-memory map: the claim being pinned is "the cursor on disk
// contains every key any table committed", not "the map did not panic".

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

func parallelService(t *testing.T, width, maxDocs int) (*Service, *multiTableStub) {
	t.Helper()
	svc, stub := newMultiTableService(t)
	svc.SetConnectorConfig(config.Connector{
		MaxConcurrent: 1, RunTimeoutSec: 60, MaxDocsPerRun: maxDocs, MaxParallelTables: width,
	})
	return svc, stub
}

func parallelRows(stub *multiTableStub, tables []string, rows int) {
	for _, table := range tables {
		entries := make([]connectorpkg.Entry, 0, rows)
		for i := 1; i <= rows; i++ {
			entries = append(entries, connectorpkg.Entry{
				Key: pgKey("erp", "public", table, string(rune('0'+i))), Size: 10,
				Revision: "r" + string(rune('0'+i)), MTime: time.Unix(0, 0).UTC(),
			})
		}
		stub.rows[table] = entries
	}
}

// TestConnectorClampParallelTables pins the two ends: unset means the serial
// behavior every earlier release was verified with, and the cap is a promise the
// deployment can keep.
func TestConnectorClampParallelTables(t *testing.T) {
	for n, want := range map[int]int{-5: 1, 0: 1, 1: 1, 2: 2, 8: 8, 9: 8, 64: 8} {
		if got := connectorClampParallelTables(n); got != want {
			t.Fatalf("clamp(%d) = %d, want %d", n, got, want)
		}
	}
	// A service that never saw a table-setting config behaves exactly like the serial
	// one: `MaxParallelTables` zero is "unset", not "unbounded".
	svc := newScanBatchTestService(t)
	if got := svc.connectorTableParallelism(); got != 1 {
		t.Fatalf("default width = %d, want 1", got)
	}
}

// TestScanConnectorTablesParallelReadsEveryTableIndependently is the acceptance of
// §5.7: with three tables in flight at once, each still gets its own instance, its
// own pages and its own detail row, and the run reports one total.
func TestScanConnectorTablesParallelReadsEveryTableIndependently(t *testing.T) {
	svc, stub := parallelService(t, 3, 50)
	tables := []string{"orders", "customers", "invoices"}
	parallelRows(stub, tables, 2)

	// Count the instances the run asks for: a shared instance would carry one table's
	// pkSeq into the next table's completeness proof, which is the failure mode that
	// silently withholds deletions.
	registry := connectorpkg.NewRegistry()
	var mu sync.Mutex
	made := 0
	registry.Replace(func() connectorpkg.Provider {
		mu.Lock()
		defer mu.Unlock()
		made++
		return stub
	}, connectorpkg.Meta{Type: "postgresql", Label: "postgresql stub"})
	svc.connectorRegistry = registry

	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Partial || stats.Failed != 0 {
		t.Fatalf("healthy parallel run must not be partial: %+v", stats)
	}
	if stats.Added != 6 {
		t.Fatalf("added = %d, want 6", stats.Added)
	}
	if len(stats.Tables) != 3 {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	for i, row := range stats.Tables {
		if row.Table != tables[i] {
			t.Fatalf("detail order = %v, want the plan's order %v", stats.Tables, tables)
		}
		if row.Added != 2 || row.Status != connectorTableOK {
			t.Fatalf("%s row = %+v", row.Table, row)
		}
	}
	// At least one instance for the run's own reads plus one per table: the count is
	// the structural version of "each table proved its own coverage". A run that
	// shared one instance would make this 1 — the very accumulation `pkSeq` cannot
	// survive.
	if made < 1+len(tables) {
		t.Fatalf("provider instances = %d, want at least %d", made, 1+len(tables))
	}

	// The cursor on disk holds every table's keys: the page commits take the whole
	// map under the lock, and a per-table copy would drop another table's page.
	reloaded := actionsConnector(t, svc)
	cursor := parseConnectorCursor(reloaded.CursorJSON)
	if len(cursor) != 6 {
		t.Fatalf("persisted cursor = %v, want 6 keys", cursor)
	}
	for _, table := range tables {
		found := 0
		for key := range cursor {
			if strings.Contains(key, "public."+table+":") {
				found++
			}
		}
		if found != 2 {
			t.Fatalf("%s keys in cursor = %d, want 2 (%v)", table, found, cursor)
		}
	}
}

// TestScanConnectorTablesParallelStopsAtATableBoundary pins the budget under
// concurrency: with one document of budget and two workers, exactly one table
// publishes and the rest are deferred — the overshoot is bounded by the workers
// already in flight, never by the loop's own curiosity.
func TestScanConnectorTablesParallelStopsAtATableBoundary(t *testing.T) {
	svc, stub := parallelService(t, 2, 1)
	tables := []string{"orders", "customers", "invoices"}
	parallelRows(stub, tables, 1)

	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Both workers are already in flight before the first one reports, so exactly two
	// tables publish: the overshoot is bounded by the width, and the deferred tables
	// stop at the next boundary rather than in the middle of a table.
	if stats.Added != 2 {
		t.Fatalf("added = %d, want the two tables already in flight", stats.Added)
	}
	deferred := connectorTablesWithStatus(stats.Tables, connectorTableDeferred)
	if deferred != 1 {
		t.Fatalf("deferred = %d of %v, want 1", deferred, stats.Tables)
	}
	if stats.Budget != 1 {
		t.Fatalf("budget echoed = %d, want 1", stats.Budget)
	}
}

// TestScanConnectorTablesParallelReportsPartial: one broken table must not turn the
// healthy ones red, and it must not be silently dropped either.
func TestScanConnectorTablesParallelReportsPartial(t *testing.T) {
	svc, stub := parallelService(t, 3, 50)
	tables := []string{"orders", "customers", "invoices"}
	parallelRows(stub, tables, 1)
	stub.listErrs["customers"] = context.DeadlineExceeded

	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("a partial run is not a run-level error: %v", err)
	}
	if !stats.Partial || len(stats.Failures) != 1 || !strings.Contains(stats.Failures[0], "customers") {
		t.Fatalf("partial = %v, failures = %v", stats.Partial, stats.Failures)
	}
	if stats.Added != 2 {
		t.Fatalf("added = %d, want the two healthy tables", stats.Added)
	}
	status := map[string]string{}
	for _, row := range stats.Tables {
		status[row.Table] = row.Status
	}
	if status["customers"] != connectorTableFailed || status["orders"] != connectorTableOK || status["invoices"] != connectorTableOK {
		t.Fatalf("statuses = %v", status)
	}
}

// TestScanConnectorTablesParallelAllTablesFailIsARunError: when no table could be
// read the run fails, and the cause stays unwrappable so a cancelled run is still
// recognizable as cancelled.
func TestScanConnectorTablesParallelAllTablesFailIsARunError(t *testing.T) {
	svc, stub := parallelService(t, 3, 50)
	tables := []string{"orders", "customers"}
	parallelRows(stub, tables, 1)
	stub.listErrs["orders"] = context.Canceled
	stub.listErrs["customers"] = context.Canceled

	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
	_, err := svc.syncConnectorOnce(context.Background(), c)
	if err == nil {
		t.Fatal("a run that read nothing must fail")
	}
	if !strings.Contains(err.Error(), "orders") || !strings.Contains(err.Error(), "customers") {
		t.Fatalf("aggregate error must name every failed table: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("aggregate error lost its cause: %v", err)
	}
}

// TestScanConnectorTablesSerialIsTheSameRun is the "width changes the clock, not
// the readings" check: the same dataset scanned at width 1 and width 4 produces the
// same detail rows and the same totals.
func TestScanConnectorTablesSerialIsTheSameRun(t *testing.T) {
	tables := []string{"orders", "customers", "invoices"}
	run := func(width int) *connectorRunStats {
		svc, stub := parallelService(t, width, 50)
		parallelRows(stub, tables, 2)
		c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
		stats, err := svc.syncConnectorOnce(context.Background(), c)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		return stats
	}
	serial := run(1)
	wide := run(4)
	if serial.Added != wide.Added || serial.Changed != wide.Changed || serial.Deleted != wide.Deleted {
		t.Fatalf("totals differ: serial %+v vs wide %+v", serial, wide)
	}
	if len(serial.Tables) != len(wide.Tables) {
		t.Fatalf("detail rows differ: %d vs %d", len(serial.Tables), len(wide.Tables))
	}
	for i := range serial.Tables {
		a, b := serial.Tables[i], wide.Tables[i]
		if a.Table != b.Table || a.Status != b.Status || a.Added != b.Added || a.Rows != b.Rows || a.Pages != b.Pages {
			t.Fatalf("row %d differs: %+v vs %+v", i, a, b)
		}
	}
	// The width itself is the one field that must differ: a reader of the detail has
	// to be able to tell a slow source from a serial deployment (doc/410 §5.7). Three
	// tables at width four is three at once, not four — the reading describes the run.
	if serial.ParallelTables != 1 || wide.ParallelTables != 3 {
		t.Fatalf("reported widths = %d / %d, want 1 / 3", serial.ParallelTables, wide.ParallelTables)
	}
}

// TestConnectorDetailReportsTheWidthItUsed pins the reading, not the mechanism: the
// `parallel` block is absent on a serial run (so absence means "one at a time",
// exactly as an absent `budget` means "nothing was deferred") and present with the
// width actually used when the run went wider than its plan's table count.
func TestConnectorDetailReportsTheWidthItUsed(t *testing.T) {
	tables := []string{"orders", "customers"}
	detail := func(width int) map[string]any {
		svc, stub := parallelService(t, width, 50)
		parallelRows(stub, tables, 1)
		c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
		stats, err := svc.syncConnectorOnce(context.Background(), c)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(connectorRunDetail(stats)), &out); err != nil {
			t.Fatalf("detail is not JSON: %v", err)
		}
		return out
	}
	if _, ok := detail(1)["parallel"]; ok {
		t.Fatal("a serial run carries a parallel block: absence has to mean one at a time")
	}
	block, _ := detail(8)["parallel"].(map[string]any)
	if block == nil || block["tables"] != float64(2) {
		// Two tables at width eight is two at once — the reading describes the run,
		// not the deployment's cap.
		t.Fatalf("parallel block = %v, want {tables: 2}", block)
	}
}

// overlapGate is how these tests show a width without `-race` (unavailable on this
// workstation: it needs cgo and a compiler). Two tables are only both "in flight" if
// the scan really started the second one before the first returned, so the first
// table's read blocks until `width` tables have arrived — a serial run never gets
// the second arrival and is released by the deadline instead, with a maximum of one.
type overlapGate struct {
	mu      sync.Mutex
	width   int
	live    int
	max     int
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func newOverlapGate(width int) *overlapGate {
	g := &overlapGate{width: width, arrived: make(chan struct{}, 16), release: make(chan struct{})}
	go func() {
		deadline := time.After(2 * time.Second)
	wait:
		for i := 0; i < g.width; i++ {
			select {
			case <-g.arrived:
			case <-deadline:
				break wait
			}
		}
		g.once.Do(func() { close(g.release) })
	}()
	return g
}

func (g *overlapGate) arrive() {
	g.mu.Lock()
	g.live++
	if g.live > g.max {
		g.max = g.live
	}
	g.mu.Unlock()
	select {
	case g.arrived <- struct{}{}:
	default:
	}
	<-g.release
	g.mu.Lock()
	g.live--
	g.mu.Unlock()
}

func (g *overlapGate) peak() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.max
}

// overlapStub is multiTableStub with a gate in front of the first page of each
// table. Every provider instance gets its own stub (as the real provider does), so
// the only thing shared is the read-only row map and the gate itself.
type overlapStub struct {
	*multiTableStub
	gate *overlapGate
}

func (o *overlapStub) List(ctx context.Context, spec map[string]any, cred map[string]string, after string) ([]connectorpkg.Entry, string, error) {
	if after == "" {
		o.gate.arrive()
	}
	return o.multiTableStub.List(ctx, spec, cred, after)
}

func overlapService(t *testing.T, width int, tables []string, gate *overlapGate) *Service {
	t.Helper()
	svc := newScanBatchTestService(t)
	svc.SetConnectorConfig(config.Connector{
		MaxConcurrent: 1, RunTimeoutSec: 60, MaxDocsPerRun: 50, MaxParallelTables: width,
	})
	template := newMultiTableStub()
	parallelRows(template, tables, 1)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Replace(func() connectorpkg.Provider {
		// Own stub, shared read-only rows: a shared stub would have two goroutines
		// appending to its `listed` slice.
		return &overlapStub{multiTableStub: &multiTableStub{rows: template.rows, listErrs: map[string]error{},
			shapes: template.shapes, absent: template.absent}, gate: gate}
	}, connectorpkg.Meta{Type: "postgresql", Label: "postgresql overlap stub"})
	seedScanBatchDataset(t, svc, "tenant-mt", "ds-mt")
	return svc
}

// TestScanConnectorTablesReadsTablesAtTheSameTime is the width's actual claim: at
// width 2 two tables are being read at once, and at width 1 never. The readings stay
// identical either way — that is what the serial test above pins — so this one only
// watches the clock-shaped fact.
func TestScanConnectorTablesReadsTablesAtTheSameTime(t *testing.T) {
	tables := []string{"orders", "customers"}
	for _, width := range []int{1, 2} {
		gate := newOverlapGate(width)
		svc := overlapService(t, width, tables, gate)
		c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON(tables...), "")
		stats, err := svc.syncConnectorOnce(context.Background(), c)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		if stats.Added != len(tables) {
			t.Fatalf("width %d added %d, want %d", width, stats.Added, len(tables))
		}
		for _, row := range stats.Tables {
			if row.Status != "ok" {
				t.Fatalf("width %d: table %s is %s", width, row.Table, row.Status)
			}
		}
		if got := gate.peak(); got != width {
			t.Fatalf("width %d saw %d tables in flight at once", width, got)
		}
	}
}

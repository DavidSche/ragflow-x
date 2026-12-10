package service

// Run budget and fairness tests (doc/410 §5.6).
//
// The three behaviours this file pins down are the three an operator notices when a
// database is too big for one run: the run stops at a table boundary, the tables it
// did not reach are named `deferred` rather than silently absent, and the next run
// starts with them.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

func ordersRow(pk string) connectorpkg.Entry {
	return connectorpkg.Entry{Key: pgKey("erp", "public", "orders", pk), Size: 10, Revision: "r-" + pk, MTime: time.Unix(0, 0).UTC()}
}

func budgetService(t *testing.T, maxDocs int) (*Service, *multiTableStub) {
	t.Helper()
	svc, stub := newMultiTableService(t)
	svc.SetConnectorConfig(config.Connector{MaxConcurrent: 1, RunTimeoutSec: 60, MaxDocsPerRun: maxDocs})
	return svc, stub
}

// TestConnectorRunTableOrderPutsTheBacklogFirst is the fairness rule itself: what
// the previous run could not finish leads, everything else keeps the spec's order.
func TestConnectorRunTableOrderPutsTheBacklogFirst(t *testing.T) {
	plan := []connectorTableRun{{Table: "a"}, {Table: "b"}, {Table: "c"}, {Table: "d"}}
	got := connectorRunTableOrder(plan, map[string]struct{}{"c": {}, "d": {}})
	want := []string{"c", "d", "a", "b"}
	for i, name := range want {
		if got[i].Table != name {
			t.Fatalf("order = %v, want %v", tablesOf(got), want)
		}
	}
	// A single table and an empty backlog are both no-ops: the schedule of a healthy
	// two-table binding must not change because a previous run happened to be partial.
	if same := connectorRunTableOrder([]connectorTableRun{{Table: "a"}}, map[string]struct{}{"a": {}}); len(same) != 1 {
		t.Fatalf("single table order = %+v", same)
	}
	if same := connectorRunTableOrder(plan, nil); len(same) != len(plan) || same[0].Table != "a" {
		t.Fatalf("nil backlog changed the order: %v", tablesOf(same))
	}
}

func tablesOf(plan []connectorTableRun) []string {
	out := make([]string, 0, len(plan))
	for _, run := range plan {
		out = append(out, run.Table)
	}
	return out
}

// TestConnectorRunStopsAtTheBudgetAndDefersTheRest is one run against three tables
// whose uploads exceed the budget: the first table publishes, the rest are named
// `deferred`, the run is `partial`, and the cursor holds no row of a table that never
// started (a phantom cursor entry would be treated as a deletion candidate later).
func TestConnectorRunStopsAtTheBudgetAndDefersTheRest(t *testing.T) {
	svc, stub := budgetService(t, 2)
	stub.rows["orders"] = []connectorpkg.Entry{ordersRow("1"), ordersRow("2")}
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	stub.rows["invoices"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "invoices", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !stats.Partial {
		t.Fatalf("a run that skipped two tables must be partial: %+v", stats)
	}
	if stats.Added != 2 || stats.Failed != 0 {
		t.Fatalf("added = %d failed = %d, want 2 and 0", stats.Added, stats.Failed)
	}
	if len(stats.Tables) != 3 {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	if stats.Tables[0].Status != connectorTableOK || stats.Tables[0].Added != 2 {
		t.Fatalf("first table = %+v", stats.Tables[0])
	}
	for _, row := range stats.Tables[1:] {
		if row.Status != connectorTableDeferred || row.Added != 0 || row.Pages != 0 {
			t.Fatalf("table %s = %+v, want deferred and untouched", row.Table, row)
		}
	}
	// Only the table that ran was scanned: deferral is a decision, not a read that
	// was thrown away.
	if len(stub.listed) != 1 || stub.listed[0] != "orders" {
		t.Fatalf("listed = %v, want only orders", stub.listed)
	}

	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	cursor := parseConnectorCursor(persisted.CursorJSON)
	if len(cursor) != 2 {
		t.Fatalf("cursor = %v, want exactly the two published rows", cursor)
	}

	var detail struct {
		Budget struct {
			MaxDocsPerRun int `json:"max_docs_per_run"`
			Published     int `json:"published"`
			Deferred      int `json:"deferred_tables"`
		} `json:"budget"`
		Tables []struct {
			Table  string `json:"table"`
			Status string `json:"status"`
		} `json:"tables"`
	}
	if err := json.Unmarshal([]byte(connectorRunDetail(stats)), &detail); err != nil {
		t.Fatalf("detail json: %v", err)
	}
	if detail.Budget.MaxDocsPerRun != 2 || detail.Budget.Published != 2 || detail.Budget.Deferred != 2 {
		t.Fatalf("budget block = %+v", detail.Budget)
	}
	if len(detail.Tables) != 3 || detail.Tables[2].Status != connectorTableDeferred {
		t.Fatalf("detail tables = %+v", detail.Tables)
	}
}

// TestConnectorBacklogTablesReadsThePreviousRun: the backlog is the previous run's
// own `deferred`/`missing` rows, and a run with no predecessor is empty rather than
// an error.
func TestConnectorBacklogTablesReadsThePreviousRun(t *testing.T) {
	svc, _ := budgetService(t, 100)
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")
	ctx := context.Background()

	if got := svc.connectorBacklogTables(ctx, c); len(got) != 0 {
		t.Fatalf("no run yet, backlog = %v", got)
	}

	detail := `{"tables":[{"table":"orders","status":"ok"},{"table":"customers","status":"deferred"},` +
		`{"table":"invoices","status":"missing"}]}`
	run := &model.ConnectorRun{
		ID: "run-backlog", ConnectorID: c.ID, TenantID: c.TenantID, Trigger: "manual",
		TriggeredBy: "u", Status: model.ConnectorRunStatusPartial, DetailJSON: detail,
	}
	if err := svc.Store.CreateConnectorRun(ctx, run); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	got := svc.connectorBacklogTables(ctx, c)
	if _, ok := got["orders"]; ok {
		t.Fatalf("a healthy table must not lead the next run: %v", got)
	}
	if _, ok := got["customers"]; !ok {
		t.Fatalf("deferred table missing from backlog: %v", got)
	}
	if _, ok := got["invoices"]; !ok {
		t.Fatalf("missing table missing from backlog: %v", got)
	}
}

// TestConnectorNextRunFinishesWhatTheBudgetLeft: the run after a budget-limited one
// starts with the deferred tables, so a database that never fits one run is still
// read end to end instead of re-reading the same head forever.
func TestConnectorNextRunFinishesWhatTheBudgetLeft(t *testing.T) {
	svc, stub := budgetService(t, 2)
	stub.rows["orders"] = []connectorpkg.Entry{ordersRow("1"), ordersRow("2")}
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	stub.rows["invoices"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "invoices", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")
	ctx := context.Background()

	first, err := svc.syncConnectorOnce(ctx, c)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if !first.Partial {
		t.Fatalf("first run should be partial: %+v", first)
	}
	// Persist the run the way the worker does, because the second run's order is read
	// from this row's detail_json.
	run := &model.ConnectorRun{
		ID: "run-first", ConnectorID: c.ID, TenantID: c.TenantID, Trigger: "manual",
		TriggeredBy: "u", Status: model.ConnectorRunStatusPartial, DetailJSON: connectorRunDetail(first),
	}
	if err := svc.Store.CreateConnectorRun(ctx, run); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	// A bigger budget on the next run is the operator's answer to a partial run.
	// The connector is re-read from the store first: the worker always runs the row it
	// just loaded, and the first run's cursor lives in that row.
	stub.listed = nil
	svc.SetConnectorConfig(config.Connector{MaxConcurrent: 1, RunTimeoutSec: 60, MaxDocsPerRun: 100})
	reloaded, err := svc.Store.GetConnector(ctx, c.TenantID, c.ID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	second, err := svc.syncConnectorOnce(ctx, reloaded)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if second.Partial || second.Failed != 0 {
		t.Fatalf("second run should be healthy: %+v", second)
	}
	want := []string{"customers", "invoices", "orders"}
	if len(stub.listed) != 3 {
		t.Fatalf("listed = %v, want %v", stub.listed, want)
	}
	for i, name := range want {
		if stub.listed[i] != name {
			t.Fatalf("scan order = %v, want %v (backlog first)", stub.listed, want)
		}
	}
	// The already-published table was re-read and skipped, not re-uploaded: the
	// unchanged count is the reading that says the budget went to the tables that
	// needed it.
	if second.Added != 2 || second.Unchanged != 2 {
		t.Fatalf("added = %d unchanged = %d, want 2 and 2 (customers+invoices added, orders unchanged)", second.Added, second.Unchanged)
	}
}

// TestConnectorRunSaysMissingWhereTheBudgetWouldSayDeferred: a gone table costs
// nothing to scan, so it must be reported as `missing` even in a run whose budget is
// already spent. Reporting it as `deferred` would read as "wait for a bigger budget"
// when the truth is "this table is not there any more" (doc/410 §3.4, §5.6).
func TestConnectorRunSaysMissingWhereTheBudgetWouldSayDeferred(t *testing.T) {
	svc, stub := budgetService(t, 1)
	stub.absent["customers"] = true
	stub.rows["orders"] = []connectorpkg.Entry{ordersRow("1"), ordersRow("2")}
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	stub.rows["invoices"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "invoices", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(stats.Tables) != 3 {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	byTable := map[string]connectorTableRunStats{}
	for _, row := range stats.Tables {
		byTable[row.Table] = row
	}
	// orders overshoots the budget by itself: a table boundary is the only safe place
	// to stop, so one big table is allowed to exceed it (doc/410 §5.6).
	if got := byTable["orders"]; got.Status != connectorTableOK || got.Added != 2 {
		t.Fatalf("orders = %+v, want ok with both rows published", got)
	}
	if got := byTable["customers"]; got.Status != connectorTableMissing {
		t.Fatalf("customers = %+v, want missing (the budget must not relabel it)", got)
	}
	if got := byTable["invoices"]; got.Status != connectorTableDeferred || got.Pages != 0 {
		t.Fatalf("invoices = %+v, want deferred and unread", got)
	}
}

// TestConnectorRunWithEveryTableGoneFailsAndSaysWhy: a binding whose tables all
// vanished from the source read nothing at all. That is a failed run — silence would
// look like a healthy sync — and the message has to name the count, or the operator
// goes looking at the budget knob instead of the source.
func TestConnectorRunWithEveryTableGoneFailsAndSaysWhy(t *testing.T) {
	svc, stub := budgetService(t, 100)
	for _, name := range []string{"orders", "customers", "invoices"} {
		stub.absent[name] = true
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err == nil {
		t.Fatalf("a run that read no table must fail: %+v", stats)
	}
	if !strings.Contains(err.Error(), errConnectorNothingRead) {
		t.Fatalf("error = %q, want it to name %q", err, errConnectorNothingRead)
	}
	if !strings.Contains(err.Error(), "3 of 3 tables missing") {
		t.Fatalf("error = %q, want the missing count", err)
	}
	for _, row := range stats.Tables {
		if row.Status != connectorTableMissing {
			t.Fatalf("table %s = %+v, want missing", row.Table, row)
		}
	}
	// Frozen, not retired: the documents of a vanished table are kept (doc/410 §3.4).
	if stats.Deleted != 0 || stats.Failed != 0 {
		t.Fatalf("deleted = %d failed = %d, want 0 and 0", stats.Deleted, stats.Failed)
	}
}

// TestConnectorRunDetailOmitsTheBudgetWhenNothingWasDeferred: the budget block is
// news only when a run stopped early. Writing `budget: {max: 50000, deferred_tables: 0}`
// onto every run would make the run detail shout about a limit nobody reached.
func TestConnectorRunDetailOmitsTheBudgetWhenNothingWasDeferred(t *testing.T) {
	healthy := &connectorRunStats{
		Budget: 50000,
		Tables: []connectorTableRunStats{{Table: "orders", Status: connectorTableOK, Added: 1}},
	}
	var detail map[string]json.RawMessage
	if err := json.Unmarshal([]byte(connectorRunDetail(healthy)), &detail); err != nil {
		t.Fatalf("detail json: %v", err)
	}
	if _, ok := detail["budget"]; ok {
		t.Fatalf("healthy run carries a budget block: %s", detail["budget"])
	}

	stopped := &connectorRunStats{
		Budget:  2,
		Partial: true,
		Tables: []connectorTableRunStats{
			{Table: "orders", Status: connectorTableOK, Added: 2},
			{Table: "invoices", Status: connectorTableDeferred},
		},
	}
	if err := json.Unmarshal([]byte(connectorRunDetail(stopped)), &detail); err != nil {
		t.Fatalf("detail json: %v", err)
	}
	if _, ok := detail["budget"]; !ok {
		t.Fatalf("a run that stopped at its budget must say so: %s", connectorRunDetail(stopped))
	}
}

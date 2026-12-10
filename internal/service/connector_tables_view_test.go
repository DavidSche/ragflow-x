package service

// The detail page's table view (doc/410 §8.4, §9.4): configured / pending_new /
// missing, each with the document count the decision behind it costs.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func seedLiveDoc(t *testing.T, svc *Service, connectorID, providerKey, state string) {
	t.Helper()
	if err := svc.Store.CreateIncrementalLedger(context.Background(), &model.IncrementalLedger{
		ID:        "led-" + connectorID + "-" + providerKey,
		TenantID:  "tenant-mt",
		DatasetID: "ds-mt",
		SourceKey: "connector:" + connectorID + ":" + providerKey,
		Revision:  1,
		Name:      providerKey,
		State:     state,
	}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
}

// TestConnectorTablesOverviewComposesTheThreeLists is the endpoint's whole job: the
// source's tables (with the binding's verdict on each), the ones it does not publish
// from, and the configured ones it no longer has.
func TestConnectorTablesOverviewComposesTheThreeLists(t *testing.T) {
	svc, stub := newMultiTableService(t)
	ctx := context.Background()
	// `invoices` is configured but gone from the source; `customers` is in the source
	// but not in the spec.
	stub.absent["invoices"] = true
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "invoices"), "")

	seedLiveDoc(t, svc, c.ID, pgKey("erp", "public", "orders", "1"), model.IncrementalStateActive)
	seedLiveDoc(t, svc, c.ID, pgKey("erp", "public", "orders", "2"), model.IncrementalStateActive)
	seedLiveDoc(t, svc, c.ID, pgKey("erp", "public", "invoices", "1"), model.IncrementalStateNeedsReview)
	// A third order was retired: its newest revision is a tombstone, so it owns nothing
	// and must not be counted as a document of `orders`.
	for _, rev := range []struct {
		id    string
		state string
	}{{"led-3-r1", model.IncrementalStateActive}, {"led-3-r2", model.IncrementalStateTombstone}} {
		revision := int64(1)
		if rev.id == "led-3-r2" {
			revision = 2
		}
		if err := svc.Store.CreateIncrementalLedger(ctx, &model.IncrementalLedger{
			ID: rev.id, TenantID: "tenant-mt", DatasetID: "ds-mt",
			SourceKey: "connector:" + c.ID + ":" + pgKey("erp", "public", "orders", "3"),
			Revision:  revision, Name: "orders__id=3.md", State: rev.state,
		}); err != nil {
			t.Fatalf("seed retired ledger: %v", err)
		}
	}

	view, err := svc.ConnectorTablesOverview(ctx, false, []string{"tenant-mt"}, c.ID)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(view.Items) != 2 {
		t.Fatalf("items = %+v, want orders and customers", view.Items)
	}
	orders, customers := view.Items[0], view.Items[1]
	if orders.Name != "orders" || !orders.Configured || orders.Drift != connectorTableDriftNone || orders.Docs != 2 {
		t.Fatalf("orders = %+v", orders)
	}
	if customers.Name != "customers" || customers.Configured || customers.Docs != 0 {
		t.Fatalf("customers = %+v", customers)
	}
	if len(view.PendingNew) != 1 || view.PendingNew[0] != "customers" {
		t.Fatalf("pending_new = %v, want [customers]", view.PendingNew)
	}
	if len(view.Missing) != 1 || view.Missing[0].Table != "invoices" || view.Missing[0].Docs != 1 {
		t.Fatalf("missing = %+v, want invoices with 1 live document", view.Missing)
	}
}

// TestConnectorTablesOverviewAttributesV1KeysToItsOneTable: a v1 binding's keys carry
// no table, so the count is the whole binding's — reported rather than left at zero,
// which would read as "this table published nothing".
func TestConnectorTablesOverviewAttributesV1KeysToItsOneTable(t *testing.T) {
	svc, _ := newMultiTableService(t)
	ctx := context.Background()
	spec := `{"host":"db.test","port":5432,"database":"erp","schema":"public","table":"orders",` +
		`"primary_key":["id"],"content_columns":["*"]}`
	c := seedMultiTableConnector(t, svc, "postgresql", spec, "")
	// The v1 key shape: provider, database, and nothing about the table.
	seedLiveDoc(t, svc, c.ID, "postgresql:erp:id=1.md", model.IncrementalStateActive)

	view, err := svc.ConnectorTablesOverview(ctx, false, []string{"tenant-mt"}, c.ID)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	// The stub schema has three tables; a v1 binding publishes from one of them, so the
	// other two are honestly `pending_new` (the truth about a single-table binding, and
	// the reason "adopt the rest" is a real feature request).
	if len(view.Items) != 3 {
		t.Fatalf("items = %+v", view.Items)
	}
	if !view.Items[0].Configured || view.Items[0].Docs != 1 {
		t.Fatalf("orders = %+v, want configured with the binding's single document", view.Items[0])
	}
	if len(view.PendingNew) != 2 {
		t.Fatalf("pending_new = %v, want customers and invoices", view.PendingNew)
	}
	if len(view.Missing) != 0 {
		t.Fatalf("missing = %+v, want none", view.Missing)
	}
}

// TestConnectorTablesOverviewReportsTheLastRunPerTable: the panel shows what the last
// run did with each table, so `deferred` and `failed` are readable without opening the
// run detail.
func TestConnectorTablesOverviewReportsTheLastRunPerTable(t *testing.T) {
	svc, _ := newMultiTableService(t)
	ctx := context.Background()
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if err := svc.Store.CreateConnectorRun(ctx, &model.ConnectorRun{
		ID: "run-tables", ConnectorID: c.ID, TenantID: c.TenantID, Trigger: "manual",
		TriggeredBy: "u", Status: model.ConnectorRunStatusPartial, CreatedAt: time.Now().UTC(),
		DetailJSON: `{"tables":[{"table":"orders","status":"ok","added":2},{"table":"customers","status":"deferred"}]}`,
	}); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	view, err := svc.ConnectorTablesOverview(ctx, false, []string{"tenant-mt"}, c.ID)
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	last := map[string]*connectorTableRunStats{}
	for _, item := range view.Items {
		last[item.Name] = item.LastRun
	}
	if last["orders"] == nil || last["orders"].Status != connectorTableOK || last["orders"].Added != 2 {
		t.Fatalf("orders last run = %+v", last["orders"])
	}
	if last["customers"] == nil || last["customers"].Status != connectorTableDeferred {
		t.Fatalf("customers last run = %+v", last["customers"])
	}
}

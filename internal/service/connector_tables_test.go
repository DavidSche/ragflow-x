package service

import (
	"context"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// discoveryStub is a provider that answers List/Download politely and, when
// `tables` is set, also offers discovery. It exists to pin the *service's* three
// answers to the same question (doc/409 T06): a provider that can discover, one
// that cannot, and one whose discovery read fails.
type discoveryStub struct {
	tables  []connectorpkg.TableInfo
	err     error
	specErr error
	specs   []map[string]any
}

func (d *discoveryStub) Type() string                      { return "discovery-stub" }
func (d *discoveryStub) ValidateSpec(map[string]any) error { return d.specErr }

func (d *discoveryStub) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

func (d *discoveryStub) List(context.Context, map[string]any, map[string]string, string) ([]connectorpkg.Entry, string, error) {
	return nil, "", nil
}

func (d *discoveryStub) Download(context.Context, map[string]any, map[string]string, string) ([]byte, error) {
	return nil, nil
}

func (d *discoveryStub) ListTables(_ context.Context, spec map[string]any, _ map[string]string) ([]connectorpkg.TableInfo, error) {
	d.specs = append(d.specs, spec)
	return d.tables, d.err
}

// plainStub is intentionally *not* a TableLister: a filesystem cannot enumerate
// tables, and the endpoint must say so instead of answering an empty list that
// reads like "this source has no tables". It does not embed discoveryStub for
// exactly that reason — an embedded ListTables would make it satisfy the
// interface by accident, which is how a fake stops proving the thing it names.
type plainStub struct{}

func (p *plainStub) Type() string                      { return "plain-stub" }
func (p *plainStub) ValidateSpec(map[string]any) error { return nil }

func (p *plainStub) Test(context.Context, map[string]any, map[string]string) error { return nil }

func (p *plainStub) List(context.Context, map[string]any, map[string]string, string) ([]connectorpkg.Entry, string, error) {
	return nil, "", nil
}

func (p *plainStub) Download(context.Context, map[string]any, map[string]string, string) ([]byte, error) {
	return nil, nil
}

func seedDiscoveryConnector(t *testing.T, svc *Service, id, provider, specJSON string) *model.Connector {
	t.Helper()
	c := &model.Connector{
		ID: id, TenantID: "tenant-discovery", Name: id, Provider: provider,
		AdapterKind: model.ConnectorAdapterNative, TargetDatasetID: "ds-discovery",
		SourceOwnershipKey: "discovery:tenant-dm:" + id, SpecJSON: specJSON,
		ScheduleKind: model.ConnectorScheduleManual, Enabled: true, Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector %s: %v", id, err)
	}
	return c
}

func newDiscoveryTestService(t *testing.T, withDiscovery bool) (*Service, *discoveryStub) {
	t.Helper()
	svc := newScanBatchTestService(t)
	svc.connectorRegistry = connectorpkg.NewRegistry()
	stub := &discoveryStub{}
	if withDiscovery {
		svc.connectorRegistry.Register(func() connectorpkg.Provider { return stub }, connectorpkg.Meta{
			Type: "discovery-stub", Label: "discovery stub",
		})
	} else {
		svc.connectorRegistry.Register(func() connectorpkg.Provider { return &plainStub{} }, connectorpkg.Meta{
			Type: "plain-stub", Label: "plain stub",
		})
	}
	return svc, stub
}

// TestListConnectorTablesPassesTheDiscoveredShapeThrough: the endpoint is a read of
// the stored spec, and what the provider found is what the wizard gets — columns in
// the source's own order, because that order is what a `content_columns: "*"`
// resolves to at scan time.
func TestListConnectorTablesPassesTheDiscoveredShapeThrough(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.tables = []connectorpkg.TableInfo{
		{Name: "kb_articles", Kind: "table", Columns: []connectorpkg.ColumnInfo{
			{Name: "id", Type: "integer"}, {Name: "title", Type: "text"},
		}},
		{Name: "kb_view", Kind: "view", Columns: []connectorpkg.ColumnInfo{{Name: "id", Type: "integer"}}},
	}
	seedDiscoveryConnector(t, svc, "conn-discover", "discovery-stub", `{"host":"db.internal","database":"kb","schema":"public"}`)

	tables, err := svc.ListConnectorTables(context.Background(), false, []string{"tenant-discovery"}, "conn-discover")
	if err != nil {
		t.Fatalf("ListConnectorTables: %v", err)
	}
	if len(tables) != 2 || tables[0].Name != "kb_articles" || tables[1].Kind != "view" {
		t.Fatalf("tables = %+v", tables)
	}
	if len(tables[0].Columns) != 2 || tables[0].Columns[1].Name != "title" {
		t.Fatalf("columns lost their order: %+v", tables[0].Columns)
	}
	// The spec the provider saw is the stored one, not something a caller could
	// hand in: discovery must not become a way to probe another database.
	if len(stub.specs) != 1 || stub.specs[0]["host"] != "db.internal" {
		t.Fatalf("provider spec = %+v, want the stored spec", stub.specs)
	}
}

// TestListConnectorTablesRefusesAProviderWithoutDiscovery: `ok == false` from the
// registry must be a documented 40333, not an empty 200. "This source cannot be
// enumerated" and "this source has no tables" are different sentences to an
// operator, and only one of them is true.
func TestListConnectorTablesRefusesAProviderWithoutDiscovery(t *testing.T) {
	svc, _ := newDiscoveryTestService(t, false)
	seedDiscoveryConnector(t, svc, "conn-plain", "plain-stub", `{"root":"/srv/kb"}`)

	_, err := svc.ListConnectorTables(context.Background(), false, []string{"tenant-discovery"}, "conn-plain")
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 400 || he.Code != 40333 {
		t.Fatalf("unsupported discovery = %v, want 400/40333", err)
	}
	if !strings.Contains(he.Message, "discovery") {
		t.Fatalf("message = %q, want it to name the missing capability", he.Message)
	}
}

// TestListConnectorTablesReportsAnUnreachableSourceByName: a source that cannot be
// read is 502/40332 and the sentence keeps the provider's own words, because that
// is where "no such table no_such_table" or "permission denied for schema public"
// lives — the two cases an operator has to tell apart.
func TestListConnectorTablesReportsAnUnreachableSourceByName(t *testing.T) {
	svc, stub := newDiscoveryTestService(t, true)
	stub.err = errTestDiscoveryUnreachable{}
	seedDiscoveryConnector(t, svc, "conn-unreachable", "discovery-stub", `{"host":"db.internal","database":"kb"}`)

	_, err := svc.ListConnectorTables(context.Background(), false, []string{"tenant-discovery"}, "conn-unreachable")
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != 502 || he.Code != 40332 {
		t.Fatalf("unreachable discovery = %v, want 502/40332", err)
	}
	if !strings.Contains(he.Message, "no_such_table") {
		t.Fatalf("message = %q, want the provider's own sentence naming the table", he.Message)
	}
}

type errTestDiscoveryUnreachable struct{}

func (errTestDiscoveryUnreachable) Error() string {
	return `ERROR: relation "no_such_table" does not exist (SQLSTATE 42P01)`
}

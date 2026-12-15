package service

// Multi-table connector tests (doc/410 §4, §5, §11).
//
// These drive the service's own layering — parse a v2 spec, plan one run per
// table, scan each against its own cursor slice — through a provider stub standing
// in for PostgreSQL. The stub builds its keys exactly the way the real provider
// does (`<dialect>:<database>:<schema.table>:<table>__<pk>.md`), because the key is
// the thing the whole design rests on: if the stub invented a friendlier key, the
// tests would pass while the product re-keyed a knowledge base.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/connectorid"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

// multiTableStub is a read-only database source with several tables. Its three
// knobs are the three things a run must survive: a table that fails, a table the
// source no longer has, and a shape that changed.
type multiTableStub struct {
	rows     map[string][]connectorpkg.Entry
	listErrs map[string]error
	shapes   map[string]string
	absent   map[string]bool
	listed   []string
	lastSpec map[string]any
}

func newMultiTableStub() *multiTableStub {
	return &multiTableStub{
		rows:     map[string][]connectorpkg.Entry{},
		listErrs: map[string]error{},
		shapes:   map[string]string{},
		absent:   map[string]bool{},
	}
}

func (m *multiTableStub) Type() string                      { return "postgresql" }
func (m *multiTableStub) ValidateSpec(map[string]any) error { return nil }

func (m *multiTableStub) Test(context.Context, map[string]any, map[string]string) error {
	return nil
}

// pgKey mirrors the real provider's key: the table path is in the middle, and the
// display name (the key's base) is `<table>__<pk>.md`.
func pgKey(database, schema, table, pk string) string {
	return "postgresql:" + database + ":" + schema + "." + table + ":" + table + "__id=" + pk + ".md"
}

func (m *multiTableStub) List(_ context.Context, spec map[string]any, _ map[string]string, after string) ([]connectorpkg.Entry, string, error) {
	table, _ := spec["table"].(string)
	if after == "" {
		m.listed = append(m.listed, table)
	}
	if err := m.listErrs[table]; err != nil {
		return nil, "", err
	}
	// The real provider fails a table the source no longer has, and an empty slice is
	// not the same thing: it hides exactly the failure that made a dropped table kill
	// the whole binding in production.
	if m.absent[table] {
		return nil, "", fmt.Errorf("table public.%s does not exist or is not visible to this user", table)
	}
	return m.rows[table], "", nil
}

func (m *multiTableStub) Download(_ context.Context, spec map[string]any, _ map[string]string, key string) ([]byte, error) {
	// The derived spec is what the provider acts on, so the test keeps the last one
	// it saw: a v2 run must hand it a `table_scope`, and a v1 run must not.
	m.lastSpec = spec
	return []byte("body of " + key), nil
}

func (m *multiTableStub) ListTables(context.Context, map[string]any, map[string]string) ([]connectorpkg.TableInfo, error) {
	out := make([]connectorpkg.TableInfo, 0, 4)
	for _, name := range []string{"orders", "customers", "invoices"} {
		if !m.absent[name] {
			// Real columns, because the static rules read them: a stub that listed bare
			// names would make every mapping look unmappable, and the adoption test would
			// pass for the wrong reason.
			out = append(out, connectorpkg.TableInfo{
				Name: name, Kind: "table", EstimatedRows: 3, PrimaryKey: []string{"id"},
				Columns: []connectorpkg.ColumnInfo{
					{Name: "id", Type: "integer"},
					{Name: "title", Type: "text"},
					{Name: "updated_at", Type: "timestamp"},
				},
			})
		}
	}
	return out, nil
}

func (m *multiTableStub) SchemaFingerprint(_ context.Context, spec map[string]any, _ map[string]string) (string, error) {
	table, _ := spec["table"].(string)
	// Same reason as List: a dropped table's columns cannot be read at all.
	if m.absent[table] {
		return "", fmt.Errorf("table public.%s does not exist or is not visible to this user", table)
	}
	if fp, ok := m.shapes[table]; ok {
		return fp, nil
	}
	return "schema/v1:" + table, nil
}

func newMultiTableService(t *testing.T) (*Service, *multiTableStub) {
	t.Helper()
	svc := newScanBatchTestService(t)
	stub := newMultiTableStub()
	svc.connectorRegistry = connectorpkg.NewRegistry()
	svc.connectorRegistry.Replace(func() connectorpkg.Provider { return stub }, connectorpkg.Meta{
		Type: "postgresql", Label: "postgresql stub",
	})
	seedScanBatchDataset(t, svc, "tenant-mt", "ds-mt")
	return svc, stub
}

// multiTableSpecJSON is the v2 shape doc/410 §10.2 fixes: one connection, one entry
// per table, and nothing table-specific left at the top level.
func multiTableSpecJSON(tables ...string) string {
	entries := make([]string, 0, len(tables))
	for _, name := range tables {
		entries = append(entries, fmt.Sprintf(`{"table":%q,"primary_key":["id"],"content_columns":["*"]}`, name))
	}
	return `{"spec_version":2,"host":"db.test","port":5432,"database":"erp","schema":"public","username":"u","page_size":100,"tables":[` +
		strings.Join(entries, ",") + `]}`
}

func seedMultiTableConnector(t *testing.T, svc *Service, provider, specJSON, cursorJSON string) *model.Connector {
	t.Helper()
	credential, hasCred, _, err := svc.sealConnectorCredential(`{"password":"p"}`)
	if err != nil {
		t.Fatalf("seal credential: %v", err)
	}
	spec, perr := parseConnectorSpec(specJSON)
	if perr != nil {
		t.Fatalf("parse spec: %v", perr)
	}
	c := &model.Connector{
		ID: "conn-mt", TenantID: "tenant-mt", Name: "erp", Provider: provider,
		AdapterKind: model.ConnectorAdapterNative, TargetDatasetID: "ds-mt",
		SourceOwnershipKey: connectorSourceOwnershipKey("tenant-mt", provider, "ds-mt", spec),
		SpecJSON:           specJSON, CredentialCrypted: credential, HasCredential: hasCred, CredentialVersion: 1,
		CursorJSON: cursorJSON, ScheduleKind: model.ConnectorScheduleManual, Enabled: true,
		Status: model.ConnectorStatusIdle,
	}
	if err := svc.Store.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	return c
}

// TestParseConnSpecReadsBothShapes is doc/410 §10.3's double read, including the
// two refusals: an unknown version and an empty table list are not "roughly v2".
func TestParseConnSpecReadsBothShapes(t *testing.T) {
	v1 := map[string]any{"database": "erp", "table": "orders", "primary_key": "id", "content_columns": "*"}
	cs, err := parseConnSpec("postgresql", v1)
	if err != nil {
		t.Fatalf("v1 parse: %v", err)
	}
	if cs.multiTable() || cs.Version != 1 || len(cs.Tables) != 1 || cs.Tables[0].Table != "orders" {
		t.Fatalf("v1 = %+v", cs)
	}
	if cs.Tables[0].Mapping.ContentAll != true || len(cs.Tables[0].Mapping.PrimaryKey) != 1 {
		t.Fatalf("v1 mapping = %+v", cs.Tables[0].Mapping)
	}

	// `tables[]` without a version marker is still v2: the migration writes only the
	// array, and a spec that needs a second field to be read is a spec that can be
	// half-written.
	raw := `{"host":"db.test","database":"erp","schema":"public","tables":[` +
		`{"table":"orders","primary_key":"id, tenant_id","content_columns":["*"]},` +
		`{"table":"customers","primary_key":["id"],"content_all":true,"soft_delete_column":"deleted_at","soft_delete_values":"1,true"}]}`
	spec := mustSpec(t, raw)
	cs, err = parseConnSpec("postgresql", spec)
	if err != nil {
		t.Fatalf("v2 parse: %v", err)
	}
	if !cs.multiTable() || len(cs.Tables) != 2 {
		t.Fatalf("v2 = %+v", cs)
	}
	if _, ok := cs.Conn["tables"]; ok {
		t.Fatal("tables[] must not be part of the connection half")
	}
	if got := cs.Tables[0].Mapping.PrimaryKey; len(got) != 2 || got[1] != "tenant_id" {
		t.Fatalf("comma primary_key = %v, want it split", got)
	}
	if got := cs.Tables[1].Mapping.SoftDeleteValues; len(got) != 2 || got[1] != "true" {
		t.Fatalf("soft_delete_values = %v", got)
	}

	for name, tc := range map[string]struct {
		raw  string
		code int
	}{
		"unknown version": {`{"spec_version":3,"database":"erp"}`, 40348},
		"empty tables":    {`{"spec_version":2,"database":"erp","tables":[]}`, 40341},
		"duplicate table": {`{"spec_version":2,"database":"erp","tables":[{"table":"a"},{"table":"a"}]}`, 40333},
		"version on rest": {`{"spec_version":2,"url":"http://x"}`, 40348},
	} {
		provider := "postgresql"
		if name == "version on rest" {
			provider = "rest"
		}
		_, perr := parseConnSpec(provider, mustSpec(t, tc.raw))
		he, ok := perr.(*httperr.Error)
		if !ok || he.Code != tc.code {
			t.Fatalf("%s: err = %v, want code %d", name, perr, tc.code)
		}
	}
}

// TestPlanCarriesTheTableIntoEveryField: the derived spec is what the provider
// reads, what the key is built from and what the cursor prefix owns. One table
// missing any of the three is a table whose documents land on another table's rows.
func TestPlanCarriesTheTableIntoEveryField(t *testing.T) {
	cs, err := parseConnSpec("postgresql", mustSpec(t, multiTableSpecJSON("orders", "customers")))
	if err != nil {
		t.Fatal(err)
	}
	plan := cs.plan("postgresql")
	if len(plan) != 2 || plan[0].Table != "orders" || plan[1].Table != "customers" {
		t.Fatalf("plan = %+v", plan)
	}
	if plan[0].KeyScope != "public.orders" || plan[0].Prefix != "postgresql:erp:public.orders:" {
		t.Fatalf("orders scope/prefix = %q / %q", plan[0].KeyScope, plan[0].Prefix)
	}
	if plan[0].Spec["table"] != "orders" || plan[0].Spec["table_scope"] != "public.orders" {
		t.Fatalf("derived spec = %+v", plan[0].Spec)
	}
	if plan[0].Spec["database"] != "erp" || plan[0].Spec["host"] != "db.test" {
		t.Fatalf("derived spec lost its connection half: %+v", plan[0].Spec)
	}
	if plan[0].Spec["page_size"] != float64(100) {
		t.Fatalf("derived spec lost page_size: %+v", plan[0].Spec)
	}
	if cs.Tables[0].Mapping.PrimaryKey[0] != "id" || !cs.Tables[0].Mapping.ContentAll {
		t.Fatalf("mapping must survive the round trip: %+v", cs.Tables[0].Mapping)
	}

	// MySQL has no schema inside a database: its scope is the table alone.
	mysql := mustSpec(t, `{"spec_version":2,"database":"erp","tables":[{"table":"orders","primary_key":["id"]}]}`)
	cs, err = parseConnSpec("mysql", mysql)
	if err != nil {
		t.Fatal(err)
	}
	if got := cs.plan("mysql")[0]; got.KeyScope != "orders" || got.Prefix != "mysql:erp:orders:" {
		t.Fatalf("mysql scope/prefix = %q / %q", got.KeyScope, got.Prefix)
	}

	// A v1 spec plans exactly one run over the untouched spec, with no prefix: the
	// whole cursor is that connector's, which is what it always was.
	v1 := mustSpec(t, `{"database":"erp","table":"orders","primary_key":["id"]}`)
	cs, err = parseConnSpec("postgresql", v1)
	if err != nil {
		t.Fatal(err)
	}
	only := cs.plan("postgresql")
	if len(only) != 1 || only[0].Prefix != "" || only[0].KeyScope != "" || only[0].Table != "" {
		t.Fatalf("v1 plan = %+v", only)
	}
	if only[0].Spec["table"] != "orders" {
		t.Fatalf("v1 plan must pass the stored spec through unchanged: %+v", only[0].Spec)
	}
}

func TestCursorSliceAndFingerprintFold(t *testing.T) {
	cursor := map[string]string{
		"postgresql:erp:public.orders:orders__id=1.md":       "r1",
		"postgresql:erp:public.orders:orders__id=2.md":       "r2",
		"postgresql:erp:public.customers:customers__id=9.md": "r9",
	}
	got := cursorSliceOf(cursor, "postgresql:erp:public.orders:")
	if len(got) != 2 || got[0] != "postgresql:erp:public.orders:orders__id=1.md" {
		t.Fatalf("orders slice = %v", got)
	}
	if all := cursorSliceOf(cursor, ""); len(all) != 3 {
		t.Fatalf("empty prefix must mean the whole cursor, got %v", all)
	}

	// The fold must not depend on map order, and it must change when any one table
	// changes: that is the whole reason it can stand in for per-table columns.
	a := connectorFoldFingerprints(map[string]string{"a": "f1", "b": "f2"})
	b := connectorFoldFingerprints(map[string]string{"b": "f2", "a": "f1"})
	c := connectorFoldFingerprints(map[string]string{"a": "f1", "b": "f3"})
	if a != b || a == c {
		t.Fatalf("fold = %q / %q / %q", a, b, c)
	}
	// Length prefixes: `ab`+`c` must not collide with `a`+`bc`.
	if connectorFoldFingerprints(map[string]string{"ab": "c"}) == connectorFoldFingerprints(map[string]string{"a": "bc"}) {
		t.Fatal("fold is ambiguous")
	}
}

// TestSyncMultiTableWritesPerTableKeysAndDetail is the P3 acceptance in one run:
// two tables, both read, two key families, two detail rows, one cursor that keeps
// them apart.
func TestSyncMultiTableWritesPerTableKeysAndDetail(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "orders", "2"), Size: 11, Revision: "r2", MTime: time.Unix(0, 0).UTC()},
	}
	// The same primary key in another table: the case that motivates the whole
	// change. Without the table in the key these two documents collide.
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 12, Revision: "c1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if stats.Partial || stats.Failed != 0 {
		t.Fatalf("healthy run must not be partial: %+v", stats)
	}
	if stats.Added != 3 {
		t.Fatalf("added = %d, want 3 (2 orders + 1 customers)", stats.Added)
	}
	if len(stats.Tables) != 2 || stats.Tables[0].Table != "orders" || stats.Tables[1].Table != "customers" {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	if stats.Tables[0].Added != 2 || stats.Tables[1].Added != 1 || stats.Tables[0].Status != connectorTableOK {
		t.Fatalf("per-table rows = %+v", stats.Tables)
	}
	if stub.listed[0] != "orders" || stub.listed[1] != "customers" {
		t.Fatalf("scan order = %v, want the spec's order", stub.listed)
	}
	if stub.lastSpec["table_scope"] != "public.customers" {
		t.Fatalf("provider must receive the table scope, got %v", stub.lastSpec)
	}

	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	cursor := parseConnectorCursor(persisted.CursorJSON)
	for _, key := range []string{
		pgKey("erp", "public", "orders", "1"), pgKey("erp", "public", "orders", "2"),
		pgKey("erp", "public", "customers", "1"),
	} {
		if cursor[key] == "" {
			t.Fatalf("cursor lost %s: %v", key, cursor)
		}
	}
	detail := connectorRunDetail(stats)
	var decoded struct {
		Tables []struct {
			Table  string `json:"table"`
			Status string `json:"status"`
			Added  int    `json:"added"`
		} `json:"tables"`
	}
	if err := json.Unmarshal([]byte(detail), &decoded); err != nil {
		t.Fatalf("detail json: %v (%s)", err, detail)
	}
	if len(decoded.Tables) != 2 || decoded.Tables[1].Table != "customers" || decoded.Tables[1].Added != 1 {
		t.Fatalf("detail tables = %+v", decoded.Tables)
	}
}

// TestSyncMultiTableIsolatesOneFailedTable: a table whose read fails leaves the run
// `partial`, not `failed`, and does not stop the tables after it (doc/410 §4.8).
func TestSyncMultiTableIsolatesOneFailedTable(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	stub.listErrs["customers"] = errors.New(`ERROR: permission denied for table customers (SQLSTATE 42501)`)
	customersKey := pgKey("erp", "public", "customers", "7")
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"),
		mustCursorJSON(map[string]string{customersKey: "c7"}))

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("one broken table must not fail the run: %v", err)
	}
	if !stats.Partial {
		t.Fatalf("stats must be partial: %+v", stats)
	}
	if stats.Added != 1 {
		t.Fatalf("the healthy table must still publish: %+v", stats)
	}
	if stats.Tables[0].Status != connectorTableOK || stats.Tables[1].Status != connectorTableFailed {
		t.Fatalf("table statuses = %+v", stats.Tables)
	}
	if !strings.Contains(stats.Tables[1].Error, "permission denied") {
		t.Fatalf("failed table must keep the provider's sentence: %q", stats.Tables[1].Error)
	}
	if len(stats.Failures) == 0 || !strings.Contains(stats.Failures[0], "customers") {
		t.Fatalf("failures must name the table: %v", stats.Failures)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parseConnectorCursor(persisted.CursorJSON)[customersKey] != "c7" {
		t.Fatalf("a failed table's cursor must be left where it was: %s", persisted.CursorJSON)
	}
}

// TestSyncMultiTableFreezesAMissingTable: a table the source no longer has is not a
// deletion (doc/410 §3.4). Its documents stay, its cursor stays, and the run says
// which table went missing instead of silently scanning one table fewer.
func TestSyncMultiTableFreezesAMissingTable(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.absent["customers"] = true
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	goneKey := pgKey("erp", "public", "customers", "7")
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"),
		mustCursorJSON(map[string]string{goneKey: "c7"}))

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(stats.Tables) != 2 || stats.Tables[1].Status != connectorTableMissing {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	if stats.Deleted != 0 || !stats.Partial {
		t.Fatalf("missing table must freeze and mark the run partial: %+v", stats)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parseConnectorCursor(persisted.CursorJSON)[goneKey] != "c7" {
		t.Fatalf("frozen table's cursor must survive: %s", persisted.CursorJSON)
	}
}

// TestSyncV1KeepsItsKeys: the v1 path is frozen by contract (doc/410 §11.1), so the
// key must stay `postgresql:<db>:id=<n>.md` and the detail must still carry one row.
func TestSyncV1KeepsItsKeys(t *testing.T) {
	svc, stub := newMultiTableService(t)
	key := "postgresql:erp:id=7.md"
	stub.rows["orders"] = []connectorpkg.Entry{{Key: key, Size: 10, Revision: "r7", MTime: time.Unix(0, 0).UTC()}}
	spec := `{"host":"db.test","database":"erp","schema":"public","table":"orders","primary_key":["id"],"content_columns":["*"]}`
	c := seedMultiTableConnector(t, svc, "postgresql", spec, "")

	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("v1 sync: %v", err)
	}
	if stats.Added != 1 || len(stats.Tables) != 1 || stats.Tables[0].Table != "" {
		t.Fatalf("v1 stats = %+v", stats)
	}
	persisted, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parseConnectorCursor(persisted.CursorJSON)[key] != "r7" {
		t.Fatalf("v1 cursor = %s", persisted.CursorJSON)
	}
	if strings.Contains(persisted.CursorJSON, "orders__") {
		t.Fatalf("v1 must not acquire a table segment: %s", persisted.CursorJSON)
	}
	if _, ok := stub.lastSpec["table_scope"]; ok {
		t.Fatalf("a v1 run must not invent a table scope: %v", stub.lastSpec)
	}
}

// TestConnectorTablesBoundSeesTheOverlapAcrossVersions: two ownership keys can still
// name one table, and that is what 40346 exists for (doc/410 §4.4).
func TestConnectorTablesBoundSeesTheOverlapAcrossVersions(t *testing.T) {
	svc, _ := newMultiTableService(t)
	ctx := context.Background()
	seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")

	overlap := mustSpec(t, `{"host":"db.test","database":"erp","schema":"public","table":"orders","primary_key":["id"]}`)
	bound, err := svc.connectorTablesBound(ctx, "tenant-mt", "ds-mt", "postgresql", overlap, "")
	if err != nil || !bound {
		t.Fatalf("v1 table inside a v2 set = %v / %v, want bound", bound, err)
	}
	if bound, _ := svc.connectorTablesBound(ctx, "tenant-mt", "ds-mt", "postgresql", overlap, "conn-mt"); bound {
		t.Fatal("the connector's own row must not conflict with itself")
	}
	disjoint := mustSpec(t, `{"host":"db.test","database":"erp","schema":"public","table":"invoices","primary_key":["id"]}`)
	if bound, _ := svc.connectorTablesBound(ctx, "tenant-mt", "ds-mt", "postgresql", disjoint, ""); bound {
		t.Fatal("a table nobody reads must not conflict")
	}
	otherDB := mustSpec(t, `{"host":"db.test","database":"crm","schema":"public","table":"orders","primary_key":["id"]}`)
	if bound, _ := svc.connectorTablesBound(ctx, "tenant-mt", "ds-mt", "postgresql", otherDB, ""); bound {
		t.Fatal("the same table name in another database is another table")
	}
	// Same table, same database, different schema: another table again, because the
	// v2 key carries the schema.
	otherSchema := mustSpec(t, `{"host":"db.test","database":"erp","schema":"staging","table":"orders","primary_key":["id"]}`)
	if bound, _ := svc.connectorTablesBound(ctx, "tenant-mt", "ds-mt", "postgresql", otherSchema, ""); bound {
		t.Fatal("the same table name in another schema is another table")
	}
}

// TestCreateConnectorRefusesAnOverlappingTableSet drives the whole create path: the
// 409 has to arrive from CreateConnector, not only from the helper, or the guard
// exists in a function nobody calls.
func TestCreateConnectorRefusesAnOverlappingTableSet(t *testing.T) {
	svc, _ := newMultiTableService(t)
	ctx := context.Background()
	first, err := svc.CreateConnector(ctx, "tenant-mt", ConnectorCreateInput{
		Name: "erp", Provider: "postgresql", TargetDatasetID: "ds-mt",
		SpecJSON: multiTableSpecJSON("orders", "customers"), CredentialJSON: `{"password":"p"}`,
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	canonical := connectorid.CanonicalTarget("postgresql", mustSpec(t, multiTableSpecJSON("orders", "customers")))
	if !strings.Contains(canonical, "|tables=2:") {
		t.Fatalf("v2 canonical target = %q, want the table-set form", canonical)
	}
	if first.SourceOwnershipKey != connectorid.OwnershipKey("tenant-mt", "postgresql", "ds-mt", mustSpec(t, multiTableSpecJSON("orders", "customers"))) {
		t.Fatalf("stored ownership key = %q, want the canonical one", first.SourceOwnershipKey)
	}
	_, cerr := svc.CreateConnector(ctx, "tenant-mt", ConnectorCreateInput{
		Name: "erp-orders", Provider: "postgresql", TargetDatasetID: "ds-mt",
		SpecJSON:       `{"database":"erp","schema":"public","table":"orders","primary_key":["id"],"content_columns":["*"],"host":"db.test","username":"u"}`,
		CredentialJSON: `{"password":"p"}`,
	})
	he, ok := cerr.(*httperr.Error)
	if !ok || he.Status != 409 || he.Code != 40346 {
		t.Fatalf("overlapping create = %v, want 409/40346", cerr)
	}
	if !strings.Contains(he.Message, "orders") {
		t.Fatalf("message must name the table: %q", he.Message)
	}
}

// TestSyncMultiTableRefusesAShapeChangeUntilPreviewed pins the fail-closed fold:
// without a per-table fingerprint column, one table whose shape moved rejects the
// whole run, and only a human's preview lets the next run adopt it (doc/410 §4.9).
func TestSyncMultiTableRefusesAShapeChangeUntilPreviewed(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	stub.shapes["customers"] = "schema/v1:customers-moved"
	reloaded, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.syncConnectorOnce(context.Background(), reloaded); err == nil ||
		!strings.Contains(err.Error(), errConnectorSchemaDrift) {
		t.Fatalf("shape change = %v, want drift refusal", err)
	}

	preview, err := svc.PreviewConnector(context.Background(), false, []string{"tenant-mt"}, c.ID, 0, false)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.SchemaChanged {
		t.Fatal("preview must report the changed shape")
	}
	if len(preview.Tables) != 2 || preview.Tables[0].Table != "orders" || preview.Tables[1].Table != "customers" {
		t.Fatalf("preview tables = %+v", preview.Tables)
	}

	reloaded, err = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stats, serr := svc.syncConnectorOnce(context.Background(), reloaded)
	if serr != nil {
		t.Fatalf("sync after preview: %v", serr)
	}
	if stats.Partial {
		t.Fatalf("accepted shape must scan cleanly: %+v", stats)
	}
	after, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.SchemaFingerprint != preview.SchemaFingerprint {
		t.Fatalf("adopted fingerprint = %q, want the previewed %q", after.SchemaFingerprint, preview.SchemaFingerprint)
	}
	if after.SchemaPreviewFingerprint != "" {
		t.Fatalf("acceptance must clear the pending preview: %q", after.SchemaPreviewFingerprint)
	}
}

func mustSpec(t *testing.T, raw string) map[string]any {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatalf("spec %s: %v", raw, err)
	}
	return spec
}

// TestSyncMultiTableAsksForOnePreviewWhenATableDisappears pins the live bug this
// fixed: a configured table that the source no longer has folded as a *hard read
// error*, so every run died with "schema check failed: table ... does not exist"
// and the preview — the one act that could clear it — returned 502 for the same
// reason. The binding was stuck with no action an operator could take, and the
// `missing` freeze (doc/410 §3.4) could never be reached.
//
// A dropped table is a shape change like any other: it must ask for exactly one
// preview, and once accepted it must freeze that table while the rest scan.
func TestSyncMultiTableAsksForOnePreviewWhenATableDisappears(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	// The source drops the table: discovery stops listing it.
	stub.absent["customers"] = true
	reloaded, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, serr := svc.syncConnectorOnce(context.Background(), reloaded)
	if serr == nil || !strings.Contains(serr.Error(), errConnectorSchemaDrift) {
		t.Fatalf("dropped table = %v, want a drift refusal a preview can clear", serr)
	}
	if strings.Contains(serr.Error(), "does not exist") {
		t.Fatalf("the gate must not read the missing table's columns: %v", serr)
	}

	preview, err := svc.PreviewConnector(context.Background(), false, []string{"tenant-mt"}, c.ID, 0, false)
	if err != nil {
		t.Fatalf("preview of a binding with a dropped table: %v", err)
	}
	if !preview.SchemaChanged {
		t.Fatal("the dropped table must change the fold the operator is asked to accept")
	}

	reloaded, err = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stats, serr := svc.syncConnectorOnce(context.Background(), reloaded)
	if serr != nil {
		t.Fatalf("sync after preview: %v", serr)
	}
	if len(stats.Tables) != 2 || stats.Tables[0].Table != "orders" || stats.Tables[0].Status != connectorTableOK {
		t.Fatalf("the surviving table must still scan: %+v", stats.Tables)
	}
	if stats.Tables[1].Status != connectorTableMissing || stats.Deleted != 0 {
		t.Fatalf("the dropped table must freeze, not be deleted: %+v", stats.Tables)
	}

	// And it must stay accept: the next run folds the same marker, so the binding
	// does not ask again for a fact no one can change.
	reloaded, err = svc.Store.GetConnector(context.Background(), c.TenantID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, serr := svc.syncConnectorOnce(context.Background(), reloaded)
	if serr != nil {
		t.Fatalf("second run after accepting the drop: %v", serr)
	}
	if again.Tables[1].Status != connectorTableMissing {
		t.Fatalf("the marker must be stable run after run: %+v", again.Tables)
	}
}

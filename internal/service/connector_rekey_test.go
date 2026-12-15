package service

// Re-key tests (doc/410 §4.3, §12.3).
//
// The fixture is the real sequence the feature exists for: a v1 binding publishes
// documents whose keys carry no table, then its spec becomes table-scoped, and the old
// documents are suddenly not documents any current table prefix covers. The ledger rows
// here are produced by actual runs through the mock engine, not written by hand, because
// the question ("is this row a pre-table document?") is answered from what a run wrote.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const rekeyTenant = "tenant-mt"
const rekeyDataset = "ds-mt"
const rekeyConnector = "conn-mt"

// v1OrdersSpecJSON is the shape every database connector shipped with: one table, its
// mapping at the top level, and no identity information in the key.
func v1OrdersSpecJSON() string {
	return `{"host":"db.test","port":5432,"database":"erp","schema":"public",` +
		`"table":"orders","primary_key":["id"],"content_columns":["*"],` +
		`"username":"u","page_size":100}`
}

// v1Key is what the provider derived before the table segment existed:
// `<dialect>:<database>:<pk>.md`, with the document's name being its base.
func v1Key(pk string) string { return "postgresql:erp:id=" + pk + ".md" }

// v1Entry and v2Entry are the same row as each identity names it: the stub hands back
// whatever key the provider would have derived, so a run's ledger rows are the rows the
// production provider produces.
func v1Entry(pk string) connectorpkg.Entry {
	return connectorpkg.Entry{Key: v1Key(pk), Size: 10, Revision: "r" + pk, MTime: time.Unix(0, 0).UTC()}
}

func v2Entry(pk string) connectorpkg.Entry {
	return connectorpkg.Entry{Key: pgKey("erp", "public", "orders", pk), Size: 10, Revision: "r" + pk, MTime: time.Unix(0, 0).UTC()}
}

// seedRekeyFixture runs one v1 scan so the ledger holds real pre-table documents.
func seedRekeyFixture(t *testing.T, svc *Service, stub *multiTableStub, pks ...string) *model.Connector {
	t.Helper()
	rows := make([]connectorpkg.Entry, 0, len(pks))
	for _, pk := range pks {
		rows = append(rows, v1Entry(pk))
	}
	stub.rows["orders"] = rows
	c := seedMultiTableConnector(t, svc, "postgresql", v1OrdersSpecJSON(), "")
	stats, err := svc.syncConnectorOnce(context.Background(), c)
	if err != nil {
		t.Fatalf("v1 scan: %v", err)
	}
	if stats.Added != len(pks) {
		t.Fatalf("v1 scan added %d, want %d", stats.Added, len(pks))
	}
	return c
}

// adoptV2Spec is what the v2 wizard leaves behind: the same binding, its source rows
// unchanged, now read and named through table-scoped keys — and, because the shape it
// publishes through changed, a preview in which a human accepted that shape (doc/409
// T07). Skipping the preview would test a state the save path cannot produce.
func adoptV2Spec(t *testing.T, svc *Service, stub *multiTableStub, connectorID string, pks ...string) *model.Connector {
	t.Helper()
	ctx := context.Background()
	c, err := svc.Store.GetConnector(ctx, rekeyTenant, connectorID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	c.SpecJSON = multiTableSpecJSON("orders")
	if ok, uerr := svc.Store.UpdateConnector(ctx, c); uerr != nil || !ok {
		t.Fatalf("adopt v2 spec: ok=%v err=%v", ok, uerr)
	}
	rows := make([]connectorpkg.Entry, 0, len(pks))
	for _, pk := range pks {
		rows = append(rows, v2Entry(pk))
	}
	stub.rows["orders"] = rows
	if _, perr := svc.PreviewConnector(ctx, false, []string{rekeyTenant}, connectorID, len(pks)+1, false); perr != nil {
		t.Fatalf("accept the new shape: %v", perr)
	}
	reloaded, err := svc.Store.GetConnector(ctx, rekeyTenant, connectorID)
	if err != nil {
		t.Fatalf("reload updated connector: %v", err)
	}
	return reloaded
}

func rekeyLedger(t *testing.T, svc *Service) []model.IncrementalLedger {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(context.Background(), rekeyTenant, rekeyDataset)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	return rows
}

// liveLedgerKeys is every source key a reader can still reach: the only reading that
// answers "what does this dataset serve".
func liveLedgerKeys(rows []model.IncrementalLedger) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if connectorLedgerLive(row.State) {
			out = append(out, row.SourceKey)
		}
	}
	return out
}

// TestConnectorRekeyOffersAnUpgradeOnAV1Binding: the numbers exist before the spec
// changes, so an operator can see what a deliberate identity upgrade costs. Nothing is
// gated there — a v1 run keeps its own identity, and that is the whole point of not
// making this a migration.
func TestConnectorRekeyOffersAnUpgradeOnAV1Binding(t *testing.T) {
	svc, stub := newMultiTableService(t)
	c := seedRekeyFixture(t, svc, stub, "1", "2")

	preview, err := svc.ConnectorRekeyPreviewFor(context.Background(), false, []string{rekeyTenant}, c.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.NeedsRekey || preview.Required {
		t.Fatalf("v1 preview must offer, not require: %+v", preview)
	}
	if preview.WillTombstone != 2 || preview.WillPublish != 2 {
		t.Fatalf("counts = %d/%d, want 2/2", preview.WillTombstone, preview.WillPublish)
	}
	if preview.FromPrefix != "postgresql:erp:" {
		t.Fatalf("from prefix = %q", preview.FromPrefix)
	}
	if preview.ToPrefix != "postgresql:erp:public.orders:" {
		t.Fatalf("to prefix = %q", preview.ToPrefix)
	}
	if len(preview.Tables) != 1 || preview.Tables[0] != "orders" || !preview.Attributed {
		t.Fatalf("tables = %v attributed=%v", preview.Tables, preview.Attributed)
	}
	if len(preview.Sample) != 2 {
		t.Fatalf("sample = %+v", preview.Sample)
	}
	if preview.Sample[0].From != "postgresql:erp:id=1.md" ||
		preview.Sample[0].To != "postgresql:erp:public.orders:orders__id=1.md" {
		t.Fatalf("sample[0] = %+v", preview.Sample[0])
	}
	if preview.EstimatedUnsearchableSeconds != 0 {
		// No connector_run row exists: these tests drive syncConnectorOnce directly, and
		// the estimator reads completed runs. Zero therefore means "nothing to measure",
		// which is the honest answer here (the estimator itself is covered separately).
		t.Fatalf("estimate without a run row = %+v", preview)
	}
	if preview.ApprovedAt != nil {
		t.Fatalf("nobody approved anything yet: %+v", preview.ApprovedAt)
	}

	// The gate stays shut for a v1 binding: a single-table connector that has run since
	// before this release must keep running.
	pending, err := svc.connectorRekeyPending(context.Background(), c)
	if err != nil || pending {
		t.Fatalf("v1 binding must not be gated: pending=%v err=%v", pending, err)
	}
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("v1 run must stay allowed: %v", err)
	}
}

// TestConnectorRekeyGatesAV2SpecUntilApprovedThenMigrates walks the whole lifecycle:
// refuse, approve, retire-then-publish, and prove the second run has nothing left to do.
func TestConnectorRekeyGatesAV2SpecUntilApprovedThenMigrates(t *testing.T) {
	ctx := context.Background()
	svc, stub := newMultiTableService(t)
	c := seedRekeyFixture(t, svc, stub, "1", "2")
	c = adoptV2Spec(t, svc, stub, c.ID, "1", "2")

	preview, err := svc.ConnectorRekeyPreviewFor(ctx, false, []string{rekeyTenant}, c.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.NeedsRekey || !preview.Required {
		t.Fatalf("a v2 spec with old documents must require the approval: %+v", preview)
	}
	if preview.WillTombstone != 2 {
		t.Fatalf("will_tombstone = %d, want 2", preview.WillTombstone)
	}

	// The run refuses before it reads the source, so the operator's next click cannot
	// publish a second copy of every document.
	if _, err := svc.syncConnectorOnce(ctx, c); !isHTTPCode(err, 409, 40347) {
		t.Fatalf("ungated run err = %v, want 409/40347", err)
	}
	if pending, err := svc.connectorRekeyPending(ctx, c); err != nil || !pending {
		t.Fatalf("gate = %v/%v, want pending", pending, err)
	}
	if _, err := svc.ConnectorRekeyPreviewFor(ctx, false, []string{rekeyTenant}, "no-such-connector"); !isHTTPCode(err, 404, 40330) {
		t.Fatalf("unknown connector err = %v, want 404", err)
	}

	approved, err := svc.ConfirmConnectorRekey(ctx, false, []string{rekeyTenant}, c.ID, "user-1")
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if approved.ApprovedAt == nil || approved.Required || !approved.NeedsRekey {
		t.Fatalf("after approval = %+v", approved)
	}
	// Confirmation changes no ledger row: retiring belongs to the run that republishes.
	for _, key := range liveLedgerKeys(rekeyLedger(t, svc)) {
		if strings.Contains(key, "orders__") {
			t.Fatalf("confirmation must not publish: %q", key)
		}
	}
	// Idempotent: a retried click answers the same payload instead of 409.
	again, err := svc.ConfirmConnectorRekey(ctx, false, []string{rekeyTenant}, c.ID, "user-1")
	if err != nil || again.ApprovedAt == nil || again.WillTombstone != 2 {
		t.Fatalf("second confirm = %+v err=%v", again, err)
	}
	var audits []model.AuditLog
	audits, _, err = svc.Store.ListAudits(ctx, rekeyTenant, 1, 10, repository.AuditFilter{Action: "connector.rekey"})
	if err != nil || len(audits) != 1 {
		t.Fatalf("audit rows = %d err=%v, want exactly one", len(audits), err)
	}

	reloaded, err := svc.Store.GetConnector(ctx, rekeyTenant, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := svc.syncConnectorOnce(ctx, reloaded)
	if err != nil {
		t.Fatalf("approved run: %v", err)
	}
	if stats.Rekey == nil {
		t.Fatal("the migrating run must record a rekey block")
	}
	if stats.Rekey.Tombstoned != 2 || stats.Rekey.Published != 2 {
		t.Fatalf("rekey block = %+v, want 2 retired and 2 published", stats.Rekey)
	}
	if stats.Added != 2 || stats.Failed != 0 {
		t.Fatalf("run = %+v", stats)
	}
	live := liveLedgerKeys(rekeyLedger(t, svc))
	if len(live) != 2 {
		t.Fatalf("live documents = %v, want only the two new keys", live)
	}
	for _, key := range live {
		if !strings.HasPrefix(key, "connector:"+c.ID+":postgresql:erp:public.orders:orders__") {
			t.Fatalf("live document %q is under the old identity", key)
		}
	}

	// The approved run leaves nothing behind: one full scan, zero work, and no rekey
	// block on the run that follows (the block means "this run migrated", not "this
	// binding once did").
	after, err := svc.Store.GetConnector(ctx, rekeyTenant, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.syncConnectorOnce(ctx, after)
	if err != nil {
		t.Fatalf("second approved run: %v", err)
	}
	if second.Added != 0 || second.Changed != 0 || second.Deleted != 0 || second.Failed != 0 {
		t.Fatalf("second run = %+v, want a no-op", second)
	}
	if second.Rekey != nil {
		t.Fatalf("second run must not report a rekey: %+v", second.Rekey)
	}
	detail := connectorRunDetail(second)
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(detail), &decoded); err != nil {
		t.Fatalf("detail json: %v (%s)", err, detail)
	}
	if _, present := decoded["rekey"]; present {
		t.Fatalf("detail must omit rekey on a plain run: %s", detail)
	}
}

// TestConfirmConnectorRekeyNormalizesAV1Spec: approving a v1 binding is what makes its
// identity table-scoped. The spec is rewritten in the same write as the approval, and it
// keeps every connection field — the write says where documents go, not how to reach the
// database.
func TestConfirmConnectorRekeyNormalizesAV1Spec(t *testing.T) {
	ctx := context.Background()
	svc, stub := newMultiTableService(t)
	c := seedRekeyFixture(t, svc, stub, "1")

	if _, err := svc.ConfirmConnectorRekey(ctx, false, []string{rekeyTenant}, c.ID, ""); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	persisted, err := svc.Store.GetConnector(ctx, rekeyTenant, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.RekeyApprovedAt == nil {
		t.Fatal("approval timestamp missing")
	}
	spec, err := parseConnectorSpec(persisted.SpecJSON)
	if err != nil {
		t.Fatalf("normalized spec is not JSON: %v", err)
	}
	if _, ok := spec["spec_version"]; ok {
		t.Fatalf("the normalized spec must not gain a version marker: %s", persisted.SpecJSON)
	}
	if _, ok := spec["table"]; ok {
		t.Fatalf("the normalized spec must not keep a flat table: %s", persisted.SpecJSON)
	}
	tables, ok := spec["tables"].([]any)
	if !ok || len(tables) != 1 {
		t.Fatalf("tables = %v", spec["tables"])
	}
	for _, key := range []string{"host", "port", "database", "schema", "username", "page_size"} {
		if _, ok := spec[key]; !ok {
			t.Fatalf("normalized spec lost %q: %s", key, persisted.SpecJSON)
		}
	}
	entry, _ := tables[0].(map[string]any)
	if entry["table"] != "orders" {
		t.Fatalf("entry = %+v", entry)
	}
	if pk, ok := entry["primary_key"].([]any); !ok || len(pk) != 1 || pk[0] != "id" {
		t.Fatalf("primary_key did not move into the entry: %+v", entry)
	}

	// The source rows did not change; only the identity they are read through did.
	stub.rows["orders"] = []connectorpkg.Entry{v2Entry("1")}
	stats, err := svc.syncConnectorOnce(ctx, persisted)
	if err != nil {
		t.Fatalf("run after confirm: %v", err)
	}
	if stats.Rekey == nil || stats.Rekey.Tombstoned != 1 || stats.Rekey.Published != 1 {
		t.Fatalf("rekey = %+v, want one retired and one published", stats.Rekey)
	}
	for _, key := range liveLedgerKeys(rekeyLedger(t, svc)) {
		if !strings.Contains(key, ":public.orders:orders__") {
			t.Fatalf("live document %q is under the old identity", key)
		}
	}
}

// TestConfirmConnectorRekeyRefusesWhenNothingIsOld: approving a retirement of nothing
// would put an approval on a connector whose documents never move, and the next real
// change would then inherit it.
func TestConfirmConnectorRekeyRefusesWhenNothingIsOld(t *testing.T) {
	ctx := context.Background()
	svc, _ := newMultiTableService(t)
	seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")

	preview, err := svc.ConnectorRekeyPreviewFor(ctx, false, []string{rekeyTenant}, rekeyConnector)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.NeedsRekey || preview.Required || preview.WillTombstone != 0 {
		t.Fatalf("empty ledger must preview nothing: %+v", preview)
	}
	if _, err := svc.ConfirmConnectorRekey(ctx, false, []string{rekeyTenant}, rekeyConnector, ""); !isHTTPCode(err, 409, 40347) {
		t.Fatalf("confirm err = %v, want 409/40347", err)
	}
	persisted, err := svc.Store.GetConnector(ctx, rekeyTenant, rekeyConnector)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.RekeyApprovedAt != nil {
		t.Fatal("a refused confirmation must not record an approval")
	}
}

// TestConnectorRekeyLegacyKeyIsACoverageQuestion: a row counts as old only when no
// current table prefix covers it. That single rule has to answer for a v1 key, a renamed
// table, an already-migrated row and another connector's row — and it must not depend on
// a stored marker, because there is none (doc/410 §4.3).
func TestConnectorRekeyLegacyKeyIsACoverageQuestion(t *testing.T) {
	prefixes := []string{"postgresql:erp:public.orders:"}
	cases := []struct {
		name string
		row  model.IncrementalLedger
		key  string
		want bool
	}{
		{"v1", model.IncrementalLedger{SourceKey: "connector:conn-1:postgresql:erp:id=1.md"}, "postgresql:erp:id=1.md", true},
		{"renamed table", model.IncrementalLedger{SourceKey: "connector:conn-1:postgresql:erp:public.sales:sales__id=1.md"}, "postgresql:erp:public.sales:sales__id=1.md", true},
		{"v2 in place", model.IncrementalLedger{SourceKey: "connector:conn-1:postgresql:erp:public.orders:orders__id=1.md"}, "", false},
		{"other connector", model.IncrementalLedger{SourceKey: "connector:conn-2:postgresql:erp:id=1.md"}, "", false},
		{"other source", model.IncrementalLedger{SourceKey: "dataset:ds-1:postgresql:erp:id=1.md"}, "", false},
		{"empty key", model.IncrementalLedger{SourceKey: "connector:conn-1:"}, "", false},
		{"other provider", model.IncrementalLedger{SourceKey: "connector:conn-1:mysql:erp:orders:orders__id=1.md"}, "mysql:erp:orders:orders__id=1.md", true},
	}
	for _, tc := range cases {
		key, got := connectorRekeyLegacyKey("conn-1", prefixes, tc.row)
		if got != tc.want || key != tc.key {
			t.Fatalf("%s: key=%q legacy=%v, want %q/%v", tc.name, key, got, tc.key, tc.want)
		}
	}
}

// TestConnectorSpecV2FromFlatMovesOnlyTheMapping keeps the normalization honest: the
// connection half is untouched, the nine mapping keys move, and nothing is invented.
func TestConnectorSpecV2FromFlatMovesOnlyTheMapping(t *testing.T) {
	raw := mustSpec(t, `{"host":"db.test","port":5432,"database":"erp","schema":"public",`+
		`"table":"orders","primary_key":"id","content_columns":"*","timestamp_column":"updated_at",`+
		`"metadata_columns":["status"],"soft_delete_column":"deleted_at","soft_delete_values":"1",`+
		`"exclude_columns":["secret_note"],"page_size":100,"sslmode":"require","unknown_extra":"kept"}`)
	v2 := connectorSpecV2FromFlat(raw)
	for _, key := range []string{"table", "primary_key", "content_columns", "timestamp_column",
		"metadata_columns", "soft_delete_column", "soft_delete_values", "exclude_columns", "content_all"} {
		if _, ok := v2[key]; ok {
			t.Fatalf("%q must move into the table entry, spec = %+v", key, v2)
		}
	}
	if v2["host"] != "db.test" || v2["database"] != "erp" || fmt.Sprint(v2["page_size"]) != "100" {
		t.Fatalf("connection half changed: %+v", v2)
	}
	if v2["unknown_extra"] != "kept" {
		t.Fatalf("an unknown connection field must survive: %+v", v2)
	}
	if _, ok := v2["spec_version"]; ok {
		t.Fatalf("no version marker is written: %+v", v2)
	}
	tables, _ := v2["tables"].([]any)
	if len(tables) != 1 {
		t.Fatalf("tables = %+v", v2["tables"])
	}
	entry, _ := tables[0].(map[string]any)
	if entry["table"] != "orders" || entry["timestamp_column"] != "updated_at" {
		t.Fatalf("entry = %+v", entry)
	}
	// The value keeps the shape the operator wrote it in; what must hold is that the
	// runtime reads it back as the same one-column key.
	parsed, perr := parseConnSpec("postgresql", mustSpec(t, mustSpecJSON(v2)))
	if perr != nil {
		t.Fatalf("normalized spec does not parse: %v", perr)
	}
	if pk := parsed.Tables[0].Mapping.PrimaryKey; len(pk) != 1 || pk[0] != "id" {
		t.Fatalf("primary_key reads back as %v", pk)
	}
	if _, ok := entry["content_all"]; ok {
		t.Fatalf("content_all must not be invented when content_columns is set: %+v", entry)
	}

	// A spec with nothing table-specific yields no entry at all rather than an empty
	// one, which is what keeps a REST spec out of this function's way.
	rest := mustSpec(t, `{"base_url":"http://x","items_path":"items","content_fields":["a"]}`)
	if got := connectorSpecV2FromFlat(rest); got != nil {
		t.Fatalf("REST spec has nothing to lift, got %+v", got)
	}
	if got := connectorSpecV2FromFlat(mustSpec(t, `{"host":"db.test","database":"erp"}`)); got != nil {
		t.Fatalf("a spec with no mapping must not gain an empty table entry: %+v", got)
	}
}

// TestConnectorRunDetailWritesRekeyOnlyWhenItHappened pins the detail contract a
// dashboard reads: an absent block means "no migration", and a present one carries the
// numbers the run actually did.
func TestConnectorRunDetailWritesRekeyOnlyWhenItHappened(t *testing.T) {
	plain := connectorRunDetail(&connectorRunStats{Added: 1})
	if strings.Contains(plain, `"rekey"`) {
		t.Fatalf("plain run detail = %s", plain)
	}
	approvedAt := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	withRekey := connectorRunDetail(&connectorRunStats{
		Added: 2,
		Rekey: &connectorRekeyOutcome{ApprovedAt: approvedAt, FromPrefix: "postgresql:erp:", ToPrefix: "postgresql:erp:public.orders:", Tombstoned: 2, Published: 2},
	})
	var decoded struct {
		Rekey *struct {
			FromPrefix string `json:"from_prefix"`
			ToPrefix   string `json:"to_prefix"`
			Tombstoned int    `json:"tombstoned"`
			Published  int    `json:"published"`
		} `json:"rekey"`
	}
	if err := json.Unmarshal([]byte(withRekey), &decoded); err != nil {
		t.Fatalf("detail json: %v (%s)", err, withRekey)
	}
	if decoded.Rekey == nil || decoded.Rekey.Tombstoned != 2 || decoded.Rekey.Published != 2 {
		t.Fatalf("rekey block = %+v", decoded.Rekey)
	}
	if decoded.Rekey.FromPrefix != "postgresql:erp:" || decoded.Rekey.ToPrefix != "postgresql:erp:public.orders:" {
		t.Fatalf("prefixes = %+v", decoded.Rekey)
	}
}

func isHTTPCode(err error, status, code int) bool {
	he, ok := err.(*httperr.Error)
	return ok && he.Status == status && he.Code == code
}

// TestConnectorRekeyEstimateComesFromTheLastCompletedRun: the window between old
// documents going dark and new ones landing is one scan long, so the only honest
// estimate is the binding's own last scan. A failed run has no duration to borrow.
func TestConnectorRekeyEstimateComesFromTheLastCompletedRun(t *testing.T) {
	ctx := context.Background()
	svc, _ := newMultiTableService(t)
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	now := time.Now().UTC()
	for _, run := range []*model.ConnectorRun{
		{ID: "run-failed", ConnectorID: c.ID, TenantID: rekeyTenant, Trigger: "manual", Status: model.ConnectorRunStatusFailed, DurationMS: 90000, CreatedAt: now.Add(-3 * time.Minute)},
		{ID: "run-ok", ConnectorID: c.ID, TenantID: rekeyTenant, Trigger: "manual", Status: model.ConnectorRunStatusSucceeded, DurationMS: 5845, CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "run-partial", ConnectorID: c.ID, TenantID: rekeyTenant, Trigger: "manual", Status: model.ConnectorRunStatusPartial, DurationMS: 2500, CreatedAt: now.Add(-time.Minute)},
	} {
		if err := svc.Store.CreateConnectorRun(ctx, run); err != nil {
			t.Fatalf("seed run %s: %v", run.ID, err)
		}
	}
	// Newest first: the partial run is what the next run would resemble.
	if got := svc.connectorLastRunSeconds(ctx, c); got != 3 {
		t.Fatalf("estimate = %d, want 3 (2500ms rounded up)", got)
	}
}

// TestRetireConnectorLegacySourcesRefusesUnapprovedWork: the retirement is irreversible,
// so the one thing it must never do is run on a promise made somewhere else.
func TestRetireConnectorLegacySourcesRefusesUnapprovedWork(t *testing.T) {
	ctx := context.Background()
	svc, stub := newMultiTableService(t)
	c := seedRekeyFixture(t, svc, stub, "1")
	c = adoptV2Spec(t, svc, stub, c.ID, "1")
	plan, err := svc.connectorRekeyPlanFor(ctx, c, mustSpec(t, c.SpecJSON), mustParseConnSpec(t, c))
	if err != nil || plan == nil {
		t.Fatalf("plan = %+v err=%v", plan, err)
	}
	cursor := map[string]string{v1Key("1"): "r1"}
	cursors := newConnectorCursors(cursor, c.CursorJSON)
	stats := &connectorRunStats{}
	if err := svc.retireConnectorLegacySources(ctx, c, plan, cursors, stats); !isHTTPCode(err, 409, 40347) {
		t.Fatalf("unapproved retirement err = %v, want 409/40347", err)
	}
	if stats.Rekey != nil || len(cursor) != 1 {
		t.Fatalf("a refused retirement must change nothing: stats=%+v cursor=%v", stats.Rekey, cursor)
	}
	// A v1 plan is never retired either, approval or not: its spec still names the keys
	// its documents already live under. The approval is set on the reloaded row because
	// the connector's identity (its ownership key) is unique per tenant and dataset.
	approved := time.Now().UTC()
	c2, err := svc.Store.GetConnector(ctx, rekeyTenant, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	c2.RekeyApprovedAt = &approved
	c2.SpecJSON = v1OrdersSpecJSON()
	if ok, uerr := svc.Store.UpdateConnector(ctx, c2); uerr != nil || !ok {
		t.Fatalf("restore v1 spec: ok=%v err=%v", ok, uerr)
	}
	v1plan, err := svc.connectorRekeyPlanFor(ctx, c2, mustSpec(t, c2.SpecJSON), mustParseConnSpec(t, c2))
	if err != nil || v1plan == nil || !v1plan.Normalize {
		t.Fatalf("v1 plan = %+v err=%v", v1plan, err)
	}
	cursor2 := map[string]string{v1Key("1"): "r1"}
	if err := svc.retireConnectorLegacySources(ctx, c2, v1plan, newConnectorCursors(cursor2, c2.CursorJSON), &connectorRunStats{}); err != nil {
		t.Fatalf("v1 plan must be a no-op: %v", err)
	}
	if len(cursor2) != 1 {
		t.Fatalf("v1 plan touched the cursor: %v", cursor2)
	}
}

func mustParseConnSpec(t *testing.T, c *model.Connector) connSpec {
	t.Helper()
	cs, err := parseConnSpec(c.Provider, mustSpec(t, c.SpecJSON))
	if err != nil {
		t.Fatalf("parse spec: %v", err)
	}
	return cs
}

// TestConnectorRekeyRetiresTheLeavingsOfARemovedTable pins the difference between two
// kinds of uncovered key. A v1 key carries no table (`postgresql:erp:id=1.md`), so the
// one table left in the plan is the only thing it can belong to. A key of a table the
// binding no longer scans carries that table already
// (`postgresql:erp:public.customers:customers__id=1.md`): attributing it to `orders`
// would republish another table's rows as its own, under a basename no scan can ever
// produce, and the operator would have approved that in a preview that called it a move.
//
// So the preview must count them as retirement only: nothing to republish, no target
// prefix, and no sample pair to read.
func TestConnectorRekeyRetiresTheLeavingsOfARemovedTable(t *testing.T) {
	ctx := context.Background()
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "orders", "2"), Size: 10, Revision: "r2", MTime: time.Unix(0, 0).UTC()},
	}
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 10, Revision: "c1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "customers", "2"), Size: 10, Revision: "c2", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if stats, err := svc.syncConnectorOnce(ctx, c); err != nil {
		t.Fatalf("two-table scan: %v", err)
	} else if stats.Added != 4 {
		t.Fatalf("two-table scan added %d, want 4", stats.Added)
	}

	// The operator deletes the `customers` row from `tables[]` and saves.
	c, err := svc.Store.GetConnector(ctx, rekeyTenant, rekeyConnector)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	c.SpecJSON = multiTableSpecJSON("orders")
	if ok, uerr := svc.Store.UpdateConnector(ctx, c); uerr != nil || !ok {
		t.Fatalf("drop the customers row: ok=%v err=%v", ok, uerr)
	}

	preview, err := svc.ConnectorRekeyPreviewFor(ctx, false, []string{rekeyTenant}, rekeyConnector)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.NeedsRekey || !preview.Required {
		t.Fatalf("orphaned documents must block the next run: %+v", preview)
	}
	if len(preview.Tables) != 1 || preview.Tables[0] != "orders" {
		t.Fatalf("tables = %v, want [orders]", preview.Tables)
	}
	if preview.WillTombstone != 2 {
		t.Fatalf("will_tombstone = %d, want 2 (the customers rows)", preview.WillTombstone)
	}
	if preview.WillPublish != 0 {
		t.Fatalf("will_publish = %d, want 0: no scan produces a customers row under orders", preview.WillPublish)
	}
	if preview.ToPrefix != "" || preview.Attributed {
		t.Fatalf("an orphaned key must not be attributed to the last table: to_prefix=%q attributed=%v",
			preview.ToPrefix, preview.Attributed)
	}
	if len(preview.Sample) != 0 {
		t.Fatalf("sample = %+v, want none: there is no honest old-key -> new-key pair", preview.Sample)
	}

	// The approval retires them, and the run afterwards reads the one table that is left.
	if _, cerr := svc.ConfirmConnectorRekey(ctx, false, []string{rekeyTenant}, rekeyConnector, "u1"); cerr != nil {
		t.Fatalf("confirm: %v", cerr)
	}
	// Dropping a table also changes the shape the binding publishes through, so the next
	// run meets the shape gate too: a human accepts it in a preview, exactly as the
	// wizard's own edit requires. The two gates are in the order a run meets them.
	if _, perr := svc.PreviewConnector(ctx, false, []string{rekeyTenant}, rekeyConnector, 10, false); perr != nil {
		t.Fatalf("accept the new shape: %v", perr)
	}
	// The approval is a column, so the run reads it from the row rather than from the
	// copy this test has been holding since the spec edit.
	approved, err := svc.Store.GetConnector(ctx, rekeyTenant, rekeyConnector)
	if err != nil {
		t.Fatalf("reload after the approval: %v", err)
	}
	stats, err := svc.syncConnectorOnce(ctx, approved)
	if err != nil {
		t.Fatalf("run after the approval: %v", err)
	}
	if stats.Rekey == nil || stats.Rekey.Tombstoned != 2 || stats.Rekey.Published != 0 {
		t.Fatalf("rekey outcome = %+v, want 2 tombstoned and 0 published", stats.Rekey)
	}
	for _, key := range liveLedgerKeys(rekeyLedger(t, svc)) {
		if strings.Contains(key, "customers") {
			t.Fatalf("%s is still live after the approval", key)
		}
	}
}

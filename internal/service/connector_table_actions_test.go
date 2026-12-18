package service

// Tests for the two acts on a table set (doc/410 §3.4, §8.4, §12 P6): adopting a
// table the source grew, and retiring a table a human decided to stop publishing.
//
// What these pin, in the order the risks matter:
//   - an adoption writes one entry and leaves every other entry byte-identical, so
//     two operators adopting two tables cannot overwrite each other;
//   - a retirement is refused *before* anything is written when its document count
//     crosses the mass-removal threshold, so "refused" and "nothing changed" are
//     the same state;
//   - the documents a retirement retires are the ledger's live ones, and the cursor
//     slice of the retired table goes with them;
//   - both acts write their own audit line, because the decision is the fact.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const actionsTenant = "tenant-mt"

func actionsConnector(t *testing.T, svc *Service) *model.Connector {
	t.Helper()
	c, err := svc.Store.GetConnector(context.Background(), actionsTenant, "conn-mt")
	if err != nil || c == nil {
		t.Fatalf("reload connector: %v", err)
	}
	return c
}

func actionsSpecTables(t *testing.T, c *model.Connector) []string {
	t.Helper()
	spec, err := parseConnectorSpec(c.SpecJSON)
	if err != nil {
		t.Fatalf("parse stored spec: %v", err)
	}
	cs, err := parseConnSpec(c.Provider, spec)
	if err != nil {
		t.Fatalf("parse stored tables: %v", err)
	}
	out := make([]string, 0, len(cs.Tables))
	for _, row := range cs.Tables {
		out = append(out, row.Table)
	}
	return out
}

func actionsAuditActions(t *testing.T, svc *Service) []string {
	t.Helper()
	logs, _, err := svc.ListAudits(context.Background(), actionsTenant, 1, 50, repository.AuditFilter{})
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	out := make([]string, 0, len(logs))
	for _, entry := range logs {
		out = append(out, entry.Action)
	}
	return out
}

func actionsHasAudit(t *testing.T, svc *Service, want string) *model.AuditLog {
	t.Helper()
	logs, _, err := svc.ListAudits(context.Background(), actionsTenant, 1, 50, repository.AuditFilter{})
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	for i := range logs {
		if logs[i].Action == want {
			return &logs[i]
		}
	}
	t.Fatalf("no %s audit line, have %v", want, actionsAuditActions(t, svc))
	return nil
}

// TestAdoptConnectorTableKeepsEveryOtherEntry is the concurrency argument for a
// per-table endpoint: adoption appends one entry and copies the rest through.
func TestAdoptConnectorTableKeepsEveryOtherEntry(t *testing.T) {
	svc, _ := newMultiTableService(t)
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	before, err := parseConnectorSpec(c.SpecJSON)
	if err != nil {
		t.Fatal(err)
	}
	ordersEntry := specEntryMap(connectorSpecEntryList(before)[0])

	_, result, err := svc.AdoptConnectorTable(context.Background(), false, []string{actionsTenant}, c.ID, ConnectorTableAdoptInput{
		Table: "customers",
		Mapping: connectorpkg.TableMapping{
			PrimaryKey: []string{"id"}, ContentAll: true, TimestampColumn: "updated_at",
		},
	})
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if result.Table != "customers" || result.EstimatedRows != 3 {
		t.Fatalf("result = %+v, want the table and what discovery said about it", result)
	}
	if result.Validate == nil || len(result.Validate.Tables) != 1 || !result.Validate.Tables[0].OK {
		t.Fatalf("adopt must echo a passing validate, got %+v", result.Validate)
	}

	reloaded := actionsConnector(t, svc)
	if got := actionsSpecTables(t, reloaded); len(got) != 2 || got[0] != "orders" || got[1] != "customers" {
		t.Fatalf("tables = %v, want orders then the adopted customers", got)
	}
	after, err := parseConnectorSpec(reloaded.SpecJSON)
	if err != nil {
		t.Fatal(err)
	}
	kept := specEntryMap(connectorSpecEntryList(after)[0])
	if len(kept) != len(ordersEntry) {
		t.Fatalf("orders entry changed shape: %v vs %v", kept, ordersEntry)
	}
	for key, want := range ordersEntry {
		if strings.TrimSpace(mustSpecJSON(map[string]any{"v": kept[key]})) != strings.TrimSpace(mustSpecJSON(map[string]any{"v": want})) {
			t.Fatalf("orders[%s] = %v, want %v", key, kept[key], want)
		}
	}
	adopted := specEntryMap(connectorSpecEntryList(after)[1])
	if adopted["timestamp_column"] != "updated_at" || adopted["content_all"] != true {
		t.Fatalf("adopted entry = %v", adopted)
	}
	// The fold must describe the table set it was written with, or the very next run
	// refuses the binding it was just given.
	if reloaded.SchemaFingerprint == "" || reloaded.SchemaPreviewFingerprint != "" {
		t.Fatalf("fingerprint = %q / preview = %q", reloaded.SchemaFingerprint, reloaded.SchemaPreviewFingerprint)
	}
	// The ownership key is a digest of the table set, so a new table is a new key: it
	// is what lets "same database, same dataset" mean "same binding" without reading
	// the spec.
	if reloaded.SourceOwnershipKey == c.SourceOwnershipKey {
		t.Fatalf("ownership key did not change with the table set: %q", c.SourceOwnershipKey)
	}
	entry := actionsHasAudit(t, svc, "connector.tables.adopt")
	if !strings.Contains(entry.DetailJSON, `"table":"customers"`) {
		t.Fatalf("audit detail = %q", entry.DetailJSON)
	}
}

// TestAdoptConnectorTableRefusesWhatItCannotProve covers the three refusals that
// happen before a write: a table already bound, a v1 key shape, and a mapping the
// static rules reject.
func TestAdoptConnectorTableRefusesWhatItCannotProve(t *testing.T) {
	svc, _ := newMultiTableService(t)
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	ctx := context.Background()

	if _, _, err := svc.AdoptConnectorTable(ctx, false, []string{actionsTenant}, c.ID, ConnectorTableAdoptInput{
		Table: "orders", Mapping: connectorpkg.TableMapping{PrimaryKey: []string{"id"}, ContentAll: true},
	}); err == nil || !strings.Contains(err.Error(), errConnectorTableAlreadyBound) {
		t.Fatalf("re-adopting a bound table: err = %v", err)
	}
	// A key that is not in the table is the ordinary typo, and it must be refused
	// before the spec is touched.
	_, _, err := svc.AdoptConnectorTable(ctx, false, []string{actionsTenant}, c.ID, ConnectorTableAdoptInput{
		Table: "customers", Mapping: connectorpkg.TableMapping{PrimaryKey: []string{"cust_id"}, ContentAll: true},
	})
	var he *httperr.Error
	if !errors.As(err, &he) || he.Code != 40341 {
		t.Fatalf("bad key: err = %v, want 40341", err)
	}
	reloaded := actionsConnector(t, svc)
	if got := actionsSpecTables(t, reloaded); len(got) != 1 || got[0] != "orders" {
		t.Fatalf("a refused adoption must not write: %v", got)
	}
	if reloaded.SpecJSON != c.SpecJSON {
		t.Fatal("a refused adoption must leave the stored spec untouched")
	}

	// The same binding, moved to the v1 key shape: a second row with its own id would
	// be a different binding, and the question here is about this one's shape.
	v1 := actionsConnector(t, svc)
	v1.SpecJSON = `{"database":"erp","table":"orders","primary_key":["id"],"content_columns":["*"]}`
	if ok, uerr := svc.Store.UpdateConnector(ctx, v1); uerr != nil || !ok {
		t.Fatalf("rewrite to v1: %v", uerr)
	}
	if _, _, err := svc.AdoptConnectorTable(ctx, false, []string{actionsTenant}, v1.ID, ConnectorTableAdoptInput{
		Table: "customers", Mapping: connectorpkg.TableMapping{PrimaryKey: []string{"id"}, ContentAll: true},
	}); err == nil || !strings.Contains(err.Error(), errConnectorTableAdoptV1) {
		t.Fatalf("v1 adoption: err = %v", err)
	}
}

// TestRetireConnectorTableTombstonesItsDocuments is the P6 acceptance for the
// retire act: the preview and the write agree on the number, the table leaves the
// spec, its documents stop being live, and its cursor slice goes with it.
func TestRetireConnectorTableTombstonesItsDocuments(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "orders", "2"), Size: 11, Revision: "r2", MTime: time.Unix(0, 0).UTC()},
	}
	stub.rows["customers"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "customers", "1"), Size: 12, Revision: "c1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	preview, err := svc.PreviewConnectorTableRetire(context.Background(), false, []string{actionsTenant}, c.ID, []string{"customers"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(preview.Tables) != 1 || preview.Tables[0].Documents != 1 || preview.Tables[0].Missing {
		t.Fatalf("preview row = %+v", preview.Tables)
	}
	if preview.Documents != 1 || preview.LiveDocuments != 3 {
		t.Fatalf("preview counts = %d of %d, want 1 of 3", preview.Documents, preview.LiveDocuments)
	}
	// One document out of three is under the threshold: the ordinary case must not
	// need a second word.
	if preview.MassRemovalRequired || preview.Refusal != "" {
		t.Fatalf("small retirement must not need approval: %+v", preview)
	}

	result, err := svc.RetireConnectorTables(context.Background(), false, []string{actionsTenant}, c.ID, []string{"customers"}, false, "")
	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	if result.Tombstoned != 1 || len(result.Tables) != 1 || result.Tables[0] != "customers" {
		t.Fatalf("result = %+v", result)
	}
	reloaded := actionsConnector(t, svc)
	if got := actionsSpecTables(t, reloaded); len(got) != 1 || got[0] != "orders" {
		t.Fatalf("tables after retire = %v", got)
	}
	// The cursor of the retired table is gone and the other table's is intact: a
	// leftover cursor is a key the next run would silently resume.
	cursor := parseConnectorCursor(reloaded.CursorJSON)
	if len(cursor) != 2 {
		t.Fatalf("cursor = %v, want only the two orders keys", cursor)
	}
	for key := range cursor {
		if strings.Contains(key, "public.customers:") {
			t.Fatalf("retired table left a cursor key: %s", key)
		}
	}
	live := actionsLiveKeys(t, svc, reloaded)
	if len(live) != 2 {
		t.Fatalf("live documents = %v, want the two orders documents", live)
	}
	for _, key := range live {
		if strings.Contains(key, "customers__") {
			t.Fatalf("retired document is still live: %s", key)
		}
	}
	// Retiring a table the binding does not publish from is not an act.
	if _, err := svc.RetireConnectorTables(context.Background(), false, []string{actionsTenant}, c.ID, []string{"invoices"}, false, ""); err == nil ||
		!strings.Contains(err.Error(), errConnectorTableNotConfigured) {
		t.Fatalf("retiring an unbound table: err = %v", err)
	}
	entry := actionsHasAudit(t, svc, "connector.tables.retire")
	var detail map[string]any
	if err := json.Unmarshal([]byte(entry.DetailJSON), &detail); err != nil {
		t.Fatalf("audit detail is not JSON: %q", entry.DetailJSON)
	}
	if detail["tombstoned"] != float64(1) || detail["mass_removal_approved"] != false {
		t.Fatalf("audit detail = %v", detail)
	}
}

// TestRetireConnectorTableRefusesMassRemovalWithoutApproval pins the one rule that
// makes the write safe: above the threshold a retirement without the explicit word
// is refused, and "refused" leaves the ledger, the spec and the cursor untouched.
func TestRetireConnectorTableRefusesMassRemovalWithoutApproval(t *testing.T) {
	svc, stub := newMultiTableService(t)
	for _, table := range []string{"orders", "customers", "invoices"} {
		stub.rows[table] = []connectorpkg.Entry{
			{Key: pgKey("erp", "public", table, "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		}
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers", "invoices"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	ctx := context.Background()

	preview, err := svc.PreviewConnectorTableRetire(ctx, false, []string{actionsTenant}, c.ID, []string{"orders", "customers"})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !preview.MassRemovalRequired || preview.Refusal == "" {
		t.Fatalf("two of three live documents must need approval: %+v", preview)
	}
	if preview.Documents != 2 || preview.LiveDocuments != 3 {
		t.Fatalf("preview counts = %d of %d", preview.Documents, preview.LiveDocuments)
	}

	_, err = svc.RetireConnectorTables(ctx, false, []string{actionsTenant}, c.ID, []string{"orders", "customers"}, false, "")
	var he *httperr.Error
	if !errors.As(err, &he) || he.Code != 41173 || he.Status != 409 {
		t.Fatalf("unapproved mass retirement: err = %v, want 409/41173", err)
	}
	if !strings.Contains(err.Error(), "nothing was tombstoned") {
		t.Fatalf("refusal must say nothing changed: %v", err)
	}
	reloaded := actionsConnector(t, svc)
	if got := actionsSpecTables(t, reloaded); len(got) != 3 {
		t.Fatalf("refused retirement changed the spec: %v", got)
	}
	if live := actionsLiveKeys(t, svc, reloaded); len(live) != 3 {
		t.Fatalf("refused retirement changed the ledger: %v", live)
	}
	if len(parseConnectorCursor(reloaded.CursorJSON)) != 3 {
		t.Fatalf("refused retirement changed the cursor: %q", reloaded.CursorJSON)
	}

	result, err := svc.RetireConnectorTables(ctx, false, []string{actionsTenant}, c.ID, []string{"orders", "customers"}, true, "")
	if err != nil {
		t.Fatalf("approved retirement: %v", err)
	}
	if result.Tombstoned != 2 || !result.MassRemovalApproved {
		t.Fatalf("result = %+v", result)
	}
	if got := actionsSpecTables(t, actionsConnector(t, svc)); len(got) != 1 || got[0] != "invoices" {
		t.Fatalf("tables after approved retirement = %v", got)
	}
	// The last table is the binding: retiring it is a delete, not a retire.
	if _, err := svc.RetireConnectorTables(ctx, false, []string{actionsTenant}, c.ID, []string{"invoices"}, true, ""); err == nil ||
		!strings.Contains(err.Error(), errConnectorTableRetireLast) {
		t.Fatalf("retiring the last table: err = %v", err)
	}
}

// TestRetireConnectorTableRefusesV1KeyShape: a v1 binding's keys carry no table, so
// "retire this table" cannot name a subset of them.
func TestRetireConnectorTableRefusesV1KeyShape(t *testing.T) {
	svc, _ := newMultiTableService(t)
	c := seedMultiTableConnector(t, svc, "postgresql", `{"database":"erp","table":"orders","primary_key":["id"],"content_columns":["*"]}`, "")
	_, err := svc.RetireConnectorTables(context.Background(), false, []string{actionsTenant}, c.ID, []string{"orders"}, true, "")
	if err == nil || !strings.Contains(err.Error(), errConnectorTableRetireV1) {
		t.Fatalf("v1 retirement: err = %v", err)
	}
}

// actionsLiveKeys is the ledger's live source keys of the test dataset, deduped by
// revision the way the table view reads them.
func actionsLiveKeys(t *testing.T, svc *Service, c *model.Connector) []string {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(context.Background(), c.TenantID, c.TargetDatasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	newest := map[string]model.IncrementalLedger{}
	for _, row := range rows {
		if prev, ok := newest[row.SourceKey]; ok && prev.Revision >= row.Revision {
			continue
		}
		newest[row.SourceKey] = row
	}
	out := make([]string, 0, len(newest))
	for key, row := range newest {
		if connectorLedgerLive(row.State) {
			out = append(out, key)
		}
	}
	return out
}

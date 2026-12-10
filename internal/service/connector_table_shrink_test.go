package service

// The front door to the retirement path (doc/410 §13 Q11).
//
// Shrinking `tables[]` in place used to be accepted and only fail later: the documents
// stayed live under keys no registered table covered, the next run met the re-key gate
// (409/40347) and, after that, the schema gate. `PUT` now refuses at the moment the
// decision is made — but only when there is something to lose, and only for a binding
// that already publishes several tables.
//
// What these pin, in the order the risks matter:
//   - a table that still owns documents is refused with the endpoint that removes them
//     properly, and the refusal writes nothing (spec, ledger, cursor, audit);
//   - a table with no documents is dropped silently — correcting a mapping that never
//     published is not a retirement;
//   - a v1 binding is untouched by this rule: its own "change the table" path is the
//     re-key gate's business, so §11.2's v1 compatibility stays byte-for-byte;
//   - the documents are counted in the dataset they live in, not in the one the same
//     request is moving the binding to.

import (
	"context"
	"strings"
	"testing"
	"time"

	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
)

func shrinkRows(stub *multiTableStub, table string, pks ...string) {
	entries := make([]connectorpkg.Entry, 0, len(pks))
	for _, pk := range pks {
		entries = append(entries, connectorpkg.Entry{
			Key:  pgKey("erp", "public", table, pk),
			Size: 10, Revision: "r" + pk, MTime: time.Unix(0, 0).UTC(),
		})
	}
	stub.rows[table] = entries
}

func TestUpdateConnectorRefusesDroppingATableThatStillOwnsDocuments(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1", "2")
	shrinkRows(stub, "customers", "1")
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	ctx := context.Background()

	_, err := svc.UpdateConnector(ctx, false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		SpecJSON: multiTableSpecJSON("orders"),
	})
	requireHttpErr(t, err, 409, 40349, "drop a table that still owns documents")
	// The body carries what the operator acts on (which table, how many documents) and
	// the one endpoint that does the whole act.
	for _, want := range []string{"customers (1 live document(s))", "/tables/retire"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not mention %q", err.Error(), want)
		}
	}
	if strings.Contains(err.Error(), "orders (") {
		t.Fatalf("refusal names the table that stays: %q", err.Error())
	}

	// "Refused" and "nothing changed" are the same state: the spec still publishes both
	// tables, the ledger still has all three documents, the cursors are intact.
	reloaded := actionsConnector(t, svc)
	if got := actionsSpecTables(t, reloaded); len(got) != 2 || got[0] != "orders" || got[1] != "customers" {
		t.Fatalf("tables after refusal = %v", got)
	}
	if live := actionsLiveKeys(t, svc, reloaded); len(live) != 3 {
		t.Fatalf("live documents after refusal = %v, want 3", live)
	}
	if cursor := parseConnectorCursor(reloaded.CursorJSON); len(cursor) != 3 {
		t.Fatalf("cursor after refusal = %v, want the three seeded keys", cursor)
	}
	for _, action := range actionsAuditActions(t, svc) {
		if action == "connector.update" {
			t.Fatal("a refused update wrote an audit line")
		}
	}
}

func TestUpdateConnectorAllowsDroppingATableWithNoDocuments(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1", "2")
	shrinkRows(stub, "customers") // configured, listed, and empty: it never published
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	ctx := context.Background()

	reloaded := actionsConnector(t, svc)
	if live := actionsLiveKeys(t, svc, reloaded); len(live) != 2 {
		t.Fatalf("live documents before update = %v, want the two orders rows", live)
	}
	if _, err := svc.UpdateConnector(ctx, false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		SpecJSON: multiTableSpecJSON("orders"),
	}); err != nil {
		t.Fatalf("dropping a table with no documents: %v", err)
	}
	if got := actionsSpecTables(t, actionsConnector(t, svc)); len(got) != 1 || got[0] != "orders" {
		t.Fatalf("tables after the allowed shrink = %v", got)
	}
	// The table that stays keeps publishing exactly what it had; nothing was retired on
	// the way out of the spec.
	if live := actionsLiveKeys(t, svc, actionsConnector(t, svc)); len(live) != 2 {
		t.Fatalf("live documents after the allowed shrink = %v", live)
	}
}

// TestUpdateConnectorRewritesTheShapeFoldWithTheTableSet is the other half of allowing
// an empty table to be dropped: the drop has to leave a binding that still runs.
//
// The stored fold covers one entry per table, so it describes the *old* set the moment
// the spec shrinks. Left alone, the very next run answers the correction with
// "connector schema changed; preview and re-accept" — blaming the source for an edit the
// operator made here. The adopt and retire endpoints write the new fold in the same act
// (`writeConnectorTableSet`); `PUT` has to do the same, and before its own write, so a
// fingerprint read that fails changes nothing.
func TestUpdateConnectorRewritesTheShapeFoldWithTheTableSet(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1", "2")
	shrinkRows(stub, "customers") // empty: the shrink is allowed
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	ctx := context.Background()
	if _, err := svc.syncConnectorOnce(ctx, c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	before := actionsConnector(t, svc).SchemaFingerprint
	if before == "" {
		t.Fatal("the seed run stored no shape fold, so this test would prove nothing")
	}

	if _, err := svc.UpdateConnector(ctx, false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		SpecJSON: multiTableSpecJSON("orders"),
	}); err != nil {
		t.Fatalf("dropping an empty table: %v", err)
	}
	after := actionsConnector(t, svc).SchemaFingerprint
	if after == before {
		t.Fatalf("shape fold after the shrink = %q, want the two-table fold replaced by the one-table fold", after)
	}
	// The proof that matters is the next run: with the stale fold it fails the schema
	// gate, with the re-derived one it just scans the table that is still published.
	c = actionsConnector(t, svc)
	if _, err := svc.syncConnectorOnce(ctx, c); err != nil {
		t.Fatalf("run after the allowed shrink: %v", err)
	}
	if got := actionsConnector(t, svc).SchemaFingerprint; got != after {
		t.Fatalf("shape fold after the next run = %q, want it unchanged at %q", got, after)
	}
}

// TestUpdateConnectorLeavesV1BindingsToTheRekeyGate guards the compatibility matrix in
// doc/410 §11.1: a v1 binding has no table list to shrink, and its "publish a different
// table" edit is answered — later, and on another surface — by the re-key gate. Moving
// that refusal into `PUT` would be a behaviour change on a path this design promised to
// leave byte-for-byte.
func TestUpdateConnectorLeavesV1BindingsToTheRekeyGate(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1")
	shrinkRows(stub, "customers", "1")
	v1 := `{"host":"db.test","port":5432,"database":"erp","schema":"public","username":"u","page_size":100,` +
		`"table":"orders","primary_key":"id","content_columns":"*"}`
	c := seedMultiTableConnector(t, svc, "postgresql", v1, "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	ctx := context.Background()

	if _, err := svc.UpdateConnector(ctx, false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		SpecJSON: strings.Replace(v1, `"table":"orders"`, `"table":"customers"`, 1),
	}); err != nil {
		t.Fatalf("v1 table edit must keep its old path, got %v", err)
	}
	if got := actionsSpecTables(t, actionsConnector(t, svc)); len(got) != 1 || got[0] != "customers" {
		t.Fatalf("v1 spec after edit = %v", got)
	}
	// The orders document is still live under the v1 key — that leftover is exactly what
	// the re-key gate exists to describe, so the guard must not have touched it.
	live := actionsLiveKeys(t, svc, actionsConnector(t, svc))
	if len(live) != 1 || !strings.Contains(live[0], "table=orders") && !strings.Contains(live[0], "id=1.md") {
		t.Fatalf("v1 live documents after edit = %v", live)
	}
}

// TestUpdateConnectorRewritesV1ShapeFoldOnATableEdit states the boundary of the fold
// rewrite: the *refusal* above is v2-only, but the fold is derived from the spec for
// both versions, so a v1 table edit must also stop leaving a fold that describes the old
// table. Without it the run after a confirmed re-key would still answer "the source
// changed" once, about a table nobody publishes any more.
//
// This is not the byte-for-byte promise in §11.1 being bent: that promise is about v1's
// spec validation, key shape and re-key gate, all of which are untouched here.
func TestUpdateConnectorRewritesV1ShapeFoldOnATableEdit(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1")
	shrinkRows(stub, "customers", "1")
	v1 := `{"host":"db.test","port":5432,"database":"erp","schema":"public","username":"u","page_size":100,` +
		`"table":"orders","primary_key":"id","content_columns":"*"}`
	c := seedMultiTableConnector(t, svc, "postgresql", v1, "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	before := actionsConnector(t, svc).SchemaFingerprint
	if before == "" {
		t.Fatal("the seed run stored no shape fold, so this test would prove nothing")
	}
	if _, err := svc.UpdateConnector(context.Background(), false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		SpecJSON: strings.Replace(v1, `"table":"orders"`, `"table":"customers"`, 1),
	}); err != nil {
		t.Fatalf("v1 table edit: %v", err)
	}
	if after := actionsConnector(t, svc).SchemaFingerprint; after == before || after == "" {
		t.Fatalf("v1 shape fold after the table edit = %q, want the customers fold", after)
	}
}

// TestUpdateConnectorCountsShrunkTableDocumentsWhereTheyLive pins the dataset half of
// the count. The same request may move the binding to another dataset; the documents of
// the table being dropped stay in the old one, and counting in the new one would report
// zero and let the removal through — after which the retirement endpoint, which only
// sees the binding's current dataset, could never reach them.
func TestUpdateConnectorCountsShrunkTableDocumentsWhereTheyLive(t *testing.T) {
	svc, stub := newMultiTableService(t)
	shrinkRows(stub, "orders", "1", "2")
	shrinkRows(stub, "customers", "1")
	seedScanBatchDataset(t, svc, "tenant-mt", "ds-mt-2")
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders", "customers"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}

	_, err := svc.UpdateConnector(context.Background(), false, []string{actionsTenant}, c.ID, ConnectorUpdateInput{
		TargetDatasetID: "ds-mt-2",
		SpecJSON:        multiTableSpecJSON("orders"),
	})
	requireHttpErr(t, err, 409, 40349, "drop a table while moving the binding to another dataset")
	if !strings.Contains(err.Error(), "customers (1 live document(s))") {
		t.Fatalf("refusal %q does not count the old dataset's document", err.Error())
	}
	reloaded := actionsConnector(t, svc)
	if reloaded.TargetDatasetID != "ds-mt" {
		t.Fatalf("refused update moved the dataset to %q", reloaded.TargetDatasetID)
	}
	if got := actionsSpecTables(t, reloaded); len(got) != 2 {
		t.Fatalf("tables after refusal = %v", got)
	}
}

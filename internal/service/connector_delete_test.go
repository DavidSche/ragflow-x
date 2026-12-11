package service

// Deleting a connector has two possible endings for what it published (doc/225 F4,
// doc/306 §8.6): the documents stay searchable and only the binding goes, or they are
// retired along with it. These tests pin the three things that can go wrong:
//
//   - the default must not touch the documents, but must still drop the connector's
//     ledger rows — a row whose binding is gone is a source nobody can act on, and that
//     is exactly the `needs_review` ghost the 151 drill found in freshness/sources;
//   - the withdrawal must retire *only* this connector's sources, through the same
//     tombstone-and-event path a scan's own removals use, and must fail loudly instead
//     of half-deleting;
//   - another connector's rows in the same dataset must survive both.

import (
	"context"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	connectorpkg "github.com/ragflow-x/ragflow-x/internal/provider/connector"
	"time"
)

// seedForeignLedgerRow plants a live row under another connector's namespace, so each
// test can prove the delete stayed inside its own prefix.
func seedForeignLedgerRow(t *testing.T, svc *Service, tenantID, datasetID string) string {
	t.Helper()
	const sourceKey = "connector:conn-other:postgresql:erp:public.orders:1"
	if err := svc.Store.CreateIncrementalLedger(context.Background(), &model.IncrementalLedger{
		ID: "rev-foreign", TenantID: tenantID, DatasetID: datasetID, SourceKey: sourceKey,
		Revision: 1, Name: "orders.txt", ContentSHA256: "sha-foreign", ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", State: model.IncrementalStateActive, RAGFlowDocumentID: "doc-foreign",
	}); err != nil {
		t.Fatalf("seed foreign ledger row: %v", err)
	}
	return sourceKey
}

func ledgerRowsOf(t *testing.T, svc *Service, tenantID, datasetID string) []model.IncrementalLedger {
	t.Helper()
	rows, err := svc.Store.ListIncrementalLedger(context.Background(), tenantID, datasetID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	return rows
}

func ledgerRowsWithPrefix(rows []model.IncrementalLedger, prefix string) []model.IncrementalLedger {
	out := make([]model.IncrementalLedger, 0, len(rows))
	for _, row := range rows {
		if strings.HasPrefix(row.SourceKey, prefix) {
			out = append(out, row)
		}
	}
	return out
}

// TestDeleteConnectorKeepsDocumentsAndDropsItsLedger is the default answer: nothing that
// is already searchable changes, but the connector's rows leave the freshness view with it.
func TestDeleteConnectorKeepsDocumentsAndDropsItsLedger(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "orders", "2"), Size: 11, Revision: "r2", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	foreign := seedForeignLedgerRow(t, svc, c.TenantID, c.TargetDatasetID)
	recorder := &documentStatusRecorder{Client: svc.RAGFlow, disabled: map[string]bool{}}
	svc.RAGFlow = recorder

	if err := svc.DeleteConnector(context.Background(), false, []string{c.TenantID}, c.ID, DeleteConnectorOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if left := ledgerRowsWithPrefix(ledgerRowsOf(t, svc, c.TenantID, c.TargetDatasetID), connectorSourceNamespace(c)); len(left) != 0 {
		t.Fatalf("ledger rows left behind = %d, want none: %v", len(left), left[0].SourceKey)
	}
	if kept := ledgerRowsWithPrefix(ledgerRowsOf(t, svc, c.TenantID, c.TargetDatasetID), "connector:conn-other:"); len(kept) != 1 || kept[0].SourceKey != foreign {
		t.Fatalf("other connector's row = %+v, want it untouched", kept)
	}
	if len(recorder.calls) != 0 {
		t.Fatalf("engine calls = %v, want none: the documents stay online", recorder.calls)
	}
	if gone, err := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID); err == nil && gone != nil {
		t.Fatalf("connector = %+v; want it deleted", gone)
	}
}

// TestDeleteConnectorWithdrawsDocumentsWhenAsked is the explicit answer: each live source
// is tombstoned, its engine document disabled, and the row kept for the observation
// window — otherwise the disabled documents would have no record saying they may be purged.
func TestDeleteConnectorWithdrawsDocumentsWhenAsked(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
		{Key: pgKey("erp", "public", "orders", "2"), Size: 11, Revision: "r2", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if live := actionsLiveKeys(t, svc, c); len(live) != 2 {
		t.Fatalf("seeded live documents = %v, want two", live)
	}
	foreign := seedForeignLedgerRow(t, svc, c.TenantID, c.TargetDatasetID)
	recorder := &documentStatusRecorder{Client: svc.RAGFlow, disabled: map[string]bool{}}
	svc.RAGFlow = recorder

	if err := svc.DeleteConnector(context.Background(), false, []string{c.TenantID}, c.ID,
		DeleteConnectorOptions{WithdrawDocuments: true}); err != nil {
		t.Fatalf("delete with withdrawal: %v", err)
	}

	rows := ledgerRowsWithPrefix(ledgerRowsOf(t, svc, c.TenantID, c.TargetDatasetID), connectorSourceNamespace(c))
	if len(rows) == 0 {
		t.Fatalf("tombstone rows were deleted; the withdrawal would leave no record that the documents may be purged")
	}
	for _, row := range rows {
		if connectorLedgerLive(row.State) {
			t.Fatalf("row %s is still live after withdrawal", row.SourceKey)
		}
		if row.PurgeAfterAt == nil {
			t.Fatalf("row %s has no purge window", row.SourceKey)
		}
		if !recorder.disabled[row.RAGFlowDocumentID] {
			t.Fatalf("document %s of %s was not disabled: calls = %v", row.RAGFlowDocumentID, row.SourceKey, recorder.calls)
		}
	}
	if kept := ledgerRowsWithPrefix(ledgerRowsOf(t, svc, c.TenantID, c.TargetDatasetID), "connector:conn-other:"); len(kept) != 1 || kept[0].SourceKey != foreign {
		t.Fatalf("other connector's row = %+v, want it untouched", kept)
	}
	if recorder.disabled["doc-foreign"] {
		t.Fatalf("another connector's document was disabled by this delete")
	}
}

// TestDeleteConnectorKeepsTheBindingWhenWithdrawalFails makes the order visible: the
// documents are retired first, so a refusal there leaves the connector in place and the
// operator with a request they can simply repeat.
func TestDeleteConnectorKeepsTheBindingWhenWithdrawalFails(t *testing.T) {
	svc, stub := newMultiTableService(t)
	stub.rows["orders"] = []connectorpkg.Entry{
		{Key: pgKey("erp", "public", "orders", "1"), Size: 10, Revision: "r1", MTime: time.Unix(0, 0).UTC()},
	}
	c := seedMultiTableConnector(t, svc, "postgresql", multiTableSpecJSON("orders"), "")
	if _, err := svc.syncConnectorOnce(context.Background(), c); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	rows := ledgerRowsWithPrefix(ledgerRowsOf(t, svc, c.TenantID, c.TargetDatasetID), connectorSourceNamespace(c))
	if len(rows) == 0 {
		t.Fatal("seed run wrote no ledger rows")
	}
	svc.RAGFlow = &documentStatusRecorder{
		Client: svc.RAGFlow, disabled: map[string]bool{},
		failDisable: map[string]bool{rows[0].RAGFlowDocumentID: true},
	}

	err := svc.DeleteConnector(context.Background(), false, []string{c.TenantID}, c.ID,
		DeleteConnectorOptions{WithdrawDocuments: true})
	if err == nil || !strings.Contains(err.Error(), "withdraw connector documents failed") {
		t.Fatalf("err = %v, want the withdrawal failure", err)
	}
	if still, gerr := svc.Store.GetConnector(context.Background(), c.TenantID, c.ID); gerr != nil || still == nil {
		t.Fatalf("connector = %+v, err = %v; a failed withdrawal must not delete it", still, gerr)
	}
}

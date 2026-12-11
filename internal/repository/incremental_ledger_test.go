package repository

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// The ledger's two reads answer two different questions, and S5 is where the
// difference started to matter:
//
//	GetIncrementalLedger        "which row is newest"        → the current attempt
//	FindActiveIncrementalLedger "what do readers get"        → the served revision
//
// After a failed attempt those are different rows. doc/306 §0.5's rollback rule ("the
// source went back to what is already published") is about the second one: asking the
// first would answer "the failure" and re-upload content that is already live.

func ledgerRow(id, tenantID, datasetID, sourceKey string, revision int64, state string) *model.IncrementalLedger {
	return &model.IncrementalLedger{
		ID: id, TenantID: tenantID, DatasetID: datasetID, SourceKey: sourceKey,
		Revision: revision, Name: id + ".txt", ContentSHA256: "sha-" + id,
		ParserPolicyHash: "policy", EmbeddingRef: "embedding", State: state,
		RAGFlowDocumentID: "doc-" + id,
	}
}

func TestFindActiveIncrementalLedgerSkipsTheNewestFailure(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	const tenant, dataset, sourceKey = "tenant-ledger", "ds-ledger", "connector:c1:docs/a.txt"

	rows := []*model.IncrementalLedger{
		ledgerRow("rev-a", tenant, dataset, sourceKey, 1, model.IncrementalStateActive),
		ledgerRow("rev-b", tenant, dataset, sourceKey, 2, model.IncrementalStateFailed),
	}
	for _, row := range rows {
		if err := s.CreateIncrementalLedger(ctx, row); err != nil {
			t.Fatalf("create %s: %v", row.ID, err)
		}
	}

	newest, err := s.GetIncrementalLedger(ctx, tenant, dataset, sourceKey)
	if err != nil {
		t.Fatalf("newest: %v", err)
	}
	if newest.ID != "rev-b" {
		t.Fatalf("newest row = %s, want the failed attempt rev-b", newest.ID)
	}
	active, err := s.FindActiveIncrementalLedger(ctx, tenant, dataset, sourceKey)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	if active == nil || active.ID != "rev-a" {
		t.Fatalf("active row = %+v, want rev-a: B never became the served revision", active)
	}
}

// TestFindActiveIncrementalLedgerDoesNotResurrectATombstone is the other direction. A
// deleted source still has its old `active` row in the history; the row *after* it is the
// tombstone that took it out of service. Re-uploading the same bytes must therefore not
// be short-circuited by "we already have this content" — the engine document is
// disabled, so the bytes have to go in again.
//
// The read still returns the old active row (it is an honest answer to "what was
// served"); what must not happen is a caller treating a tombstoned key's history as a
// reason to skip. That is why the caller asks *after* checking the newest row's state:
// see change_event_dedupe.go::observationRevertsToActiveRevision, which only asks when
// the newest row is a failed attempt.
func TestFindActiveIncrementalLedgerDoesNotResurrectATombstone(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	const tenant, dataset, sourceKey = "tenant-ledger", "ds-ledger", "connector:c1:docs/deleted.txt"

	now := time.Now().UTC()
	active := ledgerRow("rev-live", tenant, dataset, sourceKey, 1, model.IncrementalStateActive)
	tombstone := ledgerRow("rev-gone", tenant, dataset, sourceKey, 2, model.IncrementalStateTombstone)
	tombstone.TombstonedAt = &now
	tombstone.PurgeAfterAt = &now
	for _, row := range []*model.IncrementalLedger{active, tombstone} {
		if err := s.CreateIncrementalLedger(ctx, row); err != nil {
			t.Fatalf("create %s: %v", row.ID, err)
		}
	}

	newest, err := s.GetIncrementalLedger(ctx, tenant, dataset, sourceKey)
	if err != nil {
		t.Fatalf("newest: %v", err)
	}
	if newest.State != model.IncrementalStateTombstone {
		t.Fatalf("newest state = %s, want tombstone", newest.State)
	}
	found, err := s.FindActiveIncrementalLedger(ctx, tenant, dataset, sourceKey)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	if found == nil || found.ID != "rev-live" {
		t.Fatalf("active row = %+v, want the historical rev-live row", found)
	}
}

func TestFindActiveIncrementalLedgerIgnoresOtherKeysAndReplacedRevisions(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	const tenant, dataset, sourceKey = "tenant-ledger", "ds-ledger", "connector:c1:docs/a.txt"

	rows := []*model.IncrementalLedger{
		ledgerRow("rev-old", tenant, dataset, sourceKey, 1, model.IncrementalStateReplaced),
		ledgerRow("rev-other", tenant, dataset, "connector:c1:docs/b.txt", 1, model.IncrementalStateActive),
		ledgerRow("rev-other-tenant", "tenant-elsewhere", dataset, sourceKey, 1, model.IncrementalStateActive),
	}
	for _, row := range rows {
		if err := s.CreateIncrementalLedger(ctx, row); err != nil {
			t.Fatalf("create %s: %v", row.ID, err)
		}
	}

	found, err := s.FindActiveIncrementalLedger(ctx, tenant, dataset, sourceKey)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	if found != nil {
		t.Fatalf("active row = %+v, want nil: replaced is not served and the other rows are other keys", found)
	}
}

// A connector's namespace is `connector:<id>:`, and the delete asks the store to drop it
// whole. The match has to be exact on the prefix: source keys carry real underscores
// (`connector:c1:postgresql:rgx_src:public.users`), and `LIKE 'connector:c1:%'` would also
// swallow a key under a `c1X` namespace.
func TestDeleteIncrementalLedgerBySourceKeyPrefixIsExactAndScoped(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	const tenant, dataset = "tenant-ledger", "ds-ledger"

	for _, row := range []*model.IncrementalLedger{
		ledgerRow("rev-a1", tenant, dataset, "connector:c1:postgresql:rgx_src:public.users", 1, model.IncrementalStateActive),
		ledgerRow("rev-a2", tenant, dataset, "connector:c1:postgresql:rgx_src:public.orders", 1, model.IncrementalStateTombstone),
		ledgerRow("rev-decoy", tenant, dataset, "connector:c1X:postgresql:rgx_src:public.users", 1, model.IncrementalStateActive),
		ledgerRow("rev-other", tenant, dataset, "connector:c2:postgresql:rgx_src:public.users", 1, model.IncrementalStateActive),
		ledgerRow("rev-other-dataset", tenant, "ds-other", "connector:c1:postgresql:rgx_src:public.users", 1, model.IncrementalStateActive),
	} {
		if err := s.CreateIncrementalLedger(ctx, row); err != nil {
			t.Fatalf("create %s: %v", row.ID, err)
		}
	}

	removed, err := s.DeleteIncrementalLedgerBySourceKeyPrefix(ctx, tenant, dataset, "connector:c1:")
	if err != nil {
		t.Fatalf("delete by prefix: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want the two rows of connector c1", removed)
	}
	left, err := s.ListIncrementalLedger(ctx, tenant, dataset)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	got := map[string]bool{}
	for _, row := range left {
		got[row.ID] = true
	}
	if len(got) != 2 || !got["rev-decoy"] || !got["rev-other"] {
		t.Fatalf("surviving rows = %v, want the c1X decoy and the other connector", got)
	}
	if _, err := s.GetIncrementalLedger(ctx, tenant, "ds-other", "connector:c1:postgresql:rgx_src:public.users"); err != nil {
		t.Fatalf("other dataset row: %v", err)
	}
}

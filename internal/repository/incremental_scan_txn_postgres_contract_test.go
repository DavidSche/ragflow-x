package repository

// doc/340 S4 commits two writes that must both happen or neither: the page's change
// events and the checkpoint that moves past them. SQLite proves the decision; this
// contract proves the pair survives a real PostgreSQL transaction, where the
// checkpoint move is an UPDATE whose RowsAffected decides whether the connector still
// exists. Run it against a tree where the connector check trusts `RowsAffected == 0`
// silently (`_ = update.RowsAffected` in commitScanBatchOnce) and the events commit
// while the cursor does not — which is exactly the state the SQLite guard names.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestCommitScanBatchIsAtomicOnPostgreSQL(t *testing.T) {
	repo := newPostgresContractStore(t)
	ctx := context.Background()
	connectorID := "conn-pg-s4"
	seedScanBatchConnector(t, repo.(*store), "tenant-pg", connectorID, `{"docs/a.txt":"rev-1"}`)
	scope := changeEventScope{tenant: "tenant-pg", dataset: "dataset-" + connectorID, scan: "scan-pg"}
	events := seedScanBatchEvents(scope, []string{"a", "b", "c"})
	cursorJSON := fmt.Sprintf(`{"docs/a.txt":%q,"docs/b.txt":%q,"docs/c.txt":%q}`,
		events[0].SourceChangeID, events[1].SourceChangeID, events[2].SourceChangeID)
	hashes := []string{"hash-a", "hash-b", "hash-c"}
	batch := ScanBatch{TenantID: "tenant-pg", ConnectorID: connectorID,
		CursorBaseJSON: `{"docs/a.txt":"rev-1"}`, CursorSet: cursorDelta(cursorJSON), Events: events}

	// The connector is gone by the time the batch commits (an operator deleted it
	// while the scan was downloading). The batch must not leave events behind that
	// name a binding nobody can resolve.
	gone := batch
	gone.ConnectorID = "conn-pg-missing"
	if _, err := repo.CommitScanBatch(ctx, gone); !errors.Is(err, ErrScanBatchConnectorGone) {
		t.Fatalf("commit error = %v, want ErrScanBatchConnectorGone", err)
	}
	if open := scanBatchEventsOf(t, repo.(*store), "tenant-pg", scope.dataset, hashes); len(open) != 0 {
		t.Fatalf("a rolled back batch left %d events on PostgreSQL", len(open))
	}

	// The same batch, against the connector that exists, commits both halves.
	result, err := repo.CommitScanBatch(ctx, batch)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !result.CursorMoved || len(result.EventIDs) != 3 {
		t.Fatalf("commit result = %+v, want the cursor moved and three events", result)
	}
	cursor := scanBatchCursor(t, repo.(*store), "tenant-pg", connectorID)
	for i, key := range []string{"docs/a.txt", "docs/b.txt", "docs/c.txt"} {
		if cursor[key] != events[i].SourceChangeID {
			t.Fatalf("cursor[%s] = %q, want %q", key, cursor[key], events[i].SourceChangeID)
		}
	}
	if open := scanBatchEventsOf(t, repo.(*store), "tenant-pg", scope.dataset, hashes); len(open) != 3 {
		t.Fatalf("committed batch left %d events, want 3", len(open))
	}

	// Replaying the committed batch is a re-scan, not a second delivery.
	replayed, err := repo.CommitScanBatch(ctx, batch)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(replayed.EventIDs) != 3 {
		t.Fatalf("replay produced %d events, want the original 3", len(replayed.EventIDs))
	}
	if open := scanBatchEventsOf(t, repo.(*store), "tenant-pg", scope.dataset, hashes); len(open) != 3 {
		t.Fatalf("replay left %d open events, want 3", len(open))
	}
}

func TestCommitScanBatchSharesTheHeadSequenceOnPostgreSQL(t *testing.T) {
	repo := newPostgresContractStore(t)
	ctx := context.Background()
	connectorID := "conn-pg-seq"
	seedScanBatchConnector(t, repo.(*store), "tenant-pg", connectorID, `{}`)
	scope := changeEventScope{tenant: "tenant-pg", dataset: "dataset-" + connectorID, scan: "scan-pg"}

	// One source key hash, written by two callers: a scan batch (which appends inside
	// its own transaction) and a single append (which opens its own). They must land on
	// the same head counter, because a batch that skipped the head lock would hand out
	// a sequence the single append already used.
	batchEvent := scope.request(model.ChangeOpUpsert, "etag-1", "open-pg")
	batchEvent.SourceKey = "/docs/pg"
	batchEvent.SourceKeyHash = "hash-pg"
	batchEvent.IdempotencyKey = "delivery-pg-batch"
	batch := ScanBatch{
		TenantID: "tenant-pg", ConnectorID: connectorID,
		CursorBaseJSON: `{}`,
		CursorSet:      map[string]string{"docs/pg": batchEvent.SourceChangeID},
		Events:         []AppendChangeEventRequest{batchEvent},
	}
	if _, err := repo.CommitScanBatch(ctx, batch); err != nil {
		t.Fatalf("commit batch: %v", err)
	}

	single := scope.request(model.ChangeOpUpsert, "etag-2", "open-pg-later")
	single.SourceKey = "/docs/pg"
	single.SourceKeyHash = "hash-pg"
	single.IdempotencyKey = "delivery-pg-single"
	appended, err := repo.AppendChangeEvent(ctx, single)
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	// A different open dedupe key means a different unfinished change, so the single
	// append supersedes the batch's event and must be allocated the next sequence —
	// which only holds if the batch advanced the same head counter.
	open, err := repo.ListOpenChangeEvents(ctx, "tenant-pg", scope.dataset, "hash-pg")
	if err != nil {
		t.Fatalf("list open events: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("open events = %d, want exactly the superseding one", len(open))
	}
	if open[0].ID != appended.ID {
		t.Fatalf("open event = %s, want the later append %s", open[0].ID, appended.ID)
	}
	if open[0].SourceEventSeq <= 1 {
		t.Fatalf("source seq = %d, want a second sequence allocated after the batch's", open[0].SourceEventSeq)
	}
}

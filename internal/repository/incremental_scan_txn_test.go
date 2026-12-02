package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

// These are doc/340 S4's guards. They are written against the two ways the
// checkpoint/event pair can disagree, which is the only thing this file is about:
//
//	S29  an event append that fails must not let the checkpoint move
//	A ↔ E the checkpoint may only name revisions whose events are on disk
//
// They deliberately use SQLite: a rollback that only works on one engine is not a
// rollback. The PostgreSQL contract suite covers the same transaction under
// concurrency.

func seedScanBatchConnector(t *testing.T, s *store, tenantID, connectorID, cursorJSON string) *model.Connector {
	t.Helper()
	c := &model.Connector{
		ID:                 connectorID,
		TenantID:           tenantID,
		Name:               connectorID,
		Provider:           model.ConnectorProviderS3,
		AdapterKind:        model.ConnectorAdapterNative,
		TargetDatasetID:    "dataset-" + connectorID,
		SourceOwnershipKey: "scan-batch:" + connectorID,
		SpecJSON:           `{"endpoint":"http://127.0.0.1:1","bucket":"b"}`,
		CursorJSON:         cursorJSON,
		ScheduleKind:       model.ConnectorScheduleManual,
		Enabled:            true,
		Status:             model.ConnectorStatusIdle,
	}
	if err := s.CreateConnector(context.Background(), c); err != nil {
		t.Fatalf("seed connector: %v", err)
	}
	return c
}

func scanBatchCursor(t *testing.T, s *store, tenantID, connectorID string) map[string]string {
	t.Helper()
	c, err := s.GetConnector(context.Background(), tenantID, connectorID)
	if err != nil {
		t.Fatalf("reload connector: %v", err)
	}
	cursor := map[string]string{}
	if err := json.Unmarshal([]byte(c.CursorJSON), &cursor); err != nil {
		t.Fatalf("cursor %q is not JSON: %v", c.CursorJSON, err)
	}
	return cursor
}

func scanBatchEventsOf(t *testing.T, s *store, tenantID, datasetID string, sourceKeyHashes []string) []model.ChangeEvent {
	t.Helper()
	var events []model.ChangeEvent
	for _, hash := range sourceKeyHashes {
		open, err := s.ListOpenChangeEvents(context.Background(), tenantID, datasetID, hash)
		if err != nil {
			t.Fatalf("list open events for %s: %v", hash, err)
		}
		events = append(events, open...)
	}
	return events
}

func seedScanBatchEvents(scope changeEventScope, keys []string) []AppendChangeEventRequest {
	requests := make([]AppendChangeEventRequest, 0, len(keys))
	for _, key := range keys {
		req := scope.request(model.ChangeOpUpsert, "etag-"+key, "open-"+key)
		req.SourceKey = "/docs/" + key
		req.SourceKeyHash = "hash-" + key
		req.IdempotencyKey = "delivery-" + key
		requests = append(requests, req)
	}
	return requests
}

// TestScanCheckpointDoesNotMoveWhenEventWriteFails is doc/340 S29: the batch is
// all-or-nothing, in both directions. The failing append is the *second* event, so
// a partial commit (event 1 + cursor) would be visible if the transaction were
// per-statement rather than per-batch.
func TestScanCheckpointDoesNotMoveWhenEventWriteFails(t *testing.T) {
	store := changeEventStore(t)
	seedScanBatchConnector(t, store, "tenant-s4", "conn-s4", `{"docs/a.txt":"rev-1"}`)
	scope := changeEventScope{tenant: "tenant-s4", dataset: "dataset-conn-s4", scan: "scan-1"}
	events := seedScanBatchEvents(scope, []string{"a", "b"})

	// Fault injection, not validation: the batch is well-formed, and it is the
	// *second* insert into rgx_change_event that fails. A per-statement writer would
	// have left event 1 and the new checkpoint behind; only one transaction around
	// both writes can undo the first insert too.
	injected := errors.New("injected change event write failure")
	eventWrites := 0
	if err := store.DB.Callback().Create().Before("gorm:create").Register("s4_inject_event_write_failure",
		func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "rgx_change_event" {
				return
			}
			eventWrites++
			if eventWrites == 2 {
				// Intentional fault injection. AddError only stores the error on the
				// *gorm.DB and returns it, so there is no verdict to inspect here: the
				// transaction is what must surface it.
				_ = tx.AddError(injected)
			}
		}); err != nil {
		t.Fatalf("register fault injection: %v", err)
	}
	t.Cleanup(func() {
		_ = store.DB.Callback().Create().Remove("s4_inject_event_write_failure")
	})

	ctx := context.Background()
	cursorJSON := fmt.Sprintf(`{"docs/a.txt":%q,"docs/b.txt":%q}`, events[0].SourceChangeID, events[1].SourceChangeID)
	_, err := store.CommitScanBatch(ctx, ScanBatch{
		TenantID:    "tenant-s4",
		ConnectorID: "conn-s4",
		CursorJSON:  cursorJSON,
		Events:      events,
	})
	if !errors.Is(err, injected) {
		t.Fatalf("commit error = %v, want the injected event write failure", err)
	}
	if cursor := scanBatchCursor(t, store, "tenant-s4", "conn-s4"); cursor["docs/a.txt"] != "rev-1" {
		t.Fatalf("checkpoint moved past an event that was never written: %+v", cursor)
	}
	if open := scanBatchEventsOf(t, store, "tenant-s4", "dataset-conn-s4", []string{"hash-a", "hash-b"}); len(open) != 0 {
		t.Fatalf("rolled back batch left %d events behind", len(open))
	}

	// With the injection lifted the same batch commits both writes...
	if err := store.DB.Callback().Create().Remove("s4_inject_event_write_failure"); err != nil {
		t.Fatalf("remove fault injection: %v", err)
	}
	result, err := store.CommitScanBatch(ctx, ScanBatch{
		TenantID:    "tenant-s4",
		ConnectorID: "conn-s4",
		CursorJSON:  cursorJSON,
		Events:      events,
	})
	if err != nil {
		t.Fatalf("commit after repair: %v", err)
	}
	if !result.CursorMoved || len(result.EventIDs) != 2 {
		t.Fatalf("commit result = %+v, want cursor moved and two events", result)
	}
	cursor := scanBatchCursor(t, store, "tenant-s4", "conn-s4")
	if cursor["docs/a.txt"] != events[0].SourceChangeID || cursor["docs/b.txt"] != events[1].SourceChangeID {
		t.Fatalf("cursor = %+v, want both advances", cursor)
	}

	// ...and replaying it (a retry after an ambiguous commit, or a re-scan of a page
	// whose cursor was rolled back) queues no second copy.
	replayed, err := store.CommitScanBatch(ctx, ScanBatch{
		TenantID:    "tenant-s4",
		ConnectorID: "conn-s4",
		CursorJSON:  cursorJSON,
		Events:      events,
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(replayed.EventIDs) != 2 || replayed.EventIDs[0] != result.EventIDs[0] || replayed.EventIDs[1] != result.EventIDs[1] {
		t.Fatalf("replay produced different events: %v vs %v", replayed.EventIDs, result.EventIDs)
	}
	if open := scanBatchEventsOf(t, store, "tenant-s4", "dataset-conn-s4", []string{"hash-a", "hash-b"}); len(open) != 2 {
		t.Fatalf("replay left %d open events, want the original 2", len(open))
	}
}

// TestCheckpointNeverExceedsPersistedEvents is doc/340 S4's invariant in both
// directions: every revision the checkpoint names has an event on disk, and every
// event on disk is named by the checkpoint. One direction catches a scan that
// skipped a change; the other catches an event that no checkpoint will ever
// justify (which is how a re-scan ends up queueing the same change twice).
func TestCheckpointNeverExceedsPersistedEvents(t *testing.T) {
	store := changeEventStore(t)
	seedScanBatchConnector(t, store, "tenant-s4", "conn-s4", `{}`)
	scope := changeEventScope{tenant: "tenant-s4", dataset: "dataset-conn-s4", scan: "scan-1"}
	keys := []string{"a", "b", "c"}
	events := seedScanBatchEvents(scope, keys)

	ctx := context.Background()
	// The checkpoint names the revisions the events carry, which is what makes the
	// two halves comparable at all: an event's SourceChangeID *is* the revision the
	// cursor stores for that key.
	cursorJSON := fmt.Sprintf(`{"docs/a.txt":%q,"docs/b.txt":%q,"docs/c.txt":%q}`,
		events[0].SourceChangeID, events[1].SourceChangeID, events[2].SourceChangeID)
	if _, err := store.CommitScanBatch(ctx, ScanBatch{
		TenantID: "tenant-s4", ConnectorID: "conn-s4",
		CursorJSON: cursorJSON, Events: events,
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	cursor := scanBatchCursor(t, store, "tenant-s4", "conn-s4")
	persisted := scanBatchEventsOf(t, store, "tenant-s4", "dataset-conn-s4", []string{"hash-a", "hash-b", "hash-c"})
	if len(persisted) != len(cursor) {
		t.Fatalf("cursor has %d entries but %d events were persisted", len(cursor), len(persisted))
	}
	byChangeID := make(map[string]model.ChangeEvent, len(persisted))
	for _, event := range persisted {
		byChangeID[event.SourceChangeID] = event
	}
	for key, revision := range cursor {
		if _, ok := byChangeID[revision]; !ok {
			t.Fatalf("checkpoint names %s=%s but no event was persisted for that revision", key, revision)
		}
	}
	for revision, event := range byChangeID {
		if event.Status != model.ChangeEventPending {
			t.Fatalf("event %s status = %s, want pending", revision, event.Status)
		}
		if event.ScanID != scope.scan {
			t.Fatalf("event %s scan = %s, want %s", revision, event.ScanID, scope.scan)
		}
	}
}

// TestCommitScanBatchRollsBackEventsWhenTheConnectorIsGone keeps the pair honest
// in the one case where the events are valid but the checkpoint has nowhere to
// live: a connector deleted mid-scan must not leave events behind that a future
// scan of the same (recreated) connector would queue a second time.
func TestCommitScanBatchRollsBackEventsWhenTheConnectorIsGone(t *testing.T) {
	store := changeEventStore(t)
	seedScanBatchConnector(t, store, "tenant-s4", "conn-gone", `{}`)
	scope := changeEventScope{tenant: "tenant-s4", dataset: "dataset-conn-gone", scan: "scan-1"}
	events := seedScanBatchEvents(scope, []string{"a"})

	ctx := context.Background()
	if _, err := store.DeleteConnector(ctx, "tenant-s4", "conn-gone"); err != nil {
		t.Fatalf("delete connector: %v", err)
	}
	_, err := store.CommitScanBatch(ctx, ScanBatch{
		TenantID: "tenant-s4", ConnectorID: "conn-gone",
		CursorJSON: `{"docs/a.txt":"rev-a"}`, Events: events,
	})
	if !errors.Is(err, ErrScanBatchConnectorGone) {
		t.Fatalf("commit error = %v, want ErrScanBatchConnectorGone", err)
	}
	if open := scanBatchEventsOf(t, store, "tenant-s4", "dataset-conn-gone", []string{"hash-a"}); len(open) != 0 {
		t.Fatalf("a batch with no checkpoint left %d events behind", len(open))
	}
}

// TestCommitScanBatchRefusesAForeignTenantEvent is the tenant boundary: a scan may
// not queue a change into another tenant's ledger, which would be a cross-tenant
// write wearing a checkpoint's clothes.
func TestCommitScanBatchRefusesAForeignTenantEvent(t *testing.T) {
	store := changeEventStore(t)
	seedScanBatchConnector(t, store, "tenant-s4", "conn-s4", `{}`)
	scope := changeEventScope{tenant: "tenant-other", dataset: "dataset-other", scan: "scan-1"}
	events := seedScanBatchEvents(scope, []string{"a"})

	_, err := store.CommitScanBatch(context.Background(), ScanBatch{
		TenantID: "tenant-s4", ConnectorID: "conn-s4",
		CursorJSON: `{"docs/a.txt":"rev-a"}`, Events: events,
	})
	if !errors.Is(err, ErrScanBatchInvalid) {
		t.Fatalf("commit error = %v, want ErrScanBatchInvalid", err)
	}
	if open := scanBatchEventsOf(t, store, "tenant-other", "dataset-other", []string{"hash-a"}); len(open) != 0 {
		t.Fatalf("foreign-tenant event was written: %d rows", len(open))
	}
}

// TestCommitScanBatchRefusesAnEmptyBatch keeps the "nothing happened" case from
// being a successful no-op that a caller can mistake for a committed page.
func TestCommitScanBatchRefusesAnEmptyBatch(t *testing.T) {
	store := changeEventStore(t)
	seedScanBatchConnector(t, store, "tenant-s4", "conn-s4", `{}`)
	_, err := store.CommitScanBatch(context.Background(), ScanBatch{TenantID: "tenant-s4", ConnectorID: "conn-s4"})
	if !errors.Is(err, ErrScanBatchInvalid) {
		t.Fatalf("commit error = %v, want ErrScanBatchInvalid", err)
	}
}

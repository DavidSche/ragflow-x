package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

// This file is doc/340 S4: the transaction boundary a scan commits through.
//
// The rule it enforces is one sentence long — *the checkpoint may only move in
// the same transaction that records what the checkpoint is moving past*. Two
// ways to get it wrong, both of which have shipped in real systems:
//
//	checkpoint first, events later  -> an interrupted run skips the changes it
//	                                   already claimed to have seen, forever
//	events first, checkpoint later  -> a retry replays the same changes, and the
//	                                   ledger has to be the one that de-duplicates
//
// Neither is acceptable here, so both writes share one transaction: if the event
// append fails, the cursor keeps its old value and the next run re-scans the same
// page (doc/340 S29). The events are delivered through
// AppendChangeEventRequest.IdempotencyKey, so the replay is recognisable rather
// than duplicated.

const (
	// scanBatchCommitAttempts bounds replay of a whole batch when two scans race
	// on the same source head. Every attempt is a complete transaction, so a
	// neighbour's contention costs another transaction, never a half-commit.
	scanBatchCommitAttempts = 3

	// scanBatchCursorAttempts bounds the cursor's own compare-and-set: a batch
	// names the checkpoint text it was computed from, and a writer that finds the
	// row moved reads the new text and applies its delta on top of it. Eight
	// attempts is far past what one connector's own pages can produce; a run that
	// exhausts them is contending with something it cannot see, and failing the
	// batch (events and cursor both) is better than guessing.
	scanBatchCursorAttempts = 8
)

var (
	// ErrScanBatchInvalid rejects a batch that cannot be committed as stated.
	ErrScanBatchInvalid = errors.New("incremental scan batch is invalid")
	// ErrScanBatchConnectorGone means the checkpoint has nowhere to live: the
	// connector row was deleted while the scan was running. Advancing a cursor
	// that no longer exists would silently lose the scan, so the batch rolls back.
	ErrScanBatchConnectorGone = errors.New("incremental scan batch targets a connector that no longer exists")
	// ErrScanBatchCursorContended means the checkpoint moved under the batch more
	// often than the compare-and-set is willing to retry. Nothing was written.
	ErrScanBatchCursorContended = errors.New("incremental scan batch could not advance the checkpoint: it kept moving")
)

// IncrementalScanRepo is the scan's commit boundary (doc/340 S4).
//
// It is deliberately separate from ChangeEventRepo: ChangeEventRepo owns the
// event ledger's own consistency, while this one owns the promise *between* two
// tables (the checkpoint on rgx_connector and the events in rgx_change_event).
// A commit path that could write one without the other would be a way around the
// only invariant this file exists to enforce.
type IncrementalScanRepo interface {
	// CommitScanBatch records a scan's observations and advances its checkpoint in
	// one transaction. On any failure neither write survives.
	CommitScanBatch(ctx context.Context, batch ScanBatch) (*ScanBatchResult, error)
}

// ScanBatch is one durable step of a connector scan: the events the scan
// observed and the checkpoint that says it observed them.
type ScanBatch struct {
	TenantID    string
	ConnectorID string

	// CursorBaseJSON is the checkpoint this batch was computed from — the exact
	// `cursor_json` text the scanner read. The write is a compare-and-set on it:
	// if another writer moved the checkpoint first, its keys survive and this
	// batch's delta is applied on top of them instead of replacing them. Empty
	// means "whatever the row holds now", which is only right for a batch that
	// carries no cursor delta.
	CursorBaseJSON string

	// CursorSet is the delta to merge in, key -> revision.
	CursorSet map[string]string
	// CursorRemove is the delta to delete. Explicit rather than implied by
	// absence: a whole-map write cannot tell "this key moved" from "this writer
	// never saw that key", and treating the second as a deletion is exactly the
	// lost update this batch shape exists to prevent.
	CursorRemove []string

	// Events are appended in order, inside the same transaction as the cursor
	// write. Their TenantID must match the batch: a scan cannot queue changes
	// into someone else's tenant.
	Events []AppendChangeEventRequest
}

// movesCursor reports whether the batch asks for a checkpoint write.
func (b ScanBatch) movesCursor() bool {
	return len(b.CursorSet) > 0 || len(b.CursorRemove) > 0
}

// ScanBatchResult reports what the committed transaction actually did.
type ScanBatchResult struct {
	// EventIDs are the events that now represent the batch's observations. A
	// replayed delivery appears once, with the id it already had.
	EventIDs []string
	// CursorMoved is false only for a cursor-less batch.
	CursorMoved bool
	// CursorJSON is the checkpoint as it stands on disk after the commit (empty
	// when the batch moved no cursor). It is the base for the caller's next batch.
	CursorJSON string
	// MergedCursor is the key set `CursorJSON` spells out, so a caller can adopt
	// keys another writer committed rather than keep working from its own view.
	MergedCursor map[string]string
}

// CommitScanBatch writes a scan's events and its checkpoint in one transaction.
func (s *store) CommitScanBatch(ctx context.Context, batch ScanBatch) (*ScanBatchResult, error) {
	prepared, err := normalizeScanBatch(batch)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 1; attempt <= scanBatchCommitAttempts; attempt++ {
		result, err := s.commitScanBatchOnce(ctx, prepared)
		if err == nil {
			return result, nil
		}
		if !errors.Is(err, ErrSourceHeadContended) && !errors.Is(err, ErrScanBatchCursorContended) {
			return nil, err
		}
		// Both contendings are safe to replay whole: each attempt is a complete
		// transaction, the cursor merge is idempotent in both directions, and the
		// events carry delivery keys the append already dedupes on.
		lastErr = err
	}
	return nil, fmt.Errorf("incremental scan batch did not commit after %d attempts: %w", scanBatchCommitAttempts, lastErr)
}

func normalizeScanBatch(batch ScanBatch) (ScanBatch, error) {
	out := batch
	switch {
	case out.TenantID == "":
		return out, fmt.Errorf("%w: tenant is required", ErrScanBatchInvalid)
	case out.ConnectorID == "":
		return out, fmt.Errorf("%w: connector is required", ErrScanBatchInvalid)
	case !out.movesCursor() && len(out.Events) == 0:
		return out, fmt.Errorf("%w: a batch must move the cursor or record an event", ErrScanBatchInvalid)
	}
	if out.movesCursor() {
		// The base is read back from `cursor_json`, so anything that is not an
		// object means the caller (or the row) lost the shape this contract needs.
		if _, _, err := mergeCursorJSON(out.CursorBaseJSON, nil, nil); err != nil {
			return out, err
		}
		set := make(map[string]string, len(out.CursorSet))
		for key, revision := range out.CursorSet {
			if key == "" {
				return out, fmt.Errorf("%w: cursor key is empty", ErrScanBatchInvalid)
			}
			set[key] = revision
		}
		out.CursorSet = set
		out.CursorRemove = append([]string(nil), out.CursorRemove...)
	}
	out.Events = make([]AppendChangeEventRequest, 0, len(batch.Events))
	for _, request := range batch.Events {
		req, err := normalizeAppendRequest(request)
		if err != nil {
			return out, err
		}
		if req.TenantID != out.TenantID {
			return out, fmt.Errorf("%w: event tenant %q does not match the batch tenant %q",
				ErrScanBatchInvalid, req.TenantID, out.TenantID)
		}
		out.Events = append(out.Events, req)
	}
	return out, nil
}

func (s *store) commitScanBatchOnce(ctx context.Context, batch ScanBatch) (*ScanBatchResult, error) {
	var result *ScanBatchResult
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ids := make([]string, 0, len(batch.Events))
		seen := make(map[string]struct{}, len(batch.Events))
		for _, req := range batch.Events {
			event, err := appendChangeEventTx(tx, req)
			if err != nil {
				return err
			}
			if _, dup := seen[event.ID]; dup {
				// The same delivery named twice in one batch: the idempotency key
				// did its job, and the caller gets one id for it.
				continue
			}
			seen[event.ID] = struct{}{}
			ids = append(ids, event.ID)
		}
		moved := false
		cursorJSON := ""
		var merged map[string]string
		if batch.movesCursor() {
			var err error
			cursorJSON, merged, err = advanceConnectorCursorTx(tx, batch)
			if err != nil {
				return err
			}
			moved = true
		}
		result = &ScanBatchResult{EventIDs: ids, CursorMoved: moved, CursorJSON: cursorJSON, MergedCursor: merged}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// advanceConnectorCursorTx merges this batch's delta onto the checkpoint on disk
// and writes the result, retrying when another writer got there first.
//
// The compare-and-set is on `cursor_json` itself rather than on a version column:
// the text is the state being protected, it is written only through this function,
// and it needs no migration to be exact. A writer that loses the race reads the
// winner's text and applies its own delta to *that* — which is why the delta shape
// matters: merging a whole key set would write the loser's stale view of keys it
// simply did not know about.
func advanceConnectorCursorTx(tx *gorm.DB, batch ScanBatch) (string, map[string]string, error) {
	base := batch.CursorBaseJSON
	for attempt := 1; attempt <= scanBatchCursorAttempts; attempt++ {
		next, merged, err := mergeCursorJSON(base, batch.CursorSet, batch.CursorRemove)
		if err != nil {
			return "", nil, err
		}
		update := tx.Model(&model.Connector{}).
			Where("tenant_id = ? AND id = ? AND cursor_json = ?", batch.TenantID, batch.ConnectorID, base).
			Update("cursor_json", next)
		if update.Error != nil {
			return "", nil, update.Error
		}
		if update.RowsAffected > 0 {
			return next, merged, nil
		}
		// No row matched: either the connector is gone, or the checkpoint text is no
		// longer the one this batch was computed from. Only the second is retryable.
		var row struct {
			CursorJSON string
		}
		read := tx.Model(&model.Connector{}).
			Select("cursor_json").
			Where("tenant_id = ? AND id = ?", batch.TenantID, batch.ConnectorID).
			Take(&row)
		if read.Error != nil {
			if errors.Is(read.Error, gorm.ErrRecordNotFound) {
				return "", nil, ErrScanBatchConnectorGone
			}
			return "", nil, read.Error
		}
		base = row.CursorJSON
	}
	return "", nil, ErrScanBatchCursorContended
}

// mergeCursorJSON applies a cursor delta to the checkpoint text it was computed
// from, and returns the canonical text for the result plus the merged key set.
//
// The output is `json.Marshal` of a map, so equal key sets always produce equal
// bytes — the property the compare-and-set above relies on.
func mergeCursorJSON(base string, set map[string]string, remove []string) (string, map[string]string, error) {
	merged := map[string]string{}
	if strings.TrimSpace(base) != "" {
		if err := json.Unmarshal([]byte(base), &merged); err != nil {
			return "", nil, fmt.Errorf("%w: cursor is not a JSON object of revisions: %v", ErrScanBatchInvalid, err)
		}
	}
	for key, revision := range set {
		merged[key] = revision
	}
	for _, key := range remove {
		delete(merged, key)
	}
	buf, err := json.Marshal(merged)
	if err != nil {
		return "", nil, fmt.Errorf("%w: cursor cannot be encoded: %v", ErrScanBatchInvalid, err)
	}
	return string(buf), merged, nil
}

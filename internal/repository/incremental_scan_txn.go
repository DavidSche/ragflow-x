package repository

import (
	"context"
	"errors"
	"fmt"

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
)

var (
	// ErrScanBatchInvalid rejects a batch that cannot be committed as stated.
	ErrScanBatchInvalid = errors.New("incremental scan batch is invalid")
	// ErrScanBatchConnectorGone means the checkpoint has nowhere to live: the
	// connector row was deleted while the scan was running. Advancing a cursor
	// that no longer exists would silently lose the scan, so the batch rolls back.
	ErrScanBatchConnectorGone = errors.New("incremental scan batch targets a connector that no longer exists")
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

	// CursorJSON is the checkpoint as it must look after this batch. Empty means
	// "record the events without moving the cursor" (a batch that only queues).
	CursorJSON string

	// Events are appended in order, inside the same transaction as the cursor
	// write. Their TenantID must match the batch: a scan cannot queue changes
	// into someone else's tenant.
	Events []AppendChangeEventRequest
}

// ScanBatchResult reports what the committed transaction actually did.
type ScanBatchResult struct {
	// EventIDs are the events that now represent the batch's observations. A
	// replayed delivery appears once, with the id it already had.
	EventIDs []string
	// CursorMoved is false only for a cursor-less batch.
	CursorMoved bool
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
		if !errors.Is(err, ErrSourceHeadContended) {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("%w (%d attempts): %v", ErrSourceHeadContended, scanBatchCommitAttempts, lastErr)
}

func normalizeScanBatch(batch ScanBatch) (ScanBatch, error) {
	out := batch
	switch {
	case out.TenantID == "":
		return out, fmt.Errorf("%w: tenant is required", ErrScanBatchInvalid)
	case out.ConnectorID == "":
		return out, fmt.Errorf("%w: connector is required", ErrScanBatchInvalid)
	case out.CursorJSON == "" && len(out.Events) == 0:
		return out, fmt.Errorf("%w: a batch must move the cursor or record an event", ErrScanBatchInvalid)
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
		if batch.CursorJSON != "" {
			update := tx.Model(&model.Connector{}).
				Where("tenant_id = ? AND id = ?", batch.TenantID, batch.ConnectorID).
				Update("cursor_json", batch.CursorJSON)
			if update.Error != nil {
				return update.Error
			}
			if update.RowsAffected == 0 {
				return ErrScanBatchConnectorGone
			}
			moved = true
		}
		result = &ScanBatchResult{EventIDs: ids, CursorMoved: moved}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

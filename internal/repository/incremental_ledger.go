package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ErrIncrementalLedgerConflict is returned when another worker changed the
// ledger between the read and conditional update. Callers retry on the next
// sync instead of overwriting newer state.
var ErrIncrementalLedgerConflict = errors.New("incremental ledger changed concurrently")

func (s *store) GetIncrementalLedger(ctx context.Context, tenantID, datasetID, sourceKey string) (*model.IncrementalLedger, error) {
	var ledger model.IncrementalLedger
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND source_key = ?", tenantID, datasetID, sourceKey,
	).Order("revision DESC").First(&ledger).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ledger, nil
}

// FindActiveIncrementalLedger returns the newest *active* revision for one source key.
//
// GetIncrementalLedger answers "which row is newest", and after a failed attempt that
// row is the failure — not what readers are being served. doc/306 §0.5's revert rule
// ("the source went back to what is already published") is a question about the active
// revision, so it needs a different read: the newest row whose `state` is `active`.
//
// The two are not interchangeable and the difference is the A→B→A defect: B failed, B
// is the newest row, and A — the row before it — is still the document the engine
// serves. Asking "newest" would answer B; asking "newest active" answers A.
//
// Tombstones and replaced revisions are excluded by the `active` predicate, which is
// what keeps a deleted source from being resurrected by a matching fingerprint: a
// tombstoned key has no active row, so the caller uploads again (the engine document
// was disabled; "the bytes are the same" is not the question).
func (s *store) FindActiveIncrementalLedger(ctx context.Context, tenantID, datasetID, sourceKey string) (*model.IncrementalLedger, error) {
	var ledger model.IncrementalLedger
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND source_key = ? AND state = ?",
		tenantID, datasetID, sourceKey, model.IncrementalStateActive,
	).Order("revision DESC").First(&ledger).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ledger, nil
}

func (s *store) ListIncrementalLedger(ctx context.Context, tenantID, datasetID string) ([]model.IncrementalLedger, error) {
	rows := make([]model.IncrementalLedger, 0)
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ?", tenantID, datasetID,
	).Order("revision ASC").Find(&rows).Error
	return rows, err
}

// DeleteIncrementalLedgerBySourceKeyPrefix removes every revision recorded under one
// identity namespace.
//
// The namespace is `connector:<id>:`, and the one event that makes it permanently
// unreachable is the connector being deleted: nothing can produce a source key under
// that prefix again, so the rows answer no question — they only keep the dataset's
// freshness view reporting a source whose connector does not exist.
//
// The match is `substr(...)` and not `LIKE prefix || '%'`: source keys carry real
// underscores (`connector:…:postgresql:rgx_src:…`), and `_` is a LIKE wildcard, so the
// pattern would match keys the caller never named.
func (s *store) DeleteIncrementalLedgerBySourceKeyPrefix(ctx context.Context, tenantID, datasetID, prefix string) (int64, error) {
	if prefix == "" {
		return 0, gorm.ErrInvalidValue
	}
	result := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND substr(source_key, 1, ?) = ?",
		tenantID, datasetID, len(prefix), prefix,
	).Delete(&model.IncrementalLedger{})
	return result.RowsAffected, result.Error
}

// CountLiveIncrementalLedgerByContentHash answers "does any source of this tenant still
// own these bytes". `deleted` is excluded on purpose: that state is the tombstone left
// after a purge, and a tombstone records that the source existed — it must not keep the
// source's bytes on disk (doc/376). The `parsing` state is *included*: a revision that
// is still being read has bytes somebody is about to need.
func (s *store) CountLiveIncrementalLedgerByContentHash(ctx context.Context, tenantID, contentHash string) (int64, error) {
	var count int64
	err := s.WithContext(ctx).Model(&model.IncrementalLedger{}).
		Where("tenant_id = ? AND content_sha256 = ? AND state <> ?", tenantID, contentHash, model.IncrementalStateDeleted).
		Count(&count).Error
	return count, err
}

func (s *store) CreateIncrementalLedger(ctx context.Context, ledger *model.IncrementalLedger) error {
	return s.WithContext(ctx).Create(ledger).Error
}

// TouchIncrementalLedgerNameChecked stamps `name_checked_at` on one row.
//
// A targeted UPDATE rather than a read-modify-write of the whole row: the converge
// pass wrote its observation of this row earlier in the same pass, so replaying that
// copy here would undo whatever the settle did in between — and bumping `version`
// would make a concurrent settle's optimistic lock fail over a cosmetic stamp.
// Missing row (deleted between the scan and the stamp) is not an error: there is
// nothing left to take out of the scope.
func (s *store) TouchIncrementalLedgerNameChecked(ctx context.Context, id string, at time.Time) error {
	if id == "" {
		return gorm.ErrInvalidValue
	}
	return s.WithContext(ctx).Model(&model.IncrementalLedger{}).
		Where("id = ?", id).
		UpdateColumn("name_checked_at", at.UTC()).Error
}

func (s *store) UpdateIncrementalLedger(ctx context.Context, ledger *model.IncrementalLedger) error {
	if ledger == nil {
		return gorm.ErrInvalidValue
	}
	updates := map[string]interface{}{
		"name":                 ledger.Name,
		"content_sha256":       ledger.ContentSHA256,
		"parser_policy_hash":   ledger.ParserPolicyHash,
		"embedding_ref":        ledger.EmbeddingRef,
		"ragflow_document_id":  ledger.RAGFlowDocumentID,
		"previous_document_id": ledger.PreviousDocumentID,
		"parse_task_id":        ledger.ParseTaskID,
		"state":                ledger.State,
		"failure_reason":       ledger.FailureReason,
		"verified_at":          ledger.VerifiedAt,
		"last_seen_at":         ledger.LastSeenAt,
		"tombstoned_at":        ledger.TombstonedAt,
		"purge_after_at":       ledger.PurgeAfterAt,
		"version":              ledger.Version + 1,
		"updated_at":           time.Now().UTC(),
	}
	result := s.WithContext(ctx).Model(&model.IncrementalLedger{}).
		Where("id = ? AND version = ?", ledger.ID, ledger.Version).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrIncrementalLedgerConflict
	}
	ledger.Version++
	return nil
}

func (s *store) GetIncrementalLedgerByDocument(ctx context.Context, tenantID, ragflowDocumentID string) (*model.IncrementalLedger, error) {
	var ledger model.IncrementalLedger
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND ragflow_document_id = ?", tenantID, ragflowDocumentID,
	).Order("revision DESC").First(&ledger).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ledger, nil
}

package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// SourceSnapshotRepo is the completeness-proof store (doc/306 §11.6). It has two
// writers and one reader on purpose: a run opens a snapshot before it scans and
// closes it once, and everything else only ever asks "was the last one complete".
//
// There is no update-while-running method. A snapshot that could be patched page by
// page would let a crashed run leave a row that looks half-finished but complete, so
// progress lives in memory for the length of the run and is written once, at the end,
// in the same shape the operator will read.
type SourceSnapshotRepo interface {
	CreateSourceSnapshot(ctx context.Context, snap *model.SourceSnapshot) error
	FinishSourceSnapshot(ctx context.Context, snap *model.SourceSnapshot) (bool, error)
	GetSourceSnapshot(ctx context.Context, tenantID, id string) (*model.SourceSnapshot, error)
	LatestSourceSnapshot(ctx context.Context, tenantID, bindingID string) (*model.SourceSnapshot, error)
}

func (s *store) CreateSourceSnapshot(ctx context.Context, snap *model.SourceSnapshot) error {
	if snap.ID == "" {
		return fmt.Errorf("source snapshot requires an id")
	}
	return s.WithContext(ctx).Create(snap).Error
}

// FinishSourceSnapshot writes the verdict and its evidence. Only the columns a
// finished run owns are updated: `started_at`, `mode` and the scope promise are
// what the run opened with, and rewriting them at the end would let a failed run
// restate what it promised to cover.
func (s *store) FinishSourceSnapshot(ctx context.Context, snap *model.SourceSnapshot) (bool, error) {
	finished := snap.FinishedAt
	if finished == nil {
		now := time.Now().UTC()
		finished = &now
	}
	result := s.WithContext(ctx).Model(&model.SourceSnapshot{}).
		Where("tenant_id = ? AND id = ? AND status = ?", snap.TenantID, snap.ID, model.SnapshotStatusRunning).
		Updates(map[string]any{
			"status":               snap.Status,
			"finished_at":          finished,
			"shards_json":          snap.ShardsJSON,
			"page_count":           snap.PageCount,
			"pages_scanned":        snap.PagesScanned,
			"rows_scanned":         snap.RowsScanned,
			"distinct_pk_count":    snap.DistinctPKCount,
			"max_watermark":        snap.MaxWatermark,
			"last_key_json":        snap.LastKeyJSON,
			"eof":                  snap.EOF,
			"primary_key_set_hash": snap.PrimaryKeySetHash,
			"cursor_json":          snap.CursorJSON,
			"snapshot_isolation":   snap.SnapshotIsolation,
			"complete_reason":      snap.CompleteReason,
			"error":                snap.Error,
			"deletion_candidates":  snap.DeletionCandidates,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (s *store) GetSourceSnapshot(ctx context.Context, tenantID, id string) (*model.SourceSnapshot, error) {
	var snap model.SourceSnapshot
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&snap).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &snap, nil
}

// LatestSourceSnapshot answers "what did the last scan of this binding prove". It
// is ordered by start time rather than creation time because a retried run can be
// created out of order, and the question is about the newest observation.
func (s *store) LatestSourceSnapshot(ctx context.Context, tenantID, bindingID string) (*model.SourceSnapshot, error) {
	var snap model.SourceSnapshot
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND binding_id = ?", tenantID, bindingID).
		Order("started_at DESC").
		First(&snap).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &snap, nil
}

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
	PruneSourceSnapshots(ctx context.Context, cutoff time.Time, keep int) (map[string]int64, error)
	SourceSnapshotHealth(ctx context.Context) ([]SourceSnapshotHealth, error)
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

// PruneSourceSnapshots bounds the evidence table (doc/409 T26) and returns the
// number of rows removed per tenant, so the audit trail can say who lost what.
//
// A row is deleted only when it is *both* older than `cutoff` and outside the
// newest `keep` rows of its (tenant, binding, object) group. The condition is an
// intersection rather than a union on purpose: a union (`rank > keep OR started
// before cutoff`) would empty a binding that has not synced for longer than the
// window, and "why did the last run stop deleting" is exactly the question those
// rows answer. Intersected, the growth bound is still real — rows live at most
// `cutoff`, and at most `keep` per table — while the newest proof of every table
// survives regardless of how stale it is.
//
// `keep` must be at least 1: zero would allow deleting the only row that says the
// last scan completed, which is the row the deletion gate reads.
func (s *store) PruneSourceSnapshots(ctx context.Context, cutoff time.Time, keep int) (map[string]int64, error) {
	if keep < 1 {
		return nil, fmt.Errorf("source snapshot retention must keep at least one row per object")
	}
	// ROW_NUMBER over the group is the portable way to say "newest N per group" in
	// both dialects; the same shape is already used by migration-time dedupes.
	const ranked = `
		SELECT id, tenant_id, started_at FROM (
			SELECT id, tenant_id, started_at, ROW_NUMBER() OVER (
				PARTITION BY tenant_id, binding_id, object_name
				ORDER BY started_at DESC, id DESC
			) AS duplicate_rank
			FROM rgx_source_snapshot
		) ranked WHERE ranked.duplicate_rank > ? AND ranked.started_at < ?`

	counts := map[string]int64{}
	err := s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []struct {
			TenantID string
			Count    int64
		}
		countSQL := `SELECT tenant_id, COUNT(*) AS count FROM (` + ranked + `) doomed GROUP BY tenant_id`
		if err := tx.Raw(countSQL, keep, cutoff).Scan(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			counts[row.TenantID] = row.Count
		}
		// The delete re-derives the same set instead of carrying ids across two
		// statements: a snapshot written between the count and the delete is younger
		// than the cutoff anyway, so the two statements cannot disagree.
		deleteSQL := `DELETE FROM rgx_source_snapshot WHERE id IN (SELECT id FROM (` + ranked + `) doomed)`
		return tx.Exec(deleteSQL, keep, cutoff).Error
	})
	if err != nil {
		return nil, err
	}
	return counts, nil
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

// SourceSnapshotHealth is one binding's two snapshot readings (doc/409 T12): where the
// newest scan landed, and how old the newest *complete* proof is.
//
// Both come from one statement because they describe one binding: read separately, a run
// finishing between the two queries would produce a status from the newer row and a lag
// from the older picture, and the pair would look like "running since 4 hours ago".
type SourceSnapshotHealth struct {
	TenantID     string
	BindingID    string
	Status       string     // status of the newest row (by started_at, then id)
	StartedAt    time.Time  // that row's start
	LastComplete *time.Time // newest `complete` finished_at; nil means "never proved anything"
}

// SourceSnapshotHealth returns one row per (tenant, binding) that has ever opened a
// snapshot, newest row first.
//
// The window ranks the newest row per binding and a windowed `MAX(CASE …)` carries the
// newest complete `finished_at` alongside it, so a binding whose latest run aborted still
// reports the age of the proof it last had — which is the number the lag alert acts on.
// `MAX(…) OVER` yields an aggregate type, so the timestamps go through parseAggregateTime
// (SQLite hands back text, PostgreSQL hands back time.Time).
func (s *store) SourceSnapshotHealth(ctx context.Context) ([]SourceSnapshotHealth, error) {
	const query = `
		SELECT tenant_id, binding_id, status, started_at, last_complete_at FROM (
			SELECT tenant_id, binding_id, status, started_at,
				MAX(CASE WHEN status = 'complete' THEN finished_at END) OVER (
					PARTITION BY tenant_id, binding_id
				) AS last_complete_at,
				ROW_NUMBER() OVER (
					PARTITION BY tenant_id, binding_id
					ORDER BY started_at DESC, id DESC
				) AS latest_rank
			FROM rgx_source_snapshot
		) ranked WHERE ranked.latest_rank = 1`
	rows, err := s.WithContext(ctx).Raw(query).Rows()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]SourceSnapshotHealth, 0, 32)
	for rows.Next() {
		var (
			health     SourceSnapshotHealth
			started    any
			completion any
		)
		if err := rows.Scan(&health.TenantID, &health.BindingID, &health.Status, &started, &completion); err != nil {
			return nil, err
		}
		if parsed, ok := parseAggregateTime(started); ok {
			health.StartedAt = parsed
		}
		// Absence is not an error here: "never completed" is a reading, and the caller
		// publishes it as its own series rather than a lag of zero.
		if parsed, ok := parseAggregateTime(completion); ok {
			health.LastComplete = &parsed
		}
		out = append(out, health)
	}
	return out, rows.Err()
}

// ConnectorSchedule is the scheduling half of doc/409 T12's lag yardstick: what cadence a
// binding promised. Only the columns the reading needs, and only enabled bindings — a
// disabled source has no freshness expectation to be measured against.
type ConnectorSchedule struct {
	ID            string
	TenantID      string
	ScheduleKind  string
	ScheduleValue int
}

// ListEnabledConnectorSchedules returns every enabled, non-deleted binding's schedule.
//
// It goes through the ORM model (not raw SQL) so GORM's soft-delete scope applies: a
// deleted binding must not keep publishing a lag series, and a hand-written
// `deleted_at IS NULL` would be a second place that fact is encoded.
func (s *store) ListEnabledConnectorSchedules(ctx context.Context) ([]ConnectorSchedule, error) {
	var rows []ConnectorSchedule
	err := s.WithContext(ctx).Model(&model.Connector{}).
		Select("id, tenant_id, schedule_kind, schedule_value").
		Where("enabled = ?", true).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

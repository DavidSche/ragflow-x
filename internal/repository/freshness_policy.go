package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Freshness policy storage (doc/306 §11.5, G4 in doc/412).
//
// Four methods, and the shape of the API follows from one question: what does a
// caller need to answer "is this row late"? The dataset surface needs one
// resolved answer, the overview needs every answer in this tenant, and the write
// path needs to disappear a row when a field is cleared. There is deliberately no
// "list by scope" variant — the resolved read is the service's job, and a
// repository method that resolves would be the second place precedence is written
// down.
type FreshnessPolicyRepo interface {
	// ListFreshnessPolicies returns every row of one tenant: the default plus any
	// dataset overrides. One read, so the overview does not become N queries.
	ListFreshnessPolicies(ctx context.Context, tenantID string) ([]model.FreshnessPolicy, error)
	// GetFreshnessPolicy reads exactly one scope row; a missing row is (nil, nil),
	// which is how the caller distinguishes "inherits" from "stored empty".
	GetFreshnessPolicy(ctx context.Context, tenantID, scopeType, scopeID string) (*model.FreshnessPolicy, error)
	// UpsertFreshnessPolicy writes the row for its own scope. The conflict target is
	// the unique index, so two concurrent saves of the same scope converge on the
	// last writer instead of inserting a second default.
	UpsertFreshnessPolicy(ctx context.Context, row *model.FreshnessPolicy) error
	// DeleteFreshnessPolicy removes one scope row and reports whether it existed.
	DeleteFreshnessPolicy(ctx context.Context, tenantID, scopeType, scopeID string) (bool, error)
}

func (s *store) ListFreshnessPolicies(ctx context.Context, tenantID string) ([]model.FreshnessPolicy, error) {
	rows := make([]model.FreshnessPolicy, 0)
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Find(&rows).Error
	return rows, err
}

func (s *store) GetFreshnessPolicy(ctx context.Context, tenantID, scopeType, scopeID string) (*model.FreshnessPolicy, error) {
	var row model.FreshnessPolicy
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND scope_type = ? AND scope_id = ?", tenantID, scopeType, scopeID,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) UpsertFreshnessPolicy(ctx context.Context, row *model.FreshnessPolicy) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "scope_type"}, {Name: "scope_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			// The four thresholds are assigned from the incoming row including the
			// nils: clearing one field back to "not compared" is a real edit, and
			// `COALESCE(excluded.x, x)` would make it impossible to undo.
			"sync_sla_minutes":       row.SyncSLAMinutes,
			"publish_sla_minutes":    row.PublishSLAMinutes,
			"check_interval_minutes": row.CheckIntervalMinutes,
			"content_review_days":    row.ContentReviewDays,
			"updated_by":             row.UpdatedBy,
			"updated_at":             row.UpdatedAt,
		}),
	}).Create(row).Error
}

func (s *store) DeleteFreshnessPolicy(ctx context.Context, tenantID, scopeType, scopeID string) (bool, error) {
	result := s.WithContext(ctx).Where(
		"tenant_id = ? AND scope_type = ? AND scope_id = ?", tenantID, scopeType, scopeID,
	).Delete(&model.FreshnessPolicy{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

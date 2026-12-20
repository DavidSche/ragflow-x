package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// SensitivityRoutingPolicyRepo stores the tenant's grading → routing rules
// (doc/develop/419 row 11). One row per sensitivity level; reading the rule that
// applies to a request is a single-row lookup by (tenant, sensitivity).
type SensitivityRoutingPolicyRepo interface {
	// ListSensitivityRoutingPolicies returns every rule of one tenant, ordered by
	// rank so the panel lists public → top_secret without the caller sorting.
	ListSensitivityRoutingPolicies(ctx context.Context, tenantID string) ([]model.SensitivityRoutingPolicy, error)
	// GetSensitivityRoutingPolicy reads one rule by sensitivity. A missing row is
	// (nil, nil): the caller must distinguish "no rule" from "rule with empty
	// fields", because one means "not routed" and the other means "routed, model
	// unchanged".
	GetSensitivityRoutingPolicy(ctx context.Context, tenantID, sensitivity string) (*model.SensitivityRoutingPolicy, error)
	// UpsertSensitivityRoutingPolicy writes the rule for its own sensitivity. The
	// conflict target is the unique index so two concurrent saves converge.
	UpsertSensitivityRoutingPolicy(ctx context.Context, row *model.SensitivityRoutingPolicy) error
	// DeleteSensitivityRoutingPolicy removes one rule and reports whether it existed.
	DeleteSensitivityRoutingPolicy(ctx context.Context, tenantID, sensitivity string) (bool, error)
}

func (s *store) ListSensitivityRoutingPolicies(ctx context.Context, tenantID string) ([]model.SensitivityRoutingPolicy, error) {
	rows := make([]model.SensitivityRoutingPolicy, 0)
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).
		Order("CASE sensitivity WHEN 'public' THEN 0 WHEN 'internal' THEN 1 WHEN 'restricted' THEN 2 WHEN 'confidential' THEN 3 WHEN 'top_secret' THEN 4 ELSE 5 END").
		Find(&rows).Error
	return rows, err
}

func (s *store) GetSensitivityRoutingPolicy(ctx context.Context, tenantID, sensitivity string) (*model.SensitivityRoutingPolicy, error) {
	var row model.SensitivityRoutingPolicy
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND sensitivity = ?", tenantID, sensitivity,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) UpsertSensitivityRoutingPolicy(ctx context.Context, row *model.SensitivityRoutingPolicy) error {
	// `enabled` is named in Select on purpose: the column carries `default:true`,
	// and GORM replaces a false zero value with that default on insert. A rule an
	// operator switched off would come back on the next time it is written.
	// `enabled` is false-able on purpose: GORM treats a false bool as zero and
	// would let the `default:true` column default win on insert. So the row is
	// inserted through the conflict path, then `enabled` is written once more
	// explicitly through a map update — a map is the one form GORM never
	// second-guesses. Same statement count for an enabled rule (no extra write).
	wantEnabled := row.Enabled
	err := s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "sensitivity"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"model_alias":              row.ModelAlias,
			"max_top_k":                row.MaxTopK,
			"max_top_n":                row.MaxTopN,
			"min_similarity_threshold": row.MinSimilarityThreshold,
			"enabled":                  wantEnabled,
			"updated_at":               row.UpdatedAt,
		}),
	}).Create(row).Error
	if err != nil {
		return err
	}
	// GORM writes the column default (`true`) back into the struct on the insert
	// path, so the check below uses the value captured before Create. Without the
	// extra map update a rule switched off would come back on the next save.
	if !wantEnabled {
		if err := s.WithContext(ctx).Model(&model.SensitivityRoutingPolicy{}).
			Where("tenant_id = ? AND sensitivity = ?", row.TenantID, row.Sensitivity).
			Update("enabled", false).Error; err != nil {
			return err
		}
		row.Enabled = false
	}
	return nil
}

func (s *store) DeleteSensitivityRoutingPolicy(ctx context.Context, tenantID, sensitivity string) (bool, error) {
	result := s.WithContext(ctx).Where(
		"tenant_id = ? AND sensitivity = ?", tenantID, sensitivity,
	).Delete(&model.SensitivityRoutingPolicy{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

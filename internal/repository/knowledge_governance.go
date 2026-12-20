package repository

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

// KnowledgeGovernanceRepo persists the E1 field-level governance origins and
// tenant default policy (doc/develop/435). It deliberately has no lifecycle or
// todo table: governance state is derived at read time.
type KnowledgeGovernanceRepo interface {
	GetTenantGovernanceDefault(ctx context.Context, tenantID string) (*model.TenantGovernanceDefault, error)
	CreateTenantGovernanceDefault(ctx context.Context, row *model.TenantGovernanceDefault) error
	UpdateTenantGovernanceDefault(ctx context.Context, row *model.TenantGovernanceDefault, expectedPolicyVersion int64) (bool, error)
	ListAssetGovernanceOrigins(ctx context.Context, tenantID, assetType, assetID string) ([]model.AssetGovernanceOrigin, error)
	ListAllAssetGovernanceOrigins(ctx context.Context, tenantID string) ([]model.AssetGovernanceOrigin, error)
	CreateAssetGovernanceOrigin(ctx context.Context, row *model.AssetGovernanceOrigin) error
	UpdateAssetGovernanceOrigin(ctx context.Context, row *model.AssetGovernanceOrigin) error
	UpdateDatasetGovernance(ctx context.Context, link *model.DatasetLink, expectedVersion int64) (bool, error)
	ListAuditLogsForResource(ctx context.Context, tenantID, resource, resourceID string, limit int) ([]model.AuditLog, int64, error)
	CountTeamProjectsForTeam(ctx context.Context, tenantID, teamID string) (int64, error)
	UserBelongsToTeam(ctx context.Context, tenantID, teamID, userID string) (bool, error)
	LatestCompilationRunState(ctx context.Context, tenantID, datasetID string) (string, error)
}

func (s *store) GetTenantGovernanceDefault(ctx context.Context, tenantID string) (*model.TenantGovernanceDefault, error) {
	var row model.TenantGovernanceDefault
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) CreateTenantGovernanceDefault(ctx context.Context, row *model.TenantGovernanceDefault) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) UpdateTenantGovernanceDefault(ctx context.Context, row *model.TenantGovernanceDefault, expectedPolicyVersion int64) (bool, error) {
	res := s.WithContext(ctx).Model(&model.TenantGovernanceDefault{}).
		Where("tenant_id = ? AND policy_version = ?", row.TenantID, expectedPolicyVersion).
		Updates(map[string]interface{}{
			"default_owner_team_id":        row.DefaultOwnerTeamID,
			"default_sensitivity":          row.DefaultSensitivity,
			"default_business_domain":      row.DefaultBusinessDomain,
			"default_validity_mode":        row.DefaultValidityMode,
			"default_validity_days":        row.DefaultValidityDays,
			"default_review_interval_days": row.DefaultReviewIntervalDays,
			"policy_version":               row.PolicyVersion,
			"updated_by":                   row.UpdatedBy,
			"updated_at":                   row.UpdatedAt,
		})
	return res.RowsAffected > 0, res.Error
}

func (s *store) ListAssetGovernanceOrigins(ctx context.Context, tenantID, assetType, assetID string) ([]model.AssetGovernanceOrigin, error) {
	var list []model.AssetGovernanceOrigin
	err := s.WithContext(ctx).Where("tenant_id = ? AND asset_type = ? AND asset_id = ?", tenantID, assetType, assetID).
		Order("field ASC").Find(&list).Error
	return list, err
}

func (s *store) ListAllAssetGovernanceOrigins(ctx context.Context, tenantID string) ([]model.AssetGovernanceOrigin, error) {
	var list []model.AssetGovernanceOrigin
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Find(&list).Error
	return list, err
}

func (s *store) CreateAssetGovernanceOrigin(ctx context.Context, row *model.AssetGovernanceOrigin) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) UpdateAssetGovernanceOrigin(ctx context.Context, row *model.AssetGovernanceOrigin) error {
	return s.WithContext(ctx).Model(&model.AssetGovernanceOrigin{}).Where("id = ? AND tenant_id = ?", row.ID, row.TenantID).
		Updates(map[string]interface{}{
			"confirmation_state": row.ConfirmationState,
			"source":             row.Source,
			"confirmed_by":       row.ConfirmedBy,
			"confirmed_at":       row.ConfirmedAt,
			"confirm_reason":     row.ConfirmReason,
			"policy_version":     row.PolicyVersion,
			"updated_by":         row.UpdatedBy,
			"updated_at":         row.UpdatedAt,
		}).Error
}

func (s *store) UpdateDatasetGovernance(ctx context.Context, link *model.DatasetLink, expectedVersion int64) (bool, error) {
	now := time.Now().UTC()
	link.UpdatedAt = now
	res := s.WithContext(ctx).Model(&model.DatasetLink{}).
		Where("tenant_id = ? AND id = ? AND governance_version = ?", link.TenantID, link.ID, expectedVersion).
		Updates(map[string]interface{}{
			"owner_id":             nullableString(link.OwnerID),
			"owner_team_id":        nullableString(link.OwnerTeamID),
			"business_domain":      nullableString(link.BusinessDomain),
			"sensitivity":          nullableString(link.Sensitivity),
			"expires_at":           link.ExpiresAt,
			"validity_mode":        link.ValidityMode,
			"review_interval_days": link.ReviewIntervalDays,
			"governance_version":   link.GovernanceVersion,
			"updated_at":           now,
		})
	return res.RowsAffected > 0, res.Error
}

func nullableString(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}

func (s *store) ListAuditLogsForResource(ctx context.Context, tenantID, resource, resourceID string, limit int) ([]model.AuditLog, int64, error) {
	q := s.WithContext(ctx).Model(&model.AuditLog{}).
		Where("tenant_id = ? AND resource = ? AND resource_id = ?", tenantID, resource, resourceID)
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []model.AuditLog
	err := q.Order("at DESC, id DESC").Limit(limit).Find(&list).Error
	return list, total, err
}

func (s *store) CountTeamProjectsForTeam(ctx context.Context, tenantID, teamID string) (int64, error) {
	var n int64
	err := s.WithContext(ctx).Model(&model.TeamProject{}).
		Joins("JOIN rgx_team ON rgx_team.id = rgx_team_project.team_id").
		Where("rgx_team.tenant_id = ? AND rgx_team_project.team_id = ?", tenantID, teamID).
		Count(&n).Error
	return n, err
}

func (s *store) UserBelongsToTeam(ctx context.Context, tenantID, teamID, userID string) (bool, error) {
	var n int64
	err := s.WithContext(ctx).Model(&model.UserTeam{}).
		Joins("JOIN rgx_user ON rgx_user.id = rgx_user_team.user_id").
		Where("rgx_user.tenant_id = ? AND rgx_user_team.team_id = ? AND rgx_user_team.user_id = ?", tenantID, teamID, userID).
		Count(&n).Error
	return n > 0, err
}

func (s *store) LatestCompilationRunState(ctx context.Context, tenantID, datasetID string) (string, error) {
	var run model.CompilationRun
	err := s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).
		Order("created_at DESC").First(&run).Error
	if err == gorm.ErrRecordNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return run.State, nil
}

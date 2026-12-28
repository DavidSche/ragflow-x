package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func (s *store) GetConnectorACLPolicy(ctx context.Context, tenantID, connectorID string) (*model.ConnectorACLPolicy, error) {
	var row model.ConnectorACLPolicy
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND connector_id = ?", tenantID, connectorID,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// UpsertConnectorACLPolicy writes the policy and bumps its generation. The bump
// happens inside the statement (`policy_version + 1`) so two concurrent edits
// cannot both read generation 3 and both write 4: whoever commits second still
// produces a larger number.
func (s *store) UpsertConnectorACLPolicy(ctx context.Context, row *model.ConnectorACLPolicy) error {
	// PostgreSQL exposes both the target row and EXCLUDED in ON CONFLICT DO
	// UPDATE, so an unqualified `policy_version` is ambiguous there (SQLSTATE
	// 42702). Qualify the target table for PostgreSQL while leaving SQLite and
	// other dialects on the bare column expression they already accept.
	versionExpr := gorm.Expr("policy_version + 1")
	if s.Dialector != nil && s.Dialector.Name() == "postgres" {
		versionExpr = gorm.Expr("rgx_connector_acl_policy.policy_version + 1")
	}
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "connector_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"mode":              row.Mode,
			"max_stale_seconds": row.MaxStaleSeconds,
			"public_evidence":   row.PublicEvidence,
			"updated_by":        row.UpdatedBy,
			"updated_at":        row.UpdatedAt,
			"policy_version":    versionExpr,
		}),
	}).Create(row).Error
}

// ListConnectorACLPolicyByDataset returns the policies of every connector that
// targets the given workspace datasets. Retrieval needs one read per query, not
// one per dataset, and it needs *all* of them: a dataset fed by two bindings is
// only as open as its strictest binding.
func (s *store) ListConnectorACLPolicyByDataset(ctx context.Context, tenantID string, datasetIDs []string) ([]model.ConnectorACLPolicy, error) {
	rows := make([]model.ConnectorACLPolicy, 0)
	if len(datasetIDs) == 0 {
		return rows, nil
	}
	err := s.WithContext(ctx).
		Table("rgx_connector_acl_policy AS p").
		Select("p.*").
		Joins("JOIN rgx_connector AS c ON c.id = p.connector_id AND c.tenant_id = p.tenant_id").
		Where("p.tenant_id = ? AND c.target_dataset_id IN ? AND c.deleted_at IS NULL", tenantID, datasetIDs).
		Find(&rows).Error
	return rows, err
}

func (s *store) GetSourceACLProjection(ctx context.Context, tenantID, datasetID, ragflowDocumentID string) (*model.SourceACLProjection, error) {
	var row model.SourceACLProjection
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND ragflow_document_id = ?", tenantID, datasetID, ragflowDocumentID,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListSourceACLProjections(ctx context.Context, tenantID, datasetID string) ([]model.SourceACLProjection, error) {
	rows := make([]model.SourceACLProjection, 0)
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ?", tenantID, datasetID,
	).Order("ragflow_document_id").Find(&rows).Error
	return rows, err
}

// UpsertSourceACLProjection writes the projection for one engine document. An
// upsert (rather than insert-or-conflict) is the point: the fast channel exists
// to *replace* a tightened ACL in place, without a new revision and without a
// publication gate.
func (s *store) UpsertSourceACLProjection(ctx context.Context, row *model.SourceACLProjection) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "tenant_id"}, {Name: "dataset_id"}, {Name: "ragflow_document_id"},
		},
		DoUpdates: clause.AssignmentColumns([]string{
			"logical_document_id", "acl_hash", "mode", "allow_principals_json",
			"deny_principals_json", "acl_source_updated_at", "acl_observed_at",
			"acl_projected_at", "acl_effective_at", "acl_status", "public_evidence",
			"policy_version", "reason", "updated_at",
		}),
	}).Create(row).Error
}

// DeleteSourceACLProjection is used when a revision is rebuilt onto a new engine
// document: the projection is keyed by engine document id, so the old row is
// stale by construction and must not be left behind to authorize a document the
// engine no longer serves.
func (s *store) DeleteSourceACLProjection(ctx context.Context, tenantID, datasetID, ragflowDocumentID string) error {
	return s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND ragflow_document_id = ?", tenantID, datasetID, ragflowDocumentID,
	).Delete(&model.SourceACLProjection{}).Error
}

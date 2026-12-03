package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// SourceIdentityFilter narrows a dataset-scoped identity listing. All fields are
// optional; the tenant and dataset boundaries are not (they are arguments, not
// filters, so a caller cannot forget them).
type SourceIdentityFilter struct {
	Status            string
	LogicalDocumentID string
	Query             string
}

func (s *store) CreateSourceIdentityMap(ctx context.Context, row *model.SourceIdentityMap) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) GetSourceIdentityMap(ctx context.Context, tenantID, id string) (*model.SourceIdentityMap, error) {
	var row model.SourceIdentityMap
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// GetSourceIdentityMapByKey answers "which logical document does this source key
// already belong to". The lookup is by hash, because the raw key is display text
// and may be longer than the index allows.
func (s *store) GetSourceIdentityMapByKey(ctx context.Context, tenantID, datasetID, sourceKeyHash string) (*model.SourceIdentityMap, error) {
	var row model.SourceIdentityMap
	err := s.WithContext(ctx).Where(
		"tenant_id = ? AND dataset_id = ? AND source_key_hash = ?", tenantID, datasetID, sourceKeyHash,
	).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListSourceIdentityMaps(
	ctx context.Context, tenantID, datasetID string, filter SourceIdentityFilter, page, pageSize int,
) ([]model.SourceIdentityMap, int64, error) {
	query := "tenant_id = ? AND dataset_id = ?"
	args := []interface{}{tenantID, datasetID}
	if filter.Status != "" {
		query += " AND status = ?"
		args = append(args, filter.Status)
	}
	if filter.LogicalDocumentID != "" {
		query += " AND logical_document_id = ?"
		args = append(args, filter.LogicalDocumentID)
	}
	if filter.Query != "" {
		// Substring match on the display key only. Searching by hash would need the
		// caller to already know the key, which defeats the purpose of a search box.
		query += " AND source_key LIKE ?"
		args = append(args, "%"+filter.Query+"%")
	}
	return listTenantPage(ctx, s.DB, &[]model.SourceIdentityMap{}, query, "updated_at DESC, id DESC", page, pageSize, args...)
}

func (s *store) UpdateSourceIdentityMap(ctx context.Context, row *model.SourceIdentityMap) error {
	return s.WithContext(ctx).Save(row).Error
}

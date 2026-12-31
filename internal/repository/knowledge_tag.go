package repository

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// KnowledgeTagUsage is the number of datasets and documents a tag is attached
// to inside the caller's visible slice of the workspace.
type KnowledgeTagUsage struct {
	DatasetCount  int64
	DocumentCount int64
}

// KnowledgeTagRepo owns the tenant-level tag catalogue and its dataset /
// document associations (G3). It stores associations only: visibility and
// authorization are decided by the service layer through DataScope, never here.
type KnowledgeTagRepo interface {
	CreateKnowledgeTag(ctx context.Context, tag *model.KnowledgeTag) error
	UpdateKnowledgeTag(ctx context.Context, tag *model.KnowledgeTag) error
	DeleteKnowledgeTag(ctx context.Context, tenantID, tagID string) error
	GetKnowledgeTag(ctx context.Context, tenantID, tagID string) (*model.KnowledgeTag, error)
	GetKnowledgeTagByName(ctx context.Context, tenantID, name, excludeID string) (*model.KnowledgeTag, error)
	ListKnowledgeTags(ctx context.Context, tenantID string) ([]model.KnowledgeTag, error)
	KnowledgeTagUsageCounts(ctx context.Context, tenantID string, visibleDatasetIDs []string, restrict bool) (map[string]KnowledgeTagUsage, error)
	ListKnowledgeTagsForDataset(ctx context.Context, tenantID, datasetID string) ([]model.KnowledgeTag, error)
	ListKnowledgeTagsForDocument(ctx context.Context, tenantID, datasetID, documentID string) ([]model.KnowledgeTag, error)
	ReplaceDatasetTags(ctx context.Context, tenantID, datasetID string, tagIDs []string) error
	ReplaceDocumentTags(ctx context.Context, tenantID, datasetID, documentID string, tagIDs []string) error
	DeleteKnowledgeTagLinksForDataset(ctx context.Context, tenantID, datasetID string) error
	ListDatasetIDsByTag(ctx context.Context, tenantID, tagID string) ([]string, error)
}

func (s *store) CreateKnowledgeTag(ctx context.Context, tag *model.KnowledgeTag) error {
	return s.WithContext(ctx).Create(tag).Error
}

func (s *store) UpdateKnowledgeTag(ctx context.Context, tag *model.KnowledgeTag) error {
	return s.WithContext(ctx).Model(&model.KnowledgeTag{}).
		Where("id = ? AND tenant_id = ?", tag.ID, tag.TenantID).
		Updates(map[string]interface{}{
			"name":        tag.Name,
			"description": tag.Description,
			"color":       tag.Color,
			"updated_at":  tag.UpdatedAt,
		}).Error
}

func (s *store) DeleteKnowledgeTag(ctx context.Context, tenantID, tagID string) error {
	return s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND tag_id = ?", tenantID, tagID).Delete(&model.DatasetTag{}).Error; err != nil {
			return err
		}
		if err := tx.Where("tenant_id = ? AND tag_id = ?", tenantID, tagID).Delete(&model.DocumentTag{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ? AND tenant_id = ?", tagID, tenantID).Delete(&model.KnowledgeTag{}).Error
	})
}

func (s *store) GetKnowledgeTag(ctx context.Context, tenantID, tagID string) (*model.KnowledgeTag, error) {
	var tag model.KnowledgeTag
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, tagID).First(&tag).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &tag, nil
}

func (s *store) GetKnowledgeTagByName(ctx context.Context, tenantID, name, excludeID string) (*model.KnowledgeTag, error) {
	var tag model.KnowledgeTag
	q := s.WithContext(ctx).Where("tenant_id = ? AND LOWER(name) = LOWER(?)", tenantID, name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.First(&tag).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &tag, nil
}

func (s *store) ListKnowledgeTags(ctx context.Context, tenantID string) ([]model.KnowledgeTag, error) {
	var tags []model.KnowledgeTag
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("name ASC").Find(&tags).Error
	return tags, err
}

func (s *store) KnowledgeTagUsageCounts(ctx context.Context, tenantID string, visibleDatasetIDs []string, restrict bool) (map[string]KnowledgeTagUsage, error) {
	out := map[string]KnowledgeTagUsage{}
	if restrict && len(visibleDatasetIDs) == 0 {
		return out, nil
	}
	type tagCount struct {
		TagID string
		Count int64
	}
	datasetCounts := []tagCount{}
	q := s.WithContext(ctx).Model(&model.DatasetTag{}).Select("tag_id, COUNT(DISTINCT dataset_id) AS count").
		Where("tenant_id = ?", tenantID)
	if restrict {
		q = q.Where("dataset_id IN ?", visibleDatasetIDs)
	}
	if err := q.Group("tag_id").Scan(&datasetCounts).Error; err != nil {
		return nil, err
	}
	for _, row := range datasetCounts {
		usage := out[row.TagID]
		usage.DatasetCount = row.Count
		out[row.TagID] = usage
	}
	documentCounts := []tagCount{}
	dq := s.WithContext(ctx).Model(&model.DocumentTag{}).Select("tag_id, COUNT(*) AS count").
		Where("tenant_id = ?", tenantID)
	if restrict {
		dq = dq.Where("dataset_id IN ?", visibleDatasetIDs)
	}
	if err := dq.Group("tag_id").Scan(&documentCounts).Error; err != nil {
		return nil, err
	}
	for _, row := range documentCounts {
		usage := out[row.TagID]
		usage.DocumentCount = row.Count
		out[row.TagID] = usage
	}
	return out, nil
}

func (s *store) listTagsByLinks(ctx context.Context, tenantID string, linkTable string, scopeWhere string, args ...interface{}) ([]model.KnowledgeTag, error) {
	var tags []model.KnowledgeTag
	sub := s.WithContext(ctx).Table(linkTable).Select("tag_id").
		Where("tenant_id = ?", tenantID).Where(scopeWhere, args...)
	err := s.WithContext(ctx).Where("tenant_id = ? AND id IN (?)", tenantID, sub).
		Order("name ASC").Find(&tags).Error
	return tags, err
}

func (s *store) ListKnowledgeTagsForDataset(ctx context.Context, tenantID, datasetID string) ([]model.KnowledgeTag, error) {
	return s.listTagsByLinks(ctx, tenantID, "rgx_dataset_tag", "dataset_id = ?", datasetID)
}

func (s *store) ListKnowledgeTagsForDocument(ctx context.Context, tenantID, datasetID, documentID string) ([]model.KnowledgeTag, error) {
	return s.listTagsByLinks(ctx, tenantID, "rgx_document_tag", "dataset_id = ? AND document_id = ?", datasetID, documentID)
}

func uniqueTagIDs(tagIDs []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tagIDs))
	for _, tagID := range tagIDs {
		if tagID == "" || seen[tagID] {
			continue
		}
		seen[tagID] = true
		out = append(out, tagID)
	}
	return out
}

func (s *store) ReplaceDatasetTags(ctx context.Context, tenantID, datasetID string, tagIDs []string) error {
	now := time.Now().UTC()
	return s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).Delete(&model.DatasetTag{}).Error; err != nil {
			return err
		}
		rows := make([]model.DatasetTag, 0, len(tagIDs))
		for _, tagID := range uniqueTagIDs(tagIDs) {
			rows = append(rows, model.DatasetTag{
				ID: id.New(), TenantID: tenantID, DatasetID: datasetID, TagID: tagID, CreatedAt: now,
			})
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
	})
}

func (s *store) ReplaceDocumentTags(ctx context.Context, tenantID, datasetID, documentID string, tagIDs []string) error {
	now := time.Now().UTC()
	return s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND dataset_id = ? AND document_id = ?", tenantID, datasetID, documentID).
			Delete(&model.DocumentTag{}).Error; err != nil {
			return err
		}
		rows := make([]model.DocumentTag, 0, len(tagIDs))
		for _, tagID := range uniqueTagIDs(tagIDs) {
			rows = append(rows, model.DocumentTag{
				ID: id.New(), TenantID: tenantID, DatasetID: datasetID, DocumentID: documentID, TagID: tagID, CreatedAt: now,
			})
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
	})
}

func (s *store) DeleteKnowledgeTagLinksForDataset(ctx context.Context, tenantID, datasetID string) error {
	if err := s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).Delete(&model.DocumentTag{}).Error; err != nil {
		return err
	}
	return s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).Delete(&model.DatasetTag{}).Error
}

func (s *store) ListDatasetIDsByTag(ctx context.Context, tenantID, tagID string) ([]string, error) {
	var ids []string
	err := s.WithContext(ctx).Model(&model.DatasetTag{}).
		Where("tenant_id = ? AND tag_id = ?", tenantID, tagID).
		Distinct().Pluck("dataset_id", &ids).Error
	return ids, err
}

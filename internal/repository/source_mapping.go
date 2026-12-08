package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// SourceMappingRepo stores structured-source mappings (doc/306 §11.3).
//
// The write method is a single `SaveSourceMapping` rather than separate create and
// update calls: a mapping is versioned, and "did this write bump the version" must
// be one decision made in one place. Splitting it would let a caller update fields
// without touching the version, which produces documents that render differently
// under the same revision — the exact drift the version exists to prevent.
type SourceMappingRepo interface {
	ListSourceMappings(ctx context.Context, tenantID, bindingID string) ([]model.SourceMapping, error)
	GetSourceMapping(ctx context.Context, tenantID, bindingID, objectName string) (*model.SourceMapping, error)
	// SaveSourceMapping inserts a new mapping (MappingVersion 1) or bumps
	// `mapping_version` when anything that changes the rendered result differs from
	// the stored row. A write that changes nothing leaves the version alone, so
	// re-saving an unchanged form does not re-publish the dataset.
	SaveSourceMapping(ctx context.Context, m *model.SourceMapping) (created bool, bumped bool, err error)
	DeleteSourceMapping(ctx context.Context, tenantID, bindingID, objectName string) (bool, error)
}

func (s *store) ListSourceMappings(ctx context.Context, tenantID, bindingID string) ([]model.SourceMapping, error) {
	var out []model.SourceMapping
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND binding_id = ?", tenantID, bindingID).
		Order("object_name ASC").
		Find(&out).Error
	return out, err
}

func (s *store) GetSourceMapping(ctx context.Context, tenantID, bindingID, objectName string) (*model.SourceMapping, error) {
	var m model.SourceMapping
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND binding_id = ? AND object_name = ?", tenantID, bindingID, objectName).
		First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (s *store) SaveSourceMapping(ctx context.Context, m *model.SourceMapping) (bool, bool, error) {
	existing, err := s.GetSourceMapping(ctx, m.TenantID, m.BindingID, m.ObjectName)
	if err != nil {
		return false, false, err
	}
	if existing == nil {
		if m.ID == "" {
			m.ID = id.New()
		}
		if m.MappingVersion == 0 {
			m.MappingVersion = 1
		}
		if m.ModelVersion == 0 {
			m.ModelVersion = 1
		}
		if err := s.WithContext(ctx).Create(m).Error; err != nil {
			return false, false, err
		}
		return true, false, nil
	}
	bumped := mappingRendersDifferently(existing, m)
	m.ID = existing.ID
	m.MappingVersion = existing.MappingVersion
	m.ModelVersion = existing.ModelVersion
	m.CreatedAt = existing.CreatedAt
	if bumped {
		m.MappingVersion++
	}
	// `model_version` counts template changes on its own axis: a caller that edits
	// the model config is changing what the document *is*, not just which columns it
	// shows, and the two are asked about separately when a document looks wrong.
	if existing.ModelConfigJSON != m.ModelConfigJSON {
		m.ModelVersion = existing.ModelVersion + 1
	}
	if err := s.WithContext(ctx).Save(m).Error; err != nil {
		return false, bumped, err
	}
	return false, bumped, nil
}

// mappingRendersDifferently is the closed list of fields whose change invalidates
// rendered content. `lookback_seconds`, `watermark_column` and `tie_breaker` are
// deliberately absent: they change *how the source is scanned*, not what a row
// renders to, and bumping the version for them would re-publish every document
// because someone widened a window.
func mappingRendersDifferently(a, b *model.SourceMapping) bool {
	return a.PrimaryKeyJSON != b.PrimaryKeyJSON ||
		a.SoftDeleteColumn != b.SoftDeleteColumn ||
		a.FieldsJSON != b.FieldsJSON ||
		a.FilterJSON != b.FilterJSON ||
		a.KnowledgeModel != b.KnowledgeModel ||
		a.ModelConfigJSON != b.ModelConfigJSON ||
		a.RendererVersion != b.RendererVersion ||
		a.CanonicalizationVersion != b.CanonicalizationVersion
}

func (s *store) DeleteSourceMapping(ctx context.Context, tenantID, bindingID, objectName string) (bool, error) {
	result := s.WithContext(ctx).
		Where("tenant_id = ? AND binding_id = ? AND object_name = ?", tenantID, bindingID, objectName).
		Delete(&model.SourceMapping{})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

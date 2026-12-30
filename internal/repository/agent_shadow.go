package repository

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AgentFilter carries optional criteria for listing agents.
type AgentFilter struct {
	Title    string // LIKE match on title
	Status   string // exact match on status
	OwnerID  string // exact match on owner_id
	TenantID string // exact match on tenant_id
	// ShadowIDs restricts the query to an explicit visible set when
	// RestrictShadowIDs is true. The flag distinguishes "no DataScope
	// restriction" from "visible set is empty" (an empty restricted set must
	// return zero rows instead of widening to the whole scope).
	ShadowIDs         []string
	RestrictShadowIDs bool
}

// AgentShadowRepo persists the platform's agent ownership records used to keep
// multi-tenant isolation for RAGFlow agents.
type AgentShadowRepo interface {
	UpsertAgentShadow(ctx context.Context, s *model.AgentShadow) error
	SetAgentScenarioTemplate(ctx context.Context, tenantID, agentID, templateID string, version int64) error
	GetAgentShadowByTitle(ctx context.Context, tenantID, title, excludeID string) (*model.AgentShadow, error)
	ListAgentShadows(ctx context.Context, tenantID string, scopeAll bool, filter AgentFilter, page, pageSize int) ([]model.AgentShadow, int64, error)
	ListAgentShadowsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter AgentFilter, page, pageSize int) ([]model.AgentShadow, int64, error)
	ListAgentShadowSelectorsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter AgentFilter) ([]model.AgentShadow, error)
	ListAgentShadowsByTenant(ctx context.Context, tenantID string) ([]model.AgentShadow, error)
	GetAgentShadow(ctx context.Context, tenantID, agentID string, scopeAll bool) (*model.AgentShadow, error)
	GetAgentShadowForScope(ctx context.Context, scopeAll bool, tenantIDs []string, agentID string) (*model.AgentShadow, error)
	DeleteAgentShadow(ctx context.Context, agentID string) error
}

func (s *store) GetAgentShadowByTitle(ctx context.Context, tenantID, title, excludeID string) (*model.AgentShadow, error) {
	var a model.AgentShadow
	q := s.WithContext(ctx).Where("tenant_id = ? AND LOWER(title) = LOWER(?)", tenantID, title)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.First(&a).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &a, err
}

func (s *store) UpsertAgentShadow(ctx context.Context, a *model.AgentShadow) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"title": a.Title, "status": a.Status, "release": a.Release, "owner_id": a.OwnerID, "tenant_id": a.TenantID, "updated_at": a.UpdatedAt}),
	}).Create(a).Error
}

// SetAgentScenarioTemplate records template provenance on an agent shadow.
func (s *store) SetAgentScenarioTemplate(ctx context.Context, tenantID, agentID, templateID string, version int64) error {
	return s.WithContext(ctx).Model(&model.AgentShadow{}).
		Where("tenant_id = ? AND id = ?", tenantID, agentID).
		Updates(map[string]interface{}{
			"scenario_template_id":      templateID,
			"scenario_template_version": version,
			"updated_at":                time.Now().UTC(),
		}).Error
}

func applyAgentFilter(q *gorm.DB, filter AgentFilter) (*gorm.DB, bool) {
	if filter.RestrictShadowIDs {
		if len(filter.ShadowIDs) == 0 {
			return q, true
		}
		q = q.Where("id IN ?", filter.ShadowIDs)
	}
	if filter.Title != "" {
		q = q.Where("title LIKE ? ESCAPE '\\'", likePattern(filter.Title))
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.OwnerID != "" {
		q = q.Where("owner_id = ?", filter.OwnerID)
	}
	if filter.TenantID != "" {
		q = q.Where("tenant_id = ?", filter.TenantID)
	}
	return q, false
}

func (s *store) ListAgentShadows(ctx context.Context, tenantID string, scopeAll bool, filter AgentFilter, page, pageSize int) ([]model.AgentShadow, int64, error) {
	var list []model.AgentShadow
	var total int64
	q := s.WithContext(ctx).Model(&model.AgentShadow{})
	if !scopeAll {
		if tenantID == "" {
			return list, 0, nil
		}
		q = q.Where("tenant_id = ?", tenantID)
	}
	q, empty := applyAgentFilter(q, filter)
	if empty {
		return list, 0, nil
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&list).Error
	return list, total, err
}

func (s *store) ListAgentShadowsByTenant(ctx context.Context, tenantID string) ([]model.AgentShadow, error) {
	var rows []model.AgentShadow
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListAgentShadowsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter AgentFilter, page, pageSize int) ([]model.AgentShadow, int64, error) {
	var list []model.AgentShadow
	var total int64
	q := s.WithContext(ctx).Model(&model.AgentShadow{})
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return list, 0, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	q, empty := applyAgentFilter(q, filter)
	if empty {
		return list, 0, nil
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&list).Error
	return list, total, err
}

func (s *store) ListAgentShadowSelectorsForScope(ctx context.Context, scopeAll bool, tenantIDs []string, filter AgentFilter) ([]model.AgentShadow, error) {
	var list []model.AgentShadow
	q := s.WithContext(ctx).Model(&model.AgentShadow{}).Select("id", "tenant_id")
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return list, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	filter.ShadowIDs = nil
	filter.RestrictShadowIDs = false
	q, empty := applyAgentFilter(q, filter)
	if empty {
		return list, nil
	}
	err := q.Find(&list).Error
	return list, err
}

func (s *store) GetAgentShadow(ctx context.Context, tenantID, agentID string, scopeAll bool) (*model.AgentShadow, error) {
	var a model.AgentShadow
	q := s.WithContext(ctx).Where("id = ?", agentID)
	if !scopeAll {
		if tenantID == "" {
			return nil, nil
		}
		q = q.Where("tenant_id = ?", tenantID)
	}
	if err := q.First(&a).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &a, nil
}

func (s *store) GetAgentShadowForScope(ctx context.Context, scopeAll bool, tenantIDs []string, agentID string) (*model.AgentShadow, error) {
	var agent model.AgentShadow
	q := s.WithContext(ctx).Where("id = ?", agentID)
	if !scopeAll {
		if len(tenantIDs) == 0 {
			return nil, nil
		}
		q = q.Where("tenant_id IN ?", tenantIDs)
	}
	if err := q.First(&agent).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &agent, nil
}

func (s *store) DeleteAgentShadow(ctx context.Context, agentID string) error {
	return s.WithContext(ctx).Where("id = ?", agentID).Delete(&model.AgentShadow{}).Error
}

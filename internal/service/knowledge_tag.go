package service

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	maxKnowledgeTagNameRunes = 64
	maxKnowledgeTagDescRunes = 255
	maxKnowledgeTagIDs       = 50
)

var knowledgeTagColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{3,8}$`)

// KnowledgeTagInput is the create/update payload for the tenant tag catalogue.
type KnowledgeTagInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

// KnowledgeTagSummary is a tag plus usage counts within the caller's visible
// dataset slice (G3).
type KnowledgeTagSummary struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Color         string    `json:"color"`
	DatasetCount  int64     `json:"dataset_count"`
	DocumentCount int64     `json:"document_count"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func normalizeKnowledgeTagInput(input KnowledgeTagInput) (KnowledgeTagInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" {
		return input, httperr.BadRequest(40000, "tag name is required")
	}
	if utf8.RuneCountInString(input.Name) > maxKnowledgeTagNameRunes {
		return input, httperr.BadRequest(40000, "tag name must be at most 64 characters")
	}
	input.Description = strings.TrimSpace(input.Description)
	if utf8.RuneCountInString(input.Description) > maxKnowledgeTagDescRunes {
		return input, httperr.BadRequest(40000, "tag description must be at most 255 characters")
	}
	input.Color = strings.TrimSpace(input.Color)
	if input.Color != "" && !knowledgeTagColorRe.MatchString(input.Color) {
		return input, httperr.BadRequest(40000, "tag color must be a hex value such as #4f8a5b")
	}
	return input, nil
}

func normalizeTagIDs(tagIDs []string) ([]string, error) {
	if len(tagIDs) > maxKnowledgeTagIDs {
		return nil, httperr.BadRequest(40000, "at most 50 tags may be attached")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(tagIDs))
	for _, raw := range tagIDs {
		tagID := strings.TrimSpace(raw)
		if tagID == "" || seen[tagID] {
			continue
		}
		seen[tagID] = true
		out = append(out, tagID)
	}
	return out, nil
}

func (s *Service) knowledgeTagSummaries(ctx context.Context, tenantID, actorID string, tags []model.KnowledgeTag) ([]KnowledgeTagSummary, error) {
	restrict := false
	var visible []string
	if actorID != "" {
		ids, active, err := s.visibleBusinessDatasetIDs(ctx, tenantID, actorID)
		if err != nil {
			return nil, err
		}
		restrict = active
		visible = ids
	}
	usage, err := s.Store.KnowledgeTagUsageCounts(ctx, tenantID, visible, restrict)
	if err != nil {
		return nil, httperr.Internal("load tag usage failed")
	}
	out := make([]KnowledgeTagSummary, 0, len(tags))
	for _, tag := range tags {
		u := usage[tag.ID]
		out = append(out, KnowledgeTagSummary{
			ID:            tag.ID,
			TenantID:      tag.TenantID,
			Name:          tag.Name,
			Description:   tag.Description,
			Color:         tag.Color,
			DatasetCount:  u.DatasetCount,
			DocumentCount: u.DocumentCount,
			CreatedAt:     tag.CreatedAt,
			UpdatedAt:     tag.UpdatedAt,
		})
	}
	return out, nil
}

// ListKnowledgeTags returns the tenant tag catalogue with usage counts scoped
// to the caller's visible datasets.
func (s *Service) ListKnowledgeTags(ctx context.Context, tenantID, actorID string) ([]KnowledgeTagSummary, error) {
	tags, err := s.Store.ListKnowledgeTags(ctx, tenantID)
	if err != nil {
		return nil, httperr.Internal("list knowledge tags failed")
	}
	return s.knowledgeTagSummaries(ctx, tenantID, actorID, tags)
}

// CreateKnowledgeTag adds a tenant-level tag.
func (s *Service) CreateKnowledgeTag(ctx context.Context, tenantID string, input KnowledgeTagInput) (*KnowledgeTagSummary, error) {
	normalized, err := normalizeKnowledgeTagInput(input)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.GetKnowledgeTagByName(ctx, tenantID, normalized.Name, "")
	if err != nil {
		return nil, httperr.Internal("load knowledge tag failed")
	}
	if existing != nil {
		return nil, displayNameConflict("tag")
	}
	now := time.Now().UTC()
	tag := &model.KnowledgeTag{
		ID:          id.New(),
		TenantID:    tenantID,
		Name:        normalized.Name,
		Description: normalized.Description,
		Color:       normalized.Color,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.Store.CreateKnowledgeTag(ctx, tag); err != nil {
		return nil, httperr.Internal("create knowledge tag failed")
	}
	return &KnowledgeTagSummary{
		ID: tag.ID, TenantID: tag.TenantID, Name: tag.Name, Description: tag.Description,
		Color: tag.Color, CreatedAt: tag.CreatedAt, UpdatedAt: tag.UpdatedAt,
	}, nil
}

// UpdateKnowledgeTag renames or recolors an existing tenant tag.
func (s *Service) UpdateKnowledgeTag(ctx context.Context, tenantID, tagID string, input KnowledgeTagInput) (*KnowledgeTagSummary, error) {
	normalized, err := normalizeKnowledgeTagInput(input)
	if err != nil {
		return nil, err
	}
	tag, err := s.Store.GetKnowledgeTag(ctx, tenantID, tagID)
	if err != nil {
		return nil, httperr.Internal("load knowledge tag failed")
	}
	if tag == nil {
		return nil, httperr.NotFound("tag not found")
	}
	existing, err := s.Store.GetKnowledgeTagByName(ctx, tenantID, normalized.Name, tagID)
	if err != nil {
		return nil, httperr.Internal("load knowledge tag failed")
	}
	if existing != nil {
		return nil, displayNameConflict("tag")
	}
	tag.Name = normalized.Name
	tag.Description = normalized.Description
	tag.Color = normalized.Color
	tag.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateKnowledgeTag(ctx, tag); err != nil {
		return nil, httperr.Internal("update knowledge tag failed")
	}
	return &KnowledgeTagSummary{
		ID: tag.ID, TenantID: tag.TenantID, Name: tag.Name, Description: tag.Description,
		Color: tag.Color, CreatedAt: tag.CreatedAt, UpdatedAt: tag.UpdatedAt,
	}, nil
}

// DeleteKnowledgeTag removes a tag and every dataset/document association.
func (s *Service) DeleteKnowledgeTag(ctx context.Context, tenantID, tagID string) error {
	tag, err := s.Store.GetKnowledgeTag(ctx, tenantID, tagID)
	if err != nil {
		return httperr.Internal("load knowledge tag failed")
	}
	if tag == nil {
		return httperr.NotFound("tag not found")
	}
	if err := s.Store.DeleteKnowledgeTag(ctx, tenantID, tagID); err != nil {
		return httperr.Internal("delete knowledge tag failed")
	}
	return nil
}

// ListKnowledgeTagDatasets lists datasets carrying a tag, restricted to the
// caller's DataScope-visible slice.
func (s *Service) ListKnowledgeTagDatasets(ctx context.Context, tenantID, tagID, actorID string) ([]DatasetSummary, error) {
	tag, err := s.Store.GetKnowledgeTag(ctx, tenantID, tagID)
	if err != nil {
		return nil, httperr.Internal("load knowledge tag failed")
	}
	if tag == nil {
		return nil, httperr.NotFound("tag not found")
	}
	filter := repository.DatasetFilter{TagID: tagID}
	if actorID != "" {
		visible, active, err := s.visibleBusinessDatasetIDs(ctx, tenantID, actorID)
		if err != nil {
			return nil, err
		}
		if active {
			filter.RestrictDatasetIDs = true
			filter.DatasetIDs = visible
		}
	}
	links, err := s.Store.ListByTenant(ctx, tenantID, filter)
	if err != nil {
		return nil, httperr.Internal("list tag datasets failed")
	}
	tenantName := map[string]string{}
	if tenants, err := s.Store.ListAllTenants(ctx); err == nil {
		for _, tenant := range tenants {
			tenantName[tenant.ID] = tenant.Name
		}
	}
	return composeDatasetSummaries(links, tenantName, s.datasetCounts(ctx)), nil
}

// GetDatasetTags returns the tags attached to a dataset after DataScope check.
func (s *Service) GetDatasetTags(ctx context.Context, tenantID, datasetID, actorID string) ([]model.KnowledgeTag, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, actorID, dataset.ID); err != nil {
		return nil, err
	}
	tags, err := s.Store.ListKnowledgeTagsForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, httperr.Internal("list dataset tags failed")
	}
	if tags == nil {
		tags = []model.KnowledgeTag{}
	}
	return tags, nil
}

// validateTagIDs ensures every tag id belongs to the tenant catalogue.
func (s *Service) validateTagIDs(ctx context.Context, tenantID string, tagIDs []string) ([]string, error) {
	normalized, err := normalizeTagIDs(tagIDs)
	if err != nil {
		return nil, err
	}
	if len(normalized) == 0 {
		return normalized, nil
	}
	tags, err := s.Store.ListKnowledgeTags(ctx, tenantID)
	if err != nil {
		return nil, httperr.Internal("load knowledge tags failed")
	}
	known := make(map[string]bool, len(tags))
	for _, tag := range tags {
		known[tag.ID] = true
	}
	for _, tagID := range normalized {
		if !known[tagID] {
			return nil, httperr.BadRequest(40000, "unknown tag id")
		}
	}
	return normalized, nil
}

// SetDatasetTags replaces a dataset's tag set.
func (s *Service) SetDatasetTags(ctx context.Context, tenantID, datasetID, actorID string, tagIDs []string) ([]model.KnowledgeTag, error) {
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, actorID, dataset.ID); err != nil {
		return nil, err
	}
	normalized, err := s.validateTagIDs(ctx, tenantID, tagIDs)
	if err != nil {
		return nil, err
	}
	if err := s.Store.ReplaceDatasetTags(ctx, tenantID, datasetID, normalized); err != nil {
		return nil, httperr.Internal("update dataset tags failed")
	}
	tags, err := s.Store.ListKnowledgeTagsForDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, httperr.Internal("list dataset tags failed")
	}
	if tags == nil {
		tags = []model.KnowledgeTag{}
	}
	return tags, nil
}

// GetDocumentTags returns the tags attached to a document after dataset and
// DataScope verification.
func (s *Service) GetDocumentTags(ctx context.Context, tenantID, datasetID, documentID, actorID string) ([]model.KnowledgeTag, error) {
	if _, err := s.assertDatasetDocument(ctx, tenantID, datasetID, documentID, actorID); err != nil {
		return nil, err
	}
	tags, err := s.Store.ListKnowledgeTagsForDocument(ctx, tenantID, datasetID, documentID)
	if err != nil {
		return nil, httperr.Internal("list document tags failed")
	}
	if tags == nil {
		tags = []model.KnowledgeTag{}
	}
	return tags, nil
}

// SetDocumentTags replaces a document's tag set.
func (s *Service) SetDocumentTags(ctx context.Context, tenantID, datasetID, documentID, actorID string, tagIDs []string) ([]model.KnowledgeTag, error) {
	if _, err := s.assertDatasetDocument(ctx, tenantID, datasetID, documentID, actorID); err != nil {
		return nil, err
	}
	normalized, err := s.validateTagIDs(ctx, tenantID, tagIDs)
	if err != nil {
		return nil, err
	}
	if err := s.Store.ReplaceDocumentTags(ctx, tenantID, datasetID, documentID, normalized); err != nil {
		return nil, httperr.Internal("update document tags failed")
	}
	tags, err := s.Store.ListKnowledgeTagsForDocument(ctx, tenantID, datasetID, documentID)
	if err != nil {
		return nil, httperr.Internal("list document tags failed")
	}
	if tags == nil {
		tags = []model.KnowledgeTag{}
	}
	return tags, nil
}

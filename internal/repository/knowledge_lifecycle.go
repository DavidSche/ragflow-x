package repository

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// KnowledgeLifecycleRepo persists E2's dependency index, change cases,
// impact snapshots and retrieval controls (doc/develop/430).
type KnowledgeLifecycleRepo interface {
	SyncAssetDependencies(ctx context.Context, tenantID string, deps []model.AssetDependency) error
	ListAssetDependenciesByTarget(ctx context.Context, tenantID, targetType, targetID string) ([]model.AssetDependency, error)
	ListAssetDependenciesBySource(ctx context.Context, tenantID, sourceType, sourceID string) ([]model.AssetDependency, error)
	ListAllAssetDependencies(ctx context.Context, tenantID string) ([]model.AssetDependency, error)
	CountAssetDependencies(ctx context.Context, tenantID string) (int64, error)

	GetChangeCase(ctx context.Context, tenantID, id string) (*model.KnowledgeChangeCase, error)
	GetChangeCaseByValidationRun(ctx context.Context, tenantID, runID string) (*model.KnowledgeChangeCase, error)
	GetOpenChangeCase(ctx context.Context, tenantID, assetType, assetID, changeType string) (*model.KnowledgeChangeCase, error)
	GetChangeCaseByIdempotency(ctx context.Context, tenantID, createdBy, key string) (*model.KnowledgeChangeCase, error)
	CreateChangeCase(ctx context.Context, row *model.KnowledgeChangeCase) error
	UpdateChangeCaseCAS(ctx context.Context, row *model.KnowledgeChangeCase, expectedRowVersion int64) (bool, error)
	ListChangeCases(ctx context.Context, tenantID string, filter ChangeCaseFilter) ([]model.KnowledgeChangeCase, int64, error)
	CreateImpactItems(ctx context.Context, items []model.ChangeImpactItem) error
	ListImpactItems(ctx context.Context, tenantID, caseID string, analysisSeq int) ([]model.ChangeImpactItem, error)
	ResolveImpactItem(ctx context.Context, tenantID, id, resolvedBy string) (bool, error)

	NextRetrievalControlSeq(ctx context.Context, tenantID string) (int64, error)
	CreateRetrievalControl(ctx context.Context, row *model.RetrievalControl) error
	GetRetrievalControl(ctx context.Context, tenantID, id string) (*model.RetrievalControl, error)
	GetRetrievalControlByCase(ctx context.Context, tenantID, caseID string) (*model.RetrievalControl, error)
	ListRetrievalControlsByAsset(ctx context.Context, tenantID, targetType, targetID string) ([]model.RetrievalControl, error)
	ListBlockedRetrievalControls(ctx context.Context, tenantID string) ([]model.RetrievalControl, error)
	HasBlockedRetrievalControl(ctx context.Context, tenantID string, datasetIDs []string) (bool, error)
	UpdateRetrievalControlCleanup(ctx context.Context, tenantID, id string, cleanupState, cleanupError string, attempts int) error
	ReleaseRetrievalControl(ctx context.Context, row *model.RetrievalControl, expectedSeq int64) (bool, error)

	ListChatShadowsByTenant(ctx context.Context, tenantID string) ([]model.ChatShadow, error)
	ListSearchAppShadowsByTenant(ctx context.Context, tenantID string) ([]model.SearchAppShadow, error)
	ListAssistantReleasesByTenant(ctx context.Context, tenantID string) ([]model.AssistantRelease, error)
	ListDatasetBindingVersionsByTenant(ctx context.Context, tenantID string) ([]model.DatasetBindingVersion, error)
	ListEvalSetsByTenant(ctx context.Context, tenantID string) ([]model.EvalSet, error)
	ListReportCitationsByTenant(ctx context.Context, tenantID string) ([]ReportCitationRow, error)
	ListDocumentVersionsByTenant(ctx context.Context, tenantID string) ([]model.DocumentVersion, error)
	ListLogicalDocumentsByTenant(ctx context.Context, tenantID string) ([]model.LogicalDocument, error)
	ListConnectorsByTenant(ctx context.Context, tenantID string) ([]model.Connector, error)
}

// ReportCitationRow is a report citation joined with the report and revision it
// belongs to, so E2's dependency index can record report_snapshot edges.
type ReportCitationRow struct {
	ReportID               string
	RevisionID             string
	Revision               int64
	SourceDatasetID        string
	SourceEngineDatasetID  string
	SourceDocumentID       string
	SourceDocumentRevision int64
}

type ChangeCaseFilter struct {
	AssetType  string
	AssetID    string
	ChangeType string
	State      string
	StateGroup string // "open" | "terminal"
	Page       int
	PageSize   int
}

func (s *store) SyncAssetDependencies(ctx context.Context, tenantID string, deps []model.AssetDependency) error {
	return s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.AssetDependency{}).Where("tenant_id = ?", tenantID).Update("active", false).Error; err != nil {
			return err
		}
		for i := range deps {
			deps[i].TenantID = tenantID
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{
					{Name: "tenant_id"}, {Name: "dependency_type"}, {Name: "source_type"},
					{Name: "source_id"}, {Name: "source_version"}, {Name: "target_type"},
					{Name: "target_id"}, {Name: "target_version"},
				},
				DoUpdates: clause.AssignmentColumns([]string{"evidence_ref", "pinned", "active", "discovered_at", "updated_at"}),
			}).Create(&deps[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *store) ListAssetDependenciesByTarget(ctx context.Context, tenantID, targetType, targetID string) ([]model.AssetDependency, error) {
	var list []model.AssetDependency
	err := s.WithContext(ctx).Where("tenant_id = ? AND target_type = ? AND target_id = ? AND active = ?", tenantID, targetType, targetID, true).
		Order("created_at ASC").Find(&list).Error
	return list, err
}

func (s *store) ListAssetDependenciesBySource(ctx context.Context, tenantID, sourceType, sourceID string) ([]model.AssetDependency, error) {
	var list []model.AssetDependency
	err := s.WithContext(ctx).Where("tenant_id = ? AND source_type = ? AND source_id = ? AND active = ?", tenantID, sourceType, sourceID, true).
		Order("created_at ASC").Find(&list).Error
	return list, err
}

func (s *store) ListAllAssetDependencies(ctx context.Context, tenantID string) ([]model.AssetDependency, error) {
	var list []model.AssetDependency
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("created_at ASC").Find(&list).Error
	return list, err
}

func (s *store) CountAssetDependencies(ctx context.Context, tenantID string) (int64, error) {
	var count int64
	err := s.WithContext(ctx).Model(&model.AssetDependency{}).Where("tenant_id = ?", tenantID).Count(&count).Error
	return count, err
}

func (s *store) GetChangeCase(ctx context.Context, tenantID, id string) (*model.KnowledgeChangeCase, error) {
	var row model.KnowledgeChangeCase
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) GetChangeCaseByValidationRun(ctx context.Context, tenantID, runID string) (*model.KnowledgeChangeCase, error) {
	if runID == "" {
		return nil, nil
	}
	var row model.KnowledgeChangeCase
	err := s.WithContext(ctx).Where("tenant_id = ? AND validation_run_id = ?", tenantID, runID).
		Order("updated_at DESC").First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) GetOpenChangeCase(ctx context.Context, tenantID, assetType, assetID, changeType string) (*model.KnowledgeChangeCase, error) {
	var row model.KnowledgeChangeCase
	err := s.WithContext(ctx).Where("tenant_id = ? AND asset_type = ? AND asset_id = ? AND change_type = ? AND open_marker IS NOT NULL",
		tenantID, assetType, assetID, changeType).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) GetChangeCaseByIdempotency(ctx context.Context, tenantID, createdBy, key string) (*model.KnowledgeChangeCase, error) {
	if key == "" {
		return nil, nil
	}
	var row model.KnowledgeChangeCase
	err := s.WithContext(ctx).Where("tenant_id = ? AND created_by = ? AND idempotency_marker = ?", tenantID, createdBy, key).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) CreateChangeCase(ctx context.Context, row *model.KnowledgeChangeCase) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) UpdateChangeCaseCAS(ctx context.Context, row *model.KnowledgeChangeCase, expectedRowVersion int64) (bool, error) {
	res := s.WithContext(ctx).Model(&model.KnowledgeChangeCase{}).
		Where("tenant_id = ? AND id = ? AND row_version = ?", row.TenantID, row.ID, expectedRowVersion).
		Updates(map[string]interface{}{
			"project_id":                row.ProjectID,
			"state":                     row.State,
			"close_reason":              row.CloseReason,
			"open_marker":               row.OpenMarker,
			"impact_level":              row.ImpactLevel,
			"impact_index_status":       row.ImpactIndexStatus,
			"impact_index_reasons_json": row.ImpactIndexReasons,
			"analysis_seq":              row.AnalysisSeq,
			"source_event_id":           row.SourceEventID,
			"source_revision_id":        row.SourceRevisionID,
			"target_version_id":         row.TargetVersionID,
			"target_version_label":      row.TargetVersionLabel,
			"validation_run_id":         row.ValidationRunID,
			"validation_decision":       row.ValidationDecision,
			"validation_coverage":       row.ValidationCoverage,
			"validation_eval_set_id":    row.ValidationEvalSetID,
			"validation_wait_reason":    row.ValidationWaitReason,
			"approval_id":               row.ApprovalID,
			"publish_attempt_id":        row.PublishAttemptID,
			"retirement_request_id":     row.RetirementRequestID,
			"risk_accepted_by":          row.RiskAcceptedBy,
			"risk_accepted_at":          row.RiskAcceptedAt,
			"risk_acceptance_reason":    row.RiskAcceptanceReason,
			"last_error":                row.LastError,
			"attempt_count":             row.AttemptCount,
			"row_version":               row.RowVersion,
			"updated_by":                row.UpdatedBy,
			"updated_at":                row.UpdatedAt,
		})
	return res.RowsAffected > 0, res.Error
}

func (s *store) ListChangeCases(ctx context.Context, tenantID string, filter ChangeCaseFilter) ([]model.KnowledgeChangeCase, int64, error) {
	q := s.WithContext(ctx).Model(&model.KnowledgeChangeCase{}).Where("tenant_id = ?", tenantID)
	if filter.AssetType != "" {
		q = q.Where("asset_type = ?", filter.AssetType)
	}
	if filter.AssetID != "" {
		q = q.Where("asset_id = ?", filter.AssetID)
	}
	if filter.ChangeType != "" {
		q = q.Where("change_type = ?", filter.ChangeType)
	}
	if filter.State != "" {
		q = q.Where("state = ?", filter.State)
	}
	switch filter.StateGroup {
	case "open":
		q = q.Where("open_marker IS NOT NULL")
	case "terminal":
		q = q.Where("open_marker IS NULL")
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(filter.Page, filter.PageSize)
	var rows []model.KnowledgeChangeCase
	err := q.Order("updated_at DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

func (s *store) CreateImpactItems(ctx context.Context, items []model.ChangeImpactItem) error {
	if len(items) == 0 {
		return nil
	}
	return s.WithContext(ctx).Create(&items).Error
}

func (s *store) ListImpactItems(ctx context.Context, tenantID, caseID string, analysisSeq int) ([]model.ChangeImpactItem, error) {
	var rows []model.ChangeImpactItem
	err := s.WithContext(ctx).Where("tenant_id = ? AND case_id = ? AND analysis_seq = ?", tenantID, caseID, analysisSeq).
		Order("created_at ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ResolveImpactItem(ctx context.Context, tenantID, id, resolvedBy string) (bool, error) {
	now := time.Now().UTC()
	res := s.WithContext(ctx).Model(&model.ChangeImpactItem{}).
		Where("tenant_id = ? AND id = ? AND resolved_at IS NULL", tenantID, id).
		Updates(map[string]interface{}{"resolved_by": resolvedBy, "resolved_at": now})
	return res.RowsAffected > 0, res.Error
}

func (s *store) NextRetrievalControlSeq(ctx context.Context, tenantID string) (int64, error) {
	var maxSeq *int64
	err := s.WithContext(ctx).Model(&model.RetrievalControl{}).
		Where("tenant_id = ?", tenantID).
		Select("MAX(control_seq)").Scan(&maxSeq).Error
	if err != nil {
		return 0, err
	}
	if maxSeq == nil {
		return 1, nil
	}
	return *maxSeq + 1, nil
}

func (s *store) CreateRetrievalControl(ctx context.Context, row *model.RetrievalControl) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) GetRetrievalControl(ctx context.Context, tenantID, id string) (*model.RetrievalControl, error) {
	var row model.RetrievalControl
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) GetRetrievalControlByCase(ctx context.Context, tenantID, caseID string) (*model.RetrievalControl, error) {
	var row model.RetrievalControl
	err := s.WithContext(ctx).Where("tenant_id = ? AND case_id = ?", tenantID, caseID).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ListRetrievalControlsByAsset returns every control (blocked and released)
// written for one asset, newest control_seq first. The expert view needs the
// historical controls of a restore/retire case, not only the still-blocked ones.
func (s *store) ListRetrievalControlsByAsset(ctx context.Context, tenantID, targetType, targetID string) ([]model.RetrievalControl, error) {
	var rows []model.RetrievalControl
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND target_type = ? AND target_id = ?", tenantID, targetType, targetID).
		Order("control_seq DESC").Find(&rows).Error
	return rows, err
}

func (s *store) ListBlockedRetrievalControls(ctx context.Context, tenantID string) ([]model.RetrievalControl, error) {
	var rows []model.RetrievalControl
	err := s.WithContext(ctx).Where("tenant_id = ? AND state = ?", tenantID, model.RetrievalControlBlocked).
		Order("control_seq ASC").Find(&rows).Error
	return rows, err
}

func (s *store) HasBlockedRetrievalControl(ctx context.Context, tenantID string, datasetIDs []string) (bool, error) {
	if len(datasetIDs) == 0 {
		return false, nil
	}
	var count int64
	err := s.WithContext(ctx).Model(&model.RetrievalControl{}).
		Where("tenant_id = ? AND state = ?", tenantID, model.RetrievalControlBlocked).
		Where("(target_type = ? AND target_id IN ?) OR (target_type = ? AND containing_dataset_id IN ?)",
			model.RetrievalTargetDataset, datasetIDs, model.RetrievalTargetLogicalDocument, datasetIDs).
		Count(&count).Error
	return count > 0, err
}

func (s *store) UpdateRetrievalControlCleanup(ctx context.Context, tenantID, id string, cleanupState, cleanupError string, attempts int) error {
	return s.WithContext(ctx).Model(&model.RetrievalControl{}).
		Where("tenant_id = ? AND id = ?", tenantID, id).
		Updates(map[string]interface{}{
			"cleanup_state":    cleanupState,
			"cleanup_error":    cleanupError,
			"cleanup_attempts": attempts,
			"updated_at":       time.Now().UTC(),
		}).Error
}

func (s *store) ListChatShadowsByTenant(ctx context.Context, tenantID string) ([]model.ChatShadow, error) {
	var rows []model.ChatShadow
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListSearchAppShadowsByTenant(ctx context.Context, tenantID string) ([]model.SearchAppShadow, error) {
	var rows []model.SearchAppShadow
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListAssistantReleasesByTenant(ctx context.Context, tenantID string) ([]model.AssistantRelease, error) {
	var rows []model.AssistantRelease
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListDatasetBindingVersionsByTenant(ctx context.Context, tenantID string) ([]model.DatasetBindingVersion, error) {
	var rows []model.DatasetBindingVersion
	err := s.WithContext(ctx).Where("tenant_id = ? AND status = ?", tenantID, "ACTIVE").Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListEvalSetsByTenant(ctx context.Context, tenantID string) ([]model.EvalSet, error) {
	var rows []model.EvalSet
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListReportCitationsByTenant(ctx context.Context, tenantID string) ([]ReportCitationRow, error) {
	var rows []ReportCitationRow
	err := s.WithContext(ctx).Raw(`
		SELECT rv.report_id AS report_id, c.revision_id AS revision_id, rv.revision AS revision,
		       c.source_dataset_id AS source_dataset_id,
		       c.source_engine_dataset_id AS source_engine_dataset_id,
		       c.source_document_id AS source_document_id,
		       c.source_document_revision AS source_document_revision
		FROM rgx_report_citation c
		JOIN rgx_report_revision rv ON rv.id = c.revision_id AND rv.tenant_id = c.tenant_id
		WHERE c.tenant_id = ?`, tenantID).Scan(&rows).Error
	return rows, err
}

func (s *store) ListDocumentVersionsByTenant(ctx context.Context, tenantID string) ([]model.DocumentVersion, error) {
	var rows []model.DocumentVersion
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("logical_document_id ASC, version ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListLogicalDocumentsByTenant(ctx context.Context, tenantID string) ([]model.LogicalDocument, error) {
	var rows []model.LogicalDocument
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ListConnectorsByTenant(ctx context.Context, tenantID string) ([]model.Connector, error) {
	var rows []model.Connector
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) ReleaseRetrievalControl(ctx context.Context, row *model.RetrievalControl, expectedSeq int64) (bool, error) {
	res := s.WithContext(ctx).Model(&model.RetrievalControl{}).
		Where("tenant_id = ? AND id = ? AND state = ? AND control_seq = ?", row.TenantID, row.ID, model.RetrievalControlBlocked, expectedSeq).
		Updates(map[string]interface{}{
			"state":         model.RetrievalControlReleased,
			"control_seq":   row.ControlSeq,
			"released_by":   row.ReleasedBy,
			"released_at":   row.ReleasedAt,
			"cleanup_state": row.CleanupState,
			"updated_at":    row.UpdatedAt,
		})
	return res.RowsAffected > 0, res.Error
}

package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// QualityOpsRepo owns the phase-two quality operations aggregates (doc/develop/432,
// TASK-e3-phase2). It is a separate interface from KnowledgeQualityRepo because these
// rows are operational records — sampled turns, weekly reports, judge executions —
// not the policy/calibration tables the gates read.
type QualityOpsRepo interface {
	CreateQualitySampleBatchIfAbsent(ctx context.Context, batch *model.QualitySampleBatch) (bool, *model.QualitySampleBatch, error)
	GetQualitySampleBatch(ctx context.Context, tenantID, batchID string, scopes ...KnowledgeOpsDataScope) (*model.QualitySampleBatch, error)
	GetQualitySampleBatchByPeriod(ctx context.Context, tenantID, periodStart string) (*model.QualitySampleBatch, error)
	ListQualitySampleBatches(ctx context.Context, tenantID string, page, pageSize int, scopes ...KnowledgeOpsDataScope) ([]model.QualitySampleBatch, int64, error)
	UpdateQualitySampleBatchCounts(ctx context.Context, tenantID, batchID string, sampled int) error

	CreateQualitySampleItemIfAbsent(ctx context.Context, item *model.QualitySampleItem) (bool, error)
	GetQualitySampleItem(ctx context.Context, tenantID, itemID string, scopes ...KnowledgeOpsDataScope) (*model.QualitySampleItem, error)
	ListQualitySampleItems(ctx context.Context, tenantID, batchID string, filter QualitySampleItemFilter, scopes ...KnowledgeOpsDataScope) ([]model.QualitySampleItem, int64, error)
	ListSampledRequestIDs(ctx context.Context, tenantID, periodStart string) (map[string]bool, error)
	UpdateQualitySampleItemReview(ctx context.Context, tenantID, itemID, status, attribution, note, actor string, at time.Time) (bool, error)
	AssignQualitySampleItem(ctx context.Context, tenantID, itemID, assignee, actor string, at time.Time) (bool, error)
	LinkQualitySampleItemEvalCase(ctx context.Context, tenantID, itemID, evalSetID, evalCaseID string) error

	// ListQualitySamplingCandidates returns the tenant's turns in a half-open window
	// ordered deterministically; the service applies the tier rules and seeded shuffle.
	ListQualitySamplingCandidates(ctx context.Context, tenantID string, from, to time.Time, limit int) ([]model.KnowledgeOpsEvent, error)
	AnswerSnapshotsForRequests(ctx context.Context, tenantID string, requestIDs []string) (map[string]*model.AnswerSnapshot, error)
	// DatasetSensitivities maps dataset link ids / ragflow dataset ids to their
	// configured sensitivity. Unknown datasets are absent and the caller treats them
	// fail-closed as top_secret.
	DatasetSensitivities(ctx context.Context, tenantID string, datasetIDs []string) (map[string]string, error)

	GetWeeklyQualityReport(ctx context.Context, tenantID, reportID string) (*model.WeeklyQualityReport, error)
	GetWeeklyQualityReportByWeek(ctx context.Context, tenantID, weekStart string) (*model.WeeklyQualityReport, error)
	ListWeeklyQualityReports(ctx context.Context, tenantID string, page, pageSize int) ([]model.WeeklyQualityReport, int64, error)
	UpsertWeeklyQualityReport(ctx context.Context, report *model.WeeklyQualityReport) (created bool, err error)

	CreateAnswerJudgeRunIfAbsent(ctx context.Context, run *model.AnswerJudgeRun) (created bool, existing *model.AnswerJudgeRun, err error)
	GetAnswerJudgeRun(ctx context.Context, tenantID, runID string) (*model.AnswerJudgeRun, error)
	GetAnswerJudgeRunByKey(ctx context.Context, tenantID, evaluationRunID, protocolID, calibrationID string) (*model.AnswerJudgeRun, error)
	ListAnswerJudgeRuns(ctx context.Context, tenantID, evaluationRunID string, page, pageSize int, evalSetIDs ...string) ([]model.AnswerJudgeRun, int64, error)
	MarkAnswerJudgeRunStarted(ctx context.Context, tenantID, runID string, at time.Time) (bool, error)
	CompleteAnswerJudgeRun(ctx context.Context, tenantID, runID string, updates map[string]interface{}) (bool, error)
}

type QualitySampleItemFilter struct {
	ReviewStatus string
	AssignedTo   string
	Page         int
	PageSize     int
}

func (s *store) CreateQualitySampleBatchIfAbsent(ctx context.Context, batch *model.QualitySampleBatch) (bool, *model.QualitySampleBatch, error) {
	if batch.ID == "" {
		batch.ID = id.New()
	}
	result := s.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(batch)
	if result.Error != nil {
		return false, nil, result.Error
	}
	existing, err := s.GetQualitySampleBatchByPeriod(ctx, batch.TenantID, batch.PeriodStart)
	if err != nil {
		return false, nil, err
	}
	return result.RowsAffected > 0, existing, nil
}

func (s *store) GetQualitySampleBatch(ctx context.Context, tenantID, batchID string, scopes ...KnowledgeOpsDataScope) (*model.QualitySampleBatch, error) {
	var row model.QualitySampleBatch
	q := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, batchID)
	if sc := knowledgeOpsScopeOf(scopes); sc != nil {
		sub := s.WithContext(ctx).Model(&model.QualitySampleItem{}).Select("1").
			Where("rgx_quality_sample_item.tenant_id = ? AND rgx_quality_sample_item.batch_id = rgx_quality_sample_batch.id", tenantID)
		sub = knowledgeOpsEventScopeQuery(sub, sc, "rgx_quality_sample_item")
		q = q.Where("EXISTS (?)", sub)
	}
	err := q.First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) GetQualitySampleBatchByPeriod(ctx context.Context, tenantID, periodStart string) (*model.QualitySampleBatch, error) {
	var row model.QualitySampleBatch
	err := s.WithContext(ctx).Where("tenant_id = ? AND period_start = ?", tenantID, periodStart).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) ListQualitySampleBatches(ctx context.Context, tenantID string, page, pageSize int, scopes ...KnowledgeOpsDataScope) ([]model.QualitySampleBatch, int64, error) {
	var rows []model.QualitySampleBatch
	var total int64
	q := s.WithContext(ctx).Model(&model.QualitySampleBatch{}).Where("tenant_id = ?", tenantID)
	if sc := knowledgeOpsScopeOf(scopes); sc != nil {
		sub := s.WithContext(ctx).Model(&model.QualitySampleItem{}).Select("batch_id").
			Where("tenant_id = ?", tenantID)
		sub = knowledgeOpsEventScopeQuery(sub, sc, "")
		q = q.Where("id IN (?)", sub)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("period_start DESC, created_at DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

func (s *store) UpdateQualitySampleBatchCounts(ctx context.Context, tenantID, batchID string, sampled int) error {
	return s.WithContext(ctx).Model(&model.QualitySampleBatch{}).
		Where("tenant_id = ? AND id = ?", tenantID, batchID).
		Updates(map[string]interface{}{"sampled_count": sampled, "updated_at": time.Now().UTC()}).Error
}

func (s *store) CreateQualitySampleItemIfAbsent(ctx context.Context, item *model.QualitySampleItem) (bool, error) {
	if item.ID == "" {
		item.ID = id.New()
	}
	if item.ReviewStatus == "" {
		item.ReviewStatus = model.QualitySampleStatusPending
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	result := s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "request_id"}},
		DoNothing: true,
	}).Create(item)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (s *store) GetQualitySampleItem(ctx context.Context, tenantID, itemID string, scopes ...KnowledgeOpsDataScope) (*model.QualitySampleItem, error) {
	var row model.QualitySampleItem
	q := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, itemID)
	q = knowledgeOpsEventScopeQuery(q, knowledgeOpsScopeOf(scopes), "")
	err := q.First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) ListQualitySampleItems(ctx context.Context, tenantID, batchID string, filter QualitySampleItemFilter, scopes ...KnowledgeOpsDataScope) ([]model.QualitySampleItem, int64, error) {
	var rows []model.QualitySampleItem
	var total int64
	q := s.WithContext(ctx).Model(&model.QualitySampleItem{}).
		Where("tenant_id = ? AND batch_id = ?", tenantID, batchID)
	q = knowledgeOpsEventScopeQuery(q, knowledgeOpsScopeOf(scopes), "")
	if filter.ReviewStatus != "" {
		q = q.Where("review_status = ?", filter.ReviewStatus)
	}
	if filter.AssignedTo != "" {
		q = q.Where("assigned_to = ?", filter.AssignedTo)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(filter.Page, filter.PageSize)
	err := q.Order("tier ASC, created_at ASC, request_id ASC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

func (s *store) ListSampledRequestIDs(ctx context.Context, tenantID, periodStart string) (map[string]bool, error) {
	var requestIDs []string
	err := s.WithContext(ctx).Model(&model.QualitySampleItem{}).
		Where("tenant_id = ? AND period_start = ?", tenantID, periodStart).
		Pluck("request_id", &requestIDs).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(requestIDs))
	for _, rid := range requestIDs {
		out[rid] = true
	}
	return out, nil
}

func (s *store) UpdateQualitySampleItemReview(ctx context.Context, tenantID, itemID, status, attribution, note, actor string, at time.Time) (bool, error) {
	result := s.WithContext(ctx).Model(&model.QualitySampleItem{}).
		Where("tenant_id = ? AND id = ?", tenantID, itemID).
		Updates(map[string]interface{}{
			"review_status": status, "attribution": attribution, "review_note": note,
			"reviewed_by": actor, "reviewed_at": at, "updated_at": at,
		})
	return result.RowsAffected > 0, result.Error
}

func (s *store) AssignQualitySampleItem(ctx context.Context, tenantID, itemID, assignee, actor string, at time.Time) (bool, error) {
	result := s.WithContext(ctx).Model(&model.QualitySampleItem{}).
		Where("tenant_id = ? AND id = ?", tenantID, itemID).
		Updates(map[string]interface{}{
			"assigned_to": assignee, "assigned_by": actor, "assigned_at": at, "updated_at": at,
		})
	return result.RowsAffected > 0, result.Error
}

func (s *store) LinkQualitySampleItemEvalCase(ctx context.Context, tenantID, itemID, evalSetID, evalCaseID string) error {
	return s.WithContext(ctx).Model(&model.QualitySampleItem{}).
		Where("tenant_id = ? AND id = ?", tenantID, itemID).
		Updates(map[string]interface{}{
			"eval_set_id": evalSetID, "eval_case_id": evalCaseID, "updated_at": time.Now().UTC(),
		}).Error
}

func (s *store) ListQualitySamplingCandidates(ctx context.Context, tenantID string, from, to time.Time, limit int) ([]model.KnowledgeOpsEvent, error) {
	var rows []model.KnowledgeOpsEvent
	q := s.WithContext(ctx).Model(&model.KnowledgeOpsEvent{}).
		Where("tenant_id = ? AND created_at >= ? AND created_at < ?", tenantID, from, to)
	if limit <= 0 || limit > 5000 {
		limit = 5000
	}
	err := q.Order("created_at ASC, id ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

func (s *store) AnswerSnapshotsForRequests(ctx context.Context, tenantID string, requestIDs []string) (map[string]*model.AnswerSnapshot, error) {
	out := map[string]*model.AnswerSnapshot{}
	for start := 0; start < len(requestIDs); start += 500 {
		end := start + 500
		if end > len(requestIDs) {
			end = len(requestIDs)
		}
		var rows []struct {
			model.AnswerSnapshot
			RequestID string `gorm:"column:request_id"`
		}
		err := s.WithContext(ctx).
			Table("rgx_answer_snapshot").
			Select("rgx_answer_snapshot.*, rgx_answer_run.request_id AS request_id").
			Joins("JOIN rgx_answer_run ON rgx_answer_run.id = rgx_answer_snapshot.answer_run_id").
			Where("rgx_answer_snapshot.tenant_id = ? AND rgx_answer_run.request_id IN ?", tenantID, requestIDs[start:end]).
			Order("rgx_answer_snapshot.created_at DESC").
			Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		for i := range rows {
			if _, ok := out[rows[i].RequestID]; !ok {
				copy := rows[i].AnswerSnapshot
				out[rows[i].RequestID] = &copy
			}
		}
	}
	return out, nil
}

func (s *store) DatasetSensitivities(ctx context.Context, tenantID string, datasetIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(datasetIDs) == 0 {
		return out, nil
	}
	var rows []model.DatasetLink
	if err := s.WithContext(ctx).
		Where("tenant_id = ? AND (id IN ? OR ragflow_dataset_id IN ?)", tenantID, datasetIDs, datasetIDs).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.Sensitivity
		out[row.RAGFlowDatasetID] = row.Sensitivity
	}
	return out, nil
}

func (s *store) GetWeeklyQualityReport(ctx context.Context, tenantID, reportID string) (*model.WeeklyQualityReport, error) {
	var row model.WeeklyQualityReport
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, reportID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) GetWeeklyQualityReportByWeek(ctx context.Context, tenantID, weekStart string) (*model.WeeklyQualityReport, error) {
	var row model.WeeklyQualityReport
	err := s.WithContext(ctx).Where("tenant_id = ? AND week_start = ?", tenantID, weekStart).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) ListWeeklyQualityReports(ctx context.Context, tenantID string, page, pageSize int) ([]model.WeeklyQualityReport, int64, error) {
	var rows []model.WeeklyQualityReport
	var total int64
	q := s.WithContext(ctx).Model(&model.WeeklyQualityReport{}).Where("tenant_id = ?", tenantID)
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("week_start DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

// UpsertWeeklyQualityReport inserts a week's first report, or overwrites the
// content of the existing row and bumps its version. It never deletes the row,
// so the report id and the "already notified" signal stay stable across refreshes.
func (s *store) UpsertWeeklyQualityReport(ctx context.Context, report *model.WeeklyQualityReport) (bool, error) {
	var created bool
	err := s.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.WeeklyQualityReport
		err := tx.Where("tenant_id = ? AND week_start = ?", report.TenantID, report.WeekStart).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if report.ID == "" {
				report.ID = id.New()
			}
			if report.Version == 0 {
				report.Version = 1
			}
			created = true
			return tx.Create(report).Error
		}
		if err != nil {
			return err
		}
		report.ID = existing.ID
		report.Version = existing.Version + 1
		report.GeneratedAt = existing.GeneratedAt
		if report.GeneratedAt.IsZero() {
			report.GeneratedAt = time.Now().UTC()
		}
		created = false
		return tx.Model(&model.WeeklyQualityReport{}).
			Where("id = ?", existing.ID).
			Updates(map[string]interface{}{
				"version": report.Version, "content_json": report.ContentJSON,
				"generated_by": report.GeneratedBy, "trigger_source": report.Trigger,
				"updated_at": report.UpdatedAt,
			}).Error
	})
	return created, err
}

func (s *store) CreateAnswerJudgeRunIfAbsent(ctx context.Context, run *model.AnswerJudgeRun) (bool, *model.AnswerJudgeRun, error) {
	if run.ID == "" {
		run.ID = id.New()
	}
	if run.Status == "" {
		run.Status = model.JudgeRunQueued
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now().UTC()
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = run.CreatedAt
	}
	result := s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "evaluation_run_id"}, {Name: "protocol_id"}, {Name: "calibration_id"}},
		DoNothing: true,
	}).Create(run)
	if result.Error != nil {
		return false, nil, result.Error
	}
	existing, err := s.GetAnswerJudgeRunByKey(ctx, run.TenantID, run.EvaluationRunID, run.ProtocolID, run.CalibrationID)
	if err != nil {
		return false, nil, err
	}
	return result.RowsAffected > 0, existing, nil
}

func (s *store) GetAnswerJudgeRun(ctx context.Context, tenantID, runID string) (*model.AnswerJudgeRun, error) {
	var row model.AnswerJudgeRun
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, runID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) GetAnswerJudgeRunByKey(ctx context.Context, tenantID, evaluationRunID, protocolID, calibrationID string) (*model.AnswerJudgeRun, error) {
	var row model.AnswerJudgeRun
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND evaluation_run_id = ? AND protocol_id = ? AND calibration_id = ?", tenantID, evaluationRunID, protocolID, calibrationID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func (s *store) ListAnswerJudgeRuns(ctx context.Context, tenantID, evaluationRunID string, page, pageSize int, evalSetIDs ...string) ([]model.AnswerJudgeRun, int64, error) {
	if evalSetIDs != nil && len(evalSetIDs) == 0 {
		return []model.AnswerJudgeRun{}, 0, nil
	}
	var rows []model.AnswerJudgeRun
	var total int64
	q := s.WithContext(ctx).Model(&model.AnswerJudgeRun{}).Where("tenant_id = ?", tenantID)
	if evaluationRunID != "" {
		q = q.Where("evaluation_run_id = ?", evaluationRunID)
	}
	if evalSetIDs != nil {
		q = q.Where("eval_set_id IN ?", evalSetIDs)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	offset, limit := paginate(page, pageSize)
	err := q.Order("created_at DESC").Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

func (s *store) MarkAnswerJudgeRunStarted(ctx context.Context, tenantID, runID string, at time.Time) (bool, error) {
	result := s.WithContext(ctx).Model(&model.AnswerJudgeRun{}).
		Where("tenant_id = ? AND id = ? AND status = ?", tenantID, runID, model.JudgeRunQueued).
		Updates(map[string]interface{}{"status": model.JudgeRunRunning, "started_at": at, "updated_at": at})
	return result.RowsAffected > 0, result.Error
}

func (s *store) CompleteAnswerJudgeRun(ctx context.Context, tenantID, runID string, updates map[string]interface{}) (bool, error) {
	updates["updated_at"] = time.Now().UTC()
	result := s.WithContext(ctx).Model(&model.AnswerJudgeRun{}).
		Where("tenant_id = ? AND id = ? AND status IN ?", tenantID, runID,
			[]string{model.JudgeRunQueued, model.JudgeRunRunning}).
		Updates(updates)
	return result.RowsAffected > 0, result.Error
}

package repository

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm"
)

// KnowledgeQualityRepo persists E3's judge registry and exposes the narrow
// reads the quality layers and feedback closure need.
type KnowledgeQualityRepo interface {
	CreateAnswerJudgeProtocol(ctx context.Context, row *model.AnswerJudgeProtocol) error
	GetAnswerJudgeProtocol(ctx context.Context, tenantID, id string) (*model.AnswerJudgeProtocol, error)
	ListAnswerJudgeProtocols(ctx context.Context, tenantID string) ([]model.AnswerJudgeProtocol, error)
	CreateAnswerJudgeCalibration(ctx context.Context, row *model.AnswerJudgeCalibration) error
	GetAnswerJudgeCalibration(ctx context.Context, tenantID, id string) (*model.AnswerJudgeCalibration, error)
	ListAnswerJudgeCalibrations(ctx context.Context, tenantID string, protocolID string) ([]model.AnswerJudgeCalibration, error)
	RetireAnswerJudgeProtocol(ctx context.Context, tenantID, protocolID string) error
	MarkProtocolCalibrationsStale(ctx context.Context, tenantID, protocolID string) error
	GetTenantEvalJudgePolicy(ctx context.Context, tenantID string) (*model.TenantEvalJudgePolicy, error)
	SaveTenantEvalJudgePolicy(ctx context.Context, row *model.TenantEvalJudgePolicy) error
	GetEvalCaseBySource(ctx context.Context, tenantID, evalSetID, sourceEventID, sourceSnapshotID string) (*model.EvalCase, error)
	UpdateEvalCaseConfirmation(ctx context.Context, tenantID, evalCaseID, confirmedBy string, confirmedAt time.Time, expectedAnswer, keywords, citationDocIDs string) (bool, error)
	CountAnswerBindingStatuses(ctx context.Context, tenantID string, scopes ...KnowledgeOpsDataScope) (map[string]int64, error)
}

func (s *store) CreateAnswerJudgeProtocol(ctx context.Context, row *model.AnswerJudgeProtocol) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) GetAnswerJudgeProtocol(ctx context.Context, tenantID, id string) (*model.AnswerJudgeProtocol, error) {
	var row model.AnswerJudgeProtocol
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListAnswerJudgeProtocols(ctx context.Context, tenantID string) ([]model.AnswerJudgeProtocol, error) {
	var rows []model.AnswerJudgeProtocol
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("created_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

func (s *store) CreateAnswerJudgeCalibration(ctx context.Context, row *model.AnswerJudgeCalibration) error {
	return s.WithContext(ctx).Create(row).Error
}

func (s *store) GetAnswerJudgeCalibration(ctx context.Context, tenantID, id string) (*model.AnswerJudgeCalibration, error) {
	var row model.AnswerJudgeCalibration
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListAnswerJudgeCalibrations(ctx context.Context, tenantID string, protocolID string) ([]model.AnswerJudgeCalibration, error) {
	var rows []model.AnswerJudgeCalibration
	q := s.WithContext(ctx).Where("tenant_id = ?", tenantID)
	if protocolID != "" {
		q = q.Where("protocol_id = ?", protocolID)
	}
	err := q.Order("created_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

func (s *store) RetireAnswerJudgeProtocol(ctx context.Context, tenantID, protocolID string) error {
	return s.WithContext(ctx).Model(&model.AnswerJudgeProtocol{}).
		Where("tenant_id = ? AND id = ?", tenantID, protocolID).
		Update("status", model.JudgeProtocolRetired).Error
}

func (s *store) MarkProtocolCalibrationsStale(ctx context.Context, tenantID, protocolID string) error {
	return s.WithContext(ctx).Model(&model.AnswerJudgeCalibration{}).
		Where("tenant_id = ? AND protocol_id = ? AND status = ?", tenantID, protocolID, model.JudgeCalibrationValid).
		Update("status", model.JudgeCalibrationStale).Error
}

func (s *store) GetTenantEvalJudgePolicy(ctx context.Context, tenantID string) (*model.TenantEvalJudgePolicy, error) {
	var row model.TenantEvalJudgePolicy
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) SaveTenantEvalJudgePolicy(ctx context.Context, row *model.TenantEvalJudgePolicy) error {
	return s.WithContext(ctx).Save(row).Error
}

func (s *store) GetEvalCaseBySource(ctx context.Context, tenantID, evalSetID, sourceEventID, sourceSnapshotID string) (*model.EvalCase, error) {
	if sourceEventID == "" && sourceSnapshotID == "" {
		return nil, nil
	}
	var row model.EvalCase
	q := s.WithContext(ctx).Where("tenant_id = ? AND eval_set_id = ?", tenantID, evalSetID)
	switch {
	case sourceEventID != "":
		q = q.Where("source_id = ?", sourceEventID)
	case sourceSnapshotID != "":
		q = q.Where("source_answer_snapshot_id = ?", sourceSnapshotID)
	}
	err := q.Order("created_at ASC, id ASC").First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) UpdateEvalCaseConfirmation(
	ctx context.Context, tenantID, evalCaseID, confirmedBy string, confirmedAt time.Time,
	expectedAnswer, keywords, citationDocIDs string,
) (bool, error) {
	res := s.WithContext(ctx).Model(&model.EvalCase{}).
		Where("tenant_id = ? AND id = ?", tenantID, evalCaseID).
		Updates(map[string]interface{}{
			"expected_answer":           expectedAnswer,
			"expected_keywords":         keywords,
			"expected_citation_doc_ids": citationDocIDs,
			"confirmed_by":              confirmedBy,
			"confirmed_at":              confirmedAt,
			"updated_at":                confirmedAt,
		})
	return res.RowsAffected > 0, res.Error
}

func (s *store) CountAnswerBindingStatuses(ctx context.Context, tenantID string, scopes ...KnowledgeOpsDataScope) (map[string]int64, error) {
	type row struct {
		BindingStatus string
		Total         int64
	}
	var rows []row
	scope := knowledgeOpsScopeOf(scopes)
	q := s.WithContext(ctx).Model(&model.AnswerSnapshot{}).
		Select("rgx_answer_snapshot.binding_status AS binding_status, COUNT(*) AS total").
		Where("rgx_answer_snapshot.tenant_id = ?", tenantID)
	if scope != nil {
		if len(scope.AssistantIDs) == 0 {
			return map[string]int64{}, nil
		}
		q = q.Joins("JOIN rgx_answer_run ON rgx_answer_run.id = rgx_answer_snapshot.answer_run_id AND rgx_answer_run.tenant_id = rgx_answer_snapshot.tenant_id").
			Where("rgx_answer_run.assistant_id IN ?", scope.AssistantIDs)
	}
	err := q.Group("rgx_answer_snapshot.binding_status").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, r := range rows {
		out[r.BindingStatus] = r.Total
	}
	return out, nil
}

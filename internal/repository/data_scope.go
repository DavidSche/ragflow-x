package repository

import (
	"context"
	"errors"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DataScopeRepo owns the G1 DataScope fact/state/audit/decision tables frozen by
// doc/develop/450. There is deliberately no method that updates or deletes an
// audit event or a decision: they are append-only.
type DataScopeRepo interface {
	GetDataScopeState(ctx context.Context, tenantID string) (*model.DataScopeState, error)
	ListDataScopeStates(ctx context.Context) ([]model.DataScopeState, error)
	CreateDataScopeState(ctx context.Context, state *model.DataScopeState) error
	GetDataScopePreActivationWindow(ctx context.Context, tenantID string) (*model.DataScopePreActivationWindow, error)
	UpsertDataScopePreActivationWindow(ctx context.Context, window *model.DataScopePreActivationWindow) error
	BumpDataScopePolicyVersion(ctx context.Context, tenantID string, expectedOld int64) (int64, error)
	SetDataScopeMode(ctx context.Context, tenantID string, expectedOld int64, mode, reason string, restrictedAt *time.Time) (int64, error)

	ListDataScopeGrants(ctx context.Context, tenantID, resourceType string) ([]model.DataScopeGrant, error)
	GetDataScopeGrantByKey(ctx context.Context, tenantID, subjectType, subjectID, resourceType, selectorType, selectorID, effect string) (*model.DataScopeGrant, error)
	GetDataScopeGrantByID(ctx context.Context, tenantID, grantID string) (*model.DataScopeGrant, error)
	CreateDataScopeGrant(ctx context.Context, grant *model.DataScopeGrant) error
	DeleteDataScopeGrant(ctx context.Context, tenantID, id string) (bool, error)
	ListExpiredDataScopeGrants(ctx context.Context, now time.Time) ([]model.DataScopeGrant, error)

	CreateDataScopeAuditEvent(ctx context.Context, event *model.DataScopeAuditEvent) error
	LatestDataScopeAuditEvent(ctx context.Context, tenantID string) (*model.DataScopeAuditEvent, error)
	ListDataScopeAuditEvents(ctx context.Context, tenantID string, limit int) ([]model.DataScopeAuditEvent, error)
	ListDataScopeAuditEventsUpToVersion(ctx context.Context, tenantID string, maxVersion int64) ([]model.DataScopeAuditEvent, error)

	CreateDataScopeDecision(ctx context.Context, decision *model.DataScopeDecision) error
	GetDataScopeDecision(ctx context.Context, tenantID, requestID string) (*model.DataScopeDecision, error)

	GetDataScopeCapability(ctx context.Context, tenantID, datasetID string) (*model.DataScopeCapabilityDeclaration, error)
	UpsertDataScopeCapability(ctx context.Context, decl *model.DataScopeCapabilityDeclaration) error
	GetDataScopePassthroughException(ctx context.Context, tenantID, datasetID, assistantID string) (*model.DataScopePassthroughException, error)
	ListDataScopePassthroughExceptions(ctx context.Context, tenantID string) ([]model.DataScopePassthroughException, error)
	CreateDataScopePassthroughException(ctx context.Context, ex *model.DataScopePassthroughException) error
	GetDataScopeEmergencyException(ctx context.Context, tenantID, approvalID string) (*model.DataScopeEmergencyException, error)
	ListDataScopeEmergencyExceptions(ctx context.Context, tenantID string) ([]model.DataScopeEmergencyException, error)
	CreateDataScopeEmergencyException(ctx context.Context, ex *model.DataScopeEmergencyException) error
	GetDataScopeAssistantRelation(ctx context.Context, tenantID, assistantID string) (*model.DataScopeAssistantRelation, error)
	ListDataScopeAssistantRelations(ctx context.Context, tenantID string) ([]model.DataScopeAssistantRelation, error)
	UpsertDataScopeAssistantRelation(ctx context.Context, rel *model.DataScopeAssistantRelation) error
	GetDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID, turnID string) (*model.DataScopeTurnEvidence, error)
	GetLatestDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID string) (*model.DataScopeTurnEvidence, error)
	ListDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID string) ([]model.DataScopeTurnEvidence, error)
	CreateDataScopeTurnEvidence(ctx context.Context, ev *model.DataScopeTurnEvidence) error
}

func (s *store) GetDataScopeState(ctx context.Context, tenantID string) (*model.DataScopeState, error) {
	var row model.DataScopeState
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListDataScopeStates(ctx context.Context) ([]model.DataScopeState, error) {
	var rows []model.DataScopeState
	err := s.WithContext(ctx).Order("tenant_id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) CreateDataScopeState(ctx context.Context, state *model.DataScopeState) error {
	if state.PolicySchemaVersion == "" {
		state.PolicySchemaVersion = model.DataScopePolicySchemaVersion
	}
	res := s.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(state)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrDuplicatedKey
	}
	return nil
}

func (s *store) GetDataScopePreActivationWindow(ctx context.Context, tenantID string) (*model.DataScopePreActivationWindow, error) {
	var row model.DataScopePreActivationWindow
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) UpsertDataScopePreActivationWindow(ctx context.Context, window *model.DataScopePreActivationWindow) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"owner", "deadline", "approval_id", "reason", "updated_by", "updated_at",
		}),
	}).Create(window).Error
}

func (s *store) BumpDataScopePolicyVersion(ctx context.Context, tenantID string, expectedOld int64) (int64, error) {
	res := s.WithContext(ctx).Model(&model.DataScopeState{}).
		Where("tenant_id = ? AND policy_version = ?", tenantID, expectedOld).
		Updates(map[string]any{
			"policy_version":        gorm.Expr("policy_version + 1"),
			"policy_schema_version": model.DataScopePolicySchemaVersion,
		})
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected == 0 {
		// Distinguish a missing row (fail closed) from an optimistic-lock miss.
		cur, err := s.GetDataScopeState(ctx, tenantID)
		if err != nil {
			return 0, err
		}
		if cur == nil {
			return 0, gorm.ErrRecordNotFound
		}
		return cur.PolicyVersion, gorm.ErrInvalidData
	}
	cur, err := s.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	return cur.PolicyVersion, nil
}

// SetDataScopeMode switches the persisted runtime mode and bumps the policy
// version in one optimistic-lock update so mode changes enter decision digests
// and invalidate projections. Audit rows are appended by the caller in the same
// transaction.
func (s *store) SetDataScopeMode(ctx context.Context, tenantID string, expectedOld int64, mode, reason string, restrictedAt *time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.DataScopeState{}).
		Where("tenant_id = ? AND policy_version = ?", tenantID, expectedOld).
		Updates(map[string]any{
			"policy_version":        gorm.Expr("policy_version + 1"),
			"policy_schema_version": model.DataScopePolicySchemaVersion,
			"mode":                  mode,
			"restricted_reason":     reason,
			"restricted_at":         restrictedAt,
		})
	if res.Error != nil {
		return 0, res.Error
	}
	if res.RowsAffected == 0 {
		cur, err := s.GetDataScopeState(ctx, tenantID)
		if err != nil {
			return 0, err
		}
		if cur == nil {
			return 0, gorm.ErrRecordNotFound
		}
		return cur.PolicyVersion, gorm.ErrInvalidData
	}
	cur, err := s.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	return cur.PolicyVersion, nil
}

func (s *store) ListDataScopeGrants(ctx context.Context, tenantID, resourceType string) ([]model.DataScopeGrant, error) {
	var rows []model.DataScopeGrant
	q := s.WithContext(ctx).Where("tenant_id = ?", tenantID)
	if resourceType != "" {
		q = q.Where("resource_type = ?", resourceType)
	}
	err := q.Order("created_at asc, id asc").Find(&rows).Error
	return rows, err
}

func (s *store) GetDataScopeGrantByKey(ctx context.Context, tenantID, subjectType, subjectID, resourceType, selectorType, selectorID, effect string) (*model.DataScopeGrant, error) {
	var row model.DataScopeGrant
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND subject_type = ? AND subject_id = ? AND resource_type = ? AND selector_type = ? AND selector_id = ? AND effect = ?",
			tenantID, subjectType, subjectID, resourceType, selectorType, selectorID, effect).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) GetDataScopeGrantByID(ctx context.Context, tenantID, grantID string) (*model.DataScopeGrant, error) {
	var row model.DataScopeGrant
	err := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, grantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) CreateDataScopeGrant(ctx context.Context, grant *model.DataScopeGrant) error {
	if grant.ID == "" {
		grant.ID = id.New()
	}
	return s.WithContext(ctx).Create(grant).Error
}

func (s *store) DeleteDataScopeGrant(ctx context.Context, tenantID, grantID string) (bool, error) {
	res := s.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, grantID).Delete(&model.DataScopeGrant{})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

func (s *store) ListExpiredDataScopeGrants(ctx context.Context, now time.Time) ([]model.DataScopeGrant, error) {
	var rows []model.DataScopeGrant
	err := s.WithContext(ctx).Where("expires_at IS NOT NULL AND expires_at <= ?", now).Find(&rows).Error
	return rows, err
}

func (s *store) LatestDataScopeAuditEvent(ctx context.Context, tenantID string) (*model.DataScopeAuditEvent, error) {
	var row model.DataScopeAuditEvent
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("seq desc").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) CreateDataScopeAuditEvent(ctx context.Context, event *model.DataScopeAuditEvent) error {
	if event.ID == "" {
		event.ID = id.New()
	}
	return s.WithContext(ctx).Create(event).Error
}

func (s *store) ListDataScopeAuditEvents(ctx context.Context, tenantID string, limit int) ([]model.DataScopeAuditEvent, error) {
	var rows []model.DataScopeAuditEvent
	if limit <= 0 {
		limit = 50
	}
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("seq desc").Limit(limit).Find(&rows).Error
	return rows, err
}

func (s *store) ListDataScopeAuditEventsUpToVersion(ctx context.Context, tenantID string, maxVersion int64) ([]model.DataScopeAuditEvent, error) {
	var rows []model.DataScopeAuditEvent
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND new_policy_version <= ?", tenantID, maxVersion).
		Order("seq asc").Find(&rows).Error
	return rows, err
}

func (s *store) CreateDataScopeDecision(ctx context.Context, decision *model.DataScopeDecision) error {
	if decision.ID == "" {
		decision.ID = id.New()
	}
	return s.WithContext(ctx).Create(decision).Error
}

func (s *store) GetDataScopeDecision(ctx context.Context, tenantID, requestID string) (*model.DataScopeDecision, error) {
	var row model.DataScopeDecision
	err := s.WithContext(ctx).Where("tenant_id = ? AND request_id = ?", tenantID, requestID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}
func (s *store) GetDataScopeCapability(ctx context.Context, tenantID, datasetID string) (*model.DataScopeCapabilityDeclaration, error) {
	var row model.DataScopeCapabilityDeclaration
	err := s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ?", tenantID, datasetID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) UpsertDataScopeCapability(ctx context.Context, decl *model.DataScopeCapabilityDeclaration) error {
	if decl.ID == "" {
		decl.ID = id.New()
	}
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "dataset_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"connector_id", "capability", "evidence", "declared_by", "approved_by", "approval_id", "version", "valid_until", "policy_version", "policy_schema_version", "updated_at"}),
	}).Create(decl).Error
}

func (s *store) GetDataScopePassthroughException(ctx context.Context, tenantID, datasetID, assistantID string) (*model.DataScopePassthroughException, error) {
	var row model.DataScopePassthroughException
	err := s.WithContext(ctx).Where("tenant_id = ? AND dataset_id = ? AND (assistant_id = ? OR assistant_id = '')", tenantID, datasetID, assistantID).Order("expires_at desc").Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListDataScopePassthroughExceptions(ctx context.Context, tenantID string) ([]model.DataScopePassthroughException, error) {
	var rows []model.DataScopePassthroughException
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).
		Order("expires_at ASC, id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) CreateDataScopePassthroughException(ctx context.Context, ex *model.DataScopePassthroughException) error {
	if ex.ID == "" {
		ex.ID = id.New()
	}
	return s.WithContext(ctx).Create(ex).Error
}

func (s *store) GetDataScopeEmergencyException(ctx context.Context, tenantID, approvalID string) (*model.DataScopeEmergencyException, error) {
	var row model.DataScopeEmergencyException
	err := s.WithContext(ctx).Where("tenant_id = ? AND approval_id = ?", tenantID, approvalID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListDataScopeEmergencyExceptions(ctx context.Context, tenantID string) ([]model.DataScopeEmergencyException, error) {
	var rows []model.DataScopeEmergencyException
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).
		Order("expires_at ASC, id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) CreateDataScopeEmergencyException(ctx context.Context, ex *model.DataScopeEmergencyException) error {
	if ex.ID == "" {
		ex.ID = id.New()
	}
	return s.WithContext(ctx).Create(ex).Error
}

func (s *store) GetDataScopeAssistantRelation(ctx context.Context, tenantID, assistantID string) (*model.DataScopeAssistantRelation, error) {
	var row model.DataScopeAssistantRelation
	err := s.WithContext(ctx).Where("tenant_id = ? AND assistant_id = ?", tenantID, assistantID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListDataScopeAssistantRelations(ctx context.Context, tenantID string) ([]model.DataScopeAssistantRelation, error) {
	var rows []model.DataScopeAssistantRelation
	err := s.WithContext(ctx).Where("tenant_id = ?", tenantID).
		Order("assistant_id ASC").Find(&rows).Error
	return rows, err
}

func (s *store) UpsertDataScopeAssistantRelation(ctx context.Context, rel *model.DataScopeAssistantRelation) error {
	if rel.ID == "" {
		rel.ID = id.New()
	}
	return s.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "assistant_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"relation_hash", "source", "relation_valid_until", "relation_status",
			"relation_verified_at", "upstream_revision", "policy_version",
			"policy_schema_version", "updated_at",
		}),
	}).Create(rel).Error
}

func (s *store) GetLatestDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID string) (*model.DataScopeTurnEvidence, error) {
	var row model.DataScopeTurnEvidence
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND conversation_id = ?", tenantID, conversationID).
		Order("created_at DESC, id DESC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) ListDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID string) ([]model.DataScopeTurnEvidence, error) {
	var rows []model.DataScopeTurnEvidence
	err := s.WithContext(ctx).
		Where("tenant_id = ? AND conversation_id = ?", tenantID, conversationID).
		Order("created_at ASC, id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *store) GetDataScopeTurnEvidence(ctx context.Context, tenantID, conversationID, turnID string) (*model.DataScopeTurnEvidence, error) {
	var row model.DataScopeTurnEvidence
	err := s.WithContext(ctx).Where("tenant_id = ? AND conversation_id = ? AND turn_id = ?", tenantID, conversationID, turnID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *store) CreateDataScopeTurnEvidence(ctx context.Context, ev *model.DataScopeTurnEvidence) error {
	if ev.ID == "" {
		ev.ID = id.New()
	}
	return s.WithContext(ctx).Create(ev).Error
}

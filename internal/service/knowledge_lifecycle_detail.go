package service

import (
	"context"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// Expert-layer section states. The detail response never collapses "could not
// read" into "empty": an unavailable audit/control read is reported as such so
// the workbench cannot claim a clean history it did not observe.
const (
	LifecycleDetailSectionAvailable   = "available"
	LifecycleDetailSectionEmpty       = "empty"
	LifecycleDetailSectionUnavailable = "unavailable"
)

// lifecycleTimelineLimit caps one detail read; TimelineTotal still carries the
// full count so a truncated history is visible.
const lifecycleTimelineLimit = 50

// KnowledgeChangePublishDebt is the post-commit index debt of a published
// case (doc/develop/430 §7.1 fault 3). The publish attempt is committed, but
// the previous engine document may still be enabled: the case is `published`
// and this debt is shown until the existing publish reconciler clears
// `old_cleanup_pending`. It is never reported as full consistency.
type KnowledgeChangePublishDebt struct {
	AttemptID   string `json:"attempt_id"`
	State       string `json:"state"`
	EnginePhase string `json:"engine_phase"`
	DebtPending bool   `json:"debt_pending"`
	Summary     string `json:"summary"`
	LastError   string `json:"last_error,omitempty"`
}

// KnowledgeChangeCaseDetail is the expert-layer view of one change case.
type KnowledgeChangeCaseDetail struct {
	Case           *model.KnowledgeChangeCase  `json:"case"`
	ImpactItems    []model.ChangeImpactItem    `json:"impact_items"`
	PublishDebt    *KnowledgeChangePublishDebt `json:"publish_debt"`
	Controls       []model.RetrievalControl    `json:"controls"`
	ControlsStatus string                      `json:"controls_status"`
	Timeline       []model.AuditLog            `json:"timeline"`
	TimelineTotal  int64                       `json:"timeline_total"`
	TimelineStatus string                      `json:"timeline_status"`
}

// GetKnowledgeChangeCaseDetail returns the case with its current impact items,
// post-commit publish debt, retrieval controls for the asset and the audit
// timeline of the case itself.
func (s *Service) GetKnowledgeChangeCaseDetail(ctx context.Context, tenantID, caseID string) (*KnowledgeChangeCaseDetail, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	items, err := s.Store.ListImpactItems(ctx, tenantID, item.ID, item.AnalysisSeq)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.ChangeImpactItem{}
	}
	detail := &KnowledgeChangeCaseDetail{
		Case:           item,
		ImpactItems:    items,
		Controls:       []model.RetrievalControl{},
		ControlsStatus: LifecycleDetailSectionEmpty,
		Timeline:       []model.AuditLog{},
		TimelineStatus: LifecycleDetailSectionEmpty,
	}

	if debt, err := s.publishDebtForCase(ctx, tenantID, item); err == nil {
		detail.PublishDebt = debt
	}

	controls, err := s.Store.ListRetrievalControlsByAsset(ctx, tenantID, item.AssetType, item.AssetID)
	if err != nil {
		detail.ControlsStatus = LifecycleDetailSectionUnavailable
	} else if len(controls) > 0 {
		detail.Controls = controls
		detail.ControlsStatus = LifecycleDetailSectionAvailable
	}

	timeline, total, err := s.Store.ListAuditLogsForResource(ctx, tenantID, "knowledge-change-case", item.ID, lifecycleTimelineLimit)
	if err != nil {
		detail.TimelineStatus = LifecycleDetailSectionUnavailable
	} else {
		detail.TimelineTotal = total
		if len(timeline) > 0 {
			detail.Timeline = timeline
			detail.TimelineStatus = LifecycleDetailSectionAvailable
		} else {
			detail.TimelineStatus = LifecycleDetailSectionEmpty
		}
	}
	return detail, nil
}

// publishDebtForCase resolves the publish attempt attached to a case into the
// post-commit debt view. A legacy case without an attempt, or an attempt whose
// old engine document has been cleaned up, has no debt (nil / false).
func (s *Service) publishDebtForCase(ctx context.Context, tenantID string, item *model.KnowledgeChangeCase) (*KnowledgeChangePublishDebt, error) {
	if item == nil || item.PublishAttemptID == "" {
		return nil, nil
	}
	attempt, err := s.Store.GetVersionPublishAttempt(ctx, tenantID, item.PublishAttemptID)
	if err != nil {
		return nil, err
	}
	if attempt == nil {
		return &KnowledgeChangePublishDebt{
			AttemptID:   item.PublishAttemptID,
			DebtPending: true,
			Summary:     "publish attempt record is missing; index state is unverified",
		}, nil
	}
	debt := &KnowledgeChangePublishDebt{
		AttemptID:   attempt.ID,
		State:       attempt.State,
		EnginePhase: attempt.EnginePhase,
		LastError:   attempt.LastError,
	}
	switch attempt.EnginePhase {
	case model.VersionPublishStepOldCleanupPending:
		debt.DebtPending = true
		debt.Summary = "previous engine document cleanup pending; reconciler still owes disable"
	case model.VersionPublishStepCompensationRequired:
		debt.DebtPending = true
		debt.Summary = "engine state is uncertain; publish result unverified"
	case model.VersionPublishStepOldDisabled:
		debt.Summary = "previous engine document disabled"
	default:
		if attempt.State != model.VersionPublishCommitted {
			debt.Summary = "publish attempt is not committed; index state is unverified"
		}
	}
	return debt, nil
}

// recordRetrievalCleanupAudit writes one audit row per cleanup attempt so the
// expert timeline shows every failed and successful engine cleanup.
func (s *Service) recordRetrievalCleanupAudit(ctx context.Context, control model.RetrievalControl, actorID, trigger, result, cleanupErr string) {
	if control.CaseID == "" {
		return
	}
	fields := map[string]interface{}{
		"control_id":       control.ID,
		"cleanup_state":    control.CleanupState,
		"cleanup_attempts": control.CleanupAttempts,
		"trigger":          trigger,
	}
	if cleanupErr != "" {
		fields["error"] = truncateForAudit(cleanupErr, 300)
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: control.TenantID, UserID: actorID, Action: "knowledge_change_case.cleanup_attempt",
		Resource: "knowledge-change-case", ResourceID: control.CaseID, Result: result,
		DetailJSON: lifecycleAuditDetail(fields),
	})
}

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type knowledgeLifecycleCaseInput struct {
	AssetType          string `json:"asset_type"`
	AssetID            string `json:"asset_id"`
	ChangeType         string `json:"change_type"`
	TargetVersionID    string `json:"target_version_id"`
	TargetVersionLabel string `json:"target_version_label"`
	SourceRevisionID   string `json:"source_revision_id"`
	SourceEventID      string `json:"source_event_id"`
	IdempotencyKey     string `json:"idempotency_key"`
	ExpectedRowVersion int64  `json:"expected_row_version"`
	ValidationRunID    string `json:"validation_run_id"`
	ApprovalID         string `json:"approval_id"`
	PublishAttemptID   string `json:"publish_attempt_id"`
}

func (s *Service) checkLifecycleActorRole(ctx context.Context, userID string) error {
	roles, err := s.Store.ListRolesByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, role := range roles {
		if role.ID == model.RoleTenantAdmin {
			return nil
		}
	}
	return httperr.New(403, 40300, "tenant_admin role is required")
}

func (s *Service) getChangeCase(ctx context.Context, tenantID, caseID string) (*model.KnowledgeChangeCase, error) {
	item, err := s.Store.GetChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, httperr.NotFound("knowledge change case not found")
	}
	return item, nil
}

// OpenKnowledgeChangeCase creates a change case, enforcing one open case per
// (tenant, asset, change_type) and idempotent replay by key.
func (s *Service) OpenKnowledgeChangeCase(ctx context.Context, tenantID, actorID string, input knowledgeLifecycleCaseInput) (*model.KnowledgeChangeCase, error) {
	if !validLifecycleAssetType(input.AssetType) {
		return nil, httperr.BadRequest(40090, "asset_type is invalid")
	}
	if strings.TrimSpace(input.AssetID) == "" || strings.TrimSpace(input.ChangeType) == "" {
		return nil, httperr.BadRequest(40090, "asset_id and change_type are required")
	}
	if !validChangeType(input.ChangeType) {
		return nil, httperr.BadRequest(40090, "change_type is invalid")
	}
	if err := s.ensureAssetExists(ctx, tenantID, input.AssetType, input.AssetID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.IdempotencyKey) != "" {
		existing, err := s.Store.GetChangeCaseByIdempotency(ctx, tenantID, actorID, input.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return existing, nil
		}
	}
	open, err := s.Store.GetOpenChangeCase(ctx, tenantID, input.AssetType, input.AssetID, input.ChangeType)
	if err != nil {
		return nil, err
	}
	if open != nil {
		return nil, httperr.New(409, 41195, "an open change case already exists for this asset and change_type")
	}
	now := time.Now().UTC()
	item := &model.KnowledgeChangeCase{
		ID:                 id.New(),
		TenantID:           tenantID,
		AssetType:          input.AssetType,
		AssetID:            input.AssetID,
		ChangeType:         input.ChangeType,
		State:              model.CaseStateDetected,
		ImpactLevel:        model.ImpactLevelUnknown,
		ImpactIndexStatus:  model.ImpactIndexNotBuilt,
		ImpactIndexReasons: "[]",
		SourceEventID:      input.SourceEventID,
		SourceRevisionID:   input.SourceRevisionID,
		TargetVersionID:    input.TargetVersionID,
		TargetVersionLabel: input.TargetVersionLabel,
		ValidationRunID:    input.ValidationRunID,
		ApprovalID:         input.ApprovalID,
		PublishAttemptID:   input.PublishAttemptID,
		IdempotencyKey:     input.IdempotencyKey,
		CreatedBy:          actorID,
		CreatedAt:          now,
		UpdatedBy:          actorID,
		UpdatedAt:          now,
		RowVersion:         1,
	}
	if strings.TrimSpace(input.IdempotencyKey) != "" {
		marker := input.IdempotencyKey
		item.IdempotencyMarker = &marker
	}
	openMarker := "open"
	item.OpenMarker = &openMarker
	if err := s.Store.CreateChangeCase(ctx, item); err != nil {
		if isUniqueConstraintError(err) {
			return nil, httperr.New(409, 41195, "an open change case already exists for this asset and change_type")
		}
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "knowledge_change_case.create",
		Resource: "knowledge-change-case", ResourceID: item.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{"asset_type": item.AssetType, "asset_id": item.AssetID, "change_type": item.ChangeType, "state": item.State}),
	})
	return item, nil
}

// ListKnowledgeChangeCases lists cases with open/terminal grouping.
func (s *Service) ListKnowledgeChangeCases(ctx context.Context, tenantID string, filter repository.ChangeCaseFilter) ([]model.KnowledgeChangeCase, int64, error) {
	return s.Store.ListChangeCases(ctx, tenantID, filter)
}

// GetKnowledgeChangeCaseDetail returns the case with its current impact items.
func (s *Service) GetKnowledgeChangeCaseDetail(ctx context.Context, tenantID, caseID string) (*model.KnowledgeChangeCase, []model.ChangeImpactItem, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, nil, err
	}
	items, err := s.Store.ListImpactItems(ctx, tenantID, item.ID, item.AnalysisSeq)
	if err != nil {
		return nil, nil, err
	}
	return item, items, nil
}

func (s *Service) saveCaseCAS(ctx context.Context, item *model.KnowledgeChangeCase, expectedVersion int64, action string) error {
	if expectedVersion != item.RowVersion {
		return httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	item.RowVersion = expectedVersion + 1
	if isTerminalCaseState(item.State) {
		item.OpenMarker = nil
	}
	if item.OpenMarker == nil && !isTerminalCaseState(item.State) {
		marker := "open"
		item.OpenMarker = &marker
	}
	ok, err := s.Store.UpdateChangeCaseCAS(ctx, item, expectedVersion)
	if err != nil {
		return err
	}
	if !ok {
		return httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if action != "" {
		_ = s.RecordAudit(ctx, &model.AuditLog{
			TenantID: item.TenantID, UserID: item.UpdatedBy, Action: action,
			Resource: "knowledge-change-case", ResourceID: item.ID, Result: "SUCCESS",
			DetailJSON: lifecycleAuditDetail(map[string]interface{}{"state": item.State, "row_version": item.RowVersion}),
		})
	}
	return nil
}

// UpdateKnowledgeChangeCase updates the editable fields of an open case.
func (s *Service) UpdateKnowledgeChangeCase(ctx context.Context, tenantID, actorID, caseID string, input knowledgeLifecycleCaseInput) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if isTerminalCaseState(item.State) {
		return nil, httperr.New(409, 41195, "change case is closed")
	}
	if input.ExpectedRowVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if input.TargetVersionID != "" {
		item.TargetVersionID = input.TargetVersionID
	}
	if input.TargetVersionLabel != "" {
		item.TargetVersionLabel = input.TargetVersionLabel
	}
	if input.ValidationRunID != "" {
		item.ValidationRunID = input.ValidationRunID
	}
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	if err := s.saveCaseCAS(ctx, item, input.ExpectedRowVersion, "knowledge_change_case.update"); err != nil {
		return nil, err
	}
	return item, nil
}

// AnalyzeKnowledgeChangeCase runs dependency impact analysis for the case.
func (s *Service) AnalyzeKnowledgeChangeCase(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if item.State != model.CaseStateDetected && item.State != model.CaseStateImpactPending {
		return nil, httperr.New(409, 41195, "change case cannot be analyzed in this state")
	}
	if _, err := s.IndexAssetDependencies(ctx, tenantID); err != nil {
		return nil, err
	}
	deps, err := s.Store.ListAllAssetDependencies(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	count, err := s.Store.CountAssetDependencies(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	nextSeq := item.AnalysisSeq + 1
	items := buildImpactItems(tenantID, item, deps, nextSeq)
	if err := s.Store.CreateImpactItems(ctx, items); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	item.AnalysisSeq = nextSeq
	item.ImpactLevel = resolveImpactLevelForItems(items)
	item.ImpactIndexStatus = model.ImpactIndexComplete
	if count == 0 {
		item.ImpactIndexStatus = model.ImpactIndexNotBuilt
	}
	item.State = model.CaseStateImpactPending
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if item.State == model.CaseStateDetected {
		item.State = model.CaseStateImpactPending
	}
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.analyze"); err != nil {
		return nil, err
	}
	return item, nil
}

func buildImpactItems(tenantID string, item *model.KnowledgeChangeCase, deps []model.AssetDependency, analysisSeq int) []model.ChangeImpactItem {
	out := make([]model.ChangeImpactItem, 0)
	now := time.Now().UTC()
	for _, dep := range deps {
		if !dep.Active {
			continue
		}
		isTarget := dep.TargetType == item.AssetType && dep.TargetID == item.AssetID
		isSource := dep.SourceType == item.AssetType && dep.SourceID == item.AssetID
		if !isTarget && !isSource {
			continue
		}
		sourceType, sourceID, sourceVersion := dep.SourceType, dep.SourceID, dep.SourceVersion
		targetType, targetID, targetVersion := dep.TargetType, dep.TargetID, dep.TargetVersion
		if isSource && !isTarget {
			sourceType, sourceID, sourceVersion = dep.TargetType, dep.TargetID, dep.TargetVersion
			targetType, targetID, targetVersion = dep.SourceType, dep.SourceID, dep.SourceVersion
		}
		action := model.RequiredActionNotify
		if dep.DependencyType == model.AssetDependencyEvaluationReference || dep.DependencyType == model.AssetDependencyReleaseReference {
			action = model.RequiredActionRevalidate
		}
		if dep.DependencyType == model.AssetDependencyReportSnapshot {
			action = model.RequiredActionKeepSnapshot
		}
		out = append(out, model.ChangeImpactItem{
			ID: id.New(), TenantID: tenantID, CaseID: item.ID, AnalysisSeq: analysisSeq,
			DependencyID: dep.ID, DependencyType: dep.DependencyType,
			SourceType: sourceType, SourceID: sourceID, SourceVersion: sourceVersion,
			TargetType: targetType, TargetID: targetID, TargetVersion: targetVersion,
			ImpactStatus: model.ImpactStatusAffected, RequiredAction: action,
			Reason: dep.DependencyType, CreatedAt: now,
		})
	}
	return out
}

func resolveImpactLevelForItems(items []model.ChangeImpactItem) string {
	if len(items) >= 3 {
		return "high"
	}
	if len(items) > 0 {
		return "medium"
	}
	return "low"
}

// ResolveKnowledgeImpactItem marks an impact item acknowledged/resolved.
func (s *Service) ResolveKnowledgeImpactItem(ctx context.Context, tenantID, actorID, caseID, itemID string) error {
	ok, err := s.Store.ResolveImpactItem(ctx, tenantID, itemID, actorID)
	if err != nil {
		return err
	}
	if !ok {
		return httperr.NotFound("impact item not found or already resolved")
	}
	return nil
}

// RequestKnowledgeValidationGate evaluates the validation gate for a case.
func (s *Service) RequestKnowledgeValidationGate(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, decision, runID string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if item.State != model.CaseStateImpactPending && item.State != model.CaseStateDetected && item.State != model.CaseStateValidationFailed && item.State != model.CaseStateApprovalPending {
		return nil, httperr.New(409, 41195, "change case is not ready for validation")
	}
	if item.ImpactLevel == model.ImpactLevelUnknown {
		return nil, httperr.BadRequest(40090, "impact analysis is required before validation")
	}
	if runID != "" {
		item.ValidationRunID = runID
	}
	coverage := "no_eval_coverage"
	if item.ValidationRunID != "" {
		coverage = "evaluation_reference"
	}
	item.ValidationCoverage = coverage
	item.ValidationDecision = decision
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	switch decision {
	case "pass", "waived":
		item.State = model.CaseStateApprovalPending
	case "fail", "":
		item.State = model.CaseStateValidationPending
	default:
		return nil, httperr.BadRequest(40090, "validation decision is invalid")
	}
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.validation"); err != nil {
		return nil, err
	}
	return item, nil
}

// AcceptKnowledgeChangeRisk records an explicit risk acceptance reason.
func (s *Service) AcceptKnowledgeChangeRisk(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, reason string) (*model.KnowledgeChangeCase, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, httperr.BadRequest(40090, "risk acceptance reason is required")
	}
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	now := time.Now().UTC()
	actor := actorID
	item.RiskAcceptedBy = &actor
	item.RiskAcceptedAt = &now
	item.RiskAcceptanceReason = &reason
	item.State = model.CaseStateApprovalPending
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.risk_accept"); err != nil {
		return nil, err
	}
	return item, nil
}

// SubmitKnowledgeChangeApproval attaches approval context and marks pending.
func (s *Service) SubmitKnowledgeChangeApproval(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, approvalID string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if strings.TrimSpace(approvalID) != "" {
		item.ApprovalID = approvalID
	}
	if strings.TrimSpace(item.ApprovalID) != "" {
		if approval, err := s.Store.GetApproval(ctx, tenantID, item.ApprovalID); err != nil {
			return nil, err
		} else if approval == nil {
			return nil, httperr.NotFound("approval not found")
		}
	}
	item.State = model.CaseStateApprovalPending
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.submit_approval"); err != nil {
		return nil, err
	}
	return item, nil
}

// DecideKnowledgeChangeApproval advances a case after its approval decision.
func (s *Service) DecideKnowledgeChangeApproval(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, decision, note string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item.State != model.CaseStateApprovalPending {
		return nil, httperr.New(409, 41195, "change case is not pending approval")
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	switch decision {
	case model.CaseStatePublishPending:
		item.State = model.CaseStatePublishPending
	case model.CaseStateCancelled:
		item.State = model.CaseStateCancelled
		closeReason := model.CaseCloseReasonApprovalRejected
		if note == "withdrawn" {
			closeReason = model.CaseCloseReasonWithdrawn
		}
		item.CloseReason = &closeReason
	default:
		return nil, httperr.BadRequest(40090, "decision is invalid")
	}
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.approval_decision"); err != nil {
		return nil, err
	}
	return item, nil
}

// ExecuteKnowledgeChangePublish reuses the existing publication gate path.
func (s *Service) ExecuteKnowledgeChangePublish(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, reason string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item.State != model.CaseStatePublishPending {
		return nil, httperr.New(409, 41195, "change case is not ready to publish")
	}
	if item.ChangeType != model.ChangeTypeUpdate || item.AssetType != model.LifecycleAssetTypeLogicalDocument {
		return nil, httperr.New(409, 41195, "publish execution only applies to logical-document updates")
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if strings.TrimSpace(reason) == "" {
		reason = item.TargetVersionLabel
	}
	if strings.TrimSpace(reason) == "" {
		return nil, httperr.BadRequest(40090, "publish reason is required")
	}
	outcome, err := s.RequestDocumentVersionPublish(ctx, tenantID, actorID, item.AssetID, SupersedeDocumentVersionInput{Reason: reason})
	if err != nil {
		return nil, err
	}
	if outcome == nil || outcome.Published == nil {
		item.AttemptCount++
		item.UpdatedBy = actorID
		item.UpdatedAt = time.Now().UTC()
		if outcome != nil && outcome.Intent != nil {
			item.PublishAttemptID = outcome.Intent.ID
			item.LastError = outcome.Intent.BlockedReason
		} else {
			item.LastError = "publish intent is blocked"
		}
		_ = s.saveCaseCAS(ctx, item, expectedVersion, "")
		return nil, httperr.New(409, 41194, "publish intent is blocked")
	}
	item.PublishAttemptID = outcome.Published.PublishAttemptID
	item.State = model.CaseStatePublished
	closeReason := model.CaseCloseReasonCompleted
	item.CloseReason = &closeReason
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.publish"); err != nil {
		return nil, err
	}
	return item, nil
}

// CancelKnowledgeChangeCase cancels a non-terminal case, releasing its open slot.
func (s *Service) CancelKnowledgeChangeCase(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, reason string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if isTerminalCaseState(item.State) {
		return nil, httperr.New(409, 41195, "change case is closed")
	}
	if expectedVersion != item.RowVersion {
		return nil, httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	closeReason := model.CaseCloseReasonWithdrawn
	if item.State == model.CaseStateApprovalPending && strings.TrimSpace(reason) == "approval_rejected" {
		closeReason = model.CaseCloseReasonApprovalRejected
	}
	item.State = model.CaseStateCancelled
	item.CloseReason = &closeReason
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.cancel"); err != nil {
		return nil, err
	}
	return item, nil
}

// StartKnowledgeChangeRetirement atomically creates a retirement case and
// blocks retrieval for its target.
func (s *Service) StartKnowledgeChangeRetirement(ctx context.Context, tenantID, actorID string, input knowledgeLifecycleCaseInput) (*model.KnowledgeChangeCase, error) {
	input.ChangeType = model.ChangeTypeRetire
	item, err := s.OpenKnowledgeChangeCase(ctx, tenantID, actorID, input)
	if err != nil {
		return nil, err
	}
	datasetID := input.AssetID
	targetType := input.AssetType
	if targetType == model.LifecycleAssetTypeLogicalDocument {
		doc, err := s.Store.GetLogicalDocument(ctx, tenantID, input.AssetID)
		if err != nil {
			return nil, err
		}
		if doc == nil {
			return nil, httperr.NotFound("logical document not found")
		}
		datasetID = doc.DatasetID
	}
	now := time.Now().UTC()
	seq, err := s.Store.NextRetrievalControlSeq(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	scope := model.RetrievalScopeDatasetWide
	if targetType == model.LifecycleAssetTypeLogicalDocument {
		scope = model.RetrievalScopeDocumentLevel
	}
	control := &model.RetrievalControl{
		ID:                  id.New(),
		TenantID:            tenantID,
		TargetType:          targetType,
		TargetID:            input.AssetID,
		ContainingDatasetID: datasetID,
		CaseID:              item.ID,
		State:               model.RetrievalControlBlocked,
		Scope:               scope,
		CleanupState:        model.CleanupPending,
		Reason:              item.SourceEventID,
		EffectiveAt:         now,
		ControlSeq:          seq,
		CreatedBy:           actorID,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := s.Store.CreateRetrievalControl(ctx, control); err != nil {
		return nil, err
	}
	item.RetirementRequestID = control.ID
	item.State = model.CaseStateRetirementPending
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if err := s.saveCaseCAS(ctx, item, item.RowVersion, "knowledge_change_case.retirement_start"); err != nil {
		_ = s.releaseControlDirect(ctx, tenantID, control.ID, control.ControlSeq, actorID)
		return nil, err
	}
	return item, nil
}

func (s *Service) releaseControlDirect(ctx context.Context, tenantID, controlID string, expectedSeq int64, actorID string) error {
	control, err := s.Store.GetRetrievalControl(ctx, tenantID, controlID)
	if err != nil || control == nil {
		return err
	}
	now := time.Now().UTC()
	control.ControlSeq = expectedSeq + 1
	control.CleanupState = model.CleanupPending
	control.ReleasedBy = &actorID
	control.ReleasedAt = &now
	control.UpdatedAt = now
	_, err = s.Store.ReleaseRetrievalControl(ctx, control, expectedSeq)
	return err
}

// ReconcilePendingKnowledgeRetirements is the cleanup worker step.
func (s *Service) ReconcilePendingKnowledgeRetirements(ctx context.Context, tenantID string) (int, error) {
	controls, err := s.Store.ListBlockedRetrievalControls(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, control := range controls {
		if control.CleanupState == model.CleanupVerified {
			continue
		}
		processed++
		err := s.executeRetrievalCleanup(ctx, tenantID, control)
		attempts := control.CleanupAttempts + 1
		if err != nil {
			_ = s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupFailed, truncateForAudit(err.Error(), 500), attempts)
			continue
		}
		_ = s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupVerified, "", attempts)
	}
	return processed, nil
}

func (s *Service) executeRetrievalCleanup(ctx context.Context, tenantID string, control model.RetrievalControl) error {
	dataset, err := s.Store.GetDatasetLink(ctx, tenantID, control.ContainingDatasetID)
	if err != nil {
		return err
	}
	if dataset == nil {
		return fmt.Errorf("containing dataset not found")
	}
	documentIDs := []string{}
	if control.TargetType == model.LifecycleAssetTypeLogicalDocument {
		versions, err := s.Store.ListDocumentVersionsByTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, v := range versions {
			if v.LogicalDocumentID == control.TargetID && v.RAGFlowDocumentID != "" && !seen[v.RAGFlowDocumentID] {
				seen[v.RAGFlowDocumentID] = true
				documentIDs = append(documentIDs, v.RAGFlowDocumentID)
			}
		}
		if len(documentIDs) == 0 {
			return nil
		}
	} else {
		docs, err := s.RAGFlow.ListDocuments(ctx, dataset.RAGFlowDatasetID)
		if err != nil {
			return err
		}
		for _, doc := range docs {
			documentIDs = append(documentIDs, doc.ID)
		}
	}
	if err := s.SetDocumentsStatus(ctx, tenantID, dataset.ID, documentIDs, false); err != nil {
		return err
	}
	docs, err := s.RAGFlow.ListDocuments(ctx, dataset.RAGFlowDatasetID)
	if err != nil {
		return err
	}
	stillEnabled := map[string]bool{}
	for _, doc := range docs {
		status := strings.ToLower(strings.TrimSpace(doc.Status))
		enabled := status == "1" || status == "true"
		stillEnabled[doc.ID] = enabled
	}
	for _, docID := range documentIDs {
		if enabled, ok := stillEnabled[docID]; ok && enabled {
			return fmt.Errorf("engine verification failed: document %s is still enabled", docID)
		}
	}
	return nil
}

// ConfirmKnowledgeRetirement completes retirement after verified cleanup.
func (s *Service) ConfirmKnowledgeRetirement(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64) (*model.KnowledgeChangeCase, error) {
	if err := s.checkLifecycleActorRole(ctx, actorID); err != nil {
		return nil, err
	}
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item.State != model.CaseStateRetirementPending {
		return nil, httperr.New(409, 41195, "change case is not retirement pending")
	}
	control, err := s.Store.GetRetrievalControlByCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if control == nil || control.State != model.RetrievalControlBlocked || control.CleanupState != model.CleanupVerified {
		return nil, httperr.New(409, 41195, "retrieval cleanup is not verified")
	}
	item.State = model.CaseStateRetired
	closeReason := model.CaseCloseReasonCompleted
	item.CloseReason = &closeReason
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.retire"); err != nil {
		return nil, err
	}
	return item, nil
}

// ReleaseKnowledgeRetrievalControl releases a blocked control only after
// explicit operator action and verified cleanup.
func (s *Service) ReleaseKnowledgeRetrievalControl(ctx context.Context, tenantID, actorID, controlID string, expectedSeq int64) error {
	if err := s.checkLifecycleActorRole(ctx, actorID); err != nil {
		return err
	}
	control, err := s.Store.GetRetrievalControl(ctx, tenantID, controlID)
	if err != nil {
		return err
	}
	if control == nil {
		return httperr.NotFound("retrieval control not found")
	}
	if control.CleanupState != model.CleanupVerified {
		return httperr.New(409, 41195, "retrieval cleanup is not verified")
	}
	now := time.Now().UTC()
	control.ControlSeq = expectedSeq + 1
	control.ReleasedBy = &actorID
	control.ReleasedAt = &now
	control.UpdatedAt = now
	ok, err := s.Store.ReleaseRetrievalControl(ctx, control, expectedSeq)
	if err != nil {
		return err
	}
	if !ok {
		return httperr.New(409, 41180, "retrieval control version changed")
	}
	return nil
}

// RestoreKnowledgeChangeCase creates a restore case for a retired or pending asset.
func (s *Service) RestoreKnowledgeChangeCase(ctx context.Context, tenantID, actorID string, input knowledgeLifecycleCaseInput) (*model.KnowledgeChangeCase, error) {
	input.ChangeType = model.ChangeTypeRestore
	return s.OpenKnowledgeChangeCase(ctx, tenantID, actorID, input)
}

// FilterBlockedRetrievalDatasets drops datasets covered by a blocked control.
// A read failure is returned so every retrieval entry fails closed.
func (s *Service) FilterBlockedRetrievalDatasets(ctx context.Context, tenantID string, datasetIDs []string) ([]string, error) {
	if len(datasetIDs) == 0 {
		return datasetIDs, nil
	}
	controls, err := s.Store.ListBlockedRetrievalControls(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if len(controls) == 0 {
		return datasetIDs, nil
	}
	blocked := map[string]bool{}
	for _, control := range controls {
		if control.TargetType == model.LifecycleAssetTypeDataset || control.TargetType == model.RetrievalTargetDataset {
			blocked[control.TargetID] = true
			if link, err := s.Store.GetDatasetLink(ctx, tenantID, control.TargetID); err == nil && link != nil && link.RAGFlowDatasetID != "" {
				blocked[link.RAGFlowDatasetID] = true
			}
			continue
		}
		if control.CleanupState != model.CleanupVerified && control.ContainingDatasetID != "" {
			blocked[control.ContainingDatasetID] = true
			if link, err := s.Store.GetDatasetLink(ctx, tenantID, control.ContainingDatasetID); err == nil && link != nil && link.RAGFlowDatasetID != "" {
				blocked[link.RAGFlowDatasetID] = true
			}
		}
	}
	if len(blocked) == 0 {
		return datasetIDs, nil
	}
	allowed := make([]string, 0, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		if blocked[datasetID] {
			continue
		}
		allowed = append(allowed, datasetID)
	}
	return allowed, nil
}

// EnforceRetrievalControls rejects retrieval when every requested dataset is blocked.
func (s *Service) EnforceRetrievalControls(ctx context.Context, tenantID string, datasetIDs []string) error {
	allowed, err := s.FilterBlockedRetrievalDatasets(ctx, tenantID, datasetIDs)
	if err != nil {
		return httperr.New(503, 50300, "retrieval control state is unavailable")
	}
	if len(datasetIDs) > 0 && len(allowed) == 0 {
		return httperr.New(403, 42263, "referenced asset is blocked by a lifecycle control")
	}
	return nil
}

func (s *Service) ensureAssetExists(ctx context.Context, tenantID, assetType, assetID string) error {
	switch assetType {
	case model.LifecycleAssetTypeLogicalDocument:
		item, err := s.Store.GetLogicalDocument(ctx, tenantID, assetID)
		if err != nil {
			return err
		}
		if item == nil {
			return httperr.NotFound("logical document not found")
		}
	case model.LifecycleAssetTypeDataset:
		item, err := s.Store.GetDatasetLink(ctx, tenantID, assetID)
		if err != nil {
			return err
		}
		if item == nil {
			return httperr.NotFound("dataset not found")
		}
	case model.LifecycleAssetTypeDocumentVersion:
		item, err := s.Store.GetDocumentVersion(ctx, tenantID, assetID)
		if err != nil {
			return err
		}
		if item == nil {
			return httperr.NotFound("document version not found")
		}
	}
	return nil
}

func lifecycleAuditDetail(fields map[string]interface{}) string {
	raw, err := json.Marshal(fields)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func truncateForAudit(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}

func validLifecycleAssetType(value string) bool {
	return value == model.LifecycleAssetTypeDataset ||
		value == model.LifecycleAssetTypeLogicalDocument ||
		value == model.LifecycleAssetTypeDocumentVersion
}

func validChangeType(value string) bool {
	return value == model.ChangeTypeUpdate || value == model.ChangeTypeRetire ||
		value == model.ChangeTypeRestore || value == model.ChangeTypeRevalidate
}

func isTerminalCaseState(state string) bool {
	for _, candidate := range model.CaseTerminalStates() {
		if candidate == state {
			return true
		}
	}
	return false
}

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "unique") || strings.Contains(text, "duplicate")
}

// ListLifecycleDependencies returns active inbound edges for one target.
func (s *Service) ListLifecycleDependencies(ctx context.Context, tenantID, targetType, targetID string) ([]model.AssetDependency, string, error) {
	count, err := s.Store.CountAssetDependencies(ctx, tenantID)
	if err != nil {
		return nil, model.ImpactIndexFailed, err
	}
	rows, err := s.Store.ListAssetDependenciesByTarget(ctx, tenantID, targetType, targetID)
	if err != nil {
		return nil, model.ImpactIndexFailed, err
	}
	status := model.ImpactIndexComplete
	if count == 0 {
		status = model.ImpactIndexNotBuilt
	}
	return rows, status, nil
}

// RetryKnowledgeRetirementCleanup runs cleanup again for the case's control.
func (s *Service) RetryKnowledgeRetirementCleanup(ctx context.Context, tenantID, caseID string) (*model.RetrievalControl, error) {
	control, err := s.Store.GetRetrievalControlByCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if control == nil {
		return nil, httperr.NotFound("retrieval control not found")
	}
	err = s.executeRetrievalCleanup(ctx, tenantID, *control)
	attempts := control.CleanupAttempts + 1
	if err != nil {
		_ = s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupFailed, truncateForAudit(err.Error(), 500), attempts)
		return nil, err
	}
	if err := s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupVerified, "", attempts); err != nil {
		return nil, err
	}
	control.CleanupState = model.CleanupVerified
	control.CleanupAttempts = attempts
	return control, nil
}

// Aliases for the HTTP layer.
type KnowledgeLifecycleCaseInput = knowledgeLifecycleCaseInput
type ChangeCaseFilter = repository.ChangeCaseFilter

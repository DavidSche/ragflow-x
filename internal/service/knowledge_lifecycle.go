package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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
	s.emitKnowledgeLifecycleNotification(ctx, item, "knowledge_change_case.create")
	return item, nil
}

// ListKnowledgeChangeCases lists cases with open/terminal grouping.
func (s *Service) ListKnowledgeChangeCases(ctx context.Context, tenantID string, filter repository.ChangeCaseFilter) ([]model.KnowledgeChangeCase, int64, error) {
	return s.Store.ListChangeCases(ctx, tenantID, filter)
}

// rejectStaleCaseVersion returns the standard 41180 conflict after auditing the
// rejected concurrent attempt; the case row is left untouched.
func (s *Service) rejectStaleCaseVersion(ctx context.Context, item *model.KnowledgeChangeCase, expectedVersion int64, action string) error {
	s.recordCaseCASConflict(ctx, item, expectedVersion, action)
	return httperr.New(409, 41180, "governance version changed; refresh and retry")
}

func (s *Service) saveCaseCAS(ctx context.Context, item *model.KnowledgeChangeCase, expectedVersion int64, action string) error {
	if expectedVersion != item.RowVersion {
		return s.rejectStaleCaseVersion(ctx, item, expectedVersion, action)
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
		s.recordCaseCASConflict(ctx, item, expectedVersion, action)
		return httperr.New(409, 41180, "governance version changed; refresh and retry")
	}
	if action != "" {
		detail := map[string]interface{}{"state": item.State, "row_version": item.RowVersion}
		if action == "knowledge_change_case.risk_accept" {
			if item.RiskAcceptedBy != nil {
				detail["risk_accepted_by"] = *item.RiskAcceptedBy
			}
			if item.RiskAcceptedAt != nil {
				detail["risk_accepted_at"] = item.RiskAcceptedAt.UTC().Format(time.RFC3339)
			}
			if item.RiskAcceptanceReason != nil {
				detail["risk_acceptance_reason"] = *item.RiskAcceptanceReason
			}
		}
		_ = s.RecordAudit(ctx, &model.AuditLog{
			TenantID: item.TenantID, UserID: item.UpdatedBy, Action: action,
			Resource: "knowledge-change-case", ResourceID: item.ID, Result: "SUCCESS",
			DetailJSON: lifecycleAuditDetail(detail),
		})
		s.emitKnowledgeLifecycleNotification(ctx, item, action)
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
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.analyze")
	}
	if item.State != model.CaseStateDetected && item.State != model.CaseStateImpactPending {
		return nil, httperr.New(409, 41195, "change case cannot be analyzed in this state")
	}
	item.State = model.CaseStateImpactPending
	return s.attachKnowledgeCaseImpactAnalysis(ctx, tenantID, actorID, item)
}

// attachKnowledgeCaseImpactAnalysis snapshots the dependency graph into a new
// impact batch and records its level on the case. It is used by the manual
// analyze transition and by retirement creation, which must analyze after the
// blocked control is persisted so a failure cannot leave an unblocked asset.
func (s *Service) attachKnowledgeCaseImpactAnalysis(ctx context.Context, tenantID, actorID string, item *model.KnowledgeChangeCase) (*model.KnowledgeChangeCase, error) {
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
	expectedVersion := item.RowVersion
	item.AnalysisSeq = nextSeq
	item.ImpactLevel = resolveImpactLevelForItems(items)
	item.ImpactIndexStatus = model.ImpactIndexComplete
	if count == 0 {
		item.ImpactIndexStatus = model.ImpactIndexNotBuilt
	}
	item.UpdatedBy = actorID
	item.UpdatedAt = time.Now().UTC()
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
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.validate")
	}
	if item.State != model.CaseStateImpactPending && item.State != model.CaseStateDetected && item.State != model.CaseStateValidationFailed && item.State != model.CaseStateApprovalPending {
		return nil, httperr.New(409, 41195, "change case is not ready for validation")
	}
	if item.ImpactLevel == model.ImpactLevelUnknown {
		return nil, httperr.BadRequest(40090, "impact analysis is required before validation")
	}
	if err := s.enforceImpactRetrievalPrecheck(ctx, tenantID, actorID, item); err != nil {
		return nil, err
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
	if err := s.checkLifecycleActorRole(ctx, actorID); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, httperr.BadRequest(40090, "risk acceptance reason is required")
	}
	if utf8.RuneCountInString(reason) > 512 {
		return nil, httperr.BadRequest(40090, "risk acceptance reason is too long")
	}
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item.State != model.CaseStateValidationPending && item.State != model.CaseStateApprovalPending {
		return nil, httperr.New(409, 41195, "risk acceptance is only allowed while validation or approval is pending")
	}
	if expectedVersion != item.RowVersion {
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.risk_accept")
	}
	now := time.Now().UTC()
	actor := actorID
	item.RiskAcceptedBy = &actor
	item.RiskAcceptedAt = &now
	item.RiskAcceptanceReason = &reason
	if item.State == model.CaseStateValidationPending && riskAcceptanceAdvancesValidation(item.ValidationCoverage) {
		item.State = model.CaseStateApprovalPending
	}
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.risk_accept"); err != nil {
		return nil, err
	}
	return item, nil
}

// riskAcceptanceAdvancesValidation reports whether a validation_pending case
// is waiting only on missing or insufficient coverage. In-flight or
// infrastructure-failed evaluation runs still need their own result.
func riskAcceptanceAdvancesValidation(coverage string) bool {
	switch coverage {
	case "no_eval_coverage", "insufficient_sample", "insufficient_evidence", "advisory_acceptance_required":
		return true
	default:
		return false
	}
}

// SubmitKnowledgeChangeApproval attaches approval context and marks pending.
func (s *Service) SubmitKnowledgeChangeApproval(ctx context.Context, tenantID, actorID, caseID string, expectedVersion int64, approvalID string) (*model.KnowledgeChangeCase, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if expectedVersion != item.RowVersion {
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.submit_approval")
	}
	if err := s.enforceImpactRetrievalPrecheck(ctx, tenantID, actorID, item); err != nil {
		return nil, err
	}
	if strings.TrimSpace(approvalID) != "" {
		item.ApprovalID = approvalID
	} else if strings.TrimSpace(item.ApprovalID) == "" {
		action := model.ApprovalActionUpdate
		if item.ChangeType == model.ChangeTypeRetire {
			action = model.ApprovalActionRetire
		}
		approval, _, err := s.ApprovalGateForTenant(ctx, actorID, tenantID,
			model.ApprovalObjectKnowledgeChangeCase, action, item.ID,
			map[string]any{"case_id": item.ID, "asset_type": item.AssetType, "asset_id": item.AssetID,
				"target_version_label": item.TargetVersionLabel}, item.ID+":submit")
		if err != nil {
			return nil, err
		}
		if approval != nil {
			item.ApprovalID = approval.ID
		}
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
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.approval_decision")
	}
	if strings.TrimSpace(item.ApprovalID) != "" {
		approval, err := s.Store.GetApproval(ctx, tenantID, item.ApprovalID)
		if err != nil {
			return nil, err
		}
		if approval == nil {
			return nil, httperr.NotFound("approval not found")
		}
		if decision == model.CaseStatePublishPending && approval.Status != model.ApprovalStatusApproved &&
			approval.Status != model.ApprovalStatusCompleted && approval.Status != model.ApprovalStatusExecuting {
			return nil, httperr.New(409, 40909, "approval is not approved")
		}
		if decision == model.CaseStateCancelled && approval.Status == model.ApprovalStatusPendingApproval {
			return nil, httperr.New(409, 40905, "approval is still pending")
		}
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
	if expectedVersion != item.RowVersion {
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.publish")
	}
	if strings.TrimSpace(reason) == "" {
		reason = item.TargetVersionLabel
	}
	if strings.TrimSpace(reason) == "" {
		return nil, httperr.BadRequest(40090, "publish reason is required")
	}
	if item.ChangeType == model.ChangeTypeRestore {
		return s.executeKnowledgeRestorePublish(ctx, tenantID, actorID, item, expectedVersion, reason)
	}
	if item.ChangeType != model.ChangeTypeUpdate || item.AssetType != model.LifecycleAssetTypeLogicalDocument {
		return nil, httperr.New(409, 41195, "publish execution only applies to logical-document updates or restores")
	}
	if strings.TrimSpace(item.TargetVersionID) == "" {
		return nil, httperr.New(409, 41195, "publish target version is required")
	}
	outcome, err := s.RequestDocumentVersionPublish(ctx, tenantID, actorID, item.AssetID, SupersedeDocumentVersionInput{VersionID: item.TargetVersionID, Reason: reason})
	if err != nil {
		// Fault class 2 (doc/develop/430 §7.1): eval passed but the publish
		// failed. The case stays publish_pending with a bumped attempt, the
		// error and the publish attempt id (when the gate created one), and a
		// revision conflict does not silently drop the failure evidence.
		item.AttemptCount++
		item.LastError = truncateForAudit(err.Error(), 500)
		if open, openErr := s.Store.GetOpenVersionPublishAttempt(ctx, tenantID, item.AssetID); openErr == nil && open != nil {
			item.PublishAttemptID = open.ID
		}
		item.UpdatedBy = actorID
		item.UpdatedAt = time.Now().UTC()
		if saveErr := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.publish_failed"); saveErr != nil {
			return nil, err
		}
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
		_ = s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.publish_blocked")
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

// executeKnowledgeRestorePublish applies the restore sequence from doc/develop/430
// §6.4: activate the target revision, release the blocked control, run an
// availability probe, then close the case. A failed probe re-establishes a
// blocked control and moves the case to validation_failed so retrieval can
// never stay open on an unavailable asset.
func (s *Service) executeKnowledgeRestorePublish(ctx context.Context, tenantID, actorID string, item *model.KnowledgeChangeCase, expectedVersion int64, reason string) (*model.KnowledgeChangeCase, error) {
	if item.AssetType != model.LifecycleAssetTypeLogicalDocument && item.AssetType != model.LifecycleAssetTypeDataset {
		return nil, httperr.New(409, 41195, "restore publish only applies to datasets or logical documents")
	}
	controls, err := s.blockedControlsForAsset(ctx, tenantID, item.AssetType, item.AssetID)
	if err != nil {
		return nil, err
	}
	if len(controls) == 0 {
		return nil, httperr.New(409, 41195, "retrieval control is not blocked")
	}
	var targetVersion *model.DocumentVersion
	if item.AssetType == model.LifecycleAssetTypeLogicalDocument {
		targetVersion, err = s.resolveRestoreTargetVersion(ctx, tenantID, item)
		if err != nil {
			return nil, err
		}
		if targetVersion.Status == model.DocumentVersionActive {
			if err := s.reEnableEngineDocument(ctx, tenantID, s.mustLogicalDatasetID(ctx, tenantID, item.AssetID), targetVersion.RAGFlowDocumentID); err != nil {
				return nil, err
			}
		} else {
			if _, err := s.RestoreDocumentVersion(ctx, tenantID, actorID, item.AssetID, SupersedeDocumentVersionInput{
				VersionID: targetVersion.ID, Reason: reason,
			}); err != nil {
				return nil, err
			}
		}
	}
	now := time.Now().UTC()
	for _, control := range controls {
		if err := s.releaseControlDirect(ctx, tenantID, control.ID, control.ControlSeq, actorID); err != nil {
			return nil, err
		}
	}
	probeErr := s.probeRestoredAsset(ctx, tenantID, item.AssetType, item.AssetID, targetVersion)
	if probeErr != nil {
		blockErr := s.reblockRestoredAsset(ctx, tenantID, actorID, item, probeErr)
		item.State = model.CaseStateValidationFailed
		item.LastError = truncateForAudit(probeErr.Error(), 500)
		item.UpdatedBy = actorID
		item.UpdatedAt = now
		_ = s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.restore_probe_failed")
		if blockErr != nil {
			return nil, blockErr
		}
		return nil, httperr.New(403, 42263, "restored asset availability probe failed")
	}
	if targetVersion != nil {
		item.TargetVersionID = targetVersion.ID
		item.TargetVersionLabel = fmt.Sprintf("v%d", targetVersion.Version)
		item.PublishAttemptID = targetVersion.ID
	}
	item.State = model.CaseStatePublished
	closeReason := model.CaseCloseReasonCompleted
	item.CloseReason = &closeReason
	item.LastError = ""
	item.UpdatedBy = actorID
	item.UpdatedAt = now
	if err := s.saveCaseCAS(ctx, item, expectedVersion, "knowledge_change_case.restore_publish"); err != nil {
		return nil, err
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: actorID, Action: "knowledge_change_case.restore_publish",
		Resource: "knowledge-change-case", ResourceID: item.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"asset_type": item.AssetType, "asset_id": item.AssetID,
			"target_version_id": item.TargetVersionID, "released_controls": len(controls),
		}),
	})
	return item, nil
}

func (s *Service) blockedControlsForAsset(ctx context.Context, tenantID, assetType, assetID string) ([]model.RetrievalControl, error) {
	controls, err := s.Store.ListBlockedRetrievalControls(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]model.RetrievalControl, 0, len(controls))
	for _, control := range controls {
		if control.TargetType != assetType || control.TargetID != assetID {
			continue
		}
		out = append(out, control)
	}
	return out, nil
}

func (s *Service) resolveRestoreTargetVersion(ctx context.Context, tenantID string, item *model.KnowledgeChangeCase) (*model.DocumentVersion, error) {
	if strings.TrimSpace(item.TargetVersionID) != "" {
		version, err := s.Store.GetDocumentVersion(ctx, tenantID, item.TargetVersionID)
		if err != nil {
			return nil, err
		}
		if version == nil || version.LogicalDocumentID != item.AssetID {
			return nil, httperr.NotFound("restore target version not found")
		}
		return version, nil
	}
	versions, err := s.Store.ListDocumentVersionsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var selected *model.DocumentVersion
	for index := range versions {
		version := versions[index]
		if version.LogicalDocumentID != item.AssetID {
			continue
		}
		if selected == nil || version.Version > selected.Version {
			selected = &version
		}
	}
	if selected == nil {
		return nil, httperr.NotFound("restore target version not found")
	}
	return selected, nil
}

func (s *Service) mustLogicalDatasetID(ctx context.Context, tenantID, logicalID string) string {
	if doc, err := s.Store.GetLogicalDocument(ctx, tenantID, logicalID); err == nil && doc != nil {
		return doc.DatasetID
	}
	return ""
}

func (s *Service) probeRestoredAsset(ctx context.Context, tenantID, assetType, assetID string, targetVersion *model.DocumentVersion) error {
	switch assetType {
	case model.LifecycleAssetTypeLogicalDocument:
		if targetVersion == nil {
			return httperr.New(409, 41195, "restore target version is unavailable")
		}
		doc, err := s.Store.GetLogicalDocument(ctx, tenantID, assetID)
		if err != nil {
			return err
		}
		if doc == nil {
			return httperr.NotFound("logical document not found")
		}
		link, err := s.Store.GetDatasetLink(ctx, tenantID, doc.DatasetID)
		if err != nil {
			return err
		}
		if link == nil || link.RAGFlowDatasetID == "" {
			return httperr.NotFound("dataset not found")
		}
		documents, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID)
		if err != nil {
			return err
		}
		for _, document := range documents {
			if document.ID == targetVersion.RAGFlowDocumentID && document.Enabled == "1" {
				return nil
			}
		}
		return fmt.Errorf("restored document version is not available in the engine")
	case model.LifecycleAssetTypeDataset:
		link, err := s.Store.GetDatasetLink(ctx, tenantID, assetID)
		if err != nil {
			return err
		}
		if link == nil || link.RAGFlowDatasetID == "" {
			return httperr.NotFound("dataset not found")
		}
		if _, err := s.RAGFlow.ListDocuments(ctx, link.RAGFlowDatasetID); err != nil {
			return err
		}
		return nil
	default:
		return httperr.New(409, 41195, "restore asset type is unsupported")
	}
}

func (s *Service) reblockRestoredAsset(ctx context.Context, tenantID, actorID string, item *model.KnowledgeChangeCase, probeErr error) error {
	now := time.Now().UTC()
	seq, err := s.Store.NextRetrievalControlSeq(ctx, tenantID)
	if err != nil {
		return err
	}
	datasetID := item.AssetID
	scope := model.RetrievalScopeDatasetWide
	if item.AssetType == model.LifecycleAssetTypeLogicalDocument {
		scope = model.RetrievalScopeDocumentLevel
		if doc, docErr := s.Store.GetLogicalDocument(ctx, tenantID, item.AssetID); docErr == nil && doc != nil {
			datasetID = doc.DatasetID
		}
	}
	control := &model.RetrievalControl{
		ID: id.New(), TenantID: tenantID, TargetType: item.AssetType, TargetID: item.AssetID,
		Scope: scope, ContainingDatasetID: datasetID, CaseID: item.ID,
		State: model.RetrievalControlBlocked, CleanupState: model.CleanupPending,
		Reason: "restore_probe_failed", EffectiveAt: now, ControlSeq: seq,
		CreatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}
	_ = probeErr
	return s.Store.CreateRetrievalControl(ctx, control)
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
		return nil, s.rejectStaleCaseVersion(ctx, item, expectedVersion, "knowledge_change_case.cancel")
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
	// Idempotent replay (doc/develop/430 §7.1 fault 5): a repeated retirement
	// click with the same idempotency key returns the case already blocked; it
	// must not create a second retrieval control or re-run the block.
	if item.RetirementRequestID != "" || item.State != model.CaseStateDetected {
		return item, nil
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
	analyzed, analyzeErr := s.attachKnowledgeCaseImpactAnalysis(ctx, tenantID, actorID, item)
	if analyzeErr != nil {
		item.LastError = truncateForAudit(analyzeErr.Error(), 500)
		item.AttemptCount++
		item.UpdatedBy = actorID
		item.UpdatedAt = time.Now().UTC()
		if saveErr := s.saveCaseCAS(ctx, item, item.RowVersion, "knowledge_change_case.impact_failed"); saveErr != nil {
			return item, nil
		}
		return item, nil
	}
	return analyzed, nil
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

// ReconcileAllPendingKnowledgeRetirements sweeps every tenant so a process
// restart reclaims retirement cleanup tasks left blocked by the previous run.
func (s *Service) ReconcileAllPendingKnowledgeRetirements(ctx context.Context) (int, error) {
	total := 0
	for page := 1; ; page++ {
		tenants, _, err := s.Store.ListTenants(ctx, page, 100, repository.TenantFilter{})
		if err != nil {
			return total, err
		}
		for _, tenant := range tenants {
			count, err := s.ReconcilePendingKnowledgeRetirements(ctx, tenant.ID)
			total += count
			if err != nil {
				return total, err
			}
		}
		if len(tenants) < 100 {
			return total, nil
		}
	}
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
		_, _ = s.attemptRetrievalCleanup(ctx, tenantID, control, "system", "reconcile")
	}
	return processed, nil
}

// ReverifyBlockedKnowledgeRetirements is the startup/restore reconciliation
// entry (doc/develop/430 §7.2 backup/restore cross-check). It does not trust a
// persisted `cleanup_verified` mark: a restored database snapshot can carry a
// verified control whose engine documents were re-enabled (the engine metadata
// is restored independently of the database). Every blocked control that claims
// verified cleanup is downgraded and re-verified against the engine before
// ConfirmKnowledgeRetirement may rely on it again. Pending/failed controls are
// then processed by the ordinary reconcile pass.
func (s *Service) ReverifyBlockedKnowledgeRetirements(ctx context.Context) (int, error) {
	total := 0
	for page := 1; ; page++ {
		tenants, _, err := s.Store.ListTenants(ctx, page, 100, repository.TenantFilter{})
		if err != nil {
			return total, err
		}
		for _, tenant := range tenants {
			count, err := s.ReverifyBlockedKnowledgeRetirementsForTenant(ctx, tenant.ID)
			total += count
			if err != nil {
				return total, err
			}
		}
		if len(tenants) < 100 {
			return total, nil
		}
	}
}

// ReverifyBlockedKnowledgeRetirementsForTenant is the per-tenant step behind
// ReverifyBlockedKnowledgeRetirements.
func (s *Service) ReverifyBlockedKnowledgeRetirementsForTenant(ctx context.Context, tenantID string) (int, error) {
	controls, err := s.Store.ListBlockedRetrievalControls(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, control := range controls {
		processed++
		if control.CleanupState == model.CleanupVerified {
			// Downgrade the stale mark first so a crash mid-reverify leaves
			// the control pending rather than falsely verified.
			control.CleanupState = model.CleanupPending
			control.CleanupError = ""
			if err := s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupPending, "", control.CleanupAttempts); err != nil {
				return processed, err
			}
			_, _ = s.attemptRetrievalCleanup(ctx, tenantID, control, "system", "restore_reverify")
			continue
		}
		_, _ = s.attemptRetrievalCleanup(ctx, tenantID, control, "system", "restore_reverify")
	}
	return processed, nil
}

// attemptRetrievalCleanup runs one engine cleanup attempt for a blocked
// control, persists the resulting cleanup state and audits the attempt. It
// returns the engine/cleanup error; the persisted cleanup state is the source
// of truth and never regresses to verified on failure.
func (s *Service) attemptRetrievalCleanup(ctx context.Context, tenantID string, control model.RetrievalControl, actorID, trigger string) (*model.RetrievalControl, error) {
	attempts := control.CleanupAttempts + 1
	err := s.executeRetrievalCleanup(ctx, tenantID, control)
	if err != nil {
		truncated := truncateForAudit(err.Error(), 500)
		if updateErr := s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupFailed, truncated, attempts); updateErr != nil {
			return nil, updateErr
		}
		control.CleanupState = model.CleanupFailed
		control.CleanupError = truncated
		control.CleanupAttempts = attempts
		s.recordRetrievalCleanupAudit(ctx, control, actorID, trigger, "FAILED", truncated)
		return &control, err
	}
	if updateErr := s.Store.UpdateRetrievalControlCleanup(ctx, tenantID, control.ID, model.CleanupVerified, "", attempts); updateErr != nil {
		return nil, updateErr
	}
	control.CleanupState = model.CleanupVerified
	control.CleanupError = ""
	control.CleanupAttempts = attempts
	s.recordRetrievalCleanupAudit(ctx, control, actorID, trigger, "SUCCESS", "")
	return &control, nil
}

// recordCaseCASConflict audits a rejected concurrent write without changing
// the case state (doc/develop/430 §7.1 fault 6).
func (s *Service) recordCaseCASConflict(ctx context.Context, item *model.KnowledgeChangeCase, expectedVersion int64, action string) {
	if item == nil {
		return
	}
	if action == "" {
		action = "knowledge_change_case.update"
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: item.TenantID, UserID: item.UpdatedBy, Action: action,
		Resource: "knowledge-change-case", ResourceID: item.ID, Result: "CONFLICT",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"expected_row_version": expectedVersion,
			"current_row_version":  item.RowVersion,
			"attempted_state":      item.State,
		}),
	})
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

// parseRestoreVerificationCaseID extracts the server-side restore
// verification marker from an evaluation run's execution config. Only this
// marker lets the evaluation executor read an otherwise blocked asset, and
// only for the target version named by the restore case.
func parseRestoreVerificationCaseID(executionConfig string) string {
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(executionConfig), &values); err != nil {
		return ""
	}
	raw, ok := values["restore_verification_case_id"]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// AuthorizeRestoreVerificationRead scopes a controlled verification read to
// the restore case's target version. Every call is audited and the caller must
// still restrict retrieval to the returned document IDs.
func (s *Service) AuthorizeRestoreVerificationRead(ctx context.Context, tenantID, caseID, datasetID string, requestedDocumentIDs []string) ([]string, error) {
	item, err := s.getChangeCase(ctx, tenantID, caseID)
	if err != nil {
		return nil, err
	}
	if item.ChangeType != model.ChangeTypeRestore {
		return nil, httperr.New(403, 42263, "restore verification marker does not match a restore case")
	}
	if isTerminalCaseState(item.State) || (item.State == model.CaseStateValidationFailed && item.ValidationDecision == "fail") {
		return nil, httperr.New(409, 41195, "restore case is not open for verification")
	}
	var allowed []string
	switch item.AssetType {
	case model.LifecycleAssetTypeLogicalDocument:
		version, err := s.resolveRestoreTargetVersion(ctx, tenantID, item)
		if err != nil {
			return nil, err
		}
		doc, err := s.Store.GetLogicalDocument(ctx, tenantID, item.AssetID)
		if err != nil {
			return nil, err
		}
		if doc == nil {
			return nil, httperr.NotFound("logical document not found")
		}
		link, err := s.Store.GetDatasetLink(ctx, tenantID, doc.DatasetID)
		if err != nil {
			return nil, err
		}
		if link == nil || (datasetID != link.ID && datasetID != link.RAGFlowDatasetID) {
			return nil, httperr.New(403, 42263, "restore verification dataset is out of scope")
		}
		for _, requested := range requestedDocumentIDs {
			if requested != version.RAGFlowDocumentID {
				return nil, httperr.New(403, 42263, "restore verification is scoped to the target version")
			}
		}
		allowed = []string{version.RAGFlowDocumentID}
	case model.LifecycleAssetTypeDataset:
		link, err := s.Store.GetDatasetLink(ctx, tenantID, item.AssetID)
		if err != nil {
			return nil, err
		}
		if link == nil || (datasetID != link.ID && datasetID != link.RAGFlowDatasetID) {
			return nil, httperr.New(403, 42263, "restore verification dataset is out of scope")
		}
		allowed = append([]string{}, requestedDocumentIDs...)
	default:
		return nil, httperr.New(403, 42263, "restore verification asset type is unsupported")
	}
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: "system", Action: "knowledge_change_case.restore_verification_read",
		Resource: "knowledge-change-case", ResourceID: item.ID, Result: "SUCCESS",
		DetailJSON: lifecycleAuditDetail(map[string]interface{}{
			"case_id": item.ID, "asset_type": item.AssetType, "asset_id": item.AssetID,
			"dataset_id": datasetID, "document_ids": allowed,
		}),
	})
	return allowed, nil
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
// The case must still be retirement_pending: a retry can never revive or
// re-open a retired/restored asset (the control state is re-read first).
func (s *Service) RetryKnowledgeRetirementCleanup(ctx context.Context, tenantID, actorID, caseID string) (*model.RetrievalControl, error) {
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
	if control == nil {
		return nil, httperr.NotFound("retrieval control not found")
	}
	if control.State != model.RetrievalControlBlocked {
		return nil, httperr.New(409, 41195, "retrieval control is not blocked")
	}
	return s.attemptRetrievalCleanup(ctx, tenantID, *control, actorID, "retry")
}

// Aliases for the HTTP layer.
type KnowledgeLifecycleCaseInput = knowledgeLifecycleCaseInput
type ChangeCaseFilter = repository.ChangeCaseFilter

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// SweepAttachmentCleanup attempts cleanup for consumed/expired tickets and
// tickets whose result could not be persisted. A ticket is never deleted while
// a request that uses it still holds an active lease or while an Agent ticket
// remains reusable inside its TTL. Failures are persisted with their reason and
// audited; when the provider has no verified cleanup capability the sweep
// records temporary_attachment_cleanup_unavailable and never claims completion.
func (s *Service) SweepAttachmentCleanup(ctx context.Context, limit int) error {
	if limit <= 0 {
		limit = 100
	}
	cleaner, ok := s.RAGFlow.(ragflow.TemporaryAttachmentCleaner)
	var firstErr error
	now := time.Now().UTC()
	if _, err := s.Store.FailExpiredAttachmentConsumeLeases(ctx, now); err != nil {
		return err
	}
	tickets, err := s.Store.ListAttachmentTicketCleanupPending(ctx, now, limit)
	if err != nil {
		return err
	}
	for i := range tickets {
		row := &tickets[i]
		eligible, err := s.attachmentTicketCleanupEligible(ctx, row, now)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !eligible {
			continue
		}
		attempts := row.CleanupAttempts + 1
		if !ok {
			_ = s.Store.SetAttachmentTicketCleanup(ctx, row.TicketID, model.AttachmentCleanupFailed, model.AttachmentCleanupUnavailableReason, attempts)
			s.auditAttachmentCleanup(ctx, row.TenantID, row.ActorID, row.Purpose, row.AppID, "attachment_ticket", row.TicketID, row.FileID, "FAILED", model.AttachmentCleanupUnavailableReason, attempts)
			s.notifyAttachmentCleanupExhausted(ctx, row.TenantID, row.ActorID, row.Purpose, row.AppID, "attachment_ticket", row.TicketID, row.FileID, model.AttachmentCleanupUnavailableReason, attempts)
			if firstErr == nil {
				firstErr = ragflow.ErrTemporaryAttachmentCleanupUnavailable
			}
			continue
		}
		if err := cleaner.DeleteTemporaryAttachment(ctx, row.FileID); err != nil {
			reason := model.AttachmentCleanupUnavailableReason
			if !errors.Is(err, ragflow.ErrTemporaryAttachmentCleanupUnavailable) {
				reason = truncateError(err.Error(), 128)
			}
			_ = s.Store.SetAttachmentTicketCleanup(ctx, row.TicketID, model.AttachmentCleanupFailed, reason, attempts)
			s.auditAttachmentCleanup(ctx, row.TenantID, row.ActorID, row.Purpose, row.AppID, "attachment_ticket", row.TicketID, row.FileID, "FAILED", reason, attempts)
			s.notifyAttachmentCleanupExhausted(ctx, row.TenantID, row.ActorID, row.Purpose, row.AppID, "attachment_ticket", row.TicketID, row.FileID, reason, attempts)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		_ = s.Store.SetAttachmentTicketCleanup(ctx, row.TicketID, model.AttachmentCleanupDone, "", attempts)
		s.auditAttachmentCleanup(ctx, row.TenantID, row.ActorID, row.Purpose, row.AppID, "attachment_ticket", row.TicketID, row.FileID, "SUCCESS", "", attempts)
	}
	orphanCount := 0
	seen := map[string]bool{}
	for _, state := range []string{model.AttachmentOrphanStatePending, model.AttachmentOrphanStateFailed} {
		if orphanCount >= limit {
			break
		}
		orphans, err := s.Store.ListAttachmentOrphanCleanup(ctx, state, limit)
		if err != nil {
			return err
		}
		for i := range orphans {
			if orphanCount >= limit {
				break
			}
			orphan := &orphans[i]
			if seen[orphan.ID] || orphan.State == model.AttachmentOrphanStateDone {
				continue
			}
			if orphan.State == model.AttachmentOrphanStateFailed && orphan.Attempts >= model.AttachmentCleanupMaxAttempts {
				continue
			}
			seen[orphan.ID] = true
			orphanCount++
			orphan.Attempts++
			if !ok {
				orphan.State = model.AttachmentOrphanStateFailed
				orphan.LastError = model.AttachmentCleanupUnavailableReason
				orphan.UpdatedAt = time.Now().UTC()
				_ = s.Store.UpdateAttachmentOrphanCleanup(ctx, orphan)
				s.auditAttachmentCleanup(ctx, orphan.TenantID, orphan.ActorID, orphan.Purpose, orphan.AppID, "attachment_orphan", orphan.ID, orphan.FileID, "FAILED", model.AttachmentCleanupUnavailableReason, orphan.Attempts)
				s.notifyAttachmentCleanupExhausted(ctx, orphan.TenantID, orphan.ActorID, orphan.Purpose, orphan.AppID, "attachment_orphan", orphan.ID, orphan.FileID, model.AttachmentCleanupUnavailableReason, orphan.Attempts)
				if firstErr == nil {
					firstErr = ragflow.ErrTemporaryAttachmentCleanupUnavailable
				}
				continue
			}
			if err := cleaner.DeleteTemporaryAttachment(ctx, orphan.FileID); err != nil {
				reason := model.AttachmentCleanupUnavailableReason
				if !errors.Is(err, ragflow.ErrTemporaryAttachmentCleanupUnavailable) {
					reason = truncateError(err.Error(), 250)
				}
				orphan.State = model.AttachmentOrphanStateFailed
				orphan.LastError = reason
				orphan.UpdatedAt = time.Now().UTC()
				_ = s.Store.UpdateAttachmentOrphanCleanup(ctx, orphan)
				s.auditAttachmentCleanup(ctx, orphan.TenantID, orphan.ActorID, orphan.Purpose, orphan.AppID, "attachment_orphan", orphan.ID, orphan.FileID, "FAILED", reason, orphan.Attempts)
				s.notifyAttachmentCleanupExhausted(ctx, orphan.TenantID, orphan.ActorID, orphan.Purpose, orphan.AppID, "attachment_orphan", orphan.ID, orphan.FileID, reason, orphan.Attempts)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			now := time.Now().UTC()
			orphan.State = model.AttachmentOrphanStateDone
			orphan.LastError = ""
			orphan.CompletedAt = &now
			orphan.UpdatedAt = now
			_ = s.Store.UpdateAttachmentOrphanCleanup(ctx, orphan)
			s.auditAttachmentCleanup(ctx, orphan.TenantID, orphan.ActorID, orphan.Purpose, orphan.AppID, "attachment_orphan", orphan.ID, orphan.FileID, "SUCCESS", "", orphan.Attempts)
		}
	}
	return firstErr
}

// attachmentTicketCleanupEligible decides whether deleting the upstream blob
// is safe now. Chat tickets wait until their consume request is terminal; Agent
// tickets retain the blob while any same-run request is still in flight or the
// ticket is still reusable inside its TTL.
func (s *Service) attachmentTicketCleanupEligible(ctx context.Context, row *model.AttachmentTicket, now time.Time) (bool, error) {
	switch row.State {
	case model.AttachmentTicketStateExpired:
		if row.Purpose == model.AttachmentPurposeAgent && row.ConsumeAgentRunID != "" {
			active, err := s.Store.HasActiveAttachmentConsumeForAgentRun(ctx, row.ConsumeAgentRunID, now)
			if err != nil {
				return false, err
			}
			return !active, nil
		}
		return true, nil
	case model.AttachmentTicketStateConsumed:
		if row.Purpose == model.AttachmentPurposeAgent {
			if row.ExpiresAt.After(now) {
				return false, nil
			}
			active, err := s.Store.HasActiveAttachmentConsumeForAgentRun(ctx, row.ConsumeAgentRunID, now)
			if err != nil {
				return false, err
			}
			return !active, nil
		}
		if row.ConsumeRequestID == "" {
			return false, nil
		}
		req, err := s.Store.GetAttachmentConsumeRequest(ctx, row.ConsumeRequestID)
		if err != nil {
			return false, err
		}
		if req == nil {
			return false, nil
		}
		return req.State == model.AttachmentConsumeStateSucceeded || req.State == model.AttachmentConsumeStateFailed, nil
	default:
		return false, nil
	}
}

func (s *Service) auditAttachmentCleanup(ctx context.Context, tenantID, ownerActorID, purpose, appID, resource, resourceID, fileID, result, reason string, attempts int) {
	detail, _ := json.Marshal(map[string]interface{}{
		"file_id": fileID, "result": result, "reason": reason, "attempts": attempts,
		"owner_actor_id": ownerActorID, "purpose": purpose, "app_id": appID,
	})
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, Action: "attachment.cleanup", Resource: resource,
		ResourceID: resourceID, DetailJSON: string(detail), Result: result,
		AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
	})
}

// notifyAttachmentCleanupExhausted emits one alert on the terminal attempt so a
// temporary attachment that can never be deleted is not silent. Intermediate
// retries stay in audit and cleanup_attempts only.
func (s *Service) notifyAttachmentCleanupExhausted(ctx context.Context, tenantID, ownerActorID, purpose, appID, resource, resourceID, fileID, reason string, attempts int) {
	if attempts < model.AttachmentCleanupMaxAttempts {
		return
	}
	notify.Emit(ctx, notify.Event{
		Title: "temporary attachment cleanup exhausted", Severity: "error",
		TenantID: tenantID, Resource: resource, Type: "attachment_cleanup_exhausted",
		ResourceID: resourceID, ObjectType: "temporary_attachment", Action: "cleanup",
		Detail: reason + "|" + fileID,
		Fields: map[string]string{
			"file_id": fileID, "owner_actor_id": ownerActorID, "purpose": purpose,
			"app_id": appID, "reason": reason, "attempts": fmt.Sprintf("%d", attempts),
		},
	})
}

func truncateError(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

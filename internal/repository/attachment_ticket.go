package repository

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"gorm.io/gorm/clause"
)

// AttachmentTicketRepo is the G2 attachment ticket state machine persistence
// surface (doc/develop/448 §3.2). Conditional updates are the concurrency
// boundary: callers never trust a pre-read state as proof of exclusivity.
type AttachmentTicketRepo interface {
	CreateAttachmentTicket(ctx context.Context, ticket *model.AttachmentTicket) error
	GetAttachmentTicket(ctx context.Context, ticketID string) (*model.AttachmentTicket, error)
	GetAttachmentTicketByFile(ctx context.Context, tenantID, purpose, fileID string) (*model.AttachmentTicket, error)
	ConsumeAttachmentTicket(ctx context.Context, ticketID, consumeID, agentRunID string, now time.Time) (int64, error)
	MarkAttachmentTicketExpired(ctx context.Context, ticketID string, now time.Time) (int64, error)
	ListExpiredAttachmentTickets(ctx context.Context, now time.Time, limit int) ([]model.AttachmentTicket, error)
	SetAttachmentTicketCleanup(ctx context.Context, ticketID, state, lastError string, attempts int) error
	ListAttachmentTicketCleanupPending(ctx context.Context, now time.Time, limit int) ([]model.AttachmentTicket, error)
	MarkAttachmentTicketsCleanupDoneBySession(ctx context.Context, tenantID, purpose, appID, sessionID string, fileIDs []string) ([]model.AttachmentTicket, error)

	CreateAttachmentConsumeRequest(ctx context.Context, req *model.AttachmentConsumeRequest) error
	GetAttachmentConsumeRequestByKey(ctx context.Context, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey string) (*model.AttachmentConsumeRequest, error)
	GetAttachmentConsumeRequest(ctx context.Context, consumeID string) (*model.AttachmentConsumeRequest, error)
	TouchAttachmentConsumeLease(ctx context.Context, consumeID, leaseOwner string, now, leaseExpiresAt time.Time) (int64, error)
	CompleteAttachmentConsumeSuccess(ctx context.Context, consumeID, leaseOwner, resultRef string, resultExpiresAt, now time.Time) (int64, error)
	CompleteAttachmentConsumeFailure(ctx context.Context, consumeID, leaseOwner, failureCode string, now time.Time) (int64, error)
	FailExpiredAttachmentConsumeLeases(ctx context.Context, now time.Time) (int64, error)
	HasSucceededConsumeForAgentRun(ctx context.Context, consumeID, agentRunID string) (bool, error)
	HasActiveAttachmentConsumeForAgentRun(ctx context.Context, agentRunID string, now time.Time) (bool, error)

	CreateAttachmentResultSnapshot(ctx context.Context, snapshot *model.AttachmentResultSnapshot) error
	GetAttachmentResultSnapshot(ctx context.Context, resultID string) (*model.AttachmentResultSnapshot, error)
	DeleteExpiredAttachmentResultSnapshots(ctx context.Context, now time.Time) (int64, error)

	CreateAttachmentOrphanCleanup(ctx context.Context, orphan *model.AttachmentOrphanCleanup) error
	ListAttachmentOrphanCleanup(ctx context.Context, state string, limit int) ([]model.AttachmentOrphanCleanup, error)
	UpdateAttachmentOrphanCleanup(ctx context.Context, orphan *model.AttachmentOrphanCleanup) error
}

func (s *store) CreateAttachmentTicket(ctx context.Context, ticket *model.AttachmentTicket) error {
	return s.WithContext(ctx).Create(ticket).Error
}

func (s *store) GetAttachmentTicket(ctx context.Context, ticketID string) (*model.AttachmentTicket, error) {
	var row model.AttachmentTicket
	res := s.WithContext(ctx).Where("ticket_id = ?", ticketID).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *store) GetAttachmentTicketByFile(ctx context.Context, tenantID, purpose, fileID string) (*model.AttachmentTicket, error) {
	var row model.AttachmentTicket
	res := s.WithContext(ctx).Where("tenant_id = ? AND purpose = ? AND file_id = ?", tenantID, purpose, fileID).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *store) ConsumeAttachmentTicket(ctx context.Context, ticketID, consumeID, agentRunID string, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentTicket{}).
		Where("ticket_id = ? AND state = ? AND expires_at > ?", ticketID, model.AttachmentTicketStateIssued, now).
		Updates(map[string]interface{}{
			"state": model.AttachmentTicketStateConsumed, "consumed_at": now,
			"consume_request_id": consumeID, "consume_agent_run_id": agentRunID,
			"cleanup_state": model.AttachmentCleanupPending, "updated_at": now,
		})
	return res.RowsAffected, res.Error
}

func (s *store) MarkAttachmentTicketExpired(ctx context.Context, ticketID string, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentTicket{}).
		Where("ticket_id = ? AND state = ?", ticketID, model.AttachmentTicketStateIssued).
		Updates(map[string]interface{}{"state": model.AttachmentTicketStateExpired, "cleanup_state": model.AttachmentCleanupPending, "updated_at": now})
	return res.RowsAffected, res.Error
}

func (s *store) ListExpiredAttachmentTickets(ctx context.Context, now time.Time, limit int) ([]model.AttachmentTicket, error) {
	var rows []model.AttachmentTicket
	err := s.WithContext(ctx).Where("state = ? AND expires_at <= ?", model.AttachmentTicketStateIssued, now).
		Order("expires_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

func (s *store) SetAttachmentTicketCleanup(ctx context.Context, ticketID, state, lastError string, attempts int) error {
	return s.WithContext(ctx).Model(&model.AttachmentTicket{}).Where("ticket_id = ?", ticketID).
		Updates(map[string]interface{}{"cleanup_state": state, "cleanup_attempts": attempts, "cleanup_last_error": lastError, "updated_at": time.Now().UTC()}).Error
}

func (s *store) ListAttachmentTicketCleanupPending(ctx context.Context, now time.Time, limit int) ([]model.AttachmentTicket, error) {
	var rows []model.AttachmentTicket
	err := s.WithContext(ctx).Where(
		"state IN ? AND (cleanup_state = ? OR (cleanup_state = ? AND cleanup_attempts < ?)) AND NOT (purpose = ? AND state = ? AND expires_at > ?)",
		[]string{model.AttachmentTicketStateConsumed, model.AttachmentTicketStateExpired},
		model.AttachmentCleanupPending, model.AttachmentCleanupFailed, model.AttachmentCleanupMaxAttempts,
		model.AttachmentPurposeAgent, model.AttachmentTicketStateConsumed, now,
	).Order("updated_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

// MarkAttachmentTicketsCleanupDoneBySession records that an explicit chat
// session deletion removed the session's uploaded blobs upstream (verified in
// doc/develop/456 §2.3). Only succeeded consume requests qualify, and only the
// tickets whose file_id actually appears in the session's stored messages: a
// failed request, or a descriptor that never landed in the session, cannot
// have had its blob removed by deleting that session.
//
// The consume request is matched through its own consume_request_id rather than
// requested_session_id: a new session is created upstream when the caller sends
// an empty session_id, so the stored request cannot name the final session id.
// The deleted session's persisted message files are the evidence that the blob
// was removed, and the joined consume request state proves the ticket succeeded.
func (s *store) MarkAttachmentTicketsCleanupDoneBySession(ctx context.Context, tenantID, purpose, appID, sessionID string, fileIDs []string) ([]model.AttachmentTicket, error) {
	if len(fileIDs) == 0 {
		return nil, nil
	}
	succeededConsumes := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Select("consume_id").
		Where("tenant_id = ? AND purpose = ? AND app_id = ? AND state = ?",
			tenantID, purpose, appID, model.AttachmentConsumeStateSucceeded)
	var tickets []model.AttachmentTicket
	if err := s.WithContext(ctx).
		Where("tenant_id = ? AND purpose = ? AND app_id = ? AND state = ? AND consume_request_id <> '' AND consume_request_id IN (?) AND file_id IN ? AND cleanup_state IN ?",
			tenantID, purpose, appID, model.AttachmentTicketStateConsumed, succeededConsumes,
			fileIDs, []string{model.AttachmentCleanupPending, model.AttachmentCleanupFailed}).
		Order("ticket_id ASC").Find(&tickets).Error; err != nil {
		return nil, err
	}
	if len(tickets) == 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	updated := make([]model.AttachmentTicket, 0, len(tickets))
	for i := range tickets {
		res := s.WithContext(ctx).Model(&model.AttachmentTicket{}).
			Where("tenant_id = ? AND ticket_id = ? AND cleanup_state IN ?",
				tenantID, tickets[i].TicketID, []string{model.AttachmentCleanupPending, model.AttachmentCleanupFailed}).
			Updates(map[string]interface{}{
				"cleanup_state": model.AttachmentCleanupDone, "cleanup_last_error": "", "updated_at": now,
			})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected > 0 {
			updated = append(updated, tickets[i])
		}
	}
	return updated, nil
}

func (s *store) CreateAttachmentConsumeRequest(ctx context.Context, req *model.AttachmentConsumeRequest) error {
	return s.WithContext(ctx).Create(req).Error
}

func (s *store) GetAttachmentConsumeRequestByKey(ctx context.Context, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey string) (*model.AttachmentConsumeRequest, error) {
	var row model.AttachmentConsumeRequest
	res := s.WithContext(ctx).Where(
		"tenant_id = ? AND actor_id = ? AND purpose = ? AND app_id = ? AND requested_session_id = ? AND idempotency_key = ?",
		tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey,
	).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *store) GetAttachmentConsumeRequest(ctx context.Context, consumeID string) (*model.AttachmentConsumeRequest, error) {
	var row model.AttachmentConsumeRequest
	res := s.WithContext(ctx).Where("consume_id = ?", consumeID).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *store) TouchAttachmentConsumeLease(ctx context.Context, consumeID, leaseOwner string, now, leaseExpiresAt time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ? AND state = ? AND lease_owner = ? AND lease_expires_at > ?", consumeID, model.AttachmentConsumeStateInProgress, leaseOwner, now).
		Updates(map[string]interface{}{"last_heartbeat_at": now, "lease_expires_at": leaseExpiresAt})
	return res.RowsAffected, res.Error
}

func (s *store) CompleteAttachmentConsumeSuccess(ctx context.Context, consumeID, leaseOwner, resultRef string, resultExpiresAt, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ? AND state = ? AND lease_owner = ? AND lease_expires_at > ?", consumeID, model.AttachmentConsumeStateInProgress, leaseOwner, now).
		Updates(map[string]interface{}{
			"state": model.AttachmentConsumeStateSucceeded, "result_ref": resultRef,
			"result_expires_at": resultExpiresAt, "completed_at": now, "failure_code": "",
		})
	return res.RowsAffected, res.Error
}

func (s *store) CompleteAttachmentConsumeFailure(ctx context.Context, consumeID, leaseOwner, failureCode string, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ? AND state = ? AND lease_owner = ? AND lease_expires_at > ?", consumeID, model.AttachmentConsumeStateInProgress, leaseOwner, now).
		Updates(map[string]interface{}{
			"state": model.AttachmentConsumeStateFailed, "failure_code": failureCode,
			"completed_at": now,
		})
	return res.RowsAffected, res.Error
}

func (s *store) FailExpiredAttachmentConsumeLeases(ctx context.Context, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("state = ? AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?", model.AttachmentConsumeStateInProgress, now).
		Updates(map[string]interface{}{
			"state": model.AttachmentConsumeStateFailed, "failure_code": "lease_expired", "completed_at": now,
		})
	return res.RowsAffected, res.Error
}

func (s *store) HasSucceededConsumeForAgentRun(ctx context.Context, consumeID, agentRunID string) (bool, error) {
	if consumeID == "" || agentRunID == "" {
		return false, nil
	}
	var n int64
	err := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ? AND agent_run_id = ? AND state = ?", consumeID, agentRunID, model.AttachmentConsumeStateSucceeded).
		Count(&n).Error
	return n > 0, err
}

func (s *store) HasActiveAttachmentConsumeForAgentRun(ctx context.Context, agentRunID string, now time.Time) (bool, error) {
	if agentRunID == "" {
		return false, nil
	}
	var n int64
	err := s.WithContext(ctx).Model(&model.AttachmentConsumeRequest{}).
		Where("agent_run_id = ? AND state = ? AND (lease_expires_at IS NULL OR lease_expires_at > ?)",
			agentRunID, model.AttachmentConsumeStateInProgress, now).
		Count(&n).Error
	return n > 0, err
}

func (s *store) CreateAttachmentResultSnapshot(ctx context.Context, snapshot *model.AttachmentResultSnapshot) error {
	return s.WithContext(ctx).Create(snapshot).Error
}

func (s *store) GetAttachmentResultSnapshot(ctx context.Context, resultID string) (*model.AttachmentResultSnapshot, error) {
	var row model.AttachmentResultSnapshot
	res := s.WithContext(ctx).Where("result_id = ?", resultID).Limit(1).Find(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	return &row, nil
}

func (s *store) DeleteExpiredAttachmentResultSnapshots(ctx context.Context, now time.Time) (int64, error) {
	res := s.WithContext(ctx).Where("expires_at <= ?", now).Delete(&model.AttachmentResultSnapshot{})
	return res.RowsAffected, res.Error
}

func (s *store) CreateAttachmentOrphanCleanup(ctx context.Context, orphan *model.AttachmentOrphanCleanup) error {
	return s.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(orphan).Error
}

func (s *store) ListAttachmentOrphanCleanup(ctx context.Context, state string, limit int) ([]model.AttachmentOrphanCleanup, error) {
	var rows []model.AttachmentOrphanCleanup
	q := s.WithContext(ctx)
	if state != "" {
		q = q.Where("state = ?", state)
	}
	err := q.Order("created_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

func (s *store) UpdateAttachmentOrphanCleanup(ctx context.Context, orphan *model.AttachmentOrphanCleanup) error {
	return s.WithContext(ctx).Save(orphan).Error
}

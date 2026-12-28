package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

const attachmentMaintenanceBatchSize = 200

type attachmentOrphanSpoolRecord struct {
	FileID   string `json:"file_id"`
	TenantID string `json:"tenant_id"`
	ActorID  string `json:"actor_id"`
	Purpose  string `json:"purpose"`
	AppID    string `json:"app_id"`
	AgentID  string `json:"agent_id"`
	Reason   string `json:"reason"`
	Error    string `json:"error"`
	At       string `json:"at"`
}

// MaintainAttachmentState is the scheduled G2 maintenance sweep:
//  1. purge result snapshots past their retention deadline (X-side content);
//  2. fail in-progress consume requests whose lease expired (never re-run);
//  3. mark issued tickets past their expiry as expired (cleanup becomes due);
//  4. import orphan spool records written when the ticket row could not be
//     persisted, so a database outage still converges to cleanup;
//  5. attempt provider cleanup under lease and TTL safety gates.
func (s *Service) MaintainAttachmentState(ctx context.Context) error {
	var firstErr error
	now := time.Now().UTC()
	if purged, err := s.Store.DeleteExpiredAttachmentResultSnapshots(ctx, now); err != nil {
		firstErr = err
	} else if purged > 0 {
		logger.Info("expired attachment result snapshots purged", "count", purged)
	}
	if _, err := s.Store.FailExpiredAttachmentConsumeLeases(ctx, now); err != nil {
		firstErr = err
	}
	for round := 0; round < 100; round++ {
		rows, err := s.Store.ListExpiredAttachmentTickets(ctx, now, attachmentMaintenanceBatchSize)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		if len(rows) == 0 {
			break
		}
		progressed := 0
		for i := range rows {
			affected, err := s.Store.MarkAttachmentTicketExpired(ctx, rows[i].TicketID, now)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if affected > 0 {
				progressed++
			}
		}
		if progressed == 0 || len(rows) < attachmentMaintenanceBatchSize {
			break
		}
	}
	if err := s.ImportAttachmentOrphanSpool(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.SweepAttachmentCleanup(ctx, 100); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// ImportAttachmentOrphanSpool moves fsync'd orphan spool records into the
// durable orphan cleanup table. A record is renamed to .imported only after the
// row is durable; invalid records are quarantined as .invalid so one bad file
// never blocks cleanup of the rest.
func (s *Service) ImportAttachmentOrphanSpool(ctx context.Context) error {
	dir := attachmentSpoolDir(s)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var firstErr error
	imported := 0
	for _, entry := range entries {
		if imported >= attachmentMaintenanceBatchSize {
			break
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "orphan-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		var rec attachmentOrphanSpoolRecord
		if err := json.Unmarshal(data, &rec); err != nil || strings.TrimSpace(rec.FileID) == "" || strings.TrimSpace(rec.TenantID) == "" || !model.IsAttachmentPurpose(rec.Purpose) {
			logger.Error("attachment orphan spool record is invalid; quarantined", "path", path)
			_ = os.Rename(path, path+".invalid")
			continue
		}
		appID := strings.TrimSpace(rec.AppID)
		if rec.Purpose == model.AttachmentPurposeAgent && appID == "" {
			appID = strings.TrimSpace(rec.AgentID)
		}
		createdAt := time.Now().UTC()
		if parsed, pErr := time.Parse(time.RFC3339Nano, rec.At); pErr == nil {
			createdAt = parsed.UTC()
		}
		reason := strings.TrimSpace(rec.Reason)
		if reason == "" {
			reason = "ticket_persistence_failed"
		}
		orphan := &model.AttachmentOrphanCleanup{
			ID: id.New(), TenantID: rec.TenantID, FileID: rec.FileID, ActorID: rec.ActorID,
			Purpose: rec.Purpose, AppID: appID, Reason: reason,
			State: model.AttachmentOrphanStatePending, SpoolPath: path,
			CreatedAt: createdAt, UpdatedAt: time.Now().UTC(),
		}
		if err := s.Store.CreateAttachmentOrphanCleanup(ctx, orphan); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		imported++
		if err := os.Rename(path, path+".imported"); err != nil {
			logger.Warn("attachment orphan spool imported but not archived", "path", path, "err", err)
		}
	}
	return firstErr
}

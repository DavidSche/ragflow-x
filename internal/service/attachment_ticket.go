package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"gorm.io/gorm"
)

const (
	attachmentConsumeLeaseTTL       = 5 * time.Minute
	attachmentResultSnapshotTTL     = 24 * time.Hour
	attachmentTicketIDPrefix        = "att_"
	attachmentIdempotencyHeaderName = "Idempotency-Key"
	attachmentAgentRunHeaderName    = "X-Agent-Run-ID"
)

// attachmentLeaseHeartbeatInterval is a variable only so tests can shorten it;
// production always renews at one third of the lease TTL.
var attachmentLeaseHeartbeatInterval = attachmentConsumeLeaseTTL / 3

// AttachmentRequestMeta carries the explicit idempotency and agent-run identity
// supplied by HTTP headers. request_id and idempotency_key stay distinct: a
// missing Idempotency-Key generates a fresh key per request so a retried send
// cannot silently reuse a consumed ticket.
type AttachmentRequestMeta struct {
	IdempotencyKey string
	AgentRunID     string
}

type attachmentRequestMetaKey struct{}

func WithAttachmentRequestMeta(ctx context.Context, meta AttachmentRequestMeta) context.Context {
	return context.WithValue(ctx, attachmentRequestMetaKey{}, meta)
}

func attachmentRequestMetaFrom(ctx context.Context) AttachmentRequestMeta {
	if ctx == nil {
		return AttachmentRequestMeta{}
	}
	meta, _ := ctx.Value(attachmentRequestMetaKey{}).(AttachmentRequestMeta)
	meta.IdempotencyKey = strings.TrimSpace(meta.IdempotencyKey)
	meta.AgentRunID = strings.TrimSpace(meta.AgentRunID)
	return meta
}

// validateAttachmentIdempotencyKey enforces the G2 request contract: an
// attachment-bearing send must carry an explicit, bounded, printable
// Idempotency-Key. request_id stays a separate tracing identity and never
// doubles as the retry key.
func validateAttachmentIdempotencyKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", httperr.BadRequest(httperr.CodeAttachmentIdempotencyRequired, "Idempotency-Key header is required for attachment requests")
	}
	if len(key) > 128 {
		return "", httperr.BadRequest(httperr.CodeAttachmentIdempotencyInvalid, "Idempotency-Key header is invalid")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 33 || key[i] > 126 {
			return "", httperr.BadRequest(httperr.CodeAttachmentIdempotencyInvalid, "Idempotency-Key header is invalid")
		}
	}
	return key, nil
}

// validateAttachmentPartialConfirmation enforces doc/develop/448 §3.3 G2-03:
// a partial extraction may be sent only after the caller explicitly confirms
// the extracted range, and that confirmation is bound to the authoritative
// extraction digest carried by the ticket.
func validateAttachmentPartialConfirmation(row *model.AttachmentTicket, file map[string]interface{}) error {
	digest, _ := file["extraction_digest"].(string)
	digest = strings.TrimSpace(digest)
	confirmed, _ := file["extraction_confirmed"].(bool)
	if row.ExtractionState == model.AttachmentExtractionPartial {
		if !confirmed || digest == "" || digest != row.ExtractionDigest {
			return httperr.BadRequest(httperr.CodeAttachmentPartialRequired, "partial attachment extraction requires explicit confirmation bound to extraction_digest")
		}
		return nil
	}
	if digest != "" && digest != row.ExtractionDigest {
		return httperr.BadRequest(httperr.CodeAttachmentExtractionMismatch, "attachment extraction_digest does not match the uploaded file")
	}
	return nil
}

func sha256StringHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func sha256BytesHex(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func attachmentSpoolDir(s *Service) string {
	base := strings.TrimSpace(s.DataDir)
	if base == "" {
		base = filepath.Join(os.TempDir(), "ragflow-x-attachment-spool")
	} else {
		base = filepath.Join(base, "attachment-orphan-spool")
	}
	return base
}

func (s *Service) ensureAttachmentSpool() error {
	dir := attachmentSpoolDir(s)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "spool.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return file.Close()
}

// issueAttachmentTicket signs claims and persists the authoritative ticket row.
// If persistence fails it writes an fsync'd spool record and an out-of-band
// orphan cleanup row so the upstream blob is never silently forgotten.
func (s *Service) issueAttachmentTicket(ctx context.Context, uploaded *ragflow.UploadedFile, analysis attachmentExtractionResult, in AttachmentUploadInput, purpose string) error {
	now := time.Now().UTC()
	createdBy := uploaded.CreatedBy
	if createdBy == "" {
		createdBy = in.ActorID
	}
	appID := in.ChatID
	if purpose == model.AttachmentPurposeAgent {
		appID = in.AgentID
	}
	ticketID := attachmentTicketIDPrefix + id.New()
	contentDigest := sha256BytesHex(in.Content)
	expires := now.Add(agentAttachmentTicketTTL)
	claims := agentAttachmentClaims{
		TicketID: ticketID, Purpose: purpose, FileID: uploaded.ID,
		Name: uploaded.Name, Size: uploaded.Size, Extension: uploaded.Extension,
		MimeType: uploaded.MimeType, CreatedBy: createdBy,
		AgentID: in.AgentID, ChatID: in.ChatID,
		TenantID: in.TenantID, UserID: in.ActorID,
		ContentDigest: contentDigest, ExtractionDigest: analysis.Digest,
		ExtractionVersion: analysis.Version, IssuedAt: now.Unix(), ExpiresAt: expires.Unix(),
	}
	ticket := s.signAgentAttachment(claims)
	if ticket == "" {
		// The blob already exists upstream; without a signed ticket nothing can
		// ever consume or clean it, so leave the compensation trace before failing.
		s.compensateOrphanUpload(ctx, uploaded, in, purpose, errors.New("attachment ticket signing failed"))
		return httperr.New(500, httperr.CodeAttachmentTicketSigningFailed, "attachment ticket signing failed")
	}
	metaJSON, _ := json.Marshal(map[string]interface{}{
		"id": uploaded.ID, "name": uploaded.Name, "size": uploaded.Size,
		"extension": uploaded.Extension, "mime_type": uploaded.MimeType,
		"preview_url": uploaded.PreviewURL, "created_by": createdBy,
		"session_id": in.SessionID,
	})
	row := &model.AttachmentTicket{
		TicketID: ticketID, TenantID: in.TenantID, ActorID: in.ActorID,
		Purpose: purpose, AppID: appID, FileID: uploaded.ID,
		FileMetaJSON: string(metaJSON), ContentDigest: contentDigest,
		ExtractionDigest: analysis.Digest, ExtractionVersion: analysis.Version,
		ExtractionState: analysis.State, State: model.AttachmentTicketStateIssued,
		IssuedAt: now, ExpiresAt: expires,
		CleanupState: model.AttachmentCleanupPending, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Store.CreateAttachmentTicket(ctx, row); err != nil {
		s.compensateOrphanUpload(ctx, uploaded, in, purpose, err)
		return httperr.New(500, httperr.CodeAttachmentTicketPersistenceFailed, "attachment ticket persistence failed")
	}
	detail, _ := json.Marshal(map[string]interface{}{
		"ticket_id": ticketID, "file_id": uploaded.ID, "purpose": purpose, "app_id": appID,
		"state": model.AttachmentTicketStateIssued, "extraction_state": analysis.State,
	})
	_ = s.RecordAudit(ctx, &model.AuditLog{
		TenantID: in.TenantID, UserID: in.ActorID, Action: "attachment.upload",
		Resource: "attachment_ticket", ResourceID: ticketID, DetailJSON: string(detail), Result: "SUCCESS",
	})
	uploaded.UploadTicket = ticket
	return nil
}

func (s *Service) compensateOrphanUpload(ctx context.Context, uploaded *ragflow.UploadedFile, in AttachmentUploadInput, purpose string, cause error) {
	now := time.Now().UTC()
	appID := in.ChatID
	if purpose == model.AttachmentPurposeAgent {
		appID = in.AgentID
	}
	spoolPath := ""
	if err := s.ensureAttachmentSpool(); err == nil {
		record := map[string]interface{}{
			"file_id": uploaded.ID, "tenant_id": in.TenantID, "actor_id": in.ActorID,
			"purpose": purpose, "app_id": appID, "agent_id": in.AgentID,
			"reason": "ticket_persistence_failed", "error": cause.Error(), "at": now.Format(time.RFC3339Nano),
		}
		if payload, mErr := json.Marshal(record); mErr == nil {
			path := filepath.Join(attachmentSpoolDir(s), "orphan-"+sha256StringHex(uploaded.ID)+".json")
			if f, fErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); fErr == nil {
				if _, wErr := f.Write(payload); wErr == nil {
					_ = f.Sync()
					spoolPath = path
				}
				_ = f.Close()
			}
		}
	}
	orphan := &model.AttachmentOrphanCleanup{
		ID: id.New(), TenantID: in.TenantID, FileID: uploaded.ID, ActorID: in.ActorID,
		Purpose: purpose, AppID: appID, Reason: "ticket_persistence_failed",
		State: model.AttachmentOrphanStatePending, SpoolPath: spoolPath,
		CreatedAt: now, UpdatedAt: now,
	}
	spoolPersisted := spoolPath != ""
	if !spoolPersisted {
		logger.Error("attachment orphan spool persistence failed; upstream cleanup trace is DB-only",
			"file_id", uploaded.ID, "tenant_id", in.TenantID, "purpose", purpose)
	}
	rowErr := s.Store.CreateAttachmentOrphanCleanup(ctx, orphan)
	rowPersisted := rowErr == nil
	if !rowPersisted {
		logger.Error("attachment orphan cleanup row persistence failed; manual upstream cleanup required",
			"file_id", uploaded.ID, "tenant_id", in.TenantID, "purpose", purpose, "spool_path", spoolPath, "error", rowErr)
	}
	if spoolPersisted && rowPersisted {
		return
	}
	causeText := cause.Error()
	if rowErr != nil {
		causeText = causeText + "; orphan row: " + rowErr.Error()
	}
	notify.Emit(ctx, notify.Event{
		Title: "attachment orphan cleanup trace is unconfirmed", Severity: "error",
		TenantID: in.TenantID, Resource: "attachment_orphan", Type: "attachment_orphan_unconfirmed",
		ResourceID: uploaded.ID, ObjectType: "temporary_attachment", Action: "compensate",
		Detail:     causeText + "|" + uploaded.ID + "|" + in.TenantID,
		OccurredAt: now,
		Fields: map[string]string{
			"file_id": uploaded.ID, "tenant_id": in.TenantID, "actor_id": in.ActorID,
			"purpose": purpose, "app_id": appID, "spool_persisted": fmt.Sprintf("%t", spoolPersisted),
			"row_persisted": fmt.Sprintf("%t", rowPersisted), "cause": causeText,
		},
	})
}

// AttachmentConsumeInput is the server-side input to one attachment-bearing
// model request. Files are raw client references; only their signed tickets are
// trusted, and all metadata is restored from the authoritative row.
type AttachmentConsumeInput struct {
	TenantID   string
	ActorID    string
	Purpose    string
	AppID      string
	SessionID  string
	AgentRunID string
	Question   string
	Files      []map[string]interface{}
}

// AttachmentConsumeGuard represents one in-progress consume request. Complete
// persists the replayable model result; Fail records the failure without
// resurrecting consumed tickets.
type AttachmentConsumeGuard struct {
	svc          *Service
	ConsumeID    string
	LeaseOwner   string
	AgentRunID   string
	Files        []map[string]interface{}
	Sources      []DataScopeTurnEvidenceSource
	ReplayJSON   []byte
	Replayed     bool
	input        AttachmentConsumeInput
	stopLease    chan struct{}
	stopLeaseOne sync.Once
}

// startLeaseHeartbeat renews a processing lease while a long model call runs.
// Complete and Fail still prove ownership with a conditional update; if the
// lease was lost or expired, the heartbeat stops and the late owner is fenced.
func (g *AttachmentConsumeGuard) startLeaseHeartbeat(ctx context.Context) {
	if g == nil || g.svc == nil || g.Replayed {
		return
	}
	stop := make(chan struct{})
	g.stopLease = stop
	interval := attachmentLeaseHeartbeatInterval
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now().UTC()
				updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				affected, err := g.svc.Store.TouchAttachmentConsumeLease(updateCtx, g.ConsumeID, g.LeaseOwner, now, now.Add(attachmentConsumeLeaseTTL))
				cancel()
				if err != nil || affected != 1 {
					return
				}
			}
		}
	}()
}

func (g *AttachmentConsumeGuard) stopLeaseHeartbeat() {
	if g == nil || g.stopLease == nil {
		return
	}
	g.stopLeaseOne.Do(func() { close(g.stopLease) })
}

func attachmentTicketSetDigest(files []map[string]interface{}) string {
	parts := make([]string, 0, len(files))
	for _, file := range files {
		ticket, _ := file["upload_ticket"].(string)
		parts = append(parts, strings.TrimSpace(ticket))
	}
	sort.Strings(parts)
	return sha256StringHex(strings.Join(parts, "\x00"))
}

func attachmentQuestionHash(question string) string {
	return sha256StringHex(strings.TrimSpace(question))
}

// BindCitationSources records the cited knowledge datasets in the replay
// snapshot so an idempotent replay re-checks data-scope permission for the
// answer's knowledge sources, not only for its target application.
func (g *AttachmentConsumeGuard) BindCitationSources(citations []model.AnswerCitation) {
	if g == nil || g.Replayed {
		return
	}
	seen := make(map[string]bool, len(g.Sources))
	for _, source := range g.Sources {
		if source.Kind == TurnEvidenceSourceRetrieval && strings.TrimSpace(source.DatasetID) != "" {
			seen[strings.TrimSpace(source.DatasetID)] = true
		}
	}
	for _, citation := range citations {
		datasetID := strings.TrimSpace(citation.DatasetID)
		if datasetID == "" || seen[datasetID] {
			continue
		}
		seen[datasetID] = true
		g.Sources = append(g.Sources, DataScopeTurnEvidenceSource{
			Kind: TurnEvidenceSourceRetrieval, DatasetID: datasetID,
			DocumentID: strings.TrimSpace(citation.DocumentID), ChunkID: strings.TrimSpace(citation.ChunkID),
			Status: "cited",
		})
	}
}

// authorizeAttachmentTarget re-runs the target application check for both fresh
// sends and idempotent replays (replay must never bypass current authorization).
func (s *Service) authorizeAttachmentTarget(ctx context.Context, in AttachmentConsumeInput) error {
	if in.Purpose == model.AttachmentPurposeAgent {
		return s.AuthorizeAgentAttachmentUpload(ctx, in.TenantID, in.ActorID, in.AppID)
	}
	return s.AuthorizeChatAttachmentUpload(ctx, in.TenantID, in.ActorID, in.AppID, in.SessionID)
}

// BeginAttachmentConsume atomically validates tickets, claims one-time
// consumption and creates the idempotent request row. A replay returns the
// stored result without invoking the model; every other mismatch conflicts.
func (s *Service) BeginAttachmentConsume(ctx context.Context, in AttachmentConsumeInput) (*AttachmentConsumeGuard, error) {
	if len(in.Files) == 0 {
		return nil, nil
	}
	if !model.IsAttachmentPurpose(in.Purpose) {
		return nil, httperr.BadRequest(httperr.CodeAttachmentPurposeInvalid, "invalid attachment purpose")
	}
	if err := s.authorizeAttachmentTarget(ctx, in); err != nil {
		return nil, err
	}
	meta := attachmentRequestMetaFrom(ctx)
	idempotencyKey, err := validateAttachmentIdempotencyKey(meta.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	inputRun := strings.TrimSpace(in.AgentRunID)
	if inputRun != "" && meta.AgentRunID != "" && inputRun != meta.AgentRunID {
		return nil, httperr.BadRequest(httperr.CodeAttachmentAgentRunConflict, "agent run identity does not match the request context")
	}
	explicitAgentRunID := meta.AgentRunID
	if inputRun != "" {
		explicitAgentRunID = inputRun
	}
	agentRunID := ""
	if in.Purpose == model.AttachmentPurposeAgent {
		agentRunID = explicitAgentRunID
		if agentRunID == "" {
			agentRunID = "run_" + id.New()
		}
	}
	requestedSession := strings.TrimSpace(in.SessionID)
	in.SessionID = requestedSession
	questionHash := attachmentQuestionHash(in.Question)
	ticketSetDigest := attachmentTicketSetDigest(in.Files)

	now := time.Now().UTC()
	_, _ = s.Store.FailExpiredAttachmentConsumeLeases(ctx, now)
	existing, err := s.Store.GetAttachmentConsumeRequestByKey(ctx, in.TenantID, in.ActorID, in.Purpose, in.AppID, requestedSession, idempotencyKey)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return s.replayOrConflictAttachmentConsume(ctx, existing, in, explicitAgentRunID, questionHash, ticketSetDigest)
	}

	resolved := make([]map[string]interface{}, 0, len(in.Files))
	sources := make([]DataScopeTurnEvidenceSource, 0, len(in.Files))
	rows := make([]*model.AttachmentTicket, 0, len(in.Files))
	reusedRows := make([]bool, 0, len(in.Files))
	seen := map[string]bool{}
	for index, file := range in.Files {
		ticket, _ := file["upload_ticket"].(string)
		ticket = strings.TrimSpace(ticket)
		if ticket == "" {
			return nil, httperr.BadRequest(httperr.CodeAttachmentTicketRequired, fmt.Sprintf("files[%d] upload_ticket is required", index))
		}
		if seen[ticket] {
			return nil, httperr.BadRequest(httperr.CodeAttachmentReferenceInvalid, "duplicate attachment reference")
		}
		seen[ticket] = true
		claims, err := s.parseAgentAttachmentTicket(ticket)
		if err != nil {
			return nil, httperr.BadRequest(httperr.CodeAttachmentReferenceInvalid, "invalid attachment reference")
		}
		if claims.Purpose != in.Purpose || claims.TenantID != in.TenantID || claims.UserID != in.ActorID {
			return nil, httperr.Forbidden("attachment reference is not usable for this request")
		}
		if (in.Purpose == model.AttachmentPurposeAgent && claims.AgentID != in.AppID) ||
			(in.Purpose == model.AttachmentPurposeChat && claims.ChatID != in.AppID) {
			return nil, httperr.Forbidden("attachment reference is not usable for this request")
		}
		row, err := s.Store.GetAttachmentTicket(ctx, claims.TicketID)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, httperr.Forbidden("attachment reference is not usable for this request")
		}
		var fileMeta map[string]interface{}
		_ = json.Unmarshal([]byte(row.FileMetaJSON), &fileMeta)
		metaSession, _ := fileMeta["session_id"].(string)
		if strings.TrimSpace(metaSession) != "" && strings.TrimSpace(metaSession) != requestedSession {
			return nil, httperr.Forbidden("attachment reference is not usable for this session")
		}
		// A ticket already consumed in one session cannot move to another
		// session, even inside the same Agent run.
		if row.State == model.AttachmentTicketStateConsumed && row.ConsumeRequestID != "" {
			original, cErr := s.Store.GetAttachmentConsumeRequest(ctx, row.ConsumeRequestID)
			if cErr != nil {
				return nil, cErr
			}
			if original == nil || strings.TrimSpace(original.RequestedSessionID) != requestedSession {
				return nil, httperr.Forbidden("attachment reference is not usable for this session")
			}
		}
		// Controlled same-run reuse for Agent: the ticket was consumed by an
		// earlier request of the exact same agent_run_id, app and actor, so this
		// new request may reference it without re-consuming the one-time ticket.
		// A new Idempotency-Key makes a real model call; an identical key is
		// already handled as a replay above.
		allowReuse := in.Purpose == model.AttachmentPurposeAgent && agentRunID != "" &&
			row.State == model.AttachmentTicketStateConsumed &&
			row.ConsumeAgentRunID == agentRunID && row.AppID == in.AppID &&
			row.TenantID == in.TenantID && row.ActorID == in.ActorID && row.ExpiresAt.After(now)
		if allowReuse {
			// A failed request consumes its ticket for good (448 §3.2): only a
			// ticket whose owning request succeeded stays reusable inside its
			// own Agent run. Never resurrect a consumed ticket after failure.
			succeeded, sErr := s.Store.HasSucceededConsumeForAgentRun(ctx, row.ConsumeRequestID, agentRunID)
			if sErr != nil {
				return nil, sErr
			}
			allowReuse = succeeded
		}
		if err := validateAttachmentTicketClaimsState(claims, row, now, allowReuse); err != nil {
			if row.State == model.AttachmentTicketStateIssued && !row.ExpiresAt.After(now) {
				_, _ = s.Store.MarkAttachmentTicketExpired(ctx, row.TicketID, now)
				return nil, httperr.Forbidden("attachment ticket has expired")
			}
			return nil, httperr.Forbidden("attachment reference is not usable for this request")
		}
		if !attachmentExtractionSendable(row.ExtractionState) {
			return nil, httperr.BadRequest(httperr.CodeAttachmentReferenceInvalid, "invalid attachment reference")
		}
		if err := validateAttachmentPartialConfirmation(row, file); err != nil {
			return nil, err
		}
		resolved = append(resolved, attachmentProviderFile(row))
		sources = append(sources, attachmentEvidenceSource(row, ticket, in))
		rows = append(rows, row)
		reusedRows = append(reusedRows, allowReuse)
	}

	consumeID := id.New()
	leaseOwner := id.New()
	errAlready := errors.New("attachment consume key already exists")
	errConflict := errors.New("attachment ticket was consumed concurrently")
	leaseExpires := now.Add(attachmentConsumeLeaseTTL)
	record := &model.AttachmentConsumeRequest{
		ConsumeID: consumeID, TenantID: in.TenantID, ActorID: in.ActorID,
		Purpose: in.Purpose, AppID: in.AppID, RequestedSessionID: requestedSession,
		IdempotencyKey: idempotencyKey, QuestionHash: questionHash, TicketSetDigest: ticketSetDigest,
		AgentRunID: agentRunID, State: model.AttachmentConsumeStateInProgress,
		LeaseOwner: leaseOwner, ProcessingStartedAt: now, LastHeartbeatAt: now,
		LeaseExpiresAt: &leaseExpires, CreatedAt: now,
	}
	txErr := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		raced, err := tx.GetAttachmentConsumeRequestByKey(ctx, in.TenantID, in.ActorID, in.Purpose, in.AppID, requestedSession, idempotencyKey)
		if err != nil {
			return err
		}
		if raced != nil {
			return errAlready
		}
		if err := tx.CreateAttachmentConsumeRequest(ctx, record); err != nil {
			return err
		}
		for index, row := range rows {
			if reusedRows[index] {
				continue
			}
			affected, err := tx.ConsumeAttachmentTicket(ctx, row.TicketID, consumeID, agentRunID, now)
			if err != nil {
				return err
			}
			if affected != 1 {
				return errConflict
			}
		}
		return nil
	})
	if txErr != nil {
		// A concurrent request with the same key can win between the pre-check
		// and the insert. The unique constraint is the authoritative race
		// arbiter even when GORM error translation is disabled, so map the
		// driver-specific duplicate error back onto the documented replay /
		// in-progress contract instead of leaking a 500.
		if errors.Is(txErr, errAlready) || isAttachmentUniqueConflict(txErr) {
			raced, err := s.Store.GetAttachmentConsumeRequestByKey(ctx, in.TenantID, in.ActorID, in.Purpose, in.AppID, requestedSession, idempotencyKey)
			if err != nil {
				return nil, err
			}
			if raced != nil {
				return s.replayOrConflictAttachmentConsume(ctx, raced, in, explicitAgentRunID, questionHash, ticketSetDigest)
			}
			return nil, httperr.New(409, httperr.CodeAttachmentInProgress, "attachment request is already in progress")
		}
		if errors.Is(txErr, errConflict) {
			return nil, httperr.New(409, httperr.CodeAttachmentReferenceConsumed, "attachment reference was already consumed by another request")
		}
		return nil, txErr
	}
	for index, row := range rows {
		if reusedRows[index] {
			continue
		}
		detail, _ := json.Marshal(map[string]interface{}{
			"ticket_id": row.TicketID, "file_id": row.FileID, "consume_id": consumeID,
			"purpose": in.Purpose, "app_id": in.AppID, "state": model.AttachmentTicketStateConsumed,
		})
		_ = s.RecordAudit(ctx, &model.AuditLog{
			TenantID: in.TenantID, UserID: in.ActorID, Action: "attachment.consume",
			Resource: "attachment_ticket", ResourceID: row.TicketID, DetailJSON: string(detail), Result: "SUCCESS",
		})
	}
	guard := &AttachmentConsumeGuard{
		svc: s, ConsumeID: consumeID, LeaseOwner: leaseOwner, AgentRunID: agentRunID, Files: resolved,
		Sources: sources, input: in,
	}
	guard.startLeaseHeartbeat(ctx)
	return guard, nil
}

// attachmentExtractionSendable keeps the sendable extraction-state closed set
// in one place; no other state can be referenced by a completion request.
func attachmentExtractionSendable(state string) bool {
	return state == model.AttachmentExtractionExtracted || state == model.AttachmentExtractionPartial
}

func attachmentProviderFile(row *model.AttachmentTicket) map[string]interface{} {
	var meta map[string]interface{}
	_ = json.Unmarshal([]byte(row.FileMetaJSON), &meta)
	file := map[string]interface{}{"id": row.FileID}
	for _, key := range []string{"created_by", "name", "size", "extension", "mime_type"} {
		if value, ok := meta[key]; ok {
			file[key] = value
		}
	}
	return file
}

func attachmentEvidenceSource(row *model.AttachmentTicket, ticket string, in AttachmentConsumeInput) DataScopeTurnEvidenceSource {
	var meta map[string]interface{}
	_ = json.Unmarshal([]byte(row.FileMetaJSON), &meta)
	src := DataScopeTurnEvidenceSource{
		Kind: TurnEvidenceSourceAttachment, FileID: row.FileID,
		TicketDigest: turnEvidenceHashHex(ticket),
		// The evidence owner is the X actor that owns the ticket, never the
		// upstream RAGFlow file creator id stored in FileMetaJSON (which is a
		// different identity namespace and made every continuation fail 41314).
		CreatedBy:   row.ActorID,
		AssistantID: in.AppID, SessionID: strings.TrimSpace(in.SessionID), Status: "consumed",
	}
	if name, ok := meta["name"].(string); ok {
		src.Filename = name
	}
	expires := row.ExpiresAt.UTC()
	src.ExpiresAt = &expires
	return src
}

func (s *Service) replayOrConflictAttachmentConsume(ctx context.Context, existing *model.AttachmentConsumeRequest, in AttachmentConsumeInput, explicitAgentRunID, questionHash, ticketSetDigest string) (*AttachmentConsumeGuard, error) {
	if existing.QuestionHash != questionHash || existing.TicketSetDigest != ticketSetDigest {
		return nil, httperr.New(409, httperr.CodeAttachmentKeyConflict, "attachment idempotency key conflicts with a different request")
	}
	if existing.Purpose == model.AttachmentPurposeAgent && explicitAgentRunID != "" && existing.AgentRunID != explicitAgentRunID {
		return nil, httperr.New(409, httperr.CodeAttachmentKeyConflict, "attachment idempotency key conflicts with a different request")
	}
	switch existing.State {
	case model.AttachmentConsumeStateSucceeded:
		now := time.Now().UTC()
		if existing.ResultExpiresAt != nil && !existing.ResultExpiresAt.After(now) {
			return nil, httperr.New(403, httperr.CodeAttachmentSnapshotExpired, "attachment result snapshot has expired")
		}
		snapshot, err := s.Store.GetAttachmentResultSnapshot(ctx, existing.ResultRef)
		if err != nil {
			return nil, err
		}
		if snapshot == nil || !snapshot.ExpiresAt.After(now) {
			return nil, httperr.New(403, httperr.CodeAttachmentSnapshotExpired, "attachment result snapshot has expired")
		}
		if err := s.validateAttachmentReplaySnapshot(ctx, existing, snapshot); err != nil {
			return nil, err
		}
		return &AttachmentConsumeGuard{
			svc: s, ConsumeID: existing.ConsumeID, AgentRunID: existing.AgentRunID,
			ReplayJSON: []byte(snapshot.ResultJSON), Replayed: true, input: in,
		}, nil
	case model.AttachmentConsumeStateInProgress:
		return nil, httperr.New(409, httperr.CodeAttachmentInProgress, "attachment request is already in progress")
	default:
		return nil, httperr.New(409, httperr.CodeAttachmentPreviouslyFailed, "attachment request previously failed; retry with a new upload and request key")
	}
}

// validateAttachmentReplaySnapshot rechecks current authorization over the
// persisted evidence sources before a replay may return the stored result. A
// tampered snapshot or a source whose dataset access was revoked fails closed.
func (s *Service) validateAttachmentReplaySnapshot(ctx context.Context, existing *model.AttachmentConsumeRequest, snapshot *model.AttachmentResultSnapshot) error {
	if snapshot.TenantID != existing.TenantID || snapshot.ActorID != existing.ActorID ||
		snapshot.Purpose != existing.Purpose || snapshot.AppID != existing.AppID ||
		snapshot.ConsumeID != existing.ConsumeID ||
		strings.TrimSpace(snapshot.SessionID) != strings.TrimSpace(existing.RequestedSessionID) ||
		snapshot.ResultDigest != sha256BytesHex([]byte(snapshot.ResultJSON)) {
		return httperr.New(403, httperr.CodeAttachmentSnapshotUnreplayable, "attachment result snapshot is not replayable")
	}
	if strings.TrimSpace(snapshot.EvidenceSourcesJS) == "" {
		return nil
	}
	var sources []DataScopeTurnEvidenceSource
	if err := json.Unmarshal([]byte(snapshot.EvidenceSourcesJS), &sources); err != nil {
		return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, "turn evidence has no verifiable source chain")
	}
	datasets := make([]string, 0, len(sources))
	seen := map[string]bool{}
	for _, source := range sources {
		datasetID := strings.TrimSpace(source.DatasetID)
		if datasetID != "" && !seen[datasetID] {
			seen[datasetID] = true
			datasets = append(datasets, datasetID)
		}
	}
	if len(datasets) == 0 {
		return nil
	}
	return s.enforceBusinessDatasetDataScope(ctx, existing.TenantID, existing.ActorID, datasets)
}

// Complete persists the model result then releases the lease. The snapshot is
// written in the same transaction as the succeeded transition.
func (g *AttachmentConsumeGuard) Complete(ctx context.Context, result interface{}) error {
	if g == nil || g.Replayed {
		return nil
	}
	g.stopLeaseHeartbeat()
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	resultID := id.New()
	expires := now.Add(attachmentResultSnapshotTTL)
	sourcesJSON, _ := json.Marshal(g.Sources)
	snapshot := &model.AttachmentResultSnapshot{
		ResultID: resultID, TenantID: g.input.TenantID, ActorID: g.input.ActorID,
		Purpose: g.input.Purpose, AppID: g.input.AppID, SessionID: g.input.SessionID,
		ConsumeID: g.ConsumeID, ResultJSON: string(payload), ResultDigest: sha256BytesHex(payload),
		EvidenceSourcesJS: string(sourcesJSON), ExpiresAt: expires, CreatedAt: now,
	}
	lostLease := errors.New("attachment consume lease lost")
	err = g.svc.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.CreateAttachmentResultSnapshot(ctx, snapshot); err != nil {
			return err
		}
		affected, err := tx.CompleteAttachmentConsumeSuccess(ctx, g.ConsumeID, g.LeaseOwner, resultID, expires, now)
		if err != nil {
			return err
		}
		if affected != 1 {
			return lostLease
		}
		return nil
	})
	if errors.Is(err, lostLease) {
		return httperr.New(409, httperr.CodeAttachmentLeaseLost, "attachment consume lease was lost")
	}
	return err
}

// Fail records that the model call failed. The ticket stays consumed so a
// retry requires a fresh upload and ticket, never resurrecting the old one.
func (g *AttachmentConsumeGuard) Fail(ctx context.Context, failureCode string) {
	if g == nil || g.Replayed {
		return
	}
	g.stopLeaseHeartbeat()
	if strings.TrimSpace(failureCode) == "" {
		failureCode = "model_failed"
	}
	_, _ = g.svc.Store.CompleteAttachmentConsumeFailure(ctx, g.ConsumeID, g.LeaseOwner, failureCode, time.Now().UTC())
}

// isAttachmentUniqueConflict normalizes the database duplicate-key signal
// without relying on GORM TranslateError, matching the existing repository /
// connector convention: PostgreSQL 23505, MySQL 1062 and SQLite's UNIQUE
// constraint text all mean the attachment consume key already exists.
func isAttachmentUniqueConflict(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") ||
		strings.Contains(msg, "duplicate") ||
		strings.Contains(msg, "23505") ||
		strings.Contains(msg, "1062") ||
		strings.Contains(msg, "constraint failed")
}

type attachmentStreamReplay struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        []byte `json:"body"`
}

type attachmentReplayWriter struct {
	w   interface{ Write([]byte) (int, error) }
	buf []byte
}

func newAttachmentReplayWriter(w interface{ Write([]byte) (int, error) }) *attachmentReplayWriter {
	return &attachmentReplayWriter{w: w}
}

func (r *attachmentReplayWriter) Write(p []byte) (int, error) {
	n, err := r.w.Write(p)
	if n > 0 {
		r.buf = append(r.buf, p[:n]...)
	}
	return n, err
}

func (r *attachmentReplayWriter) Bytes() []byte { return r.buf }

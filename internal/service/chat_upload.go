package service

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

const maxChatAttachmentBytes = 20 << 20 // 20MB

// AttachmentUploadInput carries the target application context that must be
// authorized before any upload bytes are sent upstream (doc/develop/448 §3.2).
type AttachmentUploadInput struct {
	TenantID  string
	ActorID   string
	ChatID    string
	AgentID   string
	SessionID string
	Filename  string
	Content   []byte
	RequestID string
}

// AuthorizeChatAttachmentUpload performs the pre-upload application access
// check. Handlers call it before reading the multipart body.
func (s *Service) AuthorizeChatAttachmentUpload(ctx context.Context, tenantID, actorID, chatID, sessionID string) error {
	chatID = strings.TrimSpace(chatID)
	sessionID = strings.TrimSpace(sessionID)
	if chatID == "" {
		return httperr.BadRequest(httperr.CodeAttachmentChatRequired, "chat_id is required for attachment upload")
	}
	if err := s.AuthorizeChatTarget(ctx, &model.APIKey{TenantID: tenantID, UserID: actorID}, chatID, sessionID); err != nil {
		return err
	}
	return s.enforceAttachmentSensitivityCeiling(ctx, tenantID, model.AttachmentPurposeChat, chatID)
}

// AuthorizeAgentAttachmentUpload performs the pre-upload application access
// check for an agent attachment.
func (s *Service) AuthorizeAgentAttachmentUpload(ctx context.Context, tenantID, actorID, agentID string) error {
	if agentID == "" {
		return httperr.BadRequest(httperr.CodeAttachmentAgentRequired, "agent_id is required for attachment upload")
	}
	agent, err := s.Store.GetAgentShadow(ctx, tenantID, agentID, false)
	if err != nil {
		return err
	}
	if agent == nil {
		return httperr.NotFound("agent not found")
	}
	if agent.Status != "" && agent.Status != model.TenantStatusActive {
		return httperr.Forbidden("agent is not active")
	}
	if err := s.enforceAssistantDataScopeByID(ctx, tenantID, actorID, agentID); err != nil {
		return err
	}
	// Resolve the live canvas before the sensitivity ceiling so a vanished or
	// unreachable canvas keeps its route-level 404/502 semantics; no upload has
	// happened yet, and an existing canvas still goes through the fail-closed
	// sensitivity check below.
	live, err := s.RAGFlow.GetAgent(ctx, agentID)
	if err != nil {
		if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
			return gone
		}
		return httperr.New(502, 50292, "ragflow upload agent file failed")
	}
	if live == nil {
		return httperr.New(502, 50292, "ragflow upload agent file failed")
	}
	var datasetIDs []string
	collectionEgressDatasetIDs(map[string]any(live.Dsl), &datasetIDs)
	return s.enforceAttachmentSensitivityForDatasets(ctx, tenantID, datasetIDs)
}

// UploadChatFile authorizes the target chat, validates and extracts the
// attachment, uploads it to the engine, then persists a G2 attachment ticket.
func (s *Service) UploadChatFile(ctx context.Context, in AttachmentUploadInput) (*ragflow.UploadedFile, error) {
	in.ChatID = strings.TrimSpace(in.ChatID)
	in.SessionID = strings.TrimSpace(in.SessionID)
	if err := s.AuthorizeChatAttachmentUpload(ctx, in.TenantID, in.ActorID, in.ChatID, in.SessionID); err != nil {
		return nil, err
	}
	return s.uploadAttachment(ctx, in, model.AttachmentPurposeChat)
}

// UploadAgentFile uploads a temporary attachment bound to an agent and issues a
// G2 signed, server-tracked ticket (doc/develop/448 §3.2).
func (s *Service) UploadAgentFile(ctx context.Context, tenantID, agentID, userID, filename string, content []byte) (*ragflow.UploadedFile, error) {
	if err := s.AuthorizeAgentAttachmentUpload(ctx, tenantID, userID, agentID); err != nil {
		return nil, err
	}
	return s.uploadAttachment(ctx, AttachmentUploadInput{
		TenantID: tenantID, ActorID: userID, AgentID: agentID,
		Filename: filename, Content: content,
	}, model.AttachmentPurposeAgent)
}

func (s *Service) uploadAttachment(ctx context.Context, in AttachmentUploadInput, purpose string) (*ragflow.UploadedFile, error) {
	filename := in.Filename
	if err := validateAttachmentBasics(filename, in.Content); err != nil {
		return nil, err
	}
	analysis := analyzeAttachmentText(filename, in.Content)
	if err := attachmentExtractionError(analysis.State, filename); err != nil {
		return nil, err
	}
	// Preflight the durable compensation spool before touching upstream. If we
	// cannot leave an out-of-DB trace, we must not create an orphaned blob.
	if err := s.ensureAttachmentSpool(); err != nil {
		return nil, httperr.New(503, httperr.CodeAttachmentCompensationUnavailable, "attachment compensation channel is unavailable")
	}

	var uploaded *ragflow.UploadedFile
	var err error
	if purpose == model.AttachmentPurposeChat {
		uploaded, err = s.RAGFlow.UploadChatFile(ctx, filename, in.Content)
		if err != nil {
			return nil, httperr.New(502, 50232, "ragflow upload chat file failed")
		}
	} else {
		uploaded, err = s.RAGFlow.UploadAgentFile(ctx, in.AgentID, filename, in.Content)
		if err != nil {
			if gone := agentUpstreamGone(err, "agent not found"); gone != nil {
				return nil, gone
			}
			return nil, httperr.New(502, 50292, "ragflow upload agent file failed")
		}
	}
	// Upstream returns only a stored-file descriptor (no extracted text, state,
	// digest or version; doc/develop/456 §2.1), so X-side extraction is the only
	// authoritative state and is bound into the ticket and consume checks below.
	uploaded.Content = analysis.Text
	uploaded.ExtractionState = analysis.State
	uploaded.ExtractionDigest = analysis.Digest
	uploaded.ExtractionVersion = analysis.Version
	if err := s.issueAttachmentTicket(ctx, uploaded, analysis, in, purpose); err != nil {
		return nil, err
	}
	return uploaded, nil
}

func validateAttachmentBasics(filename string, content []byte) error {
	if strings.TrimSpace(filename) == "" {
		return httperr.BadRequest(httperr.CodeAttachmentFilenameRequired, "filename is required")
	}
	if len(content) == 0 {
		return httperr.BadRequest(httperr.CodeAttachmentFileEmpty, "file is empty")
	}
	if len(content) > maxChatAttachmentBytes {
		return httperr.BadRequest(httperr.CodeAttachmentTooLarge, "too_large: file too large (max 20MB)")
	}
	ext := lowerExt(filename)
	if !allowedAttachmentExts[ext] {
		return httperr.BadRequest(httperr.CodeAttachmentUnsupportedType, "unsupported_type: unsupported file type: "+ext)
	}
	return nil
}

func attachmentExtractionError(state, filename string) error {
	switch state {
	case model.AttachmentExtractionExtracted, model.AttachmentExtractionPartial:
		return nil
	case model.AttachmentExtractionUnsupported:
		return httperr.BadRequest(httperr.CodeAttachmentUnsupportedType, "unsupported_type: unsupported file type: "+lowerExt(filename))
	case model.AttachmentExtractionTooLarge:
		return httperr.BadRequest(httperr.CodeAttachmentTooLarge, "too_large: file too large (max 20MB)")
	case model.AttachmentExtractionNoUsableText:
		return httperr.BadRequest(httperr.CodeAttachmentNoUsableText, "no_usable_text: attachment contains no extractable text")
	default:
		return httperr.BadRequest(httperr.CodeAttachmentExtractionFailed, "corrupt: attachment cannot be extracted")
	}
}

func lowerExt(filename string) string {
	return strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
}

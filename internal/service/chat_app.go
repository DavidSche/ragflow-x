package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/sseutil"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// chatAttachmentReferences resolves the authoritative attachment reference list
// from the two shapes clients use. Upstream only reads files nested on the last
// user message when a request carries messages, while some API callers still
// send top-level files; accept either, reject both, and let the guard replace
// them with authoritative descriptors before the provider call.
func chatAttachmentReferences(messages []ragflow.Message, topFiles []map[string]interface{}) ([]map[string]interface{}, error) {
	userIndex := lastUserMessageIndex(messages)
	if userIndex < 0 {
		if len(topFiles) > 0 {
			return nil, httperr.BadRequest(httperr.CodeAttachmentReferenceInvalid, "files require a user message")
		}
		return nil, nil
	}
	nested := messages[userIndex].Files
	if len(nested) > 0 && len(topFiles) > 0 {
		return nil, httperr.BadRequest(httperr.CodeAttachmentReferenceInvalid, "files must be provided either at the top level or on the last user message, not both")
	}
	if len(nested) > 0 {
		return nested, nil
	}
	return topFiles, nil
}

func lastUserMessageIndex(messages []ragflow.Message) int {
	for index := len(messages) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(messages[index].Role), "user") {
			return index
		}
	}
	return -1
}

// stripChatAttachmentFiles removes every client-supplied descriptor before the
// request is rebuilt from ticket-backed metadata, so raw file ids or forged
// fields can never ride along on an earlier message or a nested message.
func stripChatAttachmentFiles(messages []ragflow.Message) []ragflow.Message {
	out := append([]ragflow.Message(nil), messages...)
	for index := range out {
		out[index].Files = nil
	}
	return out
}

// attachChatAttachmentFiles places the guard-returned descriptors on the last
// user message, which is where upstream stores them and later removes uploads
// from when the session is deleted.
func attachChatAttachmentFiles(messages []ragflow.Message, files []map[string]interface{}) []ragflow.Message {
	if len(files) == 0 {
		return messages
	}
	index := lastUserMessageIndex(messages)
	if index < 0 {
		return messages
	}
	out := append([]ragflow.Message(nil), messages...)
	out[index].Files = append([]map[string]interface{}(nil), files...)
	return out
}

// ResolveChatTarget reads the optional chat_id/session_id extension fields from
// an OpenAI-compatible request body. An empty chatID means the request targets
// the classic model-route gateway path.
func (s *Service) ResolveChatTarget(rawReq []byte) (chatID, sessionID string) {
	var b struct {
		ChatID    string `json:"chat_id"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(rawReq, &b)
	return b.ChatID, b.SessionID
}

// AuthorizeChatTarget verifies that an API key may invoke the requested chat
// and, when supplied, session. Chat Shadow is the platform's tenant ownership
// record; RAGFlow remains the engine and must never be trusted to make this
// decision for callers holding a tenant-scoped API key.
func (s *Service) AuthorizeChatTarget(ctx context.Context, key *model.APIKey, chatID, sessionID string) error {
	chat, err := s.getOwnedChat(ctx, key.TenantID, chatID, false)
	if err != nil {
		return httperr.New(502, 50232, "chat authorization lookup failed")
	}
	if chat == nil || chat.Status != model.TenantStatusActive {
		return httperr.NotFound("chat not found")
	}
	if sessionID != "" {
		if _, err := s.RAGFlow.GetChatSession(ctx, chatID, sessionID); err != nil {
			return httperr.NotFound("chat session not found")
		}
	}
	if _, err := s.enforceBusinessTargetByID(ctx, key.TenantID, key.UserID, "chat", chatID); err != nil {
		return err
	}
	return nil
}

// ChatAppCompletion forwards a non-streaming request to a RAGFlow chat
// assistant (retrieval-backed via the engine) and meters the usage into both
// the daily aggregate and the per-request cost detail.
func (s *Service) ChatAppCompletion(ctx context.Context, key *model.APIKey, chatID, sessionID string, rawReq []byte, requestID string) (*ChatCompletionResult, error) {
	if err := s.AuthorizeChatTarget(ctx, key, chatID, sessionID); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	var req ragflow.CompletionRequest
	if err := json.Unmarshal(rawReq, &req); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, httperr.BadRequest(40060, "invalid request body")
	}
	req.ChatID = chatID
	req.SessionID = sessionID
	req.Stream = false
	startedAt := time.Now()
	question := lastUserQuestion(req.Messages)
	datasetIDs, err := s.currentBusinessTargetDatasetIDs(ctx, key.TenantID, "chat", chatID)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	if err := s.verifyBusinessTurnContinuation(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, datasetIDs); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}

	decision, err := s.AuthorizeConversationContext(ctx, key.TenantID, key.UserID, ConversationContextAuthorizationInput{
		ActorID: key.UserID, RequestID: requestID, RequestKind: model.ContextDecisionChat, TargetKind: "chat",
		AssistantID: chatID, SessionID: sessionID, Query: question,
	})
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	memoryMessages, err := s.CollectPreModelMemoryContext(
		ctx, key.TenantID, key.UserID, question, decision,
	)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	req.Messages = applyPreModelMemoryContext(req.Messages, memoryMessages)
	// A14: an optional `report_context` attaches the report the user is reading to
	// this turn. Resolved server-side (the client sends three keys), authorized with
	// the report's own read predicate, and prepended as data — not instructions.
	followUp, err := s.buildReportFollowUpForTurn(ctx, key, rawReq)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	req.Messages = applyReportFollowUpContext(req.Messages, followUp)

	// Retrieval-layer metadata pushdown (doc/123 §8.1): the evidence rides
	// into the projection regardless of pushdown success.
	pushdown := s.applyChatPushdownForChat(ctx, key.TenantID, chatID, &req)
	// Grading-driven routing (doc/develop/419 row 11): the sensitivity of the
	// datasets the chat reads decides the model alias and the depth caps. An
	// egress refusal stops the request here, before any token is spent.
	routing := s.applyChatSensitivityRouting(ctx, key.TenantID, chatID, &req)
	if err := RoutingRefusalError(routing); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	// Independent egress admission gate (doc/develop/434 F4-01): runs after
	// sensitivity routing (which only picks a model/depth) and before any
	// provider request. A refusal is a real 403 + 42262, never a stream frame.
	if shadow, sErr := s.Store.GetChatShadow(ctx, key.TenantID, chatID, false); sErr == nil && shadow != nil {
		if err := s.EnforceRetrievalControls(ctx, key.TenantID, egressGateDatasetIDs(shadow.DatasetIDs)); err != nil {
			s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
			return nil, err
		}
	}
	if err := s.EnforceEgressGate(ctx, s.chatEgressGateInput(ctx, key.TenantID, key.UserID, chatID, requestID, routing.ModelAlias)); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	attachmentRefs, refErr := chatAttachmentReferences(req.Messages, req.Files)
	if refErr != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, refErr
	}
	req.Messages = stripChatAttachmentFiles(req.Messages)
	req.Files = nil
	attachmentGuard, err := s.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: key.TenantID, ActorID: key.UserID, Purpose: model.AttachmentPurposeChat,
		AppID: chatID, SessionID: sessionID, Question: question, Files: attachmentRefs,
	})
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	if attachmentGuard != nil {
		if attachmentGuard.Replayed {
			s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
			var replay ChatCompletionResult
			if err := json.Unmarshal(attachmentGuard.ReplayJSON, &replay); err != nil {
				return nil, err
			}
			return &replay, nil
		}
		req.Files = attachmentGuard.Files
	}
	req.Messages = applyUntrustedAttachmentContext(req.Messages, req.Files)
	if len(req.Files) > 0 {
		req.Messages = attachChatAttachmentFiles(req.Messages, req.Files)
		req.Files = nil
	}
	turnSources, sourceErr := s.buildPreModelMemorySources(ctx, key.TenantID, key.UserID, chatID, decision, memoryMessages)
	if sourceErr != nil {
		attachmentGuard.Fail(ctx, "pre_model_memory_unverifiable")
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, sourceErr
	}
	if followSrc := s.reportFollowUpEvidenceSource(followUp); followSrc != nil {
		turnSources = append(turnSources, *followSrc)
	}
	if attachmentGuard != nil {
		turnSources = append(turnSources, attachmentGuard.Sources...)
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough, Sources: turnSources,
	}); err != nil {
		attachmentGuard.Fail(ctx, "turn_evidence_unverifiable")
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return nil, err
	}
	resp, err := s.RAGFlow.ChatCompletion(ctx, chatID, req)
	if err != nil {
		attachmentGuard.Fail(ctx, "chat_completion_failed")
		notify.Emit(ctx, notify.Event{
			Title: "ragflow chat completion failed", Severity: "error", TenantID: key.TenantID,
			Resource: "chat", Type: "provider_error", ResourceID: chatID, Detail: err.Error(),
		})
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		failEvent := knowledgeEvent(key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, "", 0, 0, 0, time.Since(startedAt).Milliseconds())
		applyKnowledgeEventDatasetAttribution(failEvent, datasetIDs, nil, datasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
		s.recordKnowledgeEvent(ctx, failEvent)
		s.recordFailedAnswerDelivery(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, "", err.Error(), model.AttributionSourceActor)
		return nil, httperr.New(502, 50230, "ragflow chat completion failed")
	}
	for index := range resp.Choices {
		resp.Choices[index].Message.Content = visibleRAGFlowAnswer(resp.Choices[index].Message.Content)
	}
	resp.Answer = visibleRAGFlowAnswer(resp.Answer)
	body, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	// The readable half of the grading-routing criterion (doc/develop/419 row
	// 11): the caller sees which sensitivity level decided this answer's model
	// and depth, and the reason. Without a rule the note still says so — a
	// silent "no rule" is indistinguishable from "the rule did nothing".
	body = attachRoutingNote(body, routing)
	tIn, tOut := completionUsage(resp)
	modelName := chatID
	if resp.Model != "" {
		modelName = resp.Model
	}
	s.meterChat(ctx, key, chatID, modelName, sessionID, tIn, tOut, requestID)
	answer := ""
	if resp != nil && len(resp.Choices) > 0 {
		answer = resp.Choices[0].Message.Content
	}
	citedDatasetIDs, citedCompleteness := s.recordCitationReferencesForDatasets(ctx, key.TenantID, chatID, sessionID, requestID, datasetIDs, resp.Reference)
	turnEvent := knowledgeEvent(key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, answer, citationCountFromMaps(resp.Reference), tIn, tOut, time.Since(startedAt).Milliseconds())
	applyKnowledgeEventDatasetAttribution(turnEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	s.attachAnswerabilityClaim(turnEvent, answer, resp.Reference)
	applyReferenceMetrics(turnEvent, resp.Reference)
	s.recordKnowledgeEvent(ctx, turnEvent)
	citations := citationsFromProviderReferences(resp.Reference)
	s.recordAnswerDeliveryWithPushdown(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, answer, citations, pushdown, routing, model.AttributionSourceActor)
	s.bumpChatCount(ctx, chatID)
	s.FinalizeGatewayQuotaWithBucket(ctx, key, requestID, tIn+tOut)
	result := &ChatCompletionResult{Status: 200, Body: body}
	attachmentGuard.BindCitationSources(citations)
	if err := attachmentGuard.Complete(ctx, result); err != nil {
		return nil, err
	}
	return result, nil
}

// StreamChatAppCompletion streams a request to a RAGFlow chat assistant,
// passing the engine's SSE through unchanged while best-effort metering token
// usage from any OpenAI-style data blocks it contains.
func (s *Service) StreamChatAppCompletion(ctx context.Context, key *model.APIKey, chatID, sessionID string, rawReq []byte, w io.Writer, requestID string) (int, string, error) {
	if err := s.AuthorizeChatTarget(ctx, key, chatID, sessionID); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	var req ragflow.CompletionRequest
	if err := json.Unmarshal(rawReq, &req); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", httperr.BadRequest(40060, "invalid request body")
	}
	req.ChatID = chatID
	req.SessionID = sessionID
	req.Stream = true
	startedAt := time.Now()
	question := lastUserQuestion(req.Messages)
	datasetIDs, err := s.currentBusinessTargetDatasetIDs(ctx, key.TenantID, "chat", chatID)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	if err := s.verifyBusinessTurnContinuation(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, datasetIDs); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}

	decision, err := s.AuthorizeConversationContext(ctx, key.TenantID, key.UserID, ConversationContextAuthorizationInput{
		ActorID: key.UserID, RequestID: requestID, RequestKind: model.ContextDecisionChat, TargetKind: "chat",
		AssistantID: chatID, SessionID: sessionID, Query: question,
	})
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	memoryMessages, err := s.CollectPreModelMemoryContext(
		ctx, key.TenantID, key.UserID, question, decision,
	)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	req.Messages = applyPreModelMemoryContext(req.Messages, memoryMessages)
	// A14, stream half: the same attachment as the non-streaming path, resolved
	// before the first byte is written so a refusal is a real HTTP status rather than
	// an error frame inside a 200 SSE stream.
	followUp, err := s.buildReportFollowUpForTurn(ctx, key, rawReq)
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	req.Messages = applyReportFollowUpContext(req.Messages, followUp)

	pushdown := s.applyChatPushdownForChat(ctx, key.TenantID, chatID, &req)
	// The same grading rule on the stream half: the depth caps travel with the
	// request and an egress refusal is a real HTTP status, not a frame in a 200.
	routing := s.applyChatSensitivityRouting(ctx, key.TenantID, chatID, &req)
	if err := RoutingRefusalError(routing); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	if shadow, sErr := s.Store.GetChatShadow(ctx, key.TenantID, chatID, false); sErr == nil && shadow != nil {
		if err := s.EnforceRetrievalControls(ctx, key.TenantID, egressGateDatasetIDs(shadow.DatasetIDs)); err != nil {
			s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
			return 0, "", err
		}
	}
	if err := s.EnforceEgressGate(ctx, s.chatEgressGateInput(ctx, key.TenantID, key.UserID, chatID, requestID, routing.ModelAlias)); err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	attachmentRefs, refErr := chatAttachmentReferences(req.Messages, req.Files)
	if refErr != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", refErr
	}
	req.Messages = stripChatAttachmentFiles(req.Messages)
	req.Files = nil
	attachmentGuard, err := s.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: key.TenantID, ActorID: key.UserID, Purpose: model.AttachmentPurposeChat,
		AppID: chatID, SessionID: sessionID, Question: question, Files: attachmentRefs,
	})
	if err != nil {
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}
	if attachmentGuard != nil {
		if attachmentGuard.Replayed {
			s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
			var replay attachmentStreamReplay
			if err := json.Unmarshal(attachmentGuard.ReplayJSON, &replay); err != nil {
				return 0, "", err
			}
			if _, err := w.Write(replay.Body); err != nil {
				return 0, "", err
			}
			return replay.Status, replay.ContentType, nil
		}
		req.Files = attachmentGuard.Files
	}
	req.Messages = applyUntrustedAttachmentContext(req.Messages, req.Files)
	if len(req.Files) > 0 {
		req.Messages = attachChatAttachmentFiles(req.Messages, req.Files)
		req.Files = nil
	}
	turnSources, sourceErr := s.buildPreModelMemorySources(ctx, key.TenantID, key.UserID, chatID, decision, memoryMessages)
	if sourceErr != nil {
		attachmentGuard.Fail(ctx, "pre_model_memory_unverifiable")
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", sourceErr
	}
	if followSrc := s.reportFollowUpEvidenceSource(followUp); followSrc != nil {
		turnSources = append(turnSources, *followSrc)
	}
	if attachmentGuard != nil {
		turnSources = append(turnSources, attachmentGuard.Sources...)
	}
	if err := s.recordBusinessTurnEvidenceChain(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, datasetIDs, TurnEvidenceExtras{
		Mode: TurnEvidenceModePassthrough, Sources: turnSources,
	}); err != nil {
		attachmentGuard.Fail(ctx, "turn_evidence_unverifiable")
		s.ReleaseGatewayQuotaWithBucket(ctx, key, requestID)
		return 0, "", err
	}

	// The readable routing note on the stream half: an SSE comment frame, which
	// every SSE parser ignores and the client can still read. It is written
	// before the first provider byte for the same reason the refusal above is a
	// real HTTP status — the note describes the decision that already happened.
	if note := streamRoutingComment(routing); note != "" {
		_, _ = w.Write([]byte(note))
	}
	var tIn, tOut int64
	tee := newAttachmentReplayWriter(w)
	capture := &knowledgeOpsStreamCapture{w: tee}
	streamErr := s.RAGFlow.StreamChatCompletion(ctx, chatID, req, capture)
	// Always flush what the provider already produced: a partial delta and the
	// terminal upstream error frame both belong to the client-visible stream.
	flushErr := capture.Flush()
	// From here on nothing is client-visible any more: the answer was either
	// delivered or abandoned, and what remains is bookkeeping that has to be
	// written even when the connection that started it is already gone.
	bookCtx, bookCancel := StreamBookkeepingContext(ctx)
	defer bookCancel()
	ctx = bookCtx
	if streamErr != nil || flushErr != nil || capture.sawError {
		attachmentGuard.Fail(ctx, "chat_stream_failed")
		return 0, "text/event-stream", s.failChatAppStream(ctx, key, chatID, sessionID, requestID, question, capture, startedAt, streamErr, flushErr)
	}
	tIn, tOut = capture.tokensIn, capture.tokensOut
	// Streams do not expose a model name in the passthrough; attribute to the chat.
	s.meterChat(ctx, key, chatID, chatID, sessionID, tIn, tOut, requestID)
	citedDatasetIDs, citedCompleteness := s.recordCitationReferencesForDatasets(ctx, key.TenantID, chatID, sessionID, requestID, datasetIDs, capture.reference)
	streamEvent := knowledgeEvent(key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, capture.answer.String(), int64(capture.citations), tIn, tOut, time.Since(startedAt).Milliseconds())
	applyKnowledgeEventDatasetAttribution(streamEvent, datasetIDs, nil, datasetIDs, citedDatasetIDs, model.AttributionCompletenessUnknown, citedCompleteness)
	s.attachAnswerabilityClaim(streamEvent, capture.answer.String(), capture.reference)
	applyReferenceMetrics(streamEvent, capture.reference)
	s.recordKnowledgeEvent(ctx, streamEvent)
	citations := citationsFromProviderReferences(capture.reference)
	s.recordAnswerDeliveryWithPushdown(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, capture.answer.String(), citations, pushdown, routing, model.AttributionSourceActor)
	s.bumpChatCount(ctx, chatID)
	s.FinalizeGatewayQuotaWithBucket(ctx, key, requestID, tIn+tOut)
	attachmentGuard.BindCitationSources(citations)
	if err := attachmentGuard.Complete(ctx, attachmentStreamReplay{Status: 200, ContentType: "text/event-stream", Body: tee.Bytes()}); err != nil {
		return 0, "", err
	}
	return 200, "text/event-stream", nil
}

// failChatAppStream records a gateway chat stream that did not deliver an
// answer and returns the error the gateway must surface (doc/227 C3.3).
//
// A provider transport error, a write failure and an in-band upstream error
// frame are the same business event: the answer was not delivered, so the answer
// snapshot is written as failed and nothing is metered. They differ only in who
// already told the client - with an in-band frame the upstream did, and the gateway
// must not append a second terminal signal on top of it.
//
// The quota reservation is deliberately *not* settled here (doc/400): only the
// caller knows whether the answer had started. A stream that died before its first
// byte was refused and must be refunded; one that delivered part of an answer spent
// the provider's tokens and is charged for what it delivered. The gateway handler
// holds that knowledge (`newDeferredStreamWriter`), so it owns the settlement -
// refunding here made an aborted stream free, and it made the chat path disagree with
// the model-route passthrough about the same event.
func (s *Service) failChatAppStream(ctx context.Context, key *model.APIKey, chatID, sessionID, requestID, question string, capture *knowledgeOpsStreamCapture, startedAt time.Time, streamErr, flushErr error) error {
	// Detached here as well as at the call site: this function's whole job is
	// writing down a failure, and a failure is exactly when the caller's context
	// is likely to be dead. Depending on the caller to detach first made the
	// record disappear for six real streams on 2026-11-27.
	bookCtx, bookCancel := StreamBookkeepingContext(ctx)
	defer bookCancel()
	ctx = bookCtx
	cause := streamErr
	if cause == nil {
		cause = flushErr
	}
	if cause == nil {
		cause = errUpstreamStreamError
	}
	detail := cause.Error()
	if capture.streamError != "" {
		detail = capture.streamError
	}
	notify.Emit(ctx, notify.Event{
		Title: "ragflow stream chat completion failed", Severity: "error", TenantID: key.TenantID,
		Resource: "chat", Type: "provider_error", ResourceID: chatID, Detail: detail,
	})
	failEvent := knowledgeEvent(key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, "", 0, capture.tokensIn, capture.tokensOut, time.Since(startedAt).Milliseconds())
	failDatasetIDs, _ := s.currentBusinessTargetDatasetIDs(ctx, key.TenantID, "chat", chatID)
	applyKnowledgeEventDatasetAttribution(failEvent, failDatasetIDs, nil, failDatasetIDs, nil, model.AttributionCompletenessUnknown, model.AttributionCompletenessComplete)
	s.recordKnowledgeEvent(ctx, failEvent)
	s.recordFailedAnswerDelivery(ctx, key.TenantID, key.UserID, "chat", chatID, sessionID, requestID, question, capture.answer.String(), detail, model.AttributionSourceActor)
	failure := httperr.New(502, 50231, "ragflow stream chat completion failed")
	if capture.sawError {
		return reportedStreamFailure(failure)
	}
	return failure
}

// describeStreamError renders the provider's in-band error object for operator
// evidence, so a failed delivery snapshot keeps the upstream cause instead of a
// generic "stream failed" string.
func describeStreamError(raw any) string {
	if object, ok := raw.(map[string]any); ok {
		message, _ := object["message"].(string)
		if message == "" {
			message, _ = object["msg"].(string)
		}
		if code, ok := object["code"]; ok && message != "" {
			return fmt.Sprintf("%s (code %v)", message, code)
		}
		if message != "" {
			return message
		}
	}
	if message, ok := raw.(string); ok && message != "" {
		return message
	}
	return ""
}

// meterChat records a chat-app request into the daily aggregate and the
// per-request cost detail, scoped to the key's tenant/user. The write goes through
// GatewayMetering, which persists the intent first (doc/304 §4 E147): a served
// request whose books failed is recoverable instead of a rotated-away log line.
func (s *Service) meterChat(ctx context.Context, key *model.APIKey, chatID, modelName, sessionID string, tIn, tOut int64, requestID string) {
	s.GatewayMetering(ctx, &model.MeteringIntent{
		TenantID: key.TenantID, UserID: key.UserID, AttributionSource: model.AttributionSourceActor,
		KeyID: key.ID, RequestID: requestID,
		Date: time.Now().UTC().Format("2006-01-02"), TokensIn: tIn, TokensOut: tOut, Requests: 1,
		ChatID: chatID, Model: modelName, Scenario: "chat", SessionID: sessionID,
		EstimatedCost: (float64(tIn) + float64(tOut)) / 1000 * s.EstimatedCostPer1K,
		Estimated:     tIn+tOut == 0,
	})
}

func completionUsage(resp *ragflow.CompletionResponse) (int64, int64) {
	if resp == nil || resp.Usage == nil {
		return 0, 0
	}
	return resp.Usage.PromptTokens, resp.Usage.CompletionTokens
}

// knowledgeOpsStreamCapture suppresses provider thinking output while
// accumulating visible content, references and token usage for the quality ledger.
type knowledgeOpsStreamCapture struct {
	w           io.Writer
	answer      strings.Builder
	citations   int
	reference   []map[string]interface{}
	tokensIn    int64
	tokensOut   int64
	sawError    bool
	streamError string
	thinking    bool
	pending     []byte
}

func (c *knowledgeOpsStreamCapture) Write(p []byte) (int, error) {
	c.pending = append(c.pending, p...)
	for {
		index := bytes.IndexByte(c.pending, '\n')
		if index < 0 {
			break
		}
		line := string(c.pending[:index])
		c.pending = c.pending[index+1:]
		if err := c.writeLine(line); err != nil {
			return 0, err
		}
	}
	// One flush per provider chunk: the frames belong to the client as they are
	// produced, not when the handler eventually returns.
	c.flush()
	return len(p), nil
}

// streamFlusher is implemented by the SSE writers that can push a frame to the
// socket (`deferredStreamWriter`, gin's writer, net/http's ResponseRecorder).
// io.Writer is deliberately the service's only contract, so this stays a type
// assertion rather than a required method.
type streamFlusher interface {
	Flush()
}

func (c *knowledgeOpsStreamCapture) flush() {
	if f, ok := c.w.(streamFlusher); ok {
		f.Flush()
	}
}

func (c *knowledgeOpsStreamCapture) writeLine(line string) error {
	_, err := c.w.Write([]byte(c.sanitizeSSELine(line) + "\n"))
	return err
}

func (c *knowledgeOpsStreamCapture) Flush() error {
	if c.thinking {
		c.pending = nil
		return nil
	}
	if len(c.pending) == 0 {
		c.flush()
		return nil
	}
	line := string(c.pending)
	c.pending = nil
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "data:") {
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload != "" && payload != "[DONE]" {
			var frame map[string]any
			if json.Unmarshal([]byte(payload), &frame) != nil {
				return nil
			}
		}
	}
	err := c.writeLine(line)
	c.flush()
	return err
}

func (c *knowledgeOpsStreamCapture) sanitizeSSELine(line string) string {
	sseutil.TrackUsage(line, &c.tokensIn, &c.tokensOut)
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return line
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return line
	}
	var frame map[string]any
	if json.Unmarshal([]byte(payload), &frame) != nil {
		return line
	}
	if rawError, ok := frame["error"]; ok && rawError != nil {
		c.sawError = true
		c.streamError = describeStreamError(rawError)
		return line
	}
	event := frame
	if inner, ok := frame["data"].(map[string]any); ok {
		event = inner
	}
	if c.boolFlag(event, "start_to_think") || c.boolFlag(frame, "start_to_think") {
		c.thinking = true
	}
	if c.boolFlag(event, "end_to_think") || c.boolFlag(frame, "end_to_think") {
		c.thinking = false
	}
	changed := false
	if value, changedContent := c.observeText(event["content"]); changedContent {
		event["content"] = value
		changed = true
	}
	if value, changedAnswer := c.observeText(event["answer"]); changedAnswer {
		event["answer"] = value
		changed = true
	}
	if changedChoice := c.observeChoices(event["choices"]); changedChoice {
		changed = true
	}
	if citations, ok := event["reference"].([]any); ok {
		c.citations = len(citations)
		c.reference = appendCitationObjects(c.reference, citations)
	} else if references, ok := event["references"].([]any); ok {
		c.citations = len(references)
		c.reference = appendCitationObjects(c.reference, references)
	} else if reference, ok := event["reference"].(map[string]any); ok {
		if chunks, ok := reference["chunks"].([]any); ok {
			c.citations = len(chunks)
			c.reference = appendCitationObjects(c.reference, chunks)
		}
	}
	if !changed {
		return line
	}
	sanitized, err := json.Marshal(frame)
	if err != nil {
		return line
	}
	return trimmed[:len(trimmed)-len(payload)] + string(sanitized)
}

func (c *knowledgeOpsStreamCapture) boolFlag(event map[string]any, key string) bool {
	value, ok := event[key].(bool)
	return ok && value
}

func (c *knowledgeOpsStreamCapture) observeChoices(choices any) bool {
	values, ok := choices.([]any)
	if !ok || len(values) == 0 {
		return false
	}
	return c.observeChoice(values[0])
}

func (c *knowledgeOpsStreamCapture) observeChoice(choice any) bool {
	choiceMap, ok := choice.(map[string]any)
	if !ok {
		return false
	}
	delta, ok := choiceMap["delta"].(map[string]any)
	if !ok {
		delta, ok = choiceMap["message"].(map[string]any)
		if !ok {
			return false
		}
	}
	if value, changed := c.observeText(delta["content"]); changed {
		delta["content"] = value
		return true
	}
	return false
}

func (c *knowledgeOpsStreamCapture) observeText(value any) (any, bool) {
	text, ok := value.(string)
	if !ok {
		return value, false
	}
	if c.thinking {
		return "", true
	}
	visible := visibleRAGFlowAnswer(text)
	c.answer.WriteString(visible)
	if visible == text {
		return text, false
	}
	return visible, true
}

func appendCitationObjects(current []map[string]interface{}, values []any) []map[string]interface{} {
	for _, value := range values {
		if citation, ok := value.(map[string]interface{}); ok {
			current = append(current, citation)
		}
	}
	return current
}

// bumpChatCount increments the shadow chat's message counter after a turn.
func (s *Service) bumpChatCount(ctx context.Context, chatID string) {
	_ = s.Store.IncChatMessageCount(ctx, chatID)
}

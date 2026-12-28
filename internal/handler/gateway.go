package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/gateway/contract"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// GatewayChat is the OpenAI-compatible gateway entry point. It authenticates a
// tenant API key and forwards the request either to a RAGFlow chat assistant
// (retrieval-backed; selected by the optional chat_id/session_id extension) or
// to the classic model-route provider. Streaming is passed through as SSE with
// metering and audit.
func (h *Handler) GatewayChat(c *gin.Context) {
	ctx := withDataScopeRiskCapture(c, c.Request.Context())
	requestID := c.GetString("request_id")
	raw := c.GetHeader("Authorization")
	if len(raw) > 7 && raw[:7] == "Bearer " {
		raw = raw[7:]
	}
	key, err := h.Service.ResolveAPIKey(ctx, raw)
	if err != nil {
		response.Err(c, err)
		return
	}
	// The classic chat route resolves its key inline rather than through
	// `resolveGatewayKey`, because its IP-denial audit carries the `chat` resource.
	// It must still advertise the contract version: a caller cannot otherwise tell
	// "this build has no governance block" from "governance is off here", and this is
	// the one route where the governance block is structurally absent (GW-1).
	advertiseGatewayContract(c)
	if err := h.Service.Authorize(ctx, key.UserID, "execute", "chat"); err != nil {
		response.Err(c, err)
		return
	}
	if err := h.Service.AuthorizeAPIKeyIP(key, c.ClientIP()); err != nil {
		h.RecordAudit(ctx, &model.AuditLog{
			TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.ip_denied", Resource: "chat",
			DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: requestID,
		})
		response.Err(c, err)
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.Fail(c, 400, 40000, "invalid request body")
		return
	}

	idempotencyState, ierr := h.Service.BeginGatewayIdempotency(
		ctx, key, c.GetHeader("Idempotency-Key"), c.Request.Method,
		c.Request.URL.RequestURI(), body, requestID,
	)
	if ierr != nil {
		response.Err(c, ierr)
		return
	}
	if idempotencyState.Replayed {
		gatewayIdempotencyReplay(c, idempotencyState)
		return
	}

	// QoS A1: quota preauthorization runs before any provider call. When the
	// key carries a monthly token quota, an over-budget request is rejected
	// with 429 (never forwarded) and the remaining budget is advertised on the
	// response header so clients can pace themselves.
	quota, qerr := h.Service.PreauthorizeGatewayQuotaWithBucket(ctx, key, body, requestID)
	setGatewayQuotaHeaders(c, quota)
	if qerr != nil {
		h.gatewayQuotaFailed(c, ctx, key, quota, "chat", requestID, idempotencyState, qerr)
		return
	}

	settlement := h.trackGatewayQuota(ctx, key, requestID)
	defer settlement.refuse()

	var meta struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &meta)

	chatID, sessionID := h.Service.ResolveChatTarget(body)
	if chatID != "" {
		if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeRoutes, "chat"); err != nil {
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
			response.Err(c, err)
			return
		}
		if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeChatApps, chatID); err != nil {
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
			response.Err(c, err)
			return
		}
		if err := h.Service.AuthorizeChatTarget(ctx, key, chatID, sessionID); err != nil {
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
			response.Err(c, err)
			return
		}
		h.gatewayChatApp(c, ctx, key, chatID, sessionID, body, meta.Stream, requestID, idempotencyState, settlement)
		return
	}
	modelName := gatewayModelName(body)
	if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeModels, modelName); err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeRoutes, "chat"); err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	h.gatewayModelRoute(c, ctx, key, body, meta.Stream, requestID, idempotencyState, settlement)
}

// GatewaySearchApp exposes a controlled Search App execution path for API
// keys. It applies the same production controls as /v1/chat/completions.
func (h *Handler) GatewaySearchApp(c *gin.Context) {
	ctx := withDataScopeRiskCapture(c, c.Request.Context())
	requestID := c.GetString("request_id")
	key, err := h.resolveGatewayKey(c, requestID)
	if err != nil {
		return
	}
	if err := h.authorizeGatewayPath(c, ctx, key, "search-app", "execute", requestID); err != nil {
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.Fail(c, 400, 40000, "invalid request body")
		return
	}
	idempotencyState, ierr := h.Service.BeginGatewayIdempotency(
		ctx, key, c.GetHeader("Idempotency-Key"), c.Request.Method,
		c.Request.URL.RequestURI(), body, requestID,
	)
	if ierr != nil {
		response.Err(c, ierr)
		return
	}
	if idempotencyState.Replayed {
		gatewayIdempotencyReplay(c, idempotencyState)
		return
	}
	quota, qerr := h.Service.PreauthorizeGatewayQuotaWithBucket(ctx, key, body, requestID)
	setGatewayQuotaHeaders(c, quota)
	if qerr != nil {
		h.gatewayQuotaFailed(c, ctx, key, quota, "search-app", requestID, idempotencyState, qerr)
		return
	}
	settlement := h.trackGatewayQuota(ctx, key, requestID)
	defer settlement.refuse()
	var input struct {
		Question string `json:"question"`
		Stream   bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &input); err != nil || strings.TrimSpace(input.Question) == "" {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, "question is required")
		response.Fail(c, 400, 40000, "question is required")
		return
	}
	searchAppID := c.Param("id")
	if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeRoutes, "search-app"); err != nil {
		h.gatewayScopeFailed(c, ctx, key, "search-app", searchAppID, requestID, idempotencyState, err)
		return
	}
	if err := h.Service.AuthorizeGatewaySearchAppTarget(ctx, key, searchAppID); err != nil {
		h.gatewayScopeFailed(c, ctx, key, "search-app", searchAppID, requestID, idempotencyState, err)
		return
	}
	if input.Stream {
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		// doc/394: the 200 is committed by the first byte, not by this line. Every
		// refusal this service can find before it speaks - the assistant is gone
		// (404), the caller does not own it (40305), the upstream is unreachable
		// (50278), the quota ran out (42930) - used to travel as HTTP 200 with a
		// `data: {"error": ...}` frame, so an OpenAI-compatible client could not
		// tell a refused request from a broken answer. Same split as the workbench
		// and chat-app routes (doc/393): the status is the contract, and the error
		// frame stays reserved for a stream that really did start (doc/227 C3.3).
		deferral := newDeferredStreamWriter(c.Writer)
		var captured bytes.Buffer
		stream := newGovernanceStreamWriter(io.MultiWriter(deferral, &captured), requestID)
		if err := h.Service.StreamSearchAppCompletion(ctx, key.TenantID, key.UserID, searchAppID, input.Question, requestID, false, stream); err != nil {
			if !deferral.Committed() {
				// Nothing reached the client: this is a refused request, so the
				// governance writer is dropped unclosed (no frames to release) and the
				// caller gets the ordinary envelope with its own status and code.
				h.gatewayStreamRefused(c, ctx, key, "search-app", searchAppID, requestID, idempotencyState, err)
				return
			}
			// Release the held terminal frame without a governance frame: the caller is
			// about to receive a gateway error, and claiming governance success next to
			// it would be a second, contradictory answer.
			_ = stream.Close(false)
			h.gatewayStreamFailed(c, key, "search-app", searchAppID, requestID, idempotencyState, settlement, captured.Len(), err)
			return
		}
		// Close before Complete so the replayed bytes include the governance frame: a
		// replay must reproduce what the live caller saw, not a shorter stream.
		// The stream is over; the bookkeeping must not inherit the client's
		// connection (doc/316 §十).
		bookCtx, bookCancel := service.StreamBookkeepingContext(ctx)
		defer bookCancel()
		ctx = bookCtx
		_ = stream.Close(true)
		if !deferral.Committed() {
			// A stream that ended without a single frame still owes the client a
			// 200 text/event-stream: "nothing to say" is a decision, not an empty
			// body with no status.
			deferral.commit()
		}
		h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, captured.String())
		settlement.served(h.Service.EstimateGatewayTokens(body) + int64(captured.Len()/2))
		h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.search_app.stream", Resource: "search-app", ResourceID: searchAppID, IP: c.ClientIP(), TraceID: requestID})
		return
	}
	result, err := h.Service.SearchAppCompletion(ctx, key.TenantID, key.UserID, searchAppID, input.Question, requestID, false)
	if err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, "search-app:"+requestID)
	settlement.served(h.Service.EstimateGatewayTokens(body) + int64(len([]rune(result.Answer))/2))
	h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.search_app", Resource: "search-app", ResourceID: searchAppID, IP: c.ClientIP(), TraceID: requestID})
	governance := h.Service.GatewayGovernanceFor(result.Answer, result.Reference)
	setGatewayGovernanceHeaders(c, governance)
	response.OK(c, service.GatewaySearchAppData{Answer: result.Answer, Reference: result.Reference, Governance: governance})
}

// GatewayAgent exposes a controlled Agent completion path for API keys.
func (h *Handler) GatewayAgent(c *gin.Context) {
	ctx := c.Request.Context()
	requestID := c.GetString("request_id")
	key, err := h.resolveGatewayKey(c, requestID)
	if err != nil {
		return
	}
	if err := h.authorizeGatewayPath(c, ctx, key, "agent", "execute", requestID); err != nil {
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.Fail(c, 400, 40000, "invalid request body")
		return
	}
	idempotencyState, ierr := h.Service.BeginGatewayIdempotency(
		ctx, key, c.GetHeader("Idempotency-Key"), c.Request.Method,
		c.Request.URL.RequestURI(), body, requestID,
	)
	if ierr != nil {
		response.Err(c, ierr)
		return
	}
	if idempotencyState.Replayed {
		gatewayIdempotencyReplay(c, idempotencyState)
		return
	}
	quota, qerr := h.Service.PreauthorizeGatewayQuotaWithBucket(ctx, key, body, requestID)
	setGatewayQuotaHeaders(c, quota)
	if qerr != nil {
		h.gatewayQuotaFailed(c, ctx, key, quota, "agent", requestID, idempotencyState, qerr)
		return
	}
	settlement := h.trackGatewayQuota(ctx, key, requestID)
	defer settlement.refuse()
	var input struct {
		SessionID string                   `json:"session_id"`
		Stream    bool                     `json:"stream"`
		Messages  []ragflow.Message        `json:"messages"`
		Files     []map[string]interface{} `json:"files"`
	}
	if err := json.Unmarshal(body, &input); err != nil || len(input.Messages) == 0 {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, "messages are required")
		response.Fail(c, 400, 40000, "messages are required")
		return
	}
	agentID := c.Param("id")
	if err := h.Service.AuthorizeAPIKeyScope(key, service.APIKeyScopeRoutes, "agent"); err != nil {
		h.gatewayScopeFailed(c, ctx, key, "agent", agentID, requestID, idempotencyState, err)
		return
	}
	if err := h.Service.AuthorizeGatewayAgentTarget(ctx, key, agentID); err != nil {
		h.gatewayScopeFailed(c, ctx, key, "agent", agentID, requestID, idempotencyState, err)
		return
	}
	if input.Stream {
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		// doc/394: see gatewaySearchApp. A pipeline canvas answers 400/40162 here,
		// and before this line it answered "200 plus a frame" - the exact shape the
		// conversation centre had to guess at (doc/393 §6).
		deferral := newDeferredStreamWriter(c.Writer)
		var captured bytes.Buffer
		stream := newGovernanceStreamWriter(io.MultiWriter(deferral, &captured), requestID)
		if err := h.Service.StreamAgentChatCompletion(ctx, key.TenantID, agentID, key.UserID, input.Messages, input.Files, requestID, input.SessionID, stream); err != nil {
			if !deferral.Committed() {
				h.gatewayStreamRefused(c, ctx, key, "agent", agentID, requestID, idempotencyState, err)
				return
			}
			_ = stream.Close(false)
			h.gatewayStreamFailed(c, key, "agent", agentID, requestID, idempotencyState, settlement, captured.Len(), err)
			return
		}
		// The stream is over; the bookkeeping must not inherit the client's
		// connection (doc/316 §十).
		bookCtx, bookCancel := service.StreamBookkeepingContext(ctx)
		defer bookCancel()
		ctx = bookCtx
		_ = stream.Close(true)
		if !deferral.Committed() {
			deferral.commit()
		}
		h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, captured.String())
		settlement.served(h.Service.EstimateGatewayTokens(body) + int64(captured.Len()/2))
		h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.agent.stream", Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: requestID})
		return
	}
	resp, err := h.Service.AgentChatCompletion(ctx, key.TenantID, agentID, key.UserID, input.Messages, input.Files, requestID, input.SessionID)
	if err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, "agent:"+requestID)
	tokens := int64(len([]rune(resp.Choices[0].Message.Content)) / 2)
	if resp.Usage != nil {
		tokens = resp.Usage.PromptTokens + resp.Usage.CompletionTokens
	}
	settlement.served(h.Service.EstimateGatewayTokens(body) + tokens)
	h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.agent", Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: requestID})
	answer := ""
	if len(resp.Choices) > 0 {
		answer = resp.Choices[0].Message.Content
	}
	governance := h.Service.GatewayGovernanceFor(answer, resp.Reference)
	setGatewayGovernanceHeaders(c, governance)
	response.OK(c, service.GatewayAgentData{CompletionResponse: *resp, Governance: governance})
}

func (h *Handler) resolveGatewayKey(c *gin.Context, requestID string) (*model.APIKey, error) {
	raw := c.GetHeader("Authorization")
	if len(raw) > 7 && raw[:7] == "Bearer " {
		raw = raw[7:]
	}
	key, err := h.Service.ResolveAPIKey(c.Request.Context(), raw)
	if err != nil {
		response.Err(c, err)
		return nil, err
	}
	// Every authenticated gateway response advertises which contract version governs
	// it (doc/301 §5.10 GW-1).
	advertiseGatewayContract(c)
	if err := h.Service.AuthorizeAPIKeyIP(key, c.ClientIP()); err != nil {
		h.RecordAudit(c.Request.Context(), &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.ip_denied", Resource: "gateway", DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: requestID})
		response.Err(c, err)
		return nil, err
	}
	return key, nil
}

// advertiseGatewayContract is the only writer of `X-RGX-Policy`. Both key-resolution
// paths call it and neither builds the value itself, so the version a caller reads can
// only ever come from `contract.Version` — a second literal here is how two routes end
// up claiming different contracts.
func advertiseGatewayContract(c *gin.Context) {
	c.Header(service.GatewayPolicyHeader, contract.Version)
}

// setGatewayQuotaHeaders exposes the same post-reservation budgets on every
// gateway entrypoint so API consumers can pace Chat, Search App and Agent
// traffic with one contract.
// setGatewayGovernanceHeaders writes `X-RGX-Degraded` when the governance block is
// incomplete. Absent otherwise: a header that is present on every response and
// almost always "false" is a header clients stop reading.
func setGatewayGovernanceHeaders(c *gin.Context, governance *service.GatewayGovernance) {
	if governance.DegradedForHeader() {
		c.Header(service.GatewayDegradedHeader, "true")
	}
}

func setGatewayQuotaHeaders(c *gin.Context, quota service.QuotaResult) {
	if !quota.Enabled {
		return
	}
	if quota.TokenEnabled {
		c.Writer.Header().Set("X-Quota-Remaining", strconv.FormatInt(quota.Remaining, 10))
	}
	if quota.RequestEnabled {
		c.Writer.Header().Set("X-Quota-Requests-Remaining", strconv.FormatInt(quota.RemainingRequests, 10))
	}
	if !quota.ResetAt.IsZero() {
		// Advertised on the success path too: a client that reads "0 left" on its
		// last successful call learns when it may call again without first earning
		// a 429/430.
		c.Writer.Header().Set("X-Quota-Reset", quota.ResetAt.UTC().Format(time.RFC3339))
	}
}

// gatewayQuotaWouldBlockStatus is 430 ("Would Block"), the status the bucket
// dimensions use for a secondary-budget refusal (doc/224 §2.5 T5.1).
const gatewayQuotaWouldBlockStatus = 430

// setGatewayQuotaRetryAfter tells a refused caller how long the wait is. It is
// deliberately narrow: only a monthly-budget refusal has a reset instant, so a
// ledger-unavailable 50239 gets no `Retry-After` — that failure is not the
// caller's budget running out, and "come back in 12 days" would be a lie.
func setGatewayQuotaRetryAfter(c *gin.Context, quota service.QuotaResult, qerr error) {
	if quota.ResetAt.IsZero() || !service.IsGatewayQuotaExhausted(qerr) {
		return
	}
	seconds := int64(time.Until(quota.ResetAt).Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	c.Writer.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
}

func (h *Handler) authorizeGatewayPath(c *gin.Context, ctx context.Context, key *model.APIKey, resource, action, requestID string) error {
	if err := h.Service.Authorize(ctx, key.UserID, action, resource); err != nil {
		h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.denied", Resource: resource, DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: requestID})
		response.Err(c, err)
		return err
	}
	return nil
}

// gatewayQuotaSettlement is the reservation's single exit (doc/400).
//
// A reservation is taken before anything is known about the request, so every return
// after it has to answer one question: was anything served? The four API-key
// entrypoints used to answer it by hand in ten places, with three recollections of
// the rule. The two stream routes that refuse *inside* the service answered it
// nowhere, so a refused stream held its units until the opportunistic reaper
// (one minute, and only when the key was used again) put them back: with a request
// budget of N, N refusals in a minute exhausted the key, and the next legitimate
// request was told "insufficient quota" for a key that had served nothing.
//
// A `defer` cannot be forgotten by the next branch someone adds. `served` commits the
// meter; the deferred `refuse` refunds whatever is still unsettled. Both are
// idempotent, so a service that already refunded its own reservation is not counted
// twice.
type gatewayQuotaSettlement struct {
	h         *Handler
	key       *model.APIKey
	requestID string
	// ctx is detached from the request on purpose: the interesting case is a client
	// that hung up before the first byte, and inheriting its cancellation would make
	// the refund fail exactly then, leaving the units held until the reaper.
	ctx     context.Context
	settled bool
}

// trackGatewayQuota starts the settlement for a reservation that was just taken.
func (h *Handler) trackGatewayQuota(ctx context.Context, key *model.APIKey, requestID string) *gatewayQuotaSettlement {
	return &gatewayQuotaSettlement{h: h, key: key, requestID: requestID, ctx: context.WithoutCancel(ctx)}
}

// served commits what the caller received. It is called on every path that produced
// an answer, including a stream that started and then broke: the provider did the
// work, and a caller able to abort after the first token would otherwise never be
// charged for one. doc/400 - the line is "started", not "finished".
func (q *gatewayQuotaSettlement) served(tokens int64) {
	if q == nil || q.settled {
		return
	}
	q.settled = true
	q.h.Service.FinalizeGatewayQuotaWithBucket(q.ctx, q.key, q.requestID, tokens)
}

// settledByService closes the settlement when the call that owns the usage numbers
// already wrote the meter itself (the chat-app and model-route paths finalize inside
// the service). It writes nothing: the ledger is already right, and a second
// finalize would be a no-op that pretended otherwise.
func (q *gatewayQuotaSettlement) settledByService() {
	if q == nil {
		return
	}
	q.settled = true
}

// refuse refunds an unanswered request. Every entrypoint defers it right after the
// reservation, so the refund is the default rather than a branch someone remembers.
func (q *gatewayQuotaSettlement) refuse() {
	if q == nil || q.settled {
		return
	}
	q.settled = true
	q.h.Service.ReleaseGatewayQuotaWithBucket(q.ctx, q.key, q.requestID)
}

// gatewayQuotaFailed is the single exit for a gateway route that could not get
// past quota preauthorization.
//
// It advertises the reset time on a monthly-budget refusal (`Retry-After` and
// `X-Quota-Reset`) so a client can pace itself instead of hitting the wall until
// the month turns over, and it records `gateway.quota_exceeded` for **both**
// ledgers: it used to fire only on the key-scoped 429, so a tenant- or
// model-dimension refusal (430/42931) left no audit row even though
// `internal/gateway/contract` names that action for it.
func (h *Handler) gatewayQuotaFailed(c *gin.Context, ctx context.Context, key *model.APIKey, quota service.QuotaResult, resource, requestID string, state *service.GatewayIdempotencyState, qerr error) {
	setGatewayQuotaRetryAfter(c, quota, qerr)
	if he, ok := qerr.(*httperr.Error); ok && (he.Status == http.StatusTooManyRequests || he.Status == gatewayQuotaWouldBlockStatus) {
		h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.quota_exceeded", Resource: resource, DetailJSON: qerr.Error(), IP: c.ClientIP(), TraceID: requestID})
	}
	h.Service.FailGatewayIdempotency(ctx, state, requestID, qerr.Error())
	response.Err(c, qerr)
}

// gatewayScopeFailed records a refused scope. It deliberately does not release the
// reservation: every caller has already installed `defer settlement.refuse()`
// (doc/400), and a second release here would be the same hand-written recollection
// this refactor set out to delete - with the worse context, since the refund that
// matters is the one that still happens after the client hung up.
func (h *Handler) gatewayScopeFailed(c *gin.Context, ctx context.Context, key *model.APIKey, resource, resourceID, requestID string, state *service.GatewayIdempotencyState, err error) {
	h.Service.FailGatewayIdempotency(ctx, state, requestID, err.Error())
	h.RecordAudit(ctx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.scope_denied", Resource: resource, ResourceID: resourceID, DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: requestID})
	response.Err(c, err)
}

// gatewayStreamRefused answers a stream request that was refused before the first
// byte, and keeps the bookkeeping honest while doing it.
//
// doc/architecture/233 defines `gateway.stream_error` as "the stream failed after
// 200 was committed", so a refusal must not write that row (doc/393 §6 for the
// workbench route, doc/394 for the three API-key streams). The idempotency record
// still says the attempt failed - a replay must not report a success that never
// happened - and a 4xx stays at INFO because it is the caller's mistake, not a
// broken upstream.
func (h *Handler) gatewayStreamRefused(c *gin.Context, ctx context.Context, key *model.APIKey, resource, resourceID, requestID string, state *service.GatewayIdempotencyState, err error) {
	if c.Request.Context().Err() != nil {
		// The client left before the first byte: nothing can be written back and no
		// terminal frame is owed (doc/316 §十).
		logger.Info("gateway stream abandoned by client before the first byte", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", requestID, "resource", resource, "resource_id", resourceID)
		h.Service.FailGatewayIdempotency(context.Background(), state, requestID, err.Error())
		return
	}
	h.Service.FailGatewayIdempotency(ctx, state, requestID, err.Error())
	if internal, code := streamRefusalSeverity(err); internal {
		logger.Error("gateway stream refused by an internal failure", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", requestID, "resource", resource, "resource_id", resourceID, "code", code, "error", err)
	} else {
		logger.Info("gateway stream refused before the first byte", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", requestID, "resource", resource, "resource_id", resourceID, "code", code)
	}
	response.Err(c, err)
}

func (h *Handler) gatewayStreamFailed(c *gin.Context, key *model.APIKey, resource, resourceID, requestID string, state *service.GatewayIdempotencyState, settlement *gatewayQuotaSettlement, delivered int, err error) {
	// The request is still recorded as failed either way — an idempotency replay
	// must not report a success that never happened. What is skipped when the
	// client left is the noise: an ERROR line and an audit entry for a socket
	// nobody is reading, plus a terminal frame that cannot be delivered.
	if c.Request.Context().Err() != nil {
		logger.Info("gateway stream abandoned by client", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", requestID, "resource", resource, "resource_id", resourceID)
		h.Service.FailGatewayIdempotency(context.Background(), state, requestID, err.Error())
		return
	}
	logger.Error("gateway stream failed", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", requestID, "error", err)
	auditCtx, auditCancel := service.StreamBookkeepingContext(c.Request.Context())
	defer auditCancel()
	h.RecordAudit(auditCtx, &model.AuditLog{TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.stream_error", Resource: resource, ResourceID: resourceID, DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: requestID})
	gatewayStreamError(c.Writer, err)
	// doc/400: the caller received part of an answer, so the request costs one unit
	// plus what was delivered. That is the same rule the model-route passthrough
	// applies inside its own meter; charging nothing here (the old behaviour, via the
	// reaper's eventual refund) made an aborted stream free.
	settlement.served(estimateDeliveredTokens(delivered))
	h.Service.FailGatewayIdempotency(context.Background(), state, requestID, err.Error())
}

// estimateDeliveredTokens turns the byte count of an interrupted stream into the
// conservative token figure the ledger is charged with. Two bytes per token is the
// same ratio the completed-stream paths use, so an aborted answer is never charged
// more than the identical answer would have cost had it finished.
func estimateDeliveredTokens(deliveredBytes int) int64 {
	return int64(deliveredBytes / 2)
}

// gatewayChatApp routes to a RAGFlow chat assistant (retrieval-backed).
func (h *Handler) gatewayChatApp(c *gin.Context, ctx context.Context, key *model.APIKey, chatID, sessionID string, body []byte, stream bool, requestID string, idempotencyState *service.GatewayIdempotencyState, settlement *gatewayQuotaSettlement) {
	if stream {
		// Commit on the first byte, for the same reason as the workbench route: a
		// `report_context` refusal must be a real 400, not a frame inside a 200 stream.
		streamWriter := newDeferredStreamWriter(c.Writer)
		var captured bytes.Buffer
		ctx = service.WithAttachmentRequestMeta(ctx, service.AttachmentRequestMeta{IdempotencyKey: c.GetHeader("Idempotency-Key"), AgentRunID: c.GetHeader("X-Agent-Run-ID")})
		_, _, err := h.Service.StreamChatAppCompletion(ctx, key, chatID, sessionID, body, io.MultiWriter(streamWriter, &captured), requestID)
		if err != nil {
			if !streamWriter.Committed() {
				// Nothing was written, so this is a refused request: the ordinary
				// envelope with its own status and code (doc/393, doc/394).
				h.gatewayStreamRefused(c, ctx, key, "chat", chatID, requestID, idempotencyState, err)
				return
			}
			// doc/400: the answer started, so the provider's work is what is charged -
			// the same rule the model route's passthrough applies, and the opposite of
			// the refund this path inherited from the service. It is charged before the
			// client-gone branch below, because a caller that hangs up after the first
			// token is the exact case "started" is supposed to cover: leaving is not a
			// refund, it only means there is nobody to tell.
			settlement.served(h.Service.EstimateGatewayTokens(body) + estimateDeliveredTokens(captured.Len()))
			if c.Request.Context().Err() != nil {
				logger.Info("gateway chat stream abandoned by client", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", c.GetString("request_id"))
				return
			}
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
			logger.Error("gateway chat app stream failed", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", c.GetString("request_id"), "error", err)
			auditCtx, auditCancel := service.StreamBookkeepingContext(ctx)
			defer auditCancel()
			h.RecordAudit(auditCtx, &model.AuditLog{
				TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.stream_error", Resource: "chat", ResourceID: chatID,
				DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: c.GetString("request_id"),
			})
			gatewayStreamError(c.Writer, err)
			return
		}
		// The service metered this stream itself (`StreamChatAppCompletion` finalizes
		// with the tokens it counted); closing the settlement only keeps the deferred
		// refund silent.
		h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, captured.String())
		settlement.settledByService()
		return
	}
	ctx = service.WithAttachmentRequestMeta(ctx, service.AttachmentRequestMeta{IdempotencyKey: c.GetHeader("Idempotency-Key"), AgentRunID: c.GetHeader("X-Agent-Run-ID")})
	res, err := h.Service.ChatAppCompletion(ctx, key, chatID, sessionID, body, requestID)
	if err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.chat", Resource: "chat", ResourceID: chatID,
		IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, string(res.Body))
	settlement.settledByService()
	c.Data(res.Status, "application/json", res.Body)
}

// gatewayModelRoute keeps the existing model-route forwarding path.
func (h *Handler) gatewayModelRoute(c *gin.Context, ctx context.Context, key *model.APIKey, body []byte, stream bool, requestID string, idempotencyState *service.GatewayIdempotencyState, settlement *gatewayQuotaSettlement) {
	if stream {
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		// doc/394: the model route is the third stream behind the API key, and it
		// had the same early 200. An unreachable or refusing provider answered
		// "200 plus an error frame", so a client that checks the status (the way
		// every OpenAI SDK does) saw a successful request whose body was an error.
		deferral := newDeferredStreamWriter(c.Writer)
		var captured bytes.Buffer
		_, _, err := h.Service.WriteStreamCompletion(ctx, key, body, io.MultiWriter(deferral, &captured), requestID)
		var upstreamRefusal *service.UpstreamStreamRefusal
		if errors.As(err, &upstreamRefusal) {
			// The provider answered before streaming anything (502 from a model
			// endpoint that is down, 429 from its rate limit). The non-stream route
			// has always forwarded that status; this route had already sent 200, so
			// the provider's error document arrived as if it were a chat answer.
			// Nothing was served: forward the provider's own status and body, and
			// claim no metering beyond the idempotency record of what happened.
			modelName := gatewayModelName(body)
			notify.Emit(ctx, notify.Event{
				Title: "gateway stream provider returned an error status", Severity: "warning",
				TenantID: key.TenantID, Resource: "chat", Type: "provider_error", ResourceID: modelName,
				Detail: fmt.Sprintf("request %s was refused by the provider before the first byte with HTTP %d; the request completes with no metering (nothing was served)", requestID, upstreamRefusal.Status),
			})
			// doc/398: the refusal must be remembered as a failure, not as a
			// completion. `CompleteGatewayIdempotency` stored the provider's error
			// document as the response body, and `gatewayIdempotencyReplay` replays a
			// completed record as `200` — so a client that retried with the same
			// Idempotency-Key was handed HTTP 200 whose body was an error document.
			// Nothing was served, so there is nothing to replay as an answer.
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID,
				fmt.Sprintf("upstream returned HTTP %d before streaming anything", upstreamRefusal.Status))
			contentType := upstreamRefusal.ContentType
			if contentType == "" {
				contentType = "application/json"
			}
			c.Data(upstreamRefusal.Status, contentType, upstreamRefusal.Body)
			return
		}
		if err != nil {
			if !deferral.Committed() {
				h.gatewayStreamRefused(c, ctx, key, "chat", gatewayModelName(body), requestID, idempotencyState, err)
				return
			}
			logger.Error("gateway stream failed", "tenant_id", key.TenantID, "user_id", key.UserID, "key_id", key.ID, "request_id", c.GetString("request_id"), "error", err)
			modelName := gatewayModelName(body)
			h.RecordAudit(ctx, &model.AuditLog{
				TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.stream_error", Resource: "chat", ResourceID: modelName,
				DetailJSON: err.Error(), IP: c.ClientIP(), TraceID: c.GetString("request_id"),
			})
			gatewayStreamError(c.Writer, err)
			h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
			// Started and then broke: the passthrough's own deferred meter has already
			// committed the tokens it counted, so closing the settlement is all that is
			// left (doc/400).
			settlement.settledByService()
			return
		}
		if !deferral.Committed() {
			deferral.commit()
		}
		h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, captured.String())
		settlement.settledByService()
		return
	}
	res, err := h.Service.ChatCompletion(ctx, key, body, requestID)
	if err != nil {
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID, err.Error())
		response.Err(c, err)
		return
	}
	modelName := gatewayModelName(body)
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: key.TenantID, UserID: key.UserID, Action: "gateway.chat", Resource: "chat", ResourceID: modelName,
		DetailJSON: gatewayUpstreamDetail(res.Status), IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	if res.Status >= 300 {
		// doc/304 E146: 14 requests answered 429 by the provider were recorded as
		// COMPLETED, owed nothing (correct), and were then read back by the nightly
		// reconciliation as 14 missing metering stamps. The reading was fixed in the
		// reconciler; the *event* was never surfaced anywhere, which is why a perf run
		// that hit the provider's rate limit looked like a bookkeeping defect. An
		// upstream refusal is now an event the operator can see.
		notify.Emit(ctx, notify.Event{
			Title: "gateway provider returned an error status", Severity: "warning",
			TenantID: key.TenantID, Resource: "chat", Type: "provider_error",
			ResourceID: modelName,
			Detail: fmt.Sprintf("request %s received HTTP %d from the provider; the request completes with no metering (nothing was served)",
				requestID, res.Status),
		})
		// doc/398: an upstream refusal is a *failure*, not a completion.
		// `CompleteGatewayIdempotency` stored the provider's body, and a replay of a
		// completed record answers `200` — so the same Idempotency-Key, retried,
		// came back as HTTP 200 carrying an error document. Measured on the live
		// deployment (`gateway_quota_refusal.py`): 502 first, then 200 with the
		// provider's body. It also keeps the reconciler's own verdict true: a failed
		// request may carry no cost row, and it must not be readable as served.
		h.Service.FailGatewayIdempotency(ctx, idempotencyState, requestID,
			fmt.Sprintf("upstream returned HTTP %d; nothing was served", res.Status))
		c.Data(res.Status, "application/json", res.Body)
		return
	}
	h.Service.CompleteGatewayIdempotency(ctx, idempotencyState, requestID, string(res.Body))
	settlement.settledByService()
	c.Data(res.Status, "application/json", res.Body)
}

// gatewayUpstreamDetail keeps the audit row useful without copying a whole body: the
// status is what tells a 429 apart from a served completion.
func gatewayUpstreamDetail(status int) string {
	if status >= 300 {
		return fmt.Sprintf(`{"upstream_status":%d}`, status)
	}
	return ""
}

func gatewayIdempotencyReplay(c *gin.Context, state *service.GatewayIdempotencyState) {
	record := state.Record
	if record == nil {
		response.Err(c, httperr.New(502, 50240, "idempotency replay unavailable"))
		return
	}
	if record.Status == model.IdempotencyInProgress {
		response.Err(c, httperr.New(409, 40981, "IDEMPOTENCY_IN_PROGRESS"))
		return
	}
	if record.Status == model.IdempotencyExpired {
		response.Err(c, httperr.New(409, 40982, "idempotency record expired"))
		return
	}
	if record.Status == model.IdempotencyFailed || record.ResponseRef == "" {
		response.Err(c, httperr.New(502, 50241, "idempotent request previously failed"))
		return
	}
	if strings.HasPrefix(c.Request.URL.Path, "/api/v1/chat/completions") && strings.Contains(record.ResponseRef, "\ndata:") {
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(200)
		_, _ = io.WriteString(c.Writer, record.ResponseRef)
		return
	}
	c.Data(200, "application/json", []byte(record.ResponseRef))
}

// gatewayModelName extracts the request's model alias for audit correlation.
func gatewayModelName(body []byte) string {
	var b struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &b)
	return b.Model
}

// gatewayStreamError writes a terminal SSE error frame after streaming has
// already committed to a 200 text/event-stream response. It follows the
// OpenAI-compatible convention `data: {"error": {...}}` so standard clients
// and the workbench can recognize it as an error instead of content.
//
// A failure the upstream already reported in-band must not be duplicated: one
// stream carries exactly one terminal error signal (doc/227 C3.3).
func gatewayStreamError(w io.Writer, err error) {
	if service.IsReportedStreamFailure(err) {
		return
	}
	code := 0
	message := "gateway request failed"
	if he, ok := err.(*httperr.Error); ok {
		code = he.Code
		message = he.Message
	}
	frame, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "gateway_error",
			"code":    code,
		},
	})
	_, _ = io.WriteString(w, "data: "+string(frame)+"\n\n")
}

package handler

import (
	"encoding/json"
	"io"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

type agentCreatePayload struct {
	Title          string                 `json:"title"`
	Dsl            map[string]interface{} `json:"dsl"`
	Release        bool                   `json:"release"`
	CanvasCategory string                 `json:"canvas_category"`
}

type agentUpdatePayload struct {
	Title   string                 `json:"title"`
	Dsl     map[string]interface{} `json:"dsl"`
	Release *bool                  `json:"release"`
}

type agentPublishPayload struct {
	Release bool `json:"release"`
}

type agentSessionPayload struct {
	Name string `json:"name"`
}

type agentChatPayload struct {
	SessionID string                   `json:"session_id"`
	Messages  []ragflow.Message        `json:"messages"`
	Files     []map[string]interface{} `json:"files,omitempty"`
}

// ListAgents returns the caller's agents.
func (h *Handler) ListAgents(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	page, pageSize := pageParams(c)
	filter := repository.AgentFilter{Title: c.Query("title"), Status: c.Query("status"), OwnerID: c.Query("owner_id"), TenantID: c.Query("tenant_id")}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	items, total, err := h.Service.ListAgentsForScope(ctx, scope, filter, page, pageSize, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, items, total, page, pageSize)
}

// AgentAuthoringOptions returns the picker lists the canvas inspector needs
// (chat/rerank models, governance-scoped datasets, memories) so node parameters
// that reference a system resource are dropdowns instead of free-text id inputs.
// Read permission on `agent` is enough: the payload is catalog metadata, not
// resource content.
func (h *Handler) AgentAuthoringOptions(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	response.OK(c, h.Service.AgentAuthoringOptions(ctx, scope, c.GetString(middleware.ContextUserID)))
}

// agentValidatePayload is the body of POST /agents/validate. `canvas_category`
// decides which rule set applies (chat canvas vs ingestion pipeline).
type agentValidatePayload struct {
	Dsl            map[string]interface{} `json:"dsl"`
	CanvasCategory string                 `json:"canvas_category"`
}

// ValidateAgentDSL checks a canvas without saving it, so the editor can show the
// blocking items before the author hits save (and before publishing turns them
// into a 40099). Read permission on `agent` is enough: nothing is persisted.
func (h *Handler) ValidateAgentDSL(c *gin.Context) {
	var req agentValidatePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid agent payload")
		return
	}
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	response.OK(c, h.Service.ValidateAgentDSL(ctx, scope, req.Dsl, req.CanvasCategory))
}

// AgentValidation validates the DSL the engine currently stores for one agent.
// The editor calls it on open, so canvases saved before the validator existed are
// flagged without being re-saved.
func (h *Handler) AgentValidation(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	report, err := h.Service.ValidateStoredAgentDSL(ctx, scope, c.Param("id"), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, report)
}

// CreateAgent creates an agent owned by the caller's tenant.
func (h *Handler) CreateAgent(c *gin.Context) {
	var req agentCreatePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid agent payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "agent")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	if policy := activePromptPolicy(h, c, model.PromptScopeAgent, ""); policy != nil {
		applyPromptPolicyToAgent(&req, policy)
	}
	createPayload, payloadErr := payloadFromRequest(req)
	if payloadErr != nil {
		response.Err(c, payloadErr)
		return
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectAgent, model.ApprovalActionCreate, "new:"+req.Title, createPayload) {
		return
	}
	a, err := h.Service.CreateAgent(ctx, tenantID, req.Title, req.Dsl, req.Release, req.CanvasCategory)
	if err != nil {
		response.Err(c, err)
		return
	}
	a.OwnerID = userID
	_ = h.Service.SetAgentOwner(ctx, a, userID)
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.create", Resource: "agent", ResourceID: a.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, a)
}

// GetAgent returns an agent shadow.
func (h *Handler) GetAgent(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	a, err := h.Service.GetAgentForScope(ctx, scope, c.Param("id"), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, a)
}

// GetAgentDetail returns the live RAGFlow-side agent canvas.
func (h *Handler) GetAgentDetail(c *gin.Context) {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	scope, ok := h.resolveGovernanceScope(c, "agent")
	if !ok {
		return
	}
	live, err := h.Service.GetAgentDetailForScope(ctx, scope, c.Param("id"), c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, live)
}

// UpdateAgent edits an agent (title/dsl/release).
func (h *Handler) UpdateAgent(c *gin.Context) {
	var req agentUpdatePayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "invalid agent payload")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "agent")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	updatePayload, payloadErr := payloadFromRequest(req)
	if payloadErr != nil {
		response.Err(c, payloadErr)
		return
	}
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectAgent, model.ApprovalActionUpdate, agentID, updatePayload) {
		return
	}
	a, err := h.Service.UpdateAgent(ctx, tenantID, agentID, req.Title, req.Dsl, req.Release, false)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.update", Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, a)
}

// PublishAgent toggles an agent's publish/unpublish state.
func (h *Handler) PublishAgent(c *gin.Context) {
	var req agentPublishPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "release is required")
		return
	}
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "agent")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectAgent, model.ApprovalActionUpdate, agentID, map[string]any{"release": req.Release}) {
		return
	}
	a, err := h.Service.PublishAgent(ctx, tenantID, agentID, req.Release, false)
	if err != nil {
		response.Err(c, err)
		return
	}
	action := "agent.unpublish"
	if req.Release {
		action = "agent.publish"
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: action, Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, a)
}

// DeleteAgent deletes an agent.
//
// The platform's ownership row is removed even when the engine answers that the
// canvas is no longer the caller's to delete (doc/develop/370 §5: the engine
// says `code 103` for both "missing" and "not yours"). A row whose canvas is
// gone is a dangling pointer that answers every later call with 50283 and that
// no endpoint could remove; the audit detail records the engine's sentence when
// that happens. A delete the engine never answered (transport, timeout, 5xx)
// still fails and keeps the row.
func (h *Handler) DeleteAgent(c *gin.Context) {
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "agent")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectAgent, model.ApprovalActionDelete, agentID, map[string]any{}) {
		return
	}
	outcome, err := h.Service.DeleteAgent(ctx, tenantID, agentID, false, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	// The engine's refusal is the audit's detail: a delete that finished
	// without the engine is a drift between the two systems, and the row is
	// gone afterwards, so this line is the only place the evidence can live.
	detail := ""
	if outcome.EngineRefused {
		if encoded, mErr := json.Marshal(map[string]string{"engine_refused": outcome.EngineMessage}); mErr == nil {
			detail = string(encoded)
		}
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.delete", Resource: "agent", ResourceID: agentID, DetailJSON: detail, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteAgentResponse{ID: agentID})
}

// ListAgentVersions lists an agent's versions.
func (h *Handler) ListAgentVersions(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	versions, err := h.Service.ListAgentVersions(ctx, tenantID, c.Param("id"), false)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, versions)
}

// GetAgentVersion returns a single version of an agent.
func (h *Handler) GetAgentVersion(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	ver, err := h.Service.GetAgentVersion(ctx, tenantID, c.Param("id"), c.Param("versionId"), false)
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, ver)
}

// RollbackAgentVersion restores an agent's DSL from a saved version.
func (h *Handler) RollbackAgentVersion(c *gin.Context) {
	ctx := c.Request.Context()
	scope, ok := h.resolveGovernanceWriteScope(c, "agent")
	if !ok {
		return
	}
	tenantID := scope.CurrentTenantID()
	crossTenant := tenantID != scope.ActorTenantID
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	if h.approvalHoldForTenant(c, tenantID, crossTenant, model.ApprovalObjectAgent, model.ApprovalActionUpdate, agentID, map[string]any{"rollback_version_id": c.Param("versionId")}) {
		return
	}
	if err := h.Service.RollbackAgentVersion(ctx, tenantID, agentID, c.Param("versionId"), false); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.version.rollback", Resource: "agent", ResourceID: agentID, DetailJSON: c.Param("versionId"), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, RollbackAgentVersionResponse{ID: agentID})
}

// ListAgentSessions lists an agent's sessions.
func (h *Handler) ListAgentSessions(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	page, pageSize := pageParams(c)
	if pageSize > 100 {
		pageSize = 100
	}
	sessions, total, err := h.Service.ListAgentSessions(ctx, tenantID, c.Param("id"), false, ragflow.SessionListOptions{Page: page, PageSize: pageSize, Keywords: c.Query("keywords")}, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OKPage(c, sessions, total, page, pageSize)
}

// CreateAgentSession starts an agent session.
func (h *Handler) CreateAgentSession(c *gin.Context) {
	var req agentSessionPayload
	_ = c.ShouldBindJSON(&req)
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "session:create", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	sess, err := h.Service.CreateAgentSession(ctx, tenantID, c.Param("id"), req.Name, false, userID)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.session.create", Resource: "agent", ResourceID: c.Param("id"), DetailJSON: sess.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, sess)
}

// GetAgentSession returns an agent session.
func (h *Handler) GetAgentSession(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	sess, err := h.Service.GetAgentSession(ctx, tenantID, c.Param("id"), c.Param("sessionId"), false, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, sess)
}

// ListAgentSessionMessages returns a bounded page of agent session messages.
func (h *Handler) ListAgentSessionMessages(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), "read", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > 100 {
		limit = 50
	}
	items, next, err := h.Service.ListAgentSessionMessages(ctx, tenantID, c.Param("id"), c.Param("sessionId"), false, ragflow.SessionMessagePageOptions{Limit: limit, Cursor: c.Query("cursor")}, c.GetString(middleware.ContextUserID))
	if err != nil {
		response.Err(c, err)
		return
	}
	response.OK(c, ListAgentSessionMessagesResponse{Items: items, NextCursor: next})
}

// DeleteAgentSession deletes an agent session.
func (h *Handler) DeleteAgentSession(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "manage", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	sessionID := c.Param("sessionId")
	if err := h.Service.DeleteAgentSession(ctx, tenantID, agentID, sessionID, false, userID); err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.session.delete", Resource: "agent", ResourceID: agentID, DetailJSON: sessionID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, DeleteAgentSessionResponse{ID: sessionID})
}

// UploadAgentFile uploads a temporary attachment for an owned Agent.
func (h *Handler) UploadAgentFile(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	if err := h.Service.AuthorizeAgentAttachmentUpload(ctx, tenantID, userID, agentID); err != nil {
		response.Err(c, err)
		return
	}
	limitAttachmentUploadBody(c)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		response.Err(c, attachmentUploadReadError(err))
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size <= 0 {
		response.Fail(c, 400, httperr.CodeAttachmentFileEmpty, "file is empty")
		return
	}
	if header.Size > maxAttachmentUploadBytes {
		response.Fail(c, 400, httperr.CodeAttachmentTooLarge, "too_large: file too large (max 20MB)")
		return
	}
	data, err := io.ReadAll(file)
	if err != nil {
		response.Err(c, err)
		return
	}
	uploaded, err := h.Service.UploadAgentFile(ctx, tenantID, agentID, userID, header.Filename, data)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{
		TenantID: tenantID, UserID: userID, Action: "agent.upload", Resource: "agent",
		ResourceID: agentID, DetailJSON: uploaded.ID, IP: c.ClientIP(), TraceID: c.GetString("request_id"),
	})
	response.OK(c, uploaded)
}

// AgentChatCompletion runs an agent completion (non-streaming + metered).
func (h *Handler) AgentChatCompletion(c *gin.Context) {
	var req agentChatPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "messages are required")
		return
	}
	ctx := withDataScopeRiskCapture(c, c.Request.Context())
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	ctx = service.WithAttachmentRequestMeta(ctx, service.AttachmentRequestMeta{
		IdempotencyKey: c.GetHeader("Idempotency-Key"), AgentRunID: c.GetHeader("X-Agent-Run-ID"),
	})
	resp, err := h.Service.AgentChatCompletion(ctx, tenantID, agentID, userID, req.Messages, req.Files, c.GetString("request_id"), req.SessionID)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(ctx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.completion", Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, resp)
}

// StreamAgentChatCompletion proxies an agent completion (SSE).
func (h *Handler) StreamAgentChatCompletion(c *gin.Context) {
	var req agentChatPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, 400, 40000, "messages are required")
		return
	}
	ctx := withDataScopeRiskCapture(c, c.Request.Context())
	tenantID := c.GetString(middleware.ContextTenantID)
	userID := c.GetString(middleware.ContextUserID)
	if err := h.Service.Authorize(ctx, userID, "execute", "agent"); err != nil {
		response.Err(c, err)
		return
	}
	agentID := c.Param("id")
	ctx = service.WithAttachmentRequestMeta(ctx, service.AttachmentRequestMeta{
		IdempotencyKey: c.GetHeader("Idempotency-Key"), AgentRunID: c.GetHeader("X-Agent-Run-ID"),
	})
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	// doc/393: the 200 is committed by the first byte, not by this line. Every
	// refusal this service can find before it speaks - the agent is gone (404), the
	// canvas is a data pipeline (400/40162), the caller does not own it (40305), the
	// upstream is unreachable (50278) - used to travel as HTTP 200 with a
	// `data: {"error": "..."}` frame, so the conversation centre could only call it
	// "the model failed" and print the engine's English sentence. The status is the
	// contract: a refusal is a refusable status, and an error frame stays reserved
	// for a stream that really did start (doc/227 C3.3, A14).
	stream := newDeferredStreamWriter(c.Writer)
	if err := h.Service.StreamAgentChatCompletion(ctx, tenantID, agentID, userID, req.Messages, req.Files, c.GetString("request_id"), req.SessionID, stream); err != nil {
		// A client that walked away needs no terminal frame (doc/316 §十).
		if c.Request.Context().Err() != nil {
			logger.Info("agent stream abandoned by client", "tenant_id", tenantID, "user_id", userID, "agent_id", agentID, "request_id", c.GetString("request_id"))
			return
		}
		if !stream.Committed() {
			// Nothing was written: this was a refused request, not a broken stream.
			// Answering with the ordinary envelope is the only way the caller can tell
			// 40162 from a model that fell over.
			if internal, code := streamRefusalSeverity(err); internal {
				logger.Error("agent stream refused by an internal failure", "tenant_id", tenantID, "user_id", userID, "agent_id", agentID, "request_id", c.GetString("request_id"), "code", code, "error", err)
			} else {
				logger.Info("agent stream refused before the first byte", "tenant_id", tenantID, "user_id", userID, "agent_id", agentID, "request_id", c.GetString("request_id"), "code", code)
			}
			response.Err(c, err)
			return
		}
		// The stream already started; append an OpenAI-style error frame unless
		// the upstream already reported the failure in-band (doc/227 C3.3).
		if !service.IsReportedStreamFailure(err) {
			message := "agent completion failed"
			if he, ok := err.(*httperr.Error); ok {
				message = he.Message
			}
			msg, _ := json.Marshal(message)
			_, _ = c.Writer.WriteString("data: {\"error\":" + string(msg) + "}\n\n")
		}
		c.Writer.Flush()
		return
	}
	if !stream.Committed() {
		// A successful call that produced no bytes still owes the client a 200 SSE
		// response rather than an empty body with no status: the commitment is a
		// decision, and "nothing to say" is still a decision.
		stream.commit()
	}
	auditCtx, auditCancel := service.StreamBookkeepingContext(ctx)
	defer auditCancel()
	h.RecordAudit(auditCtx, &model.AuditLog{TenantID: tenantID, UserID: userID, Action: "agent.completion.stream", Resource: "agent", ResourceID: agentID, IP: c.ClientIP(), TraceID: c.GetString("request_id")})
}

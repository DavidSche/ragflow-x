package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/pkg/response"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// agentWebhookIDPattern is the only shape of agent id this proxy will put in an
// engine path.
//
// Gin hands `:id` through URL-decoded, so `%2F` arrives as a slash unless it is
// rejected first: `agents/..%2F..%2Fdatasets/x/webhook` would otherwise become
// `/api/v1/agents/../../datasets/x/webhook` on the engine, i.e. the proxy would
// become a way to reach every engine route no webhook credential ever
// authorized. Engine ids are UUID-ish, so the allow-list costs nothing.
var agentWebhookIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// webhookSuffixes are the engine surfaces this gateway forwards. They are the
// only path segments that may follow the id, which is how the proxy stays a
// proxy and not an open tunnel into the engine API.
const (
	webhookTriggerSuffix     = "/webhook"
	webhookTestSuffix        = "/webhook/test"
	webhookLogsSuffix        = "/webhook/logs"
	webhookCredentialsSuffix = "/webhook/credentials"
)

// AgentWebhookTrigger proxies an external webhook call to the engine.
//
// This route is registered OUTSIDE the authenticated group, and that is the
// whole design: the engine authenticates a production webhook with the
// per-user capability in `?credential=`, and it deliberately sits outside its
// own auth middleware for the same reason. If ragflow-x required a session
// here, an external system could never reach the engine, and the engine's
// credential would never be consulted — a 401 raised by the wrong service.
//
// Nothing about the answer is reshaped: status, Content-Type and body are the
// engine's, because `Immediately` mode exists to let a canvas choose them.
func (h *Handler) AgentWebhookTrigger(c *gin.Context) {
	h.forwardWebhook(c, webhookTriggerSuffix)
}

// AgentWebhookTestTrigger proxies the canvas's own test trigger.
//
// It stays behind login (`execute:agent`) exactly like the engine's route,
// because it runs the workflow on the caller's behalf and returns a trace: no
// credential is involved, and no anonymous caller may spend a workspace's
// tokens.
func (h *Handler) AgentWebhookTestTrigger(c *gin.Context) {
	if !h.authorizeAgent(c, "execute") {
		return
	}
	h.forwardWebhook(c, webhookTestSuffix)
}

// AgentWebhookLogs proxies the webhook trace log of one canvas.
func (h *Handler) AgentWebhookLogs(c *gin.Context) {
	if !h.authorizeAgent(c, "read") {
		return
	}
	h.forwardWebhook(c, webhookLogsSuffix)
}

// CreateAgentWebhookCredential issues a webhook capability for the caller.
//
// The engine returns the plaintext credential exactly once (`{credential,
// webhook_url}`) and ragflow-x keeps no copy: storing one here would create a
// second source of truth that revocation — which lives in the engine — cannot
// reach, so a revoked capability would still look valid in the platform.
//
// Two things are decided here rather than relayed:
//
//   - `webhook_url` is rewritten to point at this gateway. The engine spells it
//     as its own path (`/api/v1/agents/<id>/webhook?credential=…`); an external
//     system has to call the platform, so the URL that is shown once must be the
//     URL that works. Path and query — and therefore the credential — are
//     untouched.
//   - a non-zero engine code becomes an error envelope instead of a 200 carrying
//     the engine's sentence. A credential is shown once, so "you got it" must
//     not be a success status with an empty data object.
func (h *Handler) CreateAgentWebhookCredential(c *gin.Context) {
	if !h.authorizeAgent(c, "manage") {
		return
	}
	reply, ok := h.proxyAgentWebhookReply(c, webhookCredentialsSuffix)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(reply.Body, 1<<20))
	if closeErr := reply.Body.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		response.Fail(c, http.StatusBadGateway, 50266, "could not read the engine's credential response")
		return
	}
	grant, err := webhookCredentialGrant(raw, c)
	if err != nil {
		response.Err(c, err)
		return
	}
	h.RecordAudit(c.Request.Context(), &model.AuditLog{TenantID: c.GetString(middleware.ContextTenantID),
		UserID: c.GetString(middleware.ContextUserID), Action: "agent.webhook_credential.create",
		Resource: "agent", ResourceID: c.Param("id"), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	response.OK(c, grant)
}

// RevokeAgentWebhookCredential revokes the caller's webhook capability.
//
// Revocation is per user and lives in the engine, so this endpoint does not try
// to invalidate anything locally; it forwards and audits. A caller whose
// credential is already gone gets the engine's own answer, which is what makes
// this safe to retry.
func (h *Handler) RevokeAgentWebhookCredential(c *gin.Context) {
	if !h.authorizeAgent(c, "manage") {
		return
	}
	reply, ok := h.proxyAgentWebhookReply(c, webhookCredentialsSuffix)
	if !ok {
		return
	}
	raw := readAllBounded(reply.Body)
	h.RecordAudit(c.Request.Context(), &model.AuditLog{TenantID: c.GetString(middleware.ContextTenantID),
		UserID: c.GetString(middleware.ContextUserID), Action: "agent.webhook_credential.revoke",
		Resource: "agent", ResourceID: c.Param("id"), IP: c.ClientIP(), TraceID: c.GetString("request_id")})
	c.Data(reply.Status, engineContentType(reply), raw)
}

// authorizeAgent applies the two questions RBAC cannot answer: does this role
// hold the action, and is this agent in the caller's scope?
//
// The second one matters because the engine looks a canvas up by id alone.
// Without it, a tenant admin could drive another workspace's agent by guessing
// its id — RBAC answers "may this role execute agents", which is a different
// question from "this agent".
func (h *Handler) authorizeAgent(c *gin.Context, action string) bool {
	ctx := c.Request.Context()
	if err := h.Service.Authorize(ctx, c.GetString(middleware.ContextUserID), action, "agent"); err != nil {
		response.Err(c, err)
		return false
	}
	if !agentWebhookIDPattern.MatchString(c.Param("id")) {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid agent id")
		return false
	}
	// Writes resolve through the governance scope (cross-workspace targets need
	// an approval-backed acting context, doc/248); reads through the read scope,
	// which audits the read itself.
	var scope service.TenantScope
	var ok bool
	if action == "read" {
		scope, ok = h.resolveGovernanceScope(c, "agent")
	} else {
		scope, ok = h.resolveGovernanceWriteScope(c, "agent")
	}
	if !ok {
		return false
	}
	if action == "read" || action == "execute" {
		if _, err := h.Service.GetAgentForScope(ctx, scope, c.Param("id"), c.GetString(middleware.ContextUserID)); err != nil {
			response.Err(c, err)
			return false
		}
		return true
	}
	if _, err := h.Service.GetAgentForScope(ctx, scope, c.Param("id")); err != nil {
		response.Err(c, err)
		return false
	}
	return true
}

// forwardWebhook is the raw relay used by the three unreshaped surfaces: the
// engine's bytes, the engine's status, the engine's media type.
func (h *Handler) forwardWebhook(c *gin.Context, suffix string) {
	reply, ok := h.proxyAgentWebhookReply(c, suffix)
	if !ok {
		return
	}
	defer func() { _ = reply.Body.Close() }()
	copyEngineHeaders(c, reply)
	c.Status(reply.Status)
	// Streamed rather than buffered: a `Streaming` webhook answers after the run
	// and can be large, and buffering would give the gateway a copy of an answer
	// it has no reason to hold.
	if _, err := io.Copy(c.Writer, reply.Body); err != nil {
		logger.Warn("agent webhook proxy: copying the engine answer failed",
			"error", err.Error(), "request_id", c.GetString("request_id"))
	}
}

// proxyAgentWebhookReply forwards one request and maps a transport failure.
//
// The engine path is built here, from a validated id and one of the four known
// suffixes, and nowhere else: a caller-supplied path would make this function a
// tunnel.
func (h *Handler) proxyAgentWebhookReply(c *gin.Context, suffix string) (*service.AgentWebhookReply, bool) {
	id := c.Param("id")
	if !agentWebhookIDPattern.MatchString(id) {
		response.Fail(c, http.StatusBadRequest, 40000, "invalid agent id")
		return nil, false
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		response.Fail(c, http.StatusBadRequest, 40000, "could not read the request body")
		return nil, false
	}
	reply, svcErr := h.Service.ProxyAgentWebhook(c.Request.Context(), c.Request.Method, "/agents/"+id+suffix,
		c.Request.URL.RawQuery, c.Request.Header, body)
	if svcErr != nil {
		response.Err(c, svcErr)
		return nil, false
	}
	return reply, true
}

// copyEngineHeaders forwards the engine's response headers minus the ones that
// describe its own connection and Content-Length, which gin recomputes.
func copyEngineHeaders(c *gin.Context, reply *service.AgentWebhookReply) {
	for name, values := range reply.Header {
		if engineHeaderDropped(name) {
			continue
		}
		for _, value := range values {
			c.Writer.Header().Add(name, value)
		}
	}
}

func engineHeaderDropped(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	// Content-Encoding is deliberately NOT dropped: net/http removes it itself
	// when the transport decompressed the answer, so whatever survives here is a
	// statement about the bytes we are about to copy.
	case "Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length":
		return true
	}
	return false
}

// engineContentType returns the engine's media type, defaulting to JSON: a
// `c.Data` with an empty type would let gin guess text/plain and turn an engine
// answer into a second, wrong statement about it.
func engineContentType(reply *service.AgentWebhookReply) string {
	if ct := reply.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return "application/json"
}

// webhookCredentialGrant decodes the engine's one-time grant, checks the one
// field whose absence would waste the call, and rewrites the URL to this
// gateway.
//
// The payload is forwarded as a map rather than re-encoded into a struct: the
// engine may add a field (an expiry, a scope) and silently dropping it here
// would mean the client never learns what it was actually granted. The
// documented keys are `credential` and `webhook_url`.
func webhookCredentialGrant(raw []byte, c *gin.Context) (map[string]any, error) {
	var envelope struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, httperr.New(502, 50266, "the engine's credential answer is not a JSON envelope")
	}
	if envelope.Code != 0 {
		return nil, httperr.BadRequest(httperr.CodeUpstreamRejected,
			"ragflow rejected the webhook credential request: "+envelope.Message)
	}
	if credential, ok := envelope.Data["credential"].(string); !ok || credential == "" {
		// A 200 without a credential is the one failure this endpoint cannot pass
		// on: the caller would have spent its single chance to read the secret.
		return nil, httperr.New(502, 50266, "the engine returned no webhook credential")
	}
	if path, ok := envelope.Data["webhook_url"].(string); ok {
		if parsed, err := url.Parse(path); err == nil {
			envelope.Data["webhook_url"] = requestOrigin(c) + parsed.RequestURI()
		}
	}
	return envelope.Data, nil
}

// requestOrigin rebuilds the origin the caller used, honouring the forwarding
// headers a reverse proxy in front of ragflow-x sets.
func requestOrigin(c *gin.Context) string {
	scheme := "http"
	if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host := c.Request.Host
	if forwarded := c.GetHeader("X-Forwarded-Host"); forwarded != "" {
		host = forwarded
	}
	return scheme + "://" + host
}

func readAllBounded(body io.ReadCloser) []byte {
	defer func() { _ = body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(body, 1<<20))
	return raw
}

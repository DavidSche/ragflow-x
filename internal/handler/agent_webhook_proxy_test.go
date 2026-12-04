package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// engineCall is one request the stub engine received. The assertions in this
// file are all about what the engine *saw*, because a proxy's defect is never
// in what it returns — it is in the request it quietly rewrote on the way.
type engineCall struct {
	method   string
	path     string
	rawQuery string
	header   http.Header
	body     string
}

// stubEngine starts an engine that records one call and answers with answer.
func stubEngine(t *testing.T, answer http.HandlerFunc) (*httptest.Server, *engineCall) {
	t.Helper()
	call := &engineCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("stub engine could not read the forwarded body: %v", err)
		}
		call.method, call.path, call.rawQuery = r.Method, r.URL.Path, r.URL.RawQuery
		call.header, call.body = r.Header.Clone(), string(body)
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, call
}

// webhookTestServer wires the same shape the router registers: the trigger
// outside the authenticated group (the engine's credential is the only
// authority) and the credential surface inside it.
func webhookTestServer(t *testing.T, env *testEnv, engineURL string) *gin.Engine {
	t.Helper()
	env.svc.RAGFlow = ragflow.NewHTTPClient(engineURL, "engine-key", 5*time.Second, 2)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	public := r.Group("/api/v1")
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		public.Handle(method, "/agents/:id/webhook", env.h.AgentWebhookTrigger)
	}
	protected := r.Group("/api/v1")
	protected.Use(middleware.Auth(env.svc.JWT, env.svc))
	protected.GET("/agents/:id/webhook/logs", env.h.AgentWebhookLogs)
	protected.POST("/agents/:id/webhook/credentials", env.h.CreateAgentWebhookCredential)
	protected.DELETE("/agents/:id/webhook/credentials", env.h.RevokeAgentWebhookCredential)
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		protected.Handle(method, "/agents/:id/webhook/test", env.h.AgentWebhookTestTrigger)
	}
	return r
}

func seedWebhookAgent(t *testing.T, env *testEnv) string {
	t.Helper()
	agent, err := env.svc.CreateAgent(t.Context(), env.tenantID, "hook agent",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SetAgentOwner(t.Context(), agent, env.adminID); err != nil {
		t.Fatal(err)
	}
	return agent.ID
}

// TestAgentWebhookProxyForwardsTheRequestUntouched pins every way a proxy can
// change a request without meaning to:
//
//   - the path stays the engine's path, unescaped and uncleaned;
//   - the raw query survives verbatim, `credential` included — the engine strips
//     that parameter itself, and re-encoding it here would rebuild a value this
//     layer does not understand;
//   - the body travels as bytes: `1e3` must not become `1000`, which is what a
//     decode/re-encode round trip does to every number in the payload;
//   - the caller's own headers (`X-Order-Id` here) reach the engine, because the
//     canvas's `schema.headers` is matched against what the engine received;
//   - the caller's session credentials do not: `Cookie` and the ragflow-x
//     `Authorization` are replaced by the engine API key.
func TestAgentWebhookProxyForwardsTheRequestUntouched(t *testing.T) {
	env := setupTestEnv(t)
	agentID := seedWebhookAgent(t, env)

	srv, call := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("accepted"))
	})
	r := webhookTestServer(t, env, srv.URL)

	const payload = `{"order_id": 1e3, "amount": 100.0, "note": "keep the bytes"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook?credential=cred-1&zeta=2&alpha=1",
		strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Order-Id", "A-1001")
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("Cookie", "rgx_access=session-cookie")
	req.Header.Set("Authorization", "Bearer caller-session-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status: got %d, want the engine's %d (body %q)", rec.Code, http.StatusCreated, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type: got %q, want the engine's text/plain", got)
	}
	if rec.Body.String() != "accepted" {
		t.Fatalf("body: got %q, want the engine's bytes", rec.Body.String())
	}
	if call.method != http.MethodPost {
		t.Fatalf("method: got %q", call.method)
	}
	if want := "/api/v1/agents/" + agentID + "/webhook"; call.path != want {
		t.Fatalf("path: got %q, want %q", call.path, want)
	}
	if call.rawQuery != "credential=cred-1&zeta=2&alpha=1" {
		t.Fatalf("raw query was rewritten: got %q", call.rawQuery)
	}
	if call.body != payload {
		t.Fatalf("body was re-encoded:\n got %q\nwant %q", call.body, payload)
	}
	if got := call.header.Get("X-Order-Id"); got != "A-1001" {
		t.Fatalf("caller header was dropped: X-Order-Id=%q", got)
	}
	if got := call.header.Get("Authorization"); got != "engine-key" {
		t.Fatalf("Authorization: got %q — the engine must see its own API key, not the caller's session", got)
	}
	if got := call.header.Get("Cookie"); got != "" {
		t.Fatalf("the browser session cookie reached the engine: %q", got)
	}
	// One header, one value: a second Content-Type would make the engine guess
	// which statement about the body is the true one.
	if got := call.header.Values("Content-Type"); len(got) != 1 || got[0] != "application/json" {
		t.Fatalf("Content-Type: got %q, want exactly one application/json", got)
	}
	if got := call.header.Get("Accept"); got != "text/plain" {
		t.Fatalf("Accept was dropped: %q", got)
	}
}

// TestAgentWebhookProxyNeverLetsTheIDEscapeTheEnginePath covers the two gates:
// gin matches on the decoded path, so `..%2F..%2Fdatasets` never even reaches the
// handler; and an id that *does* reach it, but is not a plain identifier, is
// refused before the engine path is built. Both matter because gin hands `:id`
// through URL-decoded: without the second gate `agents/..%2F..%2Fdatasets/x/webhook`
// would become `/api/v1/agents/../../datasets/x/webhook` on the engine, i.e. the
// proxy would become a way to reach every engine route no credential authorized.
func TestAgentWebhookProxyNeverLetsTheIDEscapeTheEnginePath(t *testing.T) {
	for _, id := range []string{"..%2F..%2Fdatasets", "..%2F..%2Fchats", "%2e%2e%2fdatasets"} {
		env := setupTestEnv(t)
		srv, call := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		r := webhookTestServer(t, env, srv.URL)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+id+"/webhook?credential=cred-1",
			strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if call.path != "" {
			t.Fatalf("id %q reached the engine with path %q", id, call.path)
		}
		if rec.Code == http.StatusOK {
			t.Fatalf("id %q was accepted", id)
		}
	}

	// An id made only of characters gin can route on, but that the engine path
	// must not carry, is refused by the handler itself.
	if agentWebhookIDPattern.MatchString("bad id") || agentWebhookIDPattern.MatchString("../datasets") ||
		!agentWebhookIDPattern.MatchString("80f96cbf-a308-4bf2-bdcc-649ac5672960") {
		t.Fatal("agentWebhookIDPattern no longer separates identifiers from path fragments")
	}
	env := setupTestEnv(t)
	srv, call := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {})
	r := webhookTestServer(t, env, srv.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/bad%20id/webhook?credential=cred-1",
		strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-identifier id: got %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	if call.path != "" {
		t.Fatalf("a non-identifier id reached the engine: %q", call.path)
	}
}

// TestAgentWebhookProxyReportsAnUnreachableEngineAsAGatewayFailure keeps the two
// failures an operator confuses apart: 502 means "the engine is down", while the
// engine's own 102 means "this canvas is not a Webhook canvas".
func TestAgentWebhookProxyReportsAnUnreachableEngineAsAGatewayFailure(t *testing.T) {
	env := setupTestEnv(t)
	agentID := seedWebhookAgent(t, env)
	srv, _ := stubEngine(t, func(http.ResponseWriter, *http.Request) {})
	engineURL := srv.URL
	srv.Close() // closed before the request: the connection is refused
	r := webhookTestServer(t, env, engineURL)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook?credential=cred-1",
		strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status: got %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "50266") {
		t.Fatalf("body does not carry the gateway code 50266: %s", rec.Body.String())
	}
}

// TestCreateAgentWebhookCredentialRewritesTheURLToThisGateway: the engine's
// `webhook_url` is a path on the engine, so returning it verbatim would hand the
// operator a URL that cannot work (the engine is not reachable from outside).
func TestCreateAgentWebhookCredentialRewritesTheURLToThisGateway(t *testing.T) {
	env := setupTestEnv(t)
	agentID := seedWebhookAgent(t, env)
	srv, call := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"credential":"cred-abc","webhook_url":"/api/v1/agents/` +
			agentID + `/webhook?credential=cred-abc"},"message":"success"}`))
	})
	r := webhookTestServer(t, env, srv.URL)

	token := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook/credentials", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d (body %q)", rec.Code, rec.Body.String())
	}
	if call.method != http.MethodPost || call.path != "/api/v1/agents/"+agentID+"/webhook/credentials" {
		t.Fatalf("engine call: %s %s", call.method, call.path)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"credential":"cred-abc"`) {
		t.Fatalf("the credential did not reach the caller: %s", body)
	}
	// The recorder's request host is "example.com"; the rewritten URL must be an
	// absolute URL on the gateway that keeps the engine's path and query.
	if !strings.Contains(body, `"webhook_url":"http://example.com/api/v1/agents/`+agentID+
		`/webhook?credential=cred-abc"`) {
		t.Fatalf("webhook_url was not rewritten to this gateway: %s", body)
	}
}

// TestCreateAgentWebhookCredentialDoesNotReportASuccessItCannotDeliver: the
// credential is shown once, so a 200 with an empty data object would spend the
// caller's single chance to read it.
func TestCreateAgentWebhookCredentialDoesNotReportASuccessItCannotDeliver(t *testing.T) {
	tests := []struct {
		name       string
		engineBody string
		wantStatus int
		wantCode   string
	}{
		{name: "no data at all", engineBody: `{"code":0,"data":null,"message":"success"}`,
			wantStatus: http.StatusBadGateway, wantCode: "50266"},
		{name: "data without the credential", engineBody: `{"code":0,"data":{"webhook_url":"/x"},"message":"success"}`,
			wantStatus: http.StatusBadGateway, wantCode: "50266"},
		{name: "engine refused", engineBody: `{"code":102,"data":null,"message":"Agent not found."}`,
			wantStatus: http.StatusBadRequest, wantCode: "41140"},
		{name: "not an envelope", engineBody: `<html>oops</html>`,
			wantStatus: http.StatusBadGateway, wantCode: "50266"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := setupTestEnv(t)
			agentID := seedWebhookAgent(t, env)
			srv, _ := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.engineBody))
			})
			r := webhookTestServer(t, env, srv.URL)

			token := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook/credentials", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != test.wantStatus {
				t.Fatalf("status: got %d, want %d (body %q)", rec.Code, test.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), test.wantCode) {
				t.Fatalf("body does not carry code %s: %s", test.wantCode, rec.Body.String())
			}
		})
	}
}

// TestAgentWebhookTestTriggerNeedsASessionAndTheAgentScope: the test trigger runs
// the workflow on the caller's behalf, so it must not be reachable the way the
// production trigger is.
func TestAgentWebhookTestTriggerNeedsASessionAndTheAgentScope(t *testing.T) {
	env := setupTestEnv(t)
	agentID := seedWebhookAgent(t, env)
	srv, call := stubEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"finished":true},"message":"success"}`))
	})
	r := webhookTestServer(t, env, srv.URL)

	anonymous := httptest.NewRecorder()
	r.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook/test",
		strings.NewReader(`{"order_id":1}`)))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous test trigger: got %d, want 401", anonymous.Code)
	}
	if call.path != "" {
		t.Fatalf("an anonymous caller reached the engine: %s", call.path)
	}

	token := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentID+"/webhook/test",
		strings.NewReader(`{"order_id":1}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("test trigger: got %d (body %q)", rec.Code, rec.Body.String())
	}
	if want := "/api/v1/agents/" + agentID + "/webhook/test"; call.path != want {
		t.Fatalf("engine path: got %q, want %q", call.path, want)
	}
	if call.body != `{"order_id":1}` {
		t.Fatalf("test payload was re-encoded: %q", call.body)
	}
	if !strings.Contains(rec.Body.String(), `"finished":true`) {
		t.Fatalf("the engine trace did not reach the caller: %s", rec.Body.String())
	}
}

package router_test

// doc/400 — a refused request must cost nothing, and "nothing" has to survive the
// next request.
//
// doc/398 measured the *arithmetic* on the live deployment: three refusals in a row
// and `X-Quota-Requests-Remaining` did not move. That reading was true for the routes
// it happened to touch, and it was true for a reason nobody had written down: the
// service functions that fail call `ReleaseGatewayQuotaWithBucket`, and the handler's
// own refusal helper deliberately does not. Where the service does not release - the
// two stream routes that refuse *before* they call the provider - the reservation is
// left pending, and only the opportunistic reaper (one minute, and only when the key
// is used again) puts it back.
//
// The consequence is a budget that moves without a request being served: with a
// request quota of N, N quick refusals hold N pending units, and the next legitimate
// request is answered 42930 — "insufficient quota" for a key that has spent nothing.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// gatewayQuotaKey creates a key with a monthly request quota and returns its secret.
func gatewayQuotaKey(t *testing.T, app *testApp, token, name, scopes string, requestQuota int64) string {
	t.Helper()
	payload := fmt.Sprintf(`{"name":%q,"request_quota":%d}`, name, requestQuota)
	if scopes != "" {
		payload = fmt.Sprintf(`{"name":%q,"request_quota":%d,"scopes":%s}`, name, requestQuota, scopes)
	}
	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/keys", token, []byte(payload))
	if resp.StatusCode != 200 {
		t.Fatalf("create api key with request quota: %d %s", resp.StatusCode, body)
	}
	var out struct {
		Data struct {
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode api key: %v (%s)", err, body)
	}
	if out.Data.Secret == "" {
		t.Fatalf("api key has no secret: %s", body)
	}
	return out.Data.Secret
}

// TestARefusedStreamDoesNotSpendTheRequestBudget is the case doc/396's third item
// asked for, read from the outside: the budget a caller is told about must be the
// budget a caller gets.
//
// The quota is one request. One refusal, then one request that is served: the second
// call has to succeed, because the first one served nothing. Before the fix the
// refused stream left its reservation pending and the served request answered 42930.
func TestARefusedStreamDoesNotSpendTheRequestBudget(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayQuotaKey(t, app, token, "gw-quota-refusal", `{"routes":["search-app"]}`, 1)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	searchApp, err := app.svc.CreateSearchApp(t.Context(), model.PlatformTenantID, "gw-quota-search",
		&ragflow.SearchConfig{KbIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("create search app: %v", err)
	}
	if err := app.svc.SetSearchAppOwner(t.Context(), searchApp, admin.ID); err != nil {
		t.Fatalf("set search app owner: %v", err)
	}

	// 1. A refusal: the app does not exist, so nothing was served.
	resp, body := gatewayPost(t, app, "/v1/search-apps/not-a-search-app/completions", secret,
		`{"stream":true,"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown search app must be refused with 404, got %d %s", resp.StatusCode, body)
	}

	// 2. The one request the key may spend. It must be served.
	resp, body = gatewayPost(t, app, "/v1/search-apps/"+searchApp.ID+"/completions", secret,
		`{"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a refusal served nothing, so the quota-1 key must still answer once: got %d %s",
			resp.StatusCode, body)
	}

	// 3. And now the budget really is spent: the next call is the honest 429.
	resp, body = gatewayPost(t, app, "/v1/search-apps/"+searchApp.ID+"/completions", secret,
		`{"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the second served request must hit the request budget: got %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "42930") {
		t.Fatalf("the budget refusal must carry 42930, got %s", body)
	}
}

// TestAnAgentStreamRefusalDoesNotSpendTheRequestBudget is the same reading on the
// other stream route: the reservation is taken before the agent is looked up, and
// "no such agent" is refused by the service without touching the ledger.
func TestAnAgentStreamRefusalDoesNotSpendTheRequestBudget(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayQuotaKey(t, app, token, "gw-quota-agent", `{"routes":["agent"]}`, 1)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	agent, err := app.svc.CreateAgent(t.Context(), model.PlatformTenantID, "gw-quota-agent",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if err := app.svc.SetAgentOwner(t.Context(), agent, admin.ID); err != nil {
		t.Fatalf("set agent owner: %v", err)
	}

	resp, body := gatewayPost(t, app, "/v1/agents/not-an-agent/completions", secret,
		`{"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown agent must be refused with 404, got %d %s", resp.StatusCode, body)
	}

	resp, body = gatewayPost(t, app, "/v1/agents/"+agent.ID+"/completions", secret,
		`{"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the refusal served nothing, so the quota-1 key must still answer once: got %d %s",
			resp.StatusCode, body)
	}
}

// TestARefusalDoesNotLeaveAPendingReservationBehind reads the ledger itself, not
// the header. Repeated refusals with a generous budget must leave `pending` and
// `pending_requests` at zero: a leak that stays under the limit is invisible in the
// remaining-budget reading, and then fires in the field when a key is near its cap.
func TestARefusalDoesNotLeaveAPendingReservationBehind(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayQuotaKey(t, app, token, "gw-quota-leak", `{"routes":["search-app","agent","chat"]}`, 50)

	for i := 0; i < 5; i++ {
		resp, body := gatewayPost(t, app, "/v1/search-apps/not-a-search-app/completions", secret,
			`{"stream":true,"question":"q"}`)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("refusal %d: expected 404, got %d %s", i, resp.StatusCode, body)
		}
		resp, body = gatewayPost(t, app, "/v1/agents/not-an-agent/completions", secret,
			`{"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("refusal %d (agent): expected 404, got %d %s", i, resp.StatusCode, body)
		}
	}

	var key model.APIKey
	if err := app.db.Where("name = ?", "gw-quota-leak").First(&key).Error; err != nil {
		t.Fatal(err)
	}
	var limit model.QuotaLimit
	if err := app.db.Where("key_id = ?", key.ID).First(&limit).Error; err != nil {
		t.Fatalf("the key's quota row must exist after ten reservations: %v", err)
	}
	if limit.Pending != 0 || limit.PendingRequests != 0 {
		t.Fatalf("ten refusals must leave no in-flight reservation, got pending=%d pending_requests=%d",
			limit.Pending, limit.PendingRequests)
	}
	if limit.RequestsUsed != 0 {
		t.Fatalf("a refusal is not a served request, got requests_used=%d", limit.RequestsUsed)
	}
}

// TestAPipelineCanvasRefusalDoesNotSpendTheRequestBudget is the refusal that is
// decided *inside* the service, after every door check has passed: the canvas exists,
// the key may call it, and the answer is "this is a data pipeline" (40162, doc/395).
//
// This is the case that leaked. The handler's refusal helper never released, on the
// assumption that the service had, and this refusal happens before the service calls
// anything that meters. With a request budget of one, that one refusal held the only
// unit the key had.
func TestAPipelineCanvasRefusalDoesNotSpendTheRequestBudget(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayQuotaKey(t, app, token, "gw-quota-canvas", `{"routes":["agent"]}`, 1)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	pipeline, err := app.svc.CreateAgent(t.Context(), model.PlatformTenantID, "gw-quota-pipeline",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryDataflow)
	if err != nil {
		t.Fatalf("create pipeline canvas: %v", err)
	}
	if err := app.svc.SetAgentOwner(t.Context(), pipeline, admin.ID); err != nil {
		t.Fatalf("set agent owner: %v", err)
	}
	agent, err := app.svc.CreateAgent(t.Context(), model.PlatformTenantID, "gw-quota-chat",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if err := app.svc.SetAgentOwner(t.Context(), agent, admin.ID); err != nil {
		t.Fatalf("set agent owner: %v", err)
	}

	resp, body := gatewayPost(t, app, "/v1/agents/"+pipeline.ID+"/completions", secret,
		`{"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "40162") {
		t.Fatalf("a data pipeline must be refused with 400/40162, got %d %s", resp.StatusCode, body)
	}

	resp, body = gatewayPost(t, app, "/v1/agents/"+agent.ID+"/completions", secret,
		`{"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the refusal served nothing, so the quota-1 key must still answer once: got %d %s",
			resp.StatusCode, body)
	}
}

// TestAStreamThatStartedIsChargedEvenWhenItBreaks is the opposite direction, and the
// half that keeps the first fix honest: releasing every failure would make an aborted
// stream free. A stream that delivered a frame spent the provider's tokens, so it
// costs its request unit - and the next call is the honest 429.
func TestAStreamThatStartedIsChargedEvenWhenItBreaks(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayQuotaKey(t, app, token, "gw-quota-started", `{"routes":["search-app"]}`, 1)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	searchApp, err := app.svc.CreateSearchApp(t.Context(), model.PlatformTenantID, "gw-quota-broken",
		&ragflow.SearchConfig{KbIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("create search app: %v", err)
	}
	if err := app.svc.SetSearchAppOwner(t.Context(), searchApp, admin.ID); err != nil {
		t.Fatalf("set search app owner: %v", err)
	}

	// The fault reproduces an upstream that delivers its answer and then drops the
	// connection: a frame reaches the client, the status line is already 200.
	app.mock.ConfigureStreamFault(ragflow.StreamFault{TransportError: "upstream connection dropped"})
	resp, body := gatewayPost(t, app, "/v1/search-apps/"+searchApp.ID+"/completions", secret,
		`{"stream":true,"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a stream that delivered a frame stays 200, got %d %s", resp.StatusCode, body)
	}

	var key model.APIKey
	if err := app.db.Where("name = ?", "gw-quota-started").First(&key).Error; err != nil {
		t.Fatal(err)
	}
	var limit model.QuotaLimit
	if err := app.db.Where("key_id = ?", key.ID).First(&limit).Error; err != nil {
		t.Fatalf("the key's quota row must exist: %v", err)
	}
	if limit.RequestsUsed != 1 || limit.PendingRequests != 0 {
		t.Fatalf("a started stream must cost exactly one request, got used=%d pending=%d",
			limit.RequestsUsed, limit.PendingRequests)
	}

	resp, body = gatewayPost(t, app, "/v1/search-apps/"+searchApp.ID+"/completions", secret,
		`{"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "42930") {
		t.Fatalf("the request budget of one is spent by the started stream: got %d %s", resp.StatusCode, body)
	}
}

// TestAChatStreamThatStartedIsChargedToo is the same rule on the chat-assistant
// stream. It is the one path where the old code *wrote the refund down* rather than
// leaving it to the reaper: `failChatAppStream` released the reservation for every
// failure, including one that happened after the answer had started. The handler owns
// "did it start"; the service cannot see it, so the settlement moved there and this
// case pins the direction (doc/400).
func TestAChatStreamThatStartedIsChargedToo(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)

	chat, err := app.svc.CreateChat(t.Context(), model.PlatformTenantID, "gw-quota-chat", nil)
	if err != nil {
		t.Fatalf("create chat: %v", err)
	}
	secret := gatewayQuotaKey(t, app, token, "gw-quota-chat",
		`{"routes":["chat"],"chat_apps":["`+chat.ID+`"]}`, 1)

	app.mock.ConfigureStreamFault(ragflow.StreamFault{
		ContentBeforeFault: "partial answer",
		TransportError:     "upstream connection dropped",
	})
	resp, body := gatewayPost(t, app, "/v1/chat/completions", secret,
		`{"chat_id":"`+chat.ID+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a stream that delivered a frame stays 200, got %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "partial answer") {
		t.Fatalf("the delivered frame is missing: %s", body)
	}

	var key model.APIKey
	if err := app.db.Where("name = ?", "gw-quota-chat").First(&key).Error; err != nil {
		t.Fatal(err)
	}
	var limit model.QuotaLimit
	if err := app.db.Where("key_id = ?", key.ID).First(&limit).Error; err != nil {
		t.Fatalf("the key's quota row must exist: %v", err)
	}
	if limit.RequestsUsed != 1 || limit.PendingRequests != 0 {
		t.Fatalf("a started chat stream must cost exactly one request, got used=%d pending=%d",
			limit.RequestsUsed, limit.PendingRequests)
	}

	resp, body = gatewayPost(t, app, "/v1/chat/completions", secret,
		`{"chat_id":"`+chat.ID+`","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "42930") {
		t.Fatalf("the request budget of one is spent by the started stream: got %d %s", resp.StatusCode, body)
	}
}

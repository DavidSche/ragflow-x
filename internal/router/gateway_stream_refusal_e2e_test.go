package router_test

// doc/394 — the three API-key streams behind `/v1/*` had the same early-commit
// defect doc/393 §6 fixed for the workbench route: `c.Writer.WriteHeader(200)`
// ran *before* the service was asked, so a refusal could only reach the client as
// `200` plus a `data: {"error": ...}` frame.
//
// The cost is not cosmetic. Every OpenAI-compatible client checks the status
// first: a 200 means "the answer started", and the frame is then read as a
// mid-answer failure of a request that was never accepted. The refusal below
// (`400/40162`, "this canvas is a data pipeline") was even designed to be
// *refusable* — the conversation centre branches on its code — and through the
// gateway it arrived as a model failure instead.
//
// These cases read the response the way a customer's client does: status first,
// then the envelope. They go through the production router (API-key middleware,
// scope checks, quota reservation), not through a handler built by the test.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// gatewayAPIKey creates a key owned by `token`'s user and returns its secret.
func gatewayAPIKey(t *testing.T, app *testApp, token, name, scopes string) string {
	t.Helper()
	payload := fmt.Sprintf(`{"name":%q}`, name)
	if scopes != "" {
		payload = fmt.Sprintf(`{"name":%q,"scopes":%s}`, name, scopes)
	}
	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/keys", token, []byte(payload))
	if resp.StatusCode != 200 {
		t.Fatalf("create api key: %d %s", resp.StatusCode, body)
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

// gatewayPost sends one request to the API-key surface (no session cookie, only
// the bearer secret) and returns the response plus its body.
func gatewayPost(t *testing.T, app *testApp, path, secret, payload string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, app.ts.URL+path, bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return resp, buf.Bytes()
}

// TestAnAPIKeyAgentStreamRefusesAPipelineCanvasWithItsStatus is the gateway half
// of doc/393's 40162 case: the same refusal, one surface over.
func TestAnAPIKeyAgentStreamRefusesAPipelineCanvasWithItsStatus(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayAPIKey(t, app, token, "gw-agent-stream", `{"routes":["agent"]}`)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	pipeline, err := app.svc.CreateAgent(t.Context(), model.PlatformTenantID, "Ingest Pipeline (gw)",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryDataflow)
	if err != nil {
		t.Fatalf("create pipeline canvas: %v", err)
	}
	if err := app.svc.SetAgentOwner(t.Context(), pipeline, admin.ID); err != nil {
		t.Fatalf("set agent owner: %v", err)
	}

	resp, body := gatewayPost(t, app, "/v1/agents/"+pipeline.ID+"/completions", secret,
		`{"stream":true,"messages":[{"role":"user","content":"how do I renew a contract"}]}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a pipeline canvas must be refused with 400 through the gateway too, got %d %s", resp.StatusCode, body)
	}
	var envelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("the refusal must be an envelope, not a stream frame: %v (%s)", err, body)
	}
	if envelope.Code != 40162 {
		t.Fatalf("the envelope must carry 40162, got %d (%s)", envelope.Code, body)
	}
	if strings.Contains(string(body), "data: {") {
		t.Fatalf("a refusal must not travel as an SSE frame: %s", body)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/event-stream") {
		t.Fatalf("a refused request must not be labelled text/event-stream: %q", ct)
	}
}

// TestAnAPIKeySearchAppStreamKeepsItsFramesOnceItStarted is the control for the
// two refusals around it: a stream that really did deliver a frame must keep
// answering 200 and put the failure in-band (doc/227 C3.3). Without this, "answer
// everything with a status" would also satisfy the cases above.
//
// The mock provider's search-app stream is the honest way to produce that shape:
// it writes the answer frame first and then reproduces the fault, exactly like an
// upstream that delivers its answer and then drops the connection.
func TestAnAPIKeySearchAppStreamKeepsItsFramesOnceItStarted(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	secret := gatewayAPIKey(t, app, token, "gw-search-stream", `{"routes":["search-app"]}`)

	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	searchApp, err := app.svc.CreateSearchApp(t.Context(), model.PlatformTenantID, "gw-search",
		&ragflow.SearchConfig{KbIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("create search app: %v", err)
	}
	if err := app.svc.SetSearchAppOwner(t.Context(), searchApp, admin.ID); err != nil {
		t.Fatalf("set search app owner: %v", err)
	}

	app.mock.ConfigureStreamFault(ragflow.StreamFault{TransportError: "upstream connection dropped"})
	if got := app.mock.StreamFaultCalls(); got != 0 {
		t.Fatalf("fault must be armed for exactly one call, saw %d consumed already", got)
	}

	resp, body := gatewayPost(t, app, "/v1/search-apps/"+searchApp.ID+"/completions", secret,
		`{"stream":true,"question":"what is in the contract"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a stream that delivered a frame must stay 200, got %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("a started stream must be labelled text/event-stream, got %q", ct)
	}
	if !strings.Contains(string(body), "mock answer for: what is in the contract") {
		t.Fatalf("the delivered frame is missing: %s", body)
	}
	if !strings.Contains(string(body), `"type":"gateway_error"`) {
		t.Fatalf("a failure after the first frame must travel in-band: %s", body)
	}
	if got := app.mock.StreamFaultCalls(); got != 1 {
		t.Fatalf("the armed fault must have been consumed once, got %d", got)
	}
}

// TestAnAPIKeyModelStreamAnswersAFailedUpstreamWithAStatus covers the third
// stream: the model-route passthrough. It is the one an OpenAI SDK talks to, so a
// 200 here is read as `choices` and the error frame is read as a broken answer.
func TestAnAPIKeyModelStreamAnswersAFailedUpstreamWithAStatus(t *testing.T) {
	// A provider that is reachable but refuses: the gateway must forward the
	// refusal as a status, not as a frame inside a started answer.
	providerSrv := newFailingProvider(t)
	defer providerSrv.Close()

	app := newTestApp(t)
	defer app.close()
	token := app.login(t)

	provBody := fmt.Sprintf(`{"provider_type":"openai","name":"refusing","base_url":%q,"api_key":"sk-refuse","model_name":"m","register":false}`, providerSrv.URL)
	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/model-providers", token, []byte(provBody))
	if resp.StatusCode != 200 {
		t.Fatalf("create provider: %d %s", resp.StatusCode, body)
	}
	var prov struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &prov); err != nil {
		t.Fatal(err)
	}
	routeBody := fmt.Sprintf(`{"provider_id":%q,"model_alias":"refusing-model","target_model":"m"}`, prov.Data.ID)
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/model-routes", token, []byte(routeBody))
	if resp.StatusCode != 200 {
		t.Fatalf("create route: %d %s", resp.StatusCode, body)
	}
	secret := gatewayAPIKey(t, app, token, "gw-model-stream", "")

	resp, body = gatewayPost(t, app, "/v1/chat/completions", secret,
		`{"model":"refusing-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("the provider's own 502 must be forwarded as 502, got %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "model endpoint is down") {
		t.Fatalf("the provider's own body must be what the caller reads, got %s", body)
	}
	if strings.Contains(string(body), "data: {") {
		t.Fatalf("a refusal must not travel as an SSE frame: %s", body)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/event-stream") {
		t.Fatalf("a refused request must not be labelled text/event-stream: %q", ct)
	}
}

// newFailingProvider is an upstream that answers every request with a 502, which
// is what a provider whose model endpoint is down looks like from the gateway.
func newFailingProvider(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"message":"model endpoint is down"}}`)
	}))
}

// TestAWorkbenchSearchAppStreamRefusesAnUnknownAppWithAStatus is the fourth
// stream: the workbench route the console itself calls. It carried the same
// `c.Status(200)` before the service, so "this app does not exist here" reached
// the browser as a started stream whose first frame was an error.
func TestAWorkbenchSearchAppStreamRefusesAnUnknownAppWithAStatus(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/search-apps/not-a-search-app/completion/stream",
		token, []byte(`{"question":"what is in the contract"}`))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown search app must be refused with 404, got %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "data: {") {
		t.Fatalf("a refusal must not travel as an SSE frame: %s", body)
	}
	var envelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("the refusal must be an envelope: %v (%s)", err, body)
	}
	if envelope.Code == 0 {
		t.Fatalf("a refusal must carry a business code, got %s", body)
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/event-stream") {
		t.Fatalf("a refused request must not be labelled text/event-stream: %q", ct)
	}
}

// TestAWorkbenchSearchAppStreamStillAnswersFramesOnceStarted is its control: the
// same route, a real app, and the stream the console expects - once with an answer
// and once with the upstream dying after the first frame, which must stay a 200
// with the failure in-band (doc/227 C3.3). Without the second half, "answer every
// failure with a status" would also satisfy the refusal case.
func TestAWorkbenchSearchAppStreamStillAnswersFramesOnceStarted(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	token := app.login(t)
	var admin model.User
	if err := app.db.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	searchApp, err := app.svc.CreateSearchApp(t.Context(), model.PlatformTenantID, "console-search",
		&ragflow.SearchConfig{KbIDs: []string{"kb-1"}})
	if err != nil {
		t.Fatalf("create search app: %v", err)
	}
	if err := app.svc.SetSearchAppOwner(t.Context(), searchApp, admin.ID); err != nil {
		t.Fatalf("set search app owner: %v", err)
	}

	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/search-apps/"+searchApp.ID+"/completion/stream",
		token, []byte(`{"question":"what is in the contract"}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a started stream must stay 200, got %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("a started stream must be labelled text/event-stream, got %q", ct)
	}
	if !strings.Contains(string(body), "mock answer for: what is in the contract") {
		t.Fatalf("the delivered frame is missing: %s", body)
	}

	// The upstream delivers its frame and then drops: the answer really started,
	// so the status must stay 200 and the failure must arrive as the terminal
	// frame the console parses.
	app.mock.ConfigureStreamFault(ragflow.StreamFault{TransportError: "upstream connection dropped"})
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/search-apps/"+searchApp.ID+"/completion/stream",
		token, []byte(`{"question":"what is in the contract"}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a stream that delivered a frame must stay 200, got %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "data: {\"code\":500") {
		t.Fatalf("a failure after the first frame must travel in-band: %s", body)
	}
	if got := app.mock.StreamFaultCalls(); got != 1 {
		t.Fatalf("the armed fault must have been consumed once, got %d", got)
	}
}

// TestAGatewayRefusalIsNotReplayedAsAnAnswer is doc/398's live finding, pinned.
//
// The request meter was already right: on the live deployment three refused
// requests against a `request_quota=2` key were all served, the advertised
// remaining never fell, and the two control requests that followed spent exactly
// one each. What was wrong was the *idempotency record*. A provider's 502 was
// written with `CompleteGatewayIdempotency`, i.e. "this request finished and this
// is its answer", and `gatewayIdempotencyReplay` answers a completed record with
// HTTP 200. Retrying with the same Idempotency-Key therefore turned a failure
// into a success whose body was an error document — the one shape an
// OpenAI-style client has no way to interpret.
//
// The rule these cases hold: a refusal leaves a record that says "failed", and no
// replay of it is ever a 2xx.
func TestAGatewayRefusalIsNotReplayedAsAnAnswer(t *testing.T) {
	providerSrv := newFailingProvider(t)
	defer providerSrv.Close()

	app := newTestApp(t)
	defer app.close()
	token := app.login(t)

	provBody := fmt.Sprintf(`{"provider_type":"openai","name":"refusing","base_url":%q,"api_key":"sk-refuse","model_name":"m","register":false}`, providerSrv.URL)
	resp, body := app.doAuth(t, http.MethodPost, "/api/v1/model-providers", token, []byte(provBody))
	if resp.StatusCode != 200 {
		t.Fatalf("create provider: %d %s", resp.StatusCode, body)
	}
	var prov struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &prov); err != nil {
		t.Fatal(err)
	}
	routeBody := fmt.Sprintf(`{"provider_id":%q,"model_alias":"refusing-model","target_model":"m"}`, prov.Data.ID)
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/model-routes", token, []byte(routeBody))
	if resp.StatusCode != 200 {
		t.Fatalf("create route: %d %s", resp.StatusCode, body)
	}
	secret := gatewayAPIKey(t, app, token, "gw-replay", "")

	for _, stream := range []bool{false, true} {
		payload := `{"model":"refusing-model","messages":[{"role":"user","content":"hi"}]}`
		if stream {
			payload = `{"model":"refusing-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`
		}
		key := fmt.Sprintf("replay-key-%v", stream)

		first, firstBody := gatewayPostIdem(t, app, "/v1/chat/completions", secret, payload, key)
		if first.StatusCode != http.StatusBadGateway {
			t.Fatalf("stream=%v: the first attempt must forward the provider's 502, got %d %s", stream, first.StatusCode, firstBody)
		}

		replay, replayBody := gatewayPostIdem(t, app, "/v1/chat/completions", secret, payload, key)
		if replay.StatusCode >= 200 && replay.StatusCode < 300 {
			t.Fatalf(
				"stream=%v: replaying a refused request answered HTTP %d — a failure must never be replayed as an answer: %s",
				stream, replay.StatusCode, replayBody,
			)
		}
		if replay.StatusCode == http.StatusBadGateway && !strings.Contains(string(replayBody), "50241") {
			t.Fatalf("stream=%v: the replay must say the request previously failed, got %s", stream, replayBody)
		}
		if strings.Contains(string(replayBody), "model endpoint is down") && replay.StatusCode == http.StatusOK {
			t.Fatalf("stream=%v: the provider's error body came back as an answer: %s", stream, replayBody)
		}
	}
}

// gatewayPostIdem is gatewayPost with an Idempotency-Key, so the same request can
// be sent twice and the replay path exercised.
func gatewayPostIdem(t *testing.T, app *testApp, path, secret, payload, idempotencyKey string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, app.ts.URL+path, bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return resp, buf.Bytes()
}

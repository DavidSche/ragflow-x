package router_test

// doc/387 — "a role that may only talk" must be able to talk to an *agent* app,
// through the three HTTP steps the conversation centre actually performs:
//
//	GET  /api/v1/agents/:id/detail                   (read)
//	POST /api/v1/agents/:id/sessions                 (session:create)
//	POST /api/v1/agents/:id/chat/completions/stream   (execute)
//
// The route table is the production one (`router.New`), not a copy of it: the
// defect this pins was exactly a disagreement between two gates on the same
// action — the middleware asked `session:create`, the handler asked `manage`.
// A test that rebuilt its own rule table could reproduce that disagreement and
// still pass.
//
// Before the fix, step 2 answered 40305 for every `business_user`/`team_admin`
// (the roles the permission matrix grants `session:create@agent` and withholds
// `manage@agent` from), which is what "agent 类型应用在对话窗口里用不了" looked
// like from the outside: the first message never got a session to stream into.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// conversationActor is one login on one tenant, with the role the matrix gave it.
type conversationActor struct {
	userID string
	token  string
}

// conversationTenant is a tenant whose admin may author an agent and whose talker
// may only converse.
type conversationTenant struct {
	tenantID string
	admin    conversationActor
	talker   conversationActor
	agentID  string
}

func seedConversationTenant(t *testing.T, app *testApp, suffix, agentTitle string) conversationTenant {
	t.Helper()
	ctx := t.Context()
	tenant, err := app.svc.CreateTenant(ctx, "conv-tenant-"+suffix)
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	author, err := app.svc.CreateUser(ctx, tenant.ID, model.RolePlatformAdmin, service.CreateUserRequest{
		Username: "conv-admin-" + suffix, Password: "password123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatalf("create tenant admin: %v", err)
	}
	talker, err := app.svc.CreateUser(ctx, tenant.ID, model.RolePlatformAdmin, service.CreateUserRequest{
		Username: "conv-talker-" + suffix, Password: "password123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatalf("create business user: %v", err)
	}
	agent, err := app.svc.CreateAgent(ctx, tenant.ID, agentTitle,
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if err := app.svc.SetAgentOwner(ctx, agent, author.ID); err != nil {
		t.Fatalf("set agent owner: %v", err)
	}
	adminToken, err := app.svc.JWT.IssueAccess(author.ID, tenant.ID, author.Username, model.RoleTenantAdmin)
	if err != nil {
		t.Fatalf("issue admin token: %v", err)
	}
	talkToken, err := app.svc.JWT.IssueAccess(talker.ID, tenant.ID, talker.Username, model.RoleBusinessUser)
	if err != nil {
		t.Fatalf("issue talker token: %v", err)
	}
	return conversationTenant{
		tenantID: tenant.ID,
		admin:    conversationActor{userID: author.ID, token: adminToken},
		talker:   conversationActor{userID: talker.ID, token: talkToken},
		agentID:  agent.ID,
	}
}

// TestBusinessUserCanOpenAnAgentSessionAndSpeak is the end-to-end form of the user
// report behind doc/387: an agent-type application a "may only talk" account can
// see, but could not start a conversation with.
func TestBusinessUserCanOpenAnAgentSessionAndSpeak(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	env := seedConversationTenant(t, app, "a", "Approval Workflow")

	// The role really is "may only talk": it holds session:create without manage.
	if err := app.svc.Authorize(t.Context(), env.talker.userID, "session:create", "agent"); err != nil {
		t.Fatalf("business_user must hold session:create@agent: %v", err)
	}
	if err := app.svc.Authorize(t.Context(), env.talker.userID, "manage", "agent"); err == nil {
		t.Fatal("business_user must not hold manage@agent; the matrix changed under this test")
	}

	resp, body := app.doAuth(t, http.MethodGet, "/api/v1/agents/"+env.agentID+"/detail", env.talker.token, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("read agent detail as a business user: %d %s", resp.StatusCode, body)
	}

	// Step 2 — the one that used to answer 40305.
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/agents/"+env.agentID+"/sessions", env.talker.token,
		[]byte(`{"name":"first thread"}`))
	if resp.StatusCode != 200 {
		t.Fatalf("business_user could not open an agent session: %d %s", resp.StatusCode, body)
	}
	var sessionOut struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &sessionOut); err != nil {
		t.Fatalf("decode session: %v (%s)", err, body)
	}
	if strings.TrimSpace(sessionOut.Data.ID) == "" {
		t.Fatalf("agent session has no id: %s", body)
	}

	// Step 3 — the stream the conversation window renders.
	streamBody, err := json.Marshal(map[string]interface{}{
		"session_id": sessionOut.Data.ID,
		"messages":   []map[string]string{{"role": "user", "content": "how do I renew a contract"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/agents/"+env.agentID+"/chat/completions/stream", env.talker.token, streamBody)
	if resp.StatusCode != 200 {
		t.Fatalf("business_user could not stream an agent answer: %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "mock agent response") {
		t.Fatalf("stream carried no answer frame: %q", body)
	}
	if strings.Contains(string(body), "permission") {
		t.Fatalf("stream carried a permission error frame: %q", body)
	}
}

// TestAnAgentSessionIsNotOpenToEveryone is the other half of the same rule: the
// handler now asks `session:create`, which must still be a real gate. A viewer
// (read only) may see the canvas and must not be able to open a thread on it —
// otherwise "everyone may create sessions" would be the shape of the fix.
func TestAnAgentSessionIsNotOpenToEveryone(t *testing.T) {
	app := newTestApp(t)
	defer app.close()

	env := seedConversationTenant(t, app, "b", "Blocked Workflow")

	ctx := t.Context()
	viewer, err := app.svc.CreateUser(ctx, env.tenantID, model.RolePlatformAdmin, service.CreateUserRequest{
		Username: "conv-viewer-b", Password: "password123", Role: model.RoleViewer,
	})
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	viewerToken, err := app.svc.JWT.IssueAccess(viewer.ID, env.tenantID, viewer.Username, model.RoleViewer)
	if err != nil {
		t.Fatalf("issue viewer token: %v", err)
	}

	resp, body := app.doAuth(t, http.MethodGet, "/api/v1/agents/"+env.agentID+"/detail", viewerToken, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("a viewer may read the canvas: %d %s", resp.StatusCode, body)
	}
	resp, body = app.doAuth(t, http.MethodPost, "/api/v1/agents/"+env.agentID+"/sessions", viewerToken,
		[]byte(`{"name":"nope"}`))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a viewer must not open an agent session: %d %s", resp.StatusCode, body)
	}
	// The refusal must come from the route table (generic 403), not from a
	// handler-level re-check (40305): two gates for one action is exactly the
	// defect doc/387 is about, just in the other direction.
	if !strings.Contains(string(body), `"code":403`) {
		t.Fatalf("a viewer must be refused by a role answer: %s", body)
	}
	if strings.Contains(string(body), "40305") {
		t.Fatalf("the route table must be the gate; the handler re-checked and answered 40305: %s", body)
	}
}

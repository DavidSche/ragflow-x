package service

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestAgentCreateValidationCodes verifies the create payload validation uses
// codes that do not collide with the memory model-validation codes
// (40097/40098 are owned by memory; agents use 40087/40088).
func TestAgentCreateValidationCodes(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	if _, err := svc.CreateAgent(ctx, "t", "", map[string]interface{}{"x": 1}, false, ""); err == nil {
		t.Fatal("empty title must be rejected")
	} else if he := err.(*httperr.Error); he.Code != 40087 {
		t.Fatalf("empty title expected code 40087, got %d (%s)", he.Code, he.Message)
	}
	if _, err := svc.CreateAgent(ctx, "t", "A", map[string]interface{}{}, false, ""); err == nil {
		t.Fatal("empty dsl must be rejected")
	} else if he := err.(*httperr.Error); he.Code != 40088 {
		t.Fatalf("empty dsl expected code 40088, got %d (%s)", he.Code, he.Message)
	}
}

// TestAgentTenantIsolation verifies agents are owned by a single platform tenant
// and that cross-tenant reads/writes are rejected unless scopeAll.
func TestAgentTenantIsolation(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	ta, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	tb, err := svc.CreateTenant(ctx, "TenantB")
	if err != nil {
		t.Fatal(err)
	}

	agent, err := svc.CreateAgent(ctx, ta.ID, "agent-a", map[string]interface{}{"x": 1}, true, "agent_canvas")
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if agent.ID == "" || agent.TenantID != ta.ID || !agent.Release {
		t.Fatalf("unexpected agent shadow: %+v", agent)
	}

	// Tenant B must not read/detail/update/publish/delete/versions/sessions.
	if _, err := svc.GetAgent(ctx, tb.ID, agent.ID, false); err == nil {
		t.Fatal("tenant B must not read tenant A's agent")
	}
	if _, err := svc.GetAgentDetail(ctx, tb.ID, agent.ID, false); err == nil {
		t.Fatal("tenant B must not read tenant A's agent detail")
	}
	if _, err := svc.UpdateAgent(ctx, tb.ID, agent.ID, "x", nil, nil, false); err == nil {
		t.Fatal("tenant B must not update tenant A's agent")
	}
	if _, err := svc.PublishAgent(ctx, tb.ID, agent.ID, false, false); err == nil {
		t.Fatal("tenant B must not publish/unpublish tenant A's agent")
	}
	if _, err := svc.DeleteAgent(ctx, tb.ID, agent.ID, false); err == nil {
		t.Fatal("tenant B must not delete tenant A's agent")
	}
	if _, err := svc.ListAgentVersions(ctx, tb.ID, agent.ID, false); err == nil {
		t.Fatal("tenant B must not list tenant A's agent versions")
	}
	if _, _, err := svc.ListAgentSessions(ctx, tb.ID, agent.ID, false, ragflow.SessionListOptions{}); err == nil {
		t.Fatal("tenant B must not list tenant A's agent sessions")
	}
	if _, err := svc.CreateAgentSession(ctx, tb.ID, agent.ID, "S", false); err == nil {
		t.Fatal("tenant B must not create a session on tenant A's agent")
	}

	items, total, err := svc.ListAgents(ctx, tb.ID, false, repository.AgentFilter{}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("tenant B leaked tenant A agents: total=%d", total)
	}

	// Owner can operate.
	if got, err := svc.GetAgent(ctx, ta.ID, agent.ID, false); err != nil || got.ID != agent.ID {
		t.Fatalf("owner must read own agent: err=%v got=%+v", err, got)
	}
	sess, err := svc.CreateAgentSession(ctx, ta.ID, agent.ID, "S1", false)
	if err != nil {
		t.Fatalf("owner create session: %v", err)
	}
	if _, err := svc.GetAgentSession(ctx, ta.ID, agent.ID, sess.ID, false); err != nil {
		t.Fatalf("owner get session: %v", err)
	}
	if err := svc.DeleteAgentSession(ctx, ta.ID, agent.ID, sess.ID, false); err != nil {
		t.Fatalf("owner delete session: %v", err)
	}
	if _, err := svc.AgentChatCompletion(ctx, ta.ID, agent.ID, "user-1", []ragflow.Message{{Role: "user", Content: "hi"}}, nil, "req-1", ""); err != nil {
		t.Fatalf("owner completion: %v", err)
	}

	// scopeAll lets platform admins see it.
	_, total, err = svc.ListAgents(ctx, "any", true, repository.AgentFilter{}, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total < 1 {
		t.Fatalf("scopeAll should include the agent, total=%d", total)
	}
	if _, err := svc.GetAgent(ctx, tb.ID, agent.ID, true); err != nil {
		t.Fatalf("scopeAll read should succeed: %v", err)
	}
}

func TestListAgentsExposesConversationCategory(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)

	workflow, err := svc.CreateAgent(ctx, "t", "workflow", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	dataflow, err := svc.CreateAgent(ctx, "t", "dataflow", map[string]interface{}{"x": 1}, false, "dataflow_canvas")
	if err != nil {
		t.Fatal(err)
	}

	items, total, err := svc.ListAgents(ctx, "t", false, repository.AgentFilter{}, 1, 20)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("list agents: total=%d items=%+v err=%v", total, items, err)
	}
	categories := map[string]string{}
	for _, item := range items {
		categories[item.ID] = item.CanvasCategory
	}
	if categories[workflow.ID] != "agent_canvas" || categories[dataflow.ID] != "dataflow_canvas" {
		t.Fatalf("live categories were not mapped: %+v", categories)
	}
}

func TestAgentUploadOwnership(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	ta, _ := svc.CreateTenant(ctx, "TenantA")
	tb, _ := svc.CreateTenant(ctx, "TenantB")
	agent, err := svc.CreateAgent(ctx, ta.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, ta.ID, agent.ID, "user-a", "notes.txt", []byte("agent attachment"))
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.ID == "" || uploaded.Name != "notes.txt" {
		t.Fatalf("unexpected upload: %+v", uploaded)
	}
	if uploaded.UploadTicket == "" {
		t.Fatal("agent upload must issue an attachment reference")
	}
	if _, err := svc.UploadAgentFile(ctx, tb.ID, agent.ID, "user-b", "notes.txt", []byte("agent attachment")); err == nil {
		t.Fatal("tenant B must not upload to tenant A's agent")
	}
}

// deleteFailingClient answers DELETE /agents/{id} with the given error while
// every other call goes to the real client, so a test can put one specific
// failure in front of the delete without a fake engine.
type deleteFailingClient struct {
	ragflow.Client
	err error
}

func (c *deleteFailingClient) DeleteAgent(context.Context, string) error { return c.err }

type detailFailingClient struct {
	ragflow.Client
	err error
}

func (c *detailFailingClient) GetAgent(context.Context, string) (*ragflow.Agent, error) {
	return nil, c.err
}

// TestAgentDetailReportsALostCanvasAsNotFound pins what a stale shadow row reads as.
//
// 151 was repointed from the v1.0.0 engine (:8001) to the v1.1.0 one (:9383) on
// 2026-12-08 and only datasets and models came along (doc/409 T20), so 43 agent rows in
// `rgx_agent` address canvases that are not in the new engine any more. The engine answers
// those reads normally — HTTP 200 with envelope code 103 (`Make sure you have permission to
// access the agent`), its IDOR-mitigation wording for "no such canvas in your tenant") — and
// the service turned that answer into 502/50280. Every agent in the list then opened onto a
// "ragflow get agent failed" toast with an empty page and no way out, which reports a broken
// gateway for a perfectly good answer and hides the one fact an operator needs.
//
// A real outage must keep answering 502/50280: only an *answer* from the engine proves the
// canvas is gone, which is the same rule DeleteAgent follows (engineSaysTheCanvasIsGone).
func TestAgentDetailReportsALostCanvasAsNotFound(t *testing.T) {
	cases := []struct {
		name string
		err  error
		// want is the business code the read must answer with: 404 for a canvas the
		// engine says is gone, 50280 for a read the engine did not answer.
		want int
	}{
		{
			name: "v1.1.0 canvas missing answers 200 + code 103",
			err: &ragflow.Error{
				Code:       103,
				Message:    "Make sure you have permission to access the agent.",
				HTTPStatus: http.StatusOK,
				Type:       ragflow.ErrorTypeBusiness,
			},
			want: 404,
		},
		{
			name: "id-in-path route answers 404",
			err:  ragflow.NewErrorFromResponse(http.StatusNotFound, []byte(`{"code":0,"message":"not found"}`)),
			want: 404,
		},
		{
			name: "unreachable",
			err:  &ragflow.Error{Type: ragflow.ErrorTypeTransport, Message: "connection refused"},
			want: 50280,
		},
		{
			name: "server failure quoting 404",
			err:  ragflow.NewErrorFromResponse(500, []byte(`{"code":404,"message":"internal error while looking up canvas"}`)),
			want: 50280,
		},
		{
			name: "validation answer (code 102) is not gone",
			err:  ragflow.NewErrorFromResponse(http.StatusOK, []byte(`{"code":102,"message":"invalid template name"}`)),
			want: 50280,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc := newAuthzSvc(t)
			tenant, err := svc.CreateTenant(ctx, "TenantDetail")
			if err != nil {
				t.Fatal(err)
			}
			agent, err := svc.CreateAgent(ctx, tenant.ID, "detail-probe", map[string]any{"x": 1}, true, "agent_canvas")
			if err != nil {
				t.Fatalf("create agent: %v", err)
			}
			svc.RAGFlow = &detailFailingClient{Client: svc.RAGFlow, err: tc.err}

			_, err = svc.GetAgentDetail(ctx, tenant.ID, agent.ID, false)
			he, ok := err.(*httperr.Error)
			if !ok {
				t.Fatalf("the service must answer with a typed error, got %v", err)
			}
			if he.Code != tc.want {
				t.Fatalf("want business code %d, got %d/%d (%s)", tc.want, he.Status, he.Code, he.Message)
			}
			if tc.want == 404 && he.Status != 404 {
				t.Fatalf("a gone canvas must answer HTTP 404, got %d", he.Status)
			}
		})
	}
}

// TestDeleteAgentFinishesWhenTheEngineAlreadyLostTheCanvas pins the shape a
// delete must never have: a row nobody can remove.
//
// The engine can lose the canvas first — deleted in RAGFlow's own UI, or a
// delete whose engine leg succeeded and whose local leg then failed. Before
// this, DeleteAgent returned at the engine error, so the ownership row stayed
// in the list forever: reading it answered 50283, and the only endpoint that
// could remove it was the one that failed. The row is a pointer, and a pointer
// whose target is gone is not ownership.
func TestDeleteAgentFinishesWhenTheEngineAlreadyLostTheCanvas(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantGone")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "orphan-candidate", map[string]any{"x": 1}, true, "agent_canvas")
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}

	// The canvas disappears on the engine side, not through this platform.
	if err := svc.RAGFlow.DeleteAgent(ctx, agent.ID); err != nil {
		t.Fatalf("engine delete: %v", err)
	}
	// GetAgentDetail reads the canvas from the engine, so it is the call that
	// notices the canvas is gone. It must say so as 404, not as a gateway failure:
	// the engine answered normally (code 103), and the page needs "this row is a
	// leftover" to offer deleting it (see agentDetailUpstreamError).
	if _, err := svc.GetAgentDetail(ctx, tenant.ID, agent.ID, false); err == nil {
		t.Fatal("precondition: the engine must already have lost the canvas")
	} else if he, ok := err.(*httperr.Error); !ok || he.Status != 404 || he.Code != 404 {
		t.Fatalf("a canvas the engine no longer has reads as 404, got %v", err)
	}

	outcome, err := svc.DeleteAgent(ctx, tenant.ID, agent.ID, false)
	if err != nil {
		t.Fatalf("delete must finish the local cleanup, got %v", err)
	}
	if !outcome.EngineRefused {
		t.Fatal("the outcome must say the engine refused, or the audit has no way to record the drift")
	}
	if outcome.EngineMessage == "" {
		t.Fatal("the outcome must carry the engine's own sentence")
	}
	if shadow, err := svc.Store.GetAgentShadow(ctx, tenant.ID, agent.ID, false); err != nil || shadow != nil {
		t.Fatalf("the ownership row must be gone: shadow=%+v err=%v", shadow, err)
	}
}

// TestDeleteAgentKeepsTheRowWhenTheEngineDidNotAnswer is the other half of the
// rule: only an *answer* proves the canvas is gone.
//
// A transport error, a timeout, a throttled request or a 5xx says nothing about
// whether the canvas still exists. Removing the row on one of those would hand
// away ownership over a network blip — and the engine would still hold the
// canvas, now with no row pointing at it. The third case is the subtle one: an
// engine 500 whose body happens to quote `code: 404` is a server failure that
// mentioned 404, not a server saying the canvas is gone, so the decision reads
// the provider's classification (business vs transport) rather than the number
// in the body.
func TestDeleteAgentKeepsTheRowWhenTheEngineDidNotAnswer(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "unreachable",
			err: &ragflow.Error{
				Type:    ragflow.ErrorTypeTransport,
				Message: "connection refused",
				Cause:   errors.New("dial tcp 203.0.113.10:9380: connect: connection refused"),
			},
		},
		{
			name: "throttled",
			err:  ragflow.NewErrorFromResponse(429, []byte(`{"code":429,"message":"too many requests"}`)),
		},
		{
			name: "server failure quoting 404",
			err:  ragflow.NewErrorFromResponse(500, []byte(`{"code":404,"message":"internal error while looking up canvas"}`)),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc := newAuthzSvc(t)
			tenant, err := svc.CreateTenant(ctx, "TenantBlip")
			if err != nil {
				t.Fatal(err)
			}
			agent, err := svc.CreateAgent(ctx, tenant.ID, "still-owned", map[string]any{"x": 1}, true, "agent_canvas")
			if err != nil {
				t.Fatalf("create agent: %v", err)
			}
			svc.RAGFlow = &deleteFailingClient{Client: svc.RAGFlow, err: tc.err}

			if _, err := svc.DeleteAgent(ctx, tenant.ID, agent.ID, false); err == nil {
				t.Fatal("a delete the engine did not answer must fail")
			}
			if shadow, err := svc.Store.GetAgentShadow(ctx, tenant.ID, agent.ID, false); err != nil || shadow == nil {
				t.Fatalf("the ownership row must survive an unanswered delete: shadow=%+v err=%v", shadow, err)
			}
		})
	}
}

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// agentGoneClient answers every agent-scoped engine call with one canned error, so a
// table test can ask "what does this route report when the canvas is not in the engine".
//
// GetAgent answers separately: it is the read the chat path uses to tell a refusal from a
// canvas that is gone (`live` nil with no error = the engine returned nothing).
type agentGoneClient struct {
	ragflow.Client
	err    error
	live   *ragflow.Agent
	getErr error
	// gateCanvas serves the pre-provider canvas reads (pipeline classification
	// and egress binding resolution). The provider-refusal tests then observe
	// the configured live/getErr answer.
	gateCanvas      *ragflow.Agent
	gateCanvasReads int
}

func (c *agentGoneClient) GetAgent(context.Context, string) (*ragflow.Agent, error) {
	if c.gateCanvas != nil && c.gateCanvasReads > 0 {
		c.gateCanvasReads--
		return c.gateCanvas, nil
	}
	// A canvas that is explicitly present or explicitly unreadable wins over err (the chat
	// tests need a failing chat call next to a canvas that still reads back); otherwise the
	// read fails the way every other call does.
	if c.getErr != nil {
		return nil, c.getErr
	}
	if c.live != nil {
		return c.live, nil
	}
	return nil, c.err
}

func (c *agentGoneClient) UpdateAgent(context.Context, string, ragflow.UpdateAgentRequest) error {
	return c.err
}

func (c *agentGoneClient) PublishAgentVersion(context.Context, string) (*ragflow.AgentVersion, error) {
	return nil, c.err
}

func (c *agentGoneClient) ListAgentVersions(context.Context, string) ([]ragflow.AgentVersion, error) {
	return nil, c.err
}

func (c *agentGoneClient) GetAgentVersion(context.Context, string, string) (*ragflow.AgentVersion, error) {
	return nil, c.err
}

func (c *agentGoneClient) RollbackAgentVersion(context.Context, string, string) error {
	return c.err
}

func (c *agentGoneClient) ListAgentSessions(context.Context, string, ragflow.SessionListOptions) ([]ragflow.AgentSession, int64, error) {
	return nil, 0, c.err
}

func (c *agentGoneClient) CreateAgentSession(context.Context, string, string) (*ragflow.AgentSession, error) {
	return nil, c.err
}

func (c *agentGoneClient) GetAgentSession(context.Context, string, string) (*ragflow.AgentSession, error) {
	return nil, c.err
}

func (c *agentGoneClient) ListAgentSessionMessages(context.Context, string, string, ragflow.SessionMessagePageOptions) ([]ragflow.Message, string, error) {
	return nil, "", c.err
}

func (c *agentGoneClient) DeleteAgentSession(context.Context, string, string) error {
	return c.err
}

func (c *agentGoneClient) AgentChatCompletion(context.Context, ragflow.CompletionRequest) (*ragflow.CompletionResponse, error) {
	return nil, c.err
}

func (c *agentGoneClient) StreamAgentChatCompletion(context.Context, ragflow.CompletionRequest, io.Writer) error {
	return c.err
}

func (c *agentGoneClient) UploadAgentFile(context.Context, string, string, []byte) (*ragflow.UploadedFile, error) {
	return nil, c.err
}

// canvasMissing is the engine's own answer for a canvas that is not in the caller's
// tenant: HTTP 200 with envelope code 103.
func canvasMissing() error {
	return &ragflow.Error{
		Code:       103,
		Message:    "Make sure you have permission to access the agent.",
		HTTPStatus: http.StatusOK,
		Type:       ragflow.ErrorTypeBusiness,
	}
}

// engineUnreachable is not an answer: nothing is known about whether the canvas exists.
func engineUnreachable() error {
	return &ragflow.Error{Type: ragflow.ErrorTypeTransport, Message: "connection refused"}
}

// sessionMissing is the engine's answer when the session in the path is gone — the child,
// not the canvas.
func sessionMissing() error {
	return ragflow.NewErrorFromResponse(http.StatusOK, []byte(`{"code":404,"message":"agent session not found"}`))
}

// TestAgentScopedCallsReportALostCanvasAsNotFound pins the mapping for every route that is
// scoped to one agent id.
//
// The engine answers "no such canvas in your tenant" as HTTP 200 + envelope code 103 on all
// of them. Only the detail read understood that (agentDetailUpstreamError); the rest still
// answered their own 502 code — 50284 for versions, 50285 for sessions, 50282 for an update,
// 50280 for a publish — so the operator was told the gateway was down when the engine had
// answered perfectly normally, and every one of those routes hid the fact that the row is a
// leftover of an engine repoint (151, doc/409 T20).
//
// A real outage must keep answering the route's own 502: the sentence exists to describe an
// answer, and an unreachable engine gave none.
func TestAgentScopedCallsReportALostCanvasAsNotFound(t *testing.T) {
	ops := []struct {
		name string
		// code is the 502 the route answered before this mapping, kept for outages.
		code int
		call func(svc *Service, tenantID, agentID string) error
	}{
		{
			name: "list versions",
			code: 50284,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.ListAgentVersions(context.Background(), tenantID, agentID, false)
				return err
			},
		},
		{
			name: "get version",
			code: 50284,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.GetAgentVersion(context.Background(), tenantID, agentID, "v1", false)
				return err
			},
		},
		{
			name: "rollback version",
			code: 50282,
			call: func(svc *Service, tenantID, agentID string) error {
				return svc.RollbackAgentVersion(context.Background(), tenantID, agentID, "v1", false)
			},
		},
		{
			name: "list sessions",
			code: 50285,
			call: func(svc *Service, tenantID, agentID string) error {
				_, _, err := svc.ListAgentSessions(context.Background(), tenantID, agentID, false, ragflow.SessionListOptions{})
				return err
			},
		},
		{
			name: "create session",
			code: 50286,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.CreateAgentSession(context.Background(), tenantID, agentID, "probe", false)
				return err
			},
		},
		{
			name: "get session",
			code: 50287,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.GetAgentSession(context.Background(), tenantID, agentID, "s1", false)
				return err
			},
		},
		{
			name: "list session messages",
			// This route reads the session first (the messages live under it), so an
			// unreachable engine surfaces the session read's own code.
			code: 50287,
			call: func(svc *Service, tenantID, agentID string) error {
				_, _, err := svc.ListAgentSessionMessages(context.Background(), tenantID, agentID, "s1", false, ragflow.SessionMessagePageOptions{})
				return err
			},
		},
		{
			name: "delete session",
			code: 50288,
			call: func(svc *Service, tenantID, agentID string) error {
				return svc.DeleteAgentSession(context.Background(), tenantID, agentID, "s1", false)
			},
		},
		{
			name: "update agent",
			code: 50282,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.UpdateAgent(context.Background(), tenantID, agentID, "renamed", map[string]any{"x": 2}, nil, false)
				return err
			},
		},
		{
			name: "publish agent",
			code: 50280,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.PublishAgent(context.Background(), tenantID, agentID, true, false)
				return err
			},
		},
		{
			// The upload is the first call a ghost's chat box makes; it kept the
			// hardcoded 50292 for a while after the other routes learnt to say 404.
			name: "upload file",
			code: 50292,
			call: func(svc *Service, tenantID, agentID string) error {
				_, err := svc.UploadAgentFile(context.Background(), tenantID, agentID, "probe-user", "notes.txt", []byte("attachment body"))
				return err
			},
		},
	}

	for _, op := range ops {
		t.Run(op.name+" / canvas gone", func(t *testing.T) {
			svc, tenantID, agentID := agentGoneFixture(t, canvasMissing())
			err := op.call(svc, tenantID, agentID)
			he := asHTTPError(t, err)
			if he.Status != http.StatusNotFound || he.Code != http.StatusNotFound {
				t.Fatalf("want 404/404, got %d/%d (%s)", he.Status, he.Code, he.Message)
			}
			if he.Message != agentCanvasGoneMessage {
				t.Fatalf("want the one canvas-gone sentence, got %q", he.Message)
			}
		})
		t.Run(op.name+" / engine unreachable keeps its 502", func(t *testing.T) {
			svc, tenantID, agentID := agentGoneFixture(t, engineUnreachable())
			he := asHTTPError(t, op.call(svc, tenantID, agentID))
			if he.Status != http.StatusBadGateway || he.Code != op.code {
				t.Fatalf("want 502/%d, got %d/%d (%s)", op.code, he.Status, he.Code, he.Message)
			}
		})
	}
}

// TestAgentScopedCallsKeepAChildNotFoundOnTheRoute pins the other side of the same
// predicate: a 404 that names the session or version in the path is not "the canvas is
// gone", so it keeps the route's own message instead of the leftover sentence.
func TestAgentScopedCallsKeepAChildNotFoundOnTheRoute(t *testing.T) {
	svc, tenantID, agentID := agentGoneFixture(t, sessionMissing())
	he := asHTTPError(t, func() error {
		_, err := svc.GetAgentSession(context.Background(), tenantID, agentID, "gone", false)
		return err
	}())
	if he.Status != http.StatusNotFound || he.Message != "agent session not found" {
		t.Fatalf("want 404 `agent session not found`, got %d/%d (%s)", he.Status, he.Code, he.Message)
	}
}

// TestAgentChatTellsALostCanvasFromARealRefusal pins the one agent-scoped route whose
// engine answer carries no business code.
//
// The openai-compatible chat route answers a canvas that is not in this tenant with HTTP
// 403 and `{"error":{"message":"Make sure you have permission to access the agent.",
// "type":"permission_error"}}` — exactly the shape a wrong api key produces. The service
// used to flatten it into 502/50289 (`ragflow agent completion failed`). It now asks the
// engine about the canvas on that failure path only: gone → 404 with the leftover sentence;
// a canvas that still reads back → the refusal stands as a gateway failure.
func TestAgentChatTellsALostCanvasFromARealRefusal(t *testing.T) {
	refused := ragflow.NewErrorFromResponse(http.StatusForbidden,
		[]byte(`{"error":{"message":"Make sure you have permission to access the agent.","type":"permission_error"}}`))

	cases := []struct {
		name     string
		getErr   error
		getLive  *ragflow.Agent
		wantCode int
		wantHTTP int
		wantMsg  string
		wantGone bool
	}{
		{
			name:     "refusal whose canvas reads as gone",
			getErr:   canvasMissing(),
			wantCode: 404, wantHTTP: 404, wantMsg: agentCanvasGoneMessage, wantGone: true,
		},
		{
			name:     "refusal whose canvas is still there is a real 502",
			getLive:  &ragflow.Agent{ID: "live", CanvasCategory: "agent_canvas"},
			wantCode: 50289, wantHTTP: 502,
		},
		{
			name:     "a canvas read that failed proves nothing",
			getErr:   engineUnreachable(),
			wantCode: 50289, wantHTTP: 502,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, tenantID, agentID := agentGoneFixture(t, refused)
			svc.RAGFlow.(*agentGoneClient).getErr = tc.getErr
			svc.RAGFlow.(*agentGoneClient).live = tc.getLive
			svc.RAGFlow.(*agentGoneClient).gateCanvasReads = 2

			_, err := svc.AgentChatCompletion(context.Background(), tenantID, agentID, "user-1",
				[]ragflow.Message{{Role: "user", Content: "hi"}}, nil, "req-chat", "")
			he := asHTTPError(t, err)
			if he.Status != tc.wantHTTP || he.Code != tc.wantCode {
				t.Fatalf("want %d/%d, got %d/%d (%s)", tc.wantHTTP, tc.wantCode, he.Status, he.Code, he.Message)
			}
			if tc.wantGone && he.Message != tc.wantMsg {
				t.Fatalf("want %q, got %q", tc.wantMsg, he.Message)
			}
		})
	}
}

// TestAgentChatStreamMapsARefusalBeforeTheFirstByte keeps the streaming route honest on the
// same answer: it answered a ghost with the provider's raw error, which the handler's
// generic branch turned into 500/500 `internal server error` — neither the 404 the row
// deserves nor the 50278 the operation documents for an upstream it could not reach.
func TestAgentChatStreamMapsARefusalBeforeTheFirstByte(t *testing.T) {
	refused := ragflow.NewErrorFromResponse(http.StatusForbidden,
		[]byte(`{"error":{"message":"Make sure you have permission to access the agent.","type":"permission_error"}}`))

	t.Run("canvas gone answers 404", func(t *testing.T) {
		svc, tenantID, agentID := agentGoneFixture(t, refused)
		svc.RAGFlow.(*agentGoneClient).gateCanvasReads = 2
		svc.RAGFlow.(*agentGoneClient).getErr = canvasMissing()
		err := svc.StreamAgentChatCompletion(context.Background(), tenantID, agentID, "user-1",
			[]ragflow.Message{{Role: "user", Content: "hi"}}, nil, "req-stream", "", io.Discard)
		he := asHTTPError(t, err)
		if he.Status != http.StatusNotFound || he.Message != agentCanvasGoneMessage {
			t.Fatalf("want 404 with the canvas-gone sentence, got %d/%d (%s)", he.Status, he.Code, he.Message)
		}
	})

	t.Run("unreachable engine answers the op's 50278", func(t *testing.T) {
		svc, tenantID, agentID := agentGoneFixture(t, engineUnreachable())
		svc.RAGFlow.(*agentGoneClient).gateCanvasReads = 2
		err := svc.StreamAgentChatCompletion(context.Background(), tenantID, agentID, "user-1",
			[]ragflow.Message{{Role: "user", Content: "hi"}}, nil, "req-stream", "", io.Discard)
		he := asHTTPError(t, err)
		if he.Status != http.StatusBadGateway || he.Code != 50278 {
			t.Fatalf("want 502/50278, got %d/%d (%s)", he.Status, he.Code, he.Message)
		}
	})
}

// agentGoneFixture creates a tenant and an agent, then swaps in a client that fails every
// agent-scoped engine call with err.
func agentGoneFixture(t *testing.T, err error) (*Service, string, string) {
	t.Helper()
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, createErr := svc.CreateTenant(ctx, "TenantGoneRoute")
	if createErr != nil {
		t.Fatal(createErr)
	}
	agent, createErr := svc.CreateAgent(ctx, tenant.ID, "gone-probe", map[string]any{"x": 1}, false, "agent_canvas")
	if createErr != nil {
		t.Fatal(createErr)
	}
	svc.RAGFlow = &agentGoneClient{
		Client: svc.RAGFlow, err: err,
		gateCanvas: &ragflow.Agent{ID: agent.ID, Dsl: map[string]interface{}{"x": 1}},
	}
	return svc, tenant.ID, agent.ID
}

// asHTTPError fails the test unless err is the typed platform error the API answers with.
func asHTTPError(t *testing.T, err error) *httperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var he *httperr.Error
	if !errors.As(err, &he) {
		t.Fatalf("expected *httperr.Error, got %T: %v", err, err)
	}
	return he
}

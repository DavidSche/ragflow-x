package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// TestAgentDeleteSurvivesAnEngineThatLostTheCanvas walks the whole path a user
// walks with an orphaned row: the canvas is gone on the engine side, the list
// still shows the agent, and the delete button is the only way out.
//
// It asserts three things at once because all three are load-bearing:
//   - the request succeeds (the row can be removed at all),
//   - the row is actually gone (not a 200 over a surviving row),
//   - the audit detail carries the engine's own sentence, because after this
//     call there is nothing left in the platform that mentions the drift.
func TestAgentDeleteSurvivesAnEngineThatLostTheCanvas(t *testing.T) {
	env := setupTestEnv(t)
	tenantToken := env.tokenFor(t, env.adminID, env.tenantID, model.RoleTenantAdmin)

	agent, err := env.svc.CreateAgent(t.Context(), env.tenantID, "orphaned-agent",
		map[string]interface{}{"nodes": []interface{}{}}, false, model.AgentCanvasCategoryWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	// The canvas disappears on the engine, not through this platform: the same
	// shape as a canvas deleted in RAGFlow's own UI.
	if err := env.svc.RAGFlow.DeleteAgent(t.Context(), agent.ID); err != nil {
		t.Fatal(err)
	}

	resp := env.doRequest(t, http.MethodDelete, "/api/v1/agents/"+agent.ID, nil, tenantToken)
	if resp.Code != http.StatusOK {
		t.Fatalf("delete of an orphaned agent must succeed: got %d body %s", resp.Code, resp.Body.String())
	}

	if shadow, err := env.svc.Store.GetAgentShadow(t.Context(), env.tenantID, agent.ID, false); err != nil || shadow != nil {
		t.Fatalf("the row must be gone: shadow=%+v err=%v", shadow, err)
	}

	audits, err := env.svc.Store.ListAuditsAll(context.Background(), env.tenantID)
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, entry := range audits {
		if entry.Action == "agent.delete" && entry.ResourceID == agent.ID {
			detail = entry.DetailJSON
		}
	}
	if !strings.Contains(detail, "engine_refused") {
		t.Fatalf("the audit detail must say the engine refused, got %q", detail)
	}
}

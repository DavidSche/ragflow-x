package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// ScenarioID: SC-DS-11
// With DataScope active and no grants, chat, agent and search streaming all
// answer 41316 before the first byte is written and before any provider call.
func TestDataScopeStreamingDeniedBeforeFirstByte(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	live := svc.RAGFlow.(*dsBusinessClient)

	if err := svc.Store.UpsertSearchAppShadow(ctx, &model.SearchAppShadow{
		ID: "search-biz-stream", TenantID: tenantID, Name: "biz search", Status: model.TenantStatusActive,
		DatasetIDs: "link-biz-1", OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	live.SetSearchApp("search-biz-stream", []string{"rag-biz-1"}, 100)

	if err := svc.Store.UpsertAgentShadow(ctx, &model.AgentShadow{
		ID: "agent-biz-stream", TenantID: tenantID, Title: "biz agent", Status: model.TenantStatusActive, OwnerID: actorID,
	}); err != nil {
		t.Fatal(err)
	}
	live.SetAgent("agent-biz-stream", conversationalCanvasDsl("rag-biz-1"), 100)

	// Grant only the assistant resource and bind its relation, leaving the
	// dataset ungranted so every path reaches the dataset authorization layer.
	for _, assistantID := range []string{"chat-biz-1", "agent-biz-stream", "search-biz-stream"} {
		dsGrantForTest(t, svc, ds, tenantID, actorID,
			model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, assistantID, model.DataScopeEffectAllow)
		state, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil || state == nil {
			t.Fatalf("state for %s: %+v, %v", assistantID, state, err)
		}
		dsBindRelation(t, svc, ds, tenantID, actorID, assistantID, state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	}

	key := &model.APIKey{TenantID: tenantID, UserID: actorID}
	chatCalls, streamChatCalls := live.ChatCompletionCalls(), live.StreamChatCompletionCalls()
	agentCalls := live.AgentChatCompletionCalls()
	searchCalls := live.SearchAppCompletionCalls()

	var chatOut bytes.Buffer
	status, contentType, err := svc.StreamChatAppCompletion(ctx, key, "chat-biz-1", "",
		[]byte(`{"messages":[{"role":"user","content":"secret question"}]}`), &chatOut, "req-ds-11-chat")
	if dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("chat stream refusal = %v (status=%d ct=%q), want 41316", err, status, contentType)
	}
	if chatOut.Len() != 0 {
		t.Fatalf("chat stream wrote %d bytes before refusal", chatOut.Len())
	}

	var agentOut bytes.Buffer
	if err := svc.StreamAgentChatCompletion(ctx, tenantID, "agent-biz-stream", actorID,
		[]ragflow.Message{{Role: "user", Content: "secret question"}}, nil, "req-ds-11-agent", "", &agentOut); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("agent stream refusal = %v, want 41316", err)
	}
	if agentOut.Len() != 0 {
		t.Fatalf("agent stream wrote %d bytes before refusal", agentOut.Len())
	}

	var searchOut bytes.Buffer
	if err := svc.StreamSearchAppCompletion(ctx, tenantID, actorID, "search-biz-stream",
		"secret question", "req-ds-11-search", false, &searchOut); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("search stream refusal = %v, want 41316", err)
	}
	if searchOut.Len() != 0 {
		t.Fatalf("search stream wrote %d bytes before refusal", searchOut.Len())
	}

	if live.ChatCompletionCalls() != chatCalls || live.StreamChatCompletionCalls() != streamChatCalls ||
		live.AgentChatCompletionCalls() != agentCalls || live.SearchAppCompletionCalls() != searchCalls {
		t.Fatalf("provider reached before DataScope refusal: chat %d/%d -> %d/%d agent %d->%d search %d->%d",
			chatCalls, streamChatCalls, live.ChatCompletionCalls(), live.StreamChatCompletionCalls(),
			agentCalls, live.AgentChatCompletionCalls(), searchCalls, live.SearchAppCompletionCalls())
	}
}

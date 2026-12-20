package service

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// A data-pipeline canvas has no conversation. Chatting with one used to stream
// the engine's node-level failure (`component "File" invoke: File: file: inputs
// missing doc_id or file[0].name`) into the answer bubble, which reads like the
// assistant said it. Both the streaming and the non-streaming entry points must
// refuse with a translatable 4xx instead (doc/45 defect ㊳).
func TestAgentChatRefusesPipelineCanvas(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	pipeline, err := svc.CreateAgent(ctx, tenant.ID, "pipeline", map[string]interface{}{"x": 1}, false, "dataflow_canvas")
	if err != nil {
		t.Fatal(err)
	}
	dataset := confirmedPublicGateDataset(t, svc, tenant.ID, "agent-chat-kb")
	conversation, err := svc.CreateAgent(ctx, tenant.ID, "conversation", conversationalCanvasDsl(dataset.RAGFlowDatasetID), false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}

	messages := []ragflow.Message{{Role: "user", Content: "hi"}}

	_, chatErr := svc.AgentChatCompletion(ctx, tenant.ID, pipeline.ID, "user-1", messages, nil, "req-pipeline", "")
	if chatErr == nil {
		t.Fatal("non-stream chat with a pipeline canvas must be refused")
	}
	var httpErr *httperr.Error
	if !errors.As(chatErr, &httpErr) || httpErr.Code != 40162 || httpErr.Status != 400 {
		t.Fatalf("want 400/40162, got %#v", chatErr)
	}

	streamErr := svc.StreamAgentChatCompletion(ctx, tenant.ID, pipeline.ID, "user-1", messages, nil, "req-pipeline-stream", "", io.Discard)
	if streamErr == nil {
		t.Fatal("stream chat with a pipeline canvas must be refused")
	}
	if !errors.As(streamErr, &httpErr) || httpErr.Code != 40162 {
		t.Fatalf("want 40162 on the stream path, got %#v", streamErr)
	}

	// A conversational canvas keeps working: the guard must not become a
	// blanket refusal for every agent.
	if _, err := svc.AgentChatCompletion(ctx, tenant.ID, conversation.ID, "user-1", messages, nil, "req-chat", ""); err != nil {
		t.Fatalf("conversational canvas must still answer: %v", err)
	}
}

// canvas_category is caller supplied, so a data-pipeline canvas can reach the
// platform with the column left at its default. Reading only the column let
// those canvases through: the live 151 probe on 2026-12-06 created the lab
// data-pipeline DSL through POST /agents without the category and got HTTP 200
// whose answer frame carried `component "File" invoke: ... inputs missing
// doc_id` — the exact shape doc/393 set out to remove. The guard now reads the
// component set as well (doc/395).
func TestAgentChatRefusesAnUnlabelledPipelineCanvas(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	// No category: the canvas was created by an API call that never sent one.
	pipeline, err := svc.CreateAgent(ctx, tenant.ID, "imported pipeline", pipelineCanvasDsl(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	dataset := confirmedPublicGateDataset(t, svc, tenant.ID, "agent-chat-kb")
	conversation, err := svc.CreateAgent(ctx, tenant.ID, "chat canvas", conversationalCanvasDsl(dataset.RAGFlowDatasetID), false, "")
	if err != nil {
		t.Fatal(err)
	}

	messages := []ragflow.Message{{Role: "user", Content: "hi"}}

	_, chatErr := svc.AgentChatCompletion(ctx, tenant.ID, pipeline.ID, "user-1", messages, nil, "req-unlabelled", "")
	var httpErr *httperr.Error
	if !errors.As(chatErr, &httpErr) || httpErr.Code != 40162 || httpErr.Status != 400 {
		t.Fatalf("want 400/40162 for an unlabelled pipeline canvas, got %#v", chatErr)
	}
	streamErr := svc.StreamAgentChatCompletion(ctx, tenant.ID, pipeline.ID, "user-1", messages, nil, "req-unlabelled-stream", "", io.Discard)
	if !errors.As(streamErr, &httpErr) || httpErr.Code != 40162 {
		t.Fatalf("want 40162 on the stream path, got %#v", streamErr)
	}

	// The control matters: the fallback must not classify a chat canvas by a
	// component a chat canvas legitimately contains (Retrieval, LLM, Message).
	if _, err := svc.AgentChatCompletion(ctx, tenant.ID, conversation.ID, "user-1", messages, nil, "req-unlabelled-chat", ""); err != nil {
		t.Fatalf("an unlabelled chat canvas must still answer: %v", err)
	}
}

// pipelineCanvasDsl is the runnable shape the ingestion stages give a canvas:
// a File source feeding a Parser.
func pipelineCanvasDsl() map[string]interface{} {
	return map[string]interface{}{
		"components": map[string]interface{}{
			"File": map[string]interface{}{
				"obj":        map[string]interface{}{"component_name": "File"},
				"downstream": []interface{}{"parser"},
			},
			"parser": map[string]interface{}{
				"obj":      map[string]interface{}{"component_name": "Parser"},
				"upstream": []interface{}{"File"},
			},
		},
	}
}

// conversationalCanvasDsl is a chat canvas: no document ever enters it.
func conversationalCanvasDsl(datasetID string) map[string]interface{} {
	return map[string]interface{}{
		"components": map[string]interface{}{
			"begin": map[string]interface{}{
				"obj":        map[string]interface{}{"component_name": "Begin", "params": map[string]interface{}{"mode": "conversational"}},
				"downstream": []interface{}{"retrieval"},
			},
			"retrieval": map[string]interface{}{
				"obj":        map[string]interface{}{"component_name": "Retrieval", "dataset_id": datasetID},
				"upstream":   []interface{}{"begin"},
				"downstream": []interface{}{"message"},
			},
			"message": map[string]interface{}{
				"obj":      map[string]interface{}{"component_name": "Message"},
				"upstream": []interface{}{"retrieval"},
			},
		},
	}
}

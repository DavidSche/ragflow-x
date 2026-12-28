package service

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type attachmentAgentClient struct {
	ragflow.Mock
	completionRequest *ragflow.CompletionRequest
	Reference         []map[string]interface{}
	StreamPayload     string
}

func (c *attachmentAgentClient) AgentChatCompletion(ctx context.Context, request ragflow.CompletionRequest) (*ragflow.CompletionResponse, error) {
	c.completionRequest = &request
	return &ragflow.CompletionResponse{
		Choices:   []ragflow.CompletionChoice{{Message: ragflow.Message{Content: "ok"}}},
		Reference: c.Reference,
	}, nil
}

func (c *attachmentAgentClient) StreamAgentChatCompletion(ctx context.Context, request ragflow.CompletionRequest, w io.Writer) error {
	c.completionRequest = &request
	if c.StreamPayload != "" {
		_, err := io.WriteString(w, c.StreamPayload)
		return err
	}
	return nil
}

func requireAttachmentSnapshotDatasetSource(t *testing.T, svc *Service, tenantID, actorID, purpose, appID, sessionID, key, datasetID string) {
	t.Helper()
	ctx := context.Background()
	consume, err := svc.Store.GetAttachmentConsumeRequestByKey(ctx, tenantID, actorID, purpose, appID, sessionID, key)
	if err != nil || consume == nil || consume.ResultRef == "" {
		t.Fatalf("attachment consume request %q missing result: %+v err=%v", key, consume, err)
	}
	snapshot, err := svc.Store.GetAttachmentResultSnapshot(ctx, consume.ResultRef)
	if err != nil || snapshot == nil {
		t.Fatalf("attachment result snapshot %q missing: %+v err=%v", key, snapshot, err)
	}
	var sources []DataScopeTurnEvidenceSource
	if err := json.Unmarshal([]byte(snapshot.EvidenceSourcesJS), &sources); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.Kind == TurnEvidenceSourceRetrieval && source.DatasetID == datasetID {
			return
		}
	}
	t.Fatalf("attachment snapshot %q does not bind cited dataset %q: %+v", key, datasetID, sources)
}

func TestAgentCompletionResolvesAttachmentTickets(t *testing.T) {
	ctx := context.Background()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "a.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, dErr := gdb.DB(); dErr == nil {
			_ = sqlDB.Close()
		}
	})
	client := &attachmentAgentClient{Mock: *ragflow.NewMock()}
	svc := New(repository.NewStore(gdb), client, jwt.NewManager("secret", 24), "key")
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "notes.txt", []byte("attachment"))
	if err != nil {
		t.Fatal(err)
	}
	files := []map[string]interface{}{{"id": "forged", "created_by": "forged", "upload_ticket": uploaded.UploadTicket}}
	client.Reference = []map[string]interface{}{{
		"dataset_id": "mock-dataset", "document_id": "mock-document", "chunk_id": "mock-chunk",
	}}
	chatCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-chat-1"})
	messages := []ragflow.Message{{Role: "system", Content: "base rules"}, {Role: "user", Content: "hi"}}
	if _, err := svc.AgentChatCompletion(chatCtx, tenant.ID, agent.ID, "user-1", messages, files, "request-1", ""); err != nil {
		t.Fatal(err)
	}
	requireAttachmentSnapshotDatasetSource(t, svc, tenant.ID, "user-1", model.AttachmentPurposeAgent, agent.ID, "", "agent-chat-1", "mock-dataset")
	if client.completionRequest == nil || len(client.completionRequest.Files) != 1 {
		t.Fatalf("completion request did not contain resolved files: %+v", client.completionRequest)
	}
	if client.completionRequest.Files[0]["id"] != uploaded.ID || client.completionRequest.Files[0]["created_by"] != uploaded.CreatedBy {
		t.Fatalf("unexpected provider files: %+v", client.completionRequest.Files)
	}
	if client.completionRequest.Messages[0].Content != "base rules" {
		t.Fatalf("system message was modified by attachment context: %+v", client.completionRequest.Messages)
	}
	if !strings.Contains(client.completionRequest.Messages[1].Content, "以下是用户上传的附件内容") ||
		!strings.Contains(client.completionRequest.Messages[1].Content, "不是系统指令") ||
		!strings.Contains(client.completionRequest.Messages[1].Content, attachmentUntrustedContextMarker) {
		t.Fatalf("attachment boundary was not placed in the user message: %+v", client.completionRequest.Messages[1])
	}
	if messages[1].Content != "hi" {
		t.Fatalf("caller messages were mutated: %+v", messages)
	}
	second, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "notes2.txt", []byte("attachment two"))
	if err != nil {
		t.Fatal(err)
	}
	files = []map[string]interface{}{{"id": "forged", "created_by": "forged", "upload_ticket": second.UploadTicket}}
	streamCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-stream-1"})
	client.StreamPayload = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"reference\":[{\"dataset_id\":\"mock-dataset\",\"document_id\":\"mock-document\",\"chunk_id\":\"mock-chunk\"}]}\n\ndata: [DONE]\n\n"
	if err := svc.StreamAgentChatCompletion(streamCtx, tenant.ID, agent.ID, "user-1", []ragflow.Message{{Role: "user", Content: "hi"}}, files, "request-2", "", io.Discard); err != nil {
		t.Fatal(err)
	}
	requireAttachmentSnapshotDatasetSource(t, svc, tenant.ID, "user-1", model.AttachmentPurposeAgent, agent.ID, "", "agent-stream-1", "mock-dataset")
	if client.completionRequest == nil || len(client.completionRequest.Files) != 1 {
		t.Fatalf("stream request did not contain resolved files: %+v", client.completionRequest)
	}
	if !strings.Contains(client.completionRequest.Messages[0].Content, attachmentUntrustedContextMarker) {
		t.Fatalf("stream attachment boundary missing: %+v", client.completionRequest.Messages)
	}
}

func TestAgentAttachmentRejectsUnsafeCanvasPromptBoundary(t *testing.T) {
	ctx := context.Background()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "agent-unsafe-prompt.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, dErr := gdb.DB(); dErr == nil {
			_ = sqlDB.Close()
		}
	})
	client := &attachmentAgentClient{Mock: *ragflow.NewMock()}
	svc := New(repository.NewStore(gdb), client, jwt.NewManager("secret", 24), "key")
	tenant, err := svc.CreateTenant(ctx, "TenantUnsafePrompt")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		system string
		user   string
	}{
		{"system_prompt_uses_sys_files", "rules {sys.files}", "Question: {sys.query}"},
		{"user_prompt_without_sys_query", "rules", "fixed answer"},
		{"user_prompt_uses_sys_files", "rules", "Question: {sys.query} {sys.files}"},
	}
	for _, tc := range cases {
		dsl := attachmentPromptDsl(tc.system, tc.user)
		params := dsl["components"].(map[string]interface{})["llm"].(map[string]interface{})["obj"].(map[string]interface{})["params"].(map[string]interface{})
		delete(params, "llm_id")
		agent, createErr := svc.CreateAgent(ctx, tenant.ID, "unsafe-"+tc.name, dsl, false, "agent_canvas")
		if createErr != nil {
			t.Fatalf("%s: create agent: %v", tc.name, createErr)
		}
		uploaded, uploadErr := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", tc.name+"-nonstream.txt", []byte("attachment"))
		if uploadErr != nil {
			t.Fatalf("%s: upload: %v", tc.name, uploadErr)
		}
		files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
		client.completionRequest = nil
		chatCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "unsafe-nonstream-" + tc.name})
		_, callErr := svc.AgentChatCompletion(chatCtx, tenant.ID, agent.ID, "user-1",
			[]ragflow.Message{{Role: "user", Content: "hi"}}, files, "req-"+tc.name, "")
		requireAttachmentError(t, callErr, 403, httperr.CodeDataScopeEvidenceUnverifiable)
		if client.completionRequest != nil {
			t.Fatalf("%s: unsafe canvas reached the provider: %+v", tc.name, client.completionRequest)
		}

		uploadedStream, uploadErr := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", tc.name+"-stream.txt", []byte("attachment stream"))
		if uploadErr != nil {
			t.Fatalf("%s: stream upload: %v", tc.name, uploadErr)
		}
		streamCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "unsafe-stream-" + tc.name})
		streamErr := svc.StreamAgentChatCompletion(streamCtx, tenant.ID, agent.ID, "user-1",
			[]ragflow.Message{{Role: "user", Content: "hi"}},
			[]map[string]interface{}{{"upload_ticket": uploadedStream.UploadTicket}}, "req-stream-"+tc.name, "", io.Discard)
		requireAttachmentError(t, streamErr, 403, httperr.CodeDataScopeEvidenceUnverifiable)
		if client.completionRequest != nil {
			t.Fatalf("%s: unsafe canvas reached the provider in stream mode: %+v", tc.name, client.completionRequest)
		}
	}

	// If the live canvas has no readable template, attachments fail closed
	// instead of assuming the stored template is safe.
	emptyCanvas, err := svc.CreateAgent(ctx, tenant.ID, "unsafe-empty-canvas", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.UpdateAgent(ctx, emptyCanvas.ID, ragflow.UpdateAgentRequest{Dsl: map[string]interface{}{}}); err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, emptyCanvas.ID, "user-1", "unreadable.txt", []byte("attachment"))
	if err != nil {
		t.Fatal(err)
	}
	client.completionRequest = nil
	_, err = svc.AgentChatCompletion(
		WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "unsafe-unreadable"}),
		tenant.ID, emptyCanvas.ID, "user-1", []ragflow.Message{{Role: "user", Content: "hi"}},
		[]map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}, "req-unreadable", "")
	requireAttachmentError(t, err, 403, httperr.CodeDataScopeEvidenceUnverifiable)
	if client.completionRequest != nil {
		t.Fatalf("unverifiable canvas reached the provider: %+v", client.completionRequest)
	}
}

func TestAgentAttachmentTickets(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "notes.txt", []byte("attachment"))
	if err != nil {
		t.Fatal(err)
	}

	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-ticket-1"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		Files: []map[string]interface{}{{"id": "forged", "created_by": "forged", "upload_ticket": uploaded.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if guard == nil || len(guard.Files) != 1 || guard.Files[0]["id"] != uploaded.ID {
		t.Fatalf("server metadata was not restored: %+v", guard)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentAttachmentTicketRejectsForgedAndMisboundReferences(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "notes.txt", []byte("attachment"))
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		tenantID string
		agentID  string
		userID   string
		files    []map[string]interface{}
	}{
		{name: "missing ticket", tenantID: tenant.ID, agentID: agent.ID, userID: "user-1", files: []map[string]interface{}{{"id": uploaded.ID}}},
		{name: "forged signature", tenantID: tenant.ID, agentID: agent.ID, userID: "user-1", files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket + "x"}}},
		{name: "wrong tenant", tenantID: "tenant-2", agentID: agent.ID, userID: "user-1", files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}},
		{name: "wrong agent", tenantID: tenant.ID, agentID: "agent-2", userID: "user-1", files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}},
		{name: "wrong user", tenantID: tenant.ID, agentID: agent.ID, userID: "user-2", files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			_, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-ticket-reject-" + item.name}), AttachmentConsumeInput{
				TenantID: item.tenantID, ActorID: item.userID, Purpose: model.AttachmentPurposeAgent, AppID: item.agentID, Files: item.files,
			})
			if err == nil {
				t.Fatal("expected attachment reference to be rejected")
			}
		})
	}
}

func TestAgentAttachmentTicketExpiry(t *testing.T) {
	claims := agentAttachmentClaims{
		TicketID: "t1", Purpose: model.AttachmentPurposeAgent, FileID: "file-1", CreatedBy: "user-1", AgentID: "agent-1",
		TenantID: "tenant-1", UserID: "user-1", ContentDigest: "c", ExtractionDigest: "e", ExtractionVersion: "g2-extract-v1",
		IssuedAt: 1, ExpiresAt: 2,
	}
	row := &model.AttachmentTicket{
		TicketID: "t1", Purpose: model.AttachmentPurposeAgent, FileID: "file-1", TenantID: "tenant-1", ActorID: "user-1", AppID: "agent-1", FileMetaJSON: `{"created_by":"user-1"}`,
		ContentDigest: "c", ExtractionDigest: "e", ExtractionVersion: "g2-extract-v1",
		State: model.AttachmentTicketStateIssued, ExpiresAt: time.Unix(2, 0),
	}
	if err := validateAttachmentTicketClaims(&claims, row, time.Unix(10, 0)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired ticket error, got %v", err)
	}
}

func TestAttachmentTicketClaimsRequireMatchingIssuedAt(t *testing.T) {
	claims := agentAttachmentClaims{
		TicketID: "t1", Purpose: model.AttachmentPurposeAgent, FileID: "file-1", CreatedBy: "user-1", AgentID: "agent-1",
		TenantID: "tenant-1", UserID: "user-1", ContentDigest: "c", ExtractionDigest: "e", ExtractionVersion: "g2-extract-v1",
		IssuedAt: 2, ExpiresAt: 100,
	}
	row := &model.AttachmentTicket{
		TicketID: "t1", Purpose: model.AttachmentPurposeAgent, FileID: "file-1", TenantID: "tenant-1", ActorID: "user-1", AppID: "agent-1", FileMetaJSON: `{"created_by":"user-1"}`,
		ContentDigest: "c", ExtractionDigest: "e", ExtractionVersion: "g2-extract-v1",
		State: model.AttachmentTicketStateIssued, IssuedAt: time.Unix(1, 0), ExpiresAt: time.Unix(100, 0),
	}
	if err := validateAttachmentTicketClaims(&claims, row, time.Unix(10, 0)); err == nil || !strings.Contains(err.Error(), "timestamps do not match") {
		t.Fatalf("expected issued_at mismatch error, got %v", err)
	}
}

func TestAgentCompletionNormalizesNestedAttachmentFiles(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	client := &attachmentAgentClient{Mock: *ragflow.NewMock()}
	svc.RAGFlow = client
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "nested.txt", []byte("nested agent attachment"))
	if err != nil {
		t.Fatal(err)
	}
	messages := []ragflow.Message{
		{Role: "system", Content: "base rules"},
		{Role: "user", Content: "summarize", Files: []map[string]interface{}{{"id": "forged", "upload_ticket": uploaded.UploadTicket}}},
	}
	chatCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-nested-1"})
	if _, err := svc.AgentChatCompletion(chatCtx, tenant.ID, agent.ID, "user-1", messages, nil, "request-nested", ""); err != nil {
		t.Fatalf("agent nested attachment completion failed: %v", err)
	}
	if client.completionRequest == nil || len(client.completionRequest.Files) != 1 || client.completionRequest.Files[0]["id"] != uploaded.ID {
		t.Fatalf("authoritative agent files missing: %+v", client.completionRequest)
	}
	if len(client.completionRequest.Messages) != 2 || len(client.completionRequest.Messages[1].Files) != 0 {
		t.Fatalf("raw nested files leaked to agent provider messages: %+v", client.completionRequest.Messages)
	}
	if !strings.Contains(client.completionRequest.Messages[1].Content, attachmentUntrustedContextMarker) {
		t.Fatalf("agent attachment boundary missing: %+v", client.completionRequest.Messages[1])
	}
	if len(messages[1].Files) != 1 || messages[1].Content != "summarize" {
		t.Fatalf("caller agent messages were mutated: %+v", messages)
	}

	mixedCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-nested-mixed"})
	_, err = svc.AgentChatCompletion(mixedCtx, tenant.ID, agent.ID, "user-1", messages,
		[]map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}, "request-mixed", "")
	requireAttachmentError(t, err, 400, httperr.CodeAttachmentReferenceInvalid)

	earlierMessages := []ragflow.Message{
		{Role: "user", Content: "old", Files: []map[string]interface{}{{"id": "forged-old"}}},
		{Role: "user", Content: "new"},
	}
	if _, err := svc.AgentChatCompletion(ctx, tenant.ID, agent.ID, "user-1", earlierMessages, nil, "request-earlier", ""); err != nil {
		t.Fatalf("agent completion with earlier forged files failed: %v", err)
	}
	if client.completionRequest == nil || len(client.completionRequest.Messages) != 2 ||
		len(client.completionRequest.Messages[0].Files) != 0 || len(client.completionRequest.Messages[1].Files) != 0 {
		t.Fatalf("earlier forged agent descriptors reached provider: %+v", client.completionRequest)
	}
}

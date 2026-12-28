package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

type failingTicketStore struct {
	repository.Store
}

func (s *failingTicketStore) CreateAttachmentTicket(context.Context, *model.AttachmentTicket) error {
	return errors.New("ticket store unavailable")
}

func uploadTicketFile(t *testing.T, svc *Service, tenantID, actorID, chatID, sessionID, name string, body []byte) *ragflow.UploadedFile {
	t.Helper()
	uploaded, err := svc.UploadChatFile(context.Background(), AttachmentUploadInput{
		TenantID: tenantID, ActorID: actorID, ChatID: chatID, SessionID: sessionID,
		Filename: name, Content: body,
	})
	if err != nil {
		t.Fatal(err)
	}
	return uploaded
}

func TestAttachmentConsumeReplaysIdempotentSuccessAndSupportsAgentRunReuse(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "notes.txt", []byte("hello attachment"))
	files := []map[string]interface{}{{"id": "forged", "created_by": "forged", "upload_ticket": uploaded.UploadTicket}}
	keyCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-k1"})
	guard, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q1", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if guard == nil || guard.Replayed {
		t.Fatalf("unexpected first guard: %+v", guard)
	}
	result := map[string]interface{}{"answer": "ok"}
	if err := guard.Complete(ctx, result); err != nil {
		t.Fatal(err)
	}
	replay, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q1", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if replay == nil || !replay.Replayed || !strings.Contains(string(replay.ReplayJSON), `"answer":"ok"`) {
		t.Fatalf("idempotent replay did not return the original result: %+v", replay)
	}
	conflictCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-k1"})
	if _, err := svc.BeginAttachmentConsume(conflictCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "different", Files: files,
	}); err == nil {
		t.Fatal("different question under same idempotency key should conflict")
	} else if he, ok := err.(*httperr.Error); !ok || he.Code != 41421 {
		t.Fatalf("expected 41421, got %#v", err)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-k2"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q1", Files: files,
	}); err == nil {
		t.Fatal("consumed chat ticket must not be reusable by a new request")
	}

	agent, err := svc.CreateAgent(ctx, tenant.ID, "agent", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	agentUpload, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "agent.txt", []byte("agent data"))
	if err != nil {
		t.Fatal(err)
	}
	agentFiles := []map[string]interface{}{{"id": "forged", "upload_ticket": agentUpload.UploadTicket}}
	runCtx1 := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "run-k1", AgentRunID: "run-1"})
	first, err := svc.BeginAttachmentConsume(runCtx1, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent,
		AppID: agent.ID, SessionID: "agent-session", Question: "step1", Files: agentFiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Complete(ctx, map[string]interface{}{"step": 1}); err != nil {
		t.Fatal(err)
	}
	runCtx2 := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "run-k2", AgentRunID: "run-1"})
	second, err := svc.BeginAttachmentConsume(runCtx2, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent,
		AppID: agent.ID, SessionID: "agent-session", Question: "step2", Files: agentFiles,
	})
	if err != nil {
		t.Fatalf("same agent run should reuse the ticket: %v", err)
	}
	if second == nil || second.Replayed {
		t.Fatalf("same-run reuse should be a new request, got %+v", second)
	}
	if err := second.Complete(ctx, map[string]interface{}{"step": 2}); err != nil {
		t.Fatal(err)
	}
	// Same run in another session must not reuse the consumed attachment.
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "run-k3", AgentRunID: "run-1"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent,
		AppID: agent.ID, SessionID: "other-session", Question: "step3", Files: agentFiles,
	}); err == nil {
		t.Fatal("cross-session reuse must be rejected")
	}
	// Another run cannot reuse the consumed ticket.
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "run-k4", AgentRunID: "run-2"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent,
		AppID: agent.ID, SessionID: "agent-session", Question: "step4", Files: agentFiles,
	}); err == nil {
		t.Fatal("different agent run must be rejected")
	}
}

func TestAttachmentConsumeRejectsCrossUserAndCrossSessionAndFailedRetry(t *testing.T) {
	ctx := context.Background()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	s1, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s2")
	if err != nil {
		t.Fatal(err)
	}
	uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, s1.ID, "notes.txt", []byte("hello"))
	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "cross-user"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-2", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: s1.ID, Question: "q", Files: files,
	}); err == nil {
		t.Fatal("cross-user attachment reference must be rejected")
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "cross-session"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: s2.ID, Question: "q", Files: files,
	}); err == nil {
		t.Fatal("cross-session attachment reference must be rejected")
	}
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "fail-k"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: s1.ID, Question: "q", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	guard.Fail(ctx, "model_failed")
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "fail-k"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: s1.ID, Question: "q", Files: files,
	}); err == nil {
		t.Fatal("failed request key must not revive the consumed ticket")
	} else if he, ok := err.(*httperr.Error); !ok || he.Code != 41427 {
		t.Fatalf("expected 41427, got %#v", err)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "retry-new"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: s1.ID, Question: "q", Files: files,
	}); err == nil {
		t.Fatal("retry must require a fresh upload and ticket")
	}
}

func TestAttachmentUploadPersistsOrphanWhenTicketWriteFails(t *testing.T) {
	ctx := context.Background()
	svc, tenantID, chatID := newUploadTestService(t)
	svc.DataDir = t.TempDir()
	baseStore := svc.Store
	svc.Store = &failingTicketStore{Store: baseStore}
	_, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
		Filename: "notes.txt", Content: []byte("orphan body"),
	})
	if err == nil {
		t.Fatal("expected ticket persistence failure")
	} else if he, ok := err.(*httperr.Error); !ok || he.Status != 500 || he.Code != httperr.CodeAttachmentTicketPersistenceFailed {
		t.Fatalf("expected 500 persistence error, got %#v", err)
	}
	orphans, err := baseStore.ListAttachmentOrphanCleanup(ctx, model.AttachmentOrphanStatePending, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 1 || orphans[0].Reason != "ticket_persistence_failed" || orphans[0].SpoolPath == "" {
		t.Fatalf("expected one durable orphan cleanup row, got %+v", orphans)
	}
	if _, err := os.Stat(orphans[0].SpoolPath); err != nil {
		t.Fatalf("orphan spool file was not written: %v", err)
	}
	_ = svc.SweepAttachmentCleanup(ctx, 10)
	after, err := baseStore.ListAttachmentOrphanCleanup(ctx, model.AttachmentOrphanStateDone, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 {
		t.Fatalf("expected orphan cleanup done with mock cleaner, got %+v", after)
	}
}

func TestAttachmentSweepRecordsUnavailableProvider(t *testing.T) {
	ctx := context.Background()
	svc, tenantID, chatID := newUploadTestService(t)
	svc.RAGFlow = &unavailableCleanupClient{Mock: *ragflow.NewMock()}
	uploaded := uploadTicketFile(t, svc, tenantID, "user-1", chatID, "", "notes.txt", []byte("body"))
	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "sweep-k"}), AttachmentConsumeInput{
		TenantID: tenantID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chatID, Question: "q", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SweepAttachmentCleanup(ctx, 10); !errors.Is(err, ragflow.ErrTemporaryAttachmentCleanupUnavailable) {
		t.Fatalf("expected unavailable cleanup error, got %v", err)
	}
	ticket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenantID, model.AttachmentPurposeChat, uploaded.ID)
	if err != nil || ticket == nil {
		t.Fatalf("ticket missing: %v", err)
	}
	if ticket.CleanupState != model.AttachmentCleanupFailed ||
		ticket.CleanupLastError != model.AttachmentCleanupUnavailableReason ||
		ticket.CleanupAttempts != 1 {
		t.Fatalf("unavailable cleanup must be persisted as failed, got %+v", ticket)
	}
}

type unavailableCleanupClient struct {
	ragflow.Mock
}

func (c *unavailableCleanupClient) DeleteTemporaryAttachment(context.Context, string) error {
	return ragflow.ErrTemporaryAttachmentCleanupUnavailable
}

func TestAttachmentUploadExtractionFailureStates(t *testing.T) {
	svc, tenantID, chatID := newUploadTestService(t)
	ctx := context.Background()
	cases := []struct {
		name     string
		filename string
		content  []byte
		code     int
	}{
		{name: "no usable text", filename: "blank.txt", content: []byte("   \n\t  "), code: 41406},
		{name: "corrupt docx", filename: "broken.docx", content: []byte("not a zip archive"), code: 41405},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
				TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
				Filename: tc.filename, Content: tc.content,
			})
			he, ok := err.(*httperr.Error)
			if !ok || he.Code != tc.code {
				t.Fatalf("expected %d, got %#v", tc.code, err)
			}
		})
	}
}

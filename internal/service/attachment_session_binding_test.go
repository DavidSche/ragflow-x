package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestAttachmentSessionBindingNormalizesRequestedSession(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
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
	uploaded, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenant.ID, ActorID: "user-1",
		ChatID: "  " + chat.ID + "  ", SessionID: "  " + session.ID + "  ",
		Filename: "notes.txt", Content: []byte("hello attachment"),
	})
	if err != nil {
		t.Fatalf("padded chat/session upload should normalize before authorization: %v", err)
	}
	claims, err := svc.parseAgentAttachmentTicket(uploaded.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	row, err := svc.Store.GetAttachmentTicket(ctx, claims.TicketID)
	if err != nil || row == nil {
		t.Fatalf("ticket row lookup failed: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal([]byte(row.FileMetaJSON), &meta); err != nil {
		t.Fatal(err)
	}
	if got, _ := meta["session_id"].(string); got != session.ID {
		t.Fatalf("ticket meta session_id = %q, want normalized %q", got, session.ID)
	}

	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	keyCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "padded-session"})
	guard, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: "  " + session.ID + "  ", Question: "q1", Files: files,
	})
	if err != nil {
		t.Fatalf("padded requested session should normalize before binding: %v", err)
	}
	if len(guard.Sources) != 1 || guard.Sources[0].SessionID != session.ID {
		t.Fatalf("evidence source session = %+v, want %q", guard.Sources, session.ID)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"answer": "ok"}); err != nil {
		t.Fatal(err)
	}
	consume, err := svc.Store.GetAttachmentConsumeRequest(ctx, guard.ConsumeID)
	if err != nil || consume == nil {
		t.Fatalf("consume request lookup failed: %v", err)
	}
	if consume.RequestedSessionID != session.ID {
		t.Fatalf("consume requested_session_id = %q, want %q", consume.RequestedSessionID, session.ID)
	}
	snapshot, err := svc.Store.GetAttachmentResultSnapshot(ctx, consume.ResultRef)
	if err != nil || snapshot == nil {
		t.Fatalf("result snapshot lookup failed: %v", err)
	}
	if snapshot.SessionID != session.ID {
		t.Fatalf("result snapshot session_id = %q, want %q", snapshot.SessionID, session.ID)
	}
	if err := svc.verifyTurnAttachmentSource(ctx, tenant.ID, "user-1", "chat", chat.ID, session.ID, guard.Sources[0]); err != nil {
		t.Fatalf("normalized consume evidence should verify: %v", err)
	}
	other, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s2")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.verifyTurnAttachmentSource(ctx, tenant.ID, "user-1", "chat", chat.ID, other.ID, guard.Sources[0]); err == nil {
		t.Fatal("consumed evidence must stay bound to the requested session")
	}
}

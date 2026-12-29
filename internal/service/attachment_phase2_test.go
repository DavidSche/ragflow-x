package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	"gorm.io/gorm"
)

func newAttachmentPhase2Service(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "attachment-phase2.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("secret", 24), "key")
	t.Cleanup(func() {
		if sqlDB, dErr := gdb.DB(); dErr == nil {
			_ = sqlDB.Close()
		}
	})
	return svc, gdb
}

func requireAttachmentError(t *testing.T, err error, status, code int) {
	t.Helper()
	he, ok := err.(*httperr.Error)
	if !ok || he.Status != status || he.Code != code {
		t.Fatalf("expected HTTP %d/%d, got %#v", status, code, err)
	}
}

func TestAttachmentRequestContractRejections(t *testing.T) {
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
	uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "notes.txt", []byte("hello"))
	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}

	if _, err := svc.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: "bogus", AppID: chat.ID, SessionID: session.ID, Files: files,
	}); err == nil {
		t.Fatal("invalid purpose must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentPurposeInvalid)
	}

	if _, err := svc.BeginAttachmentConsume(ctx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID, Files: files,
	}); err == nil {
		t.Fatal("missing Idempotency-Key must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentIdempotencyRequired)
	}

	for _, key := range []string{strings.Repeat("k", 129), "bad key"} {
		if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: key}), AttachmentConsumeInput{
			TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID, Files: files,
		}); err == nil {
			t.Fatalf("invalid Idempotency-Key %q must be rejected", key)
		} else {
			requireAttachmentError(t, err, 400, httperr.CodeAttachmentIdempotencyInvalid)
		}
	}

	if err := svc.AuthorizeChatAttachmentUpload(ctx, tenant.ID, "user-1", "", ""); err == nil {
		t.Fatal("chat attachment upload without chat_id must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentChatRequired)
	}
	if err := svc.AuthorizeAgentAttachmentUpload(ctx, tenant.ID, "user-1", ""); err == nil {
		t.Fatal("agent attachment upload without agent_id must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentAgentRequired)
	}

	// The ticket must be present and unique before the transaction opens.
	validCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "required-k"})
	if _, err := svc.BeginAttachmentConsume(validCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Files: []map[string]interface{}{{"id": "forged"}},
	}); err == nil {
		t.Fatal("missing upload_ticket must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentTicketRequired)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "duplicate-k"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}, {"upload_ticket": uploaded.UploadTicket}},
	}); err == nil {
		t.Fatal("duplicate attachment reference must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentReferenceInvalid)
	}

	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	agentUpload, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "agent.txt", []byte("agent body"))
	if err != nil {
		t.Fatal(err)
	}
	conflictCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "run-conflict", AgentRunID: "run-a"})
	if _, err := svc.BeginAttachmentConsume(conflictCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		AgentRunID: "run-b", Files: []map[string]interface{}{{"upload_ticket": agentUpload.UploadTicket}},
	}); err == nil {
		t.Fatal("mismatched agent run identity must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentAgentRunConflict)
	}
}

func TestAttachmentPartialConfirmationContract(t *testing.T) {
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
	big := []byte(strings.Repeat("a", maxAttachmentExtractedRunes+10))
	uploaded, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenant.ID, ActorID: "user-1", ChatID: chat.ID, SessionID: session.ID,
		Filename: "large.txt", Content: big,
	})
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.ExtractionState != model.AttachmentExtractionPartial || uploaded.ExtractionDigest == "" {
		t.Fatalf("expected partial extraction metadata, got %+v", uploaded)
	}

	base := func(digest string, confirmed bool) []map[string]interface{} {
		file := map[string]interface{}{"upload_ticket": uploaded.UploadTicket}
		if digest != "" {
			file["extraction_digest"] = digest
		}
		if confirmed {
			file["extraction_confirmed"] = true
		}
		return []map[string]interface{}{file}
	}
	for _, tc := range []struct {
		name string
		key  string
		body []map[string]interface{}
	}{
		{name: "missing confirmation", key: "partial-1", body: base(uploaded.ExtractionDigest, false)},
		{name: "missing digest", key: "partial-2", body: base("", true)},
		{name: "wrong digest", key: "partial-3", body: base(strings.Repeat("0", 64), true)},
	} {
		if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: tc.key}), AttachmentConsumeInput{
			TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
			AppID: chat.ID, SessionID: session.ID, Question: "q", Files: tc.body,
		}); err == nil {
			t.Fatalf("%s must be rejected", tc.name)
		} else {
			requireAttachmentError(t, err, 400, httperr.CodeAttachmentPartialRequired)
		}
	}
	confirmedCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "partial-ok"})
	guard, err := svc.BeginAttachmentConsume(confirmedCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q", Files: base(uploaded.ExtractionDigest, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}

	plain, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenant.ID, ActorID: "user-1", ChatID: chat.ID, SessionID: session.ID,
		Filename: "plain.txt", Content: []byte("plain body"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "digest-mismatch"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": plain.UploadTicket, "extraction_digest": strings.Repeat("f", 64)}},
	}); err == nil {
		t.Fatal("mismatched extraction_digest must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentExtractionMismatch)
	}
}

func TestAttachmentMultiFileRequestIsAtomic(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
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
	first := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "first.txt", []byte("first"))
	second := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "second.txt", []byte("second"))

	// One invalid reference in a multi-file request rejects the whole request
	// before any ticket is consumed.
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "multi-bad"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{
			{"upload_ticket": first.UploadTicket},
			{"upload_ticket": "not-a-ticket"},
		},
	}); err == nil {
		t.Fatal("partially invalid multi-file request must fail")
	}
	row, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeChat, first.ID)
	if err != nil || row == nil || row.State != model.AttachmentTicketStateIssued {
		t.Fatalf("valid ticket must remain issued after multi-file rejection: %+v err=%v", row, err)
	}
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "multi-good"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{
			{"upload_ticket": first.UploadTicket},
			{"upload_ticket": second.UploadTicket},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(guard.Files) != 2 {
		t.Fatalf("expected two resolved files, got %+v", guard.Files)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}

	// A ticket whose extraction state is not sendable is not an attachment
	// reference at all, even if its signature is valid.
	third := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "third.txt", []byte("third"))
	if err := gdb.Model(&model.AttachmentTicket{}).
		Where("tenant_id = ? AND purpose = ? AND file_id = ?", tenant.ID, model.AttachmentPurposeChat, third.ID).
		Update("extraction_state", model.AttachmentExtractionCorrupt).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "unsendable"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": third.UploadTicket}},
	}); err == nil {
		t.Fatal("unsendable extraction state must be rejected")
	} else {
		requireAttachmentError(t, err, 400, httperr.CodeAttachmentReferenceInvalid)
	}
}

func TestAttachmentReplayRevocationAndSnapshotFailures(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	newChat := func(name string) (*model.ChatShadow, string) {
		chat, cErr := svc.CreateChat(ctx, tenant.ID, name, nil)
		if cErr != nil {
			t.Fatal(cErr)
		}
		session, sErr := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s1")
		if sErr != nil {
			t.Fatal(sErr)
		}
		return chat, session.ID
	}
	succeed := func(chatID, sessionID, file string, key string) *AttachmentConsumeRequestSnapshot {
		uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chatID, sessionID, file, []byte("body-"+file))
		keyCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: key})
		files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
		guard, bErr := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
			TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chatID, SessionID: sessionID, Question: "q", Files: files,
		})
		if bErr != nil {
			t.Fatal(bErr)
		}
		if cErr := guard.Complete(ctx, map[string]interface{}{"answer": file}); cErr != nil {
			t.Fatal(cErr)
		}
		req, rErr := svc.Store.GetAttachmentConsumeRequest(ctx, guard.ConsumeID)
		if rErr != nil || req == nil {
			t.Fatalf("consume request missing: %v", rErr)
		}
		return &AttachmentConsumeRequestSnapshot{chatID: chatID, sessionID: sessionID, guard: guard, request: req, files: files, keyCtx: keyCtx}
	}

	// Revoking the target application stops replay even for the same key.
	chat1, session1 := newChat("revoked")
	revoked := succeed(chat1.ID, session1, "revoked.txt", "revoke-k")
	if replay, err := svc.BeginAttachmentConsume(revoked.keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat1.ID, SessionID: session1,
		Question: "q", Files: revoked.files,
	}); err != nil || replay == nil || !replay.Replayed {
		t.Fatalf("baseline replay should succeed before revocation: %+v err=%v", replay, err)
	}
	if err := svc.BatchUpdateChatStatus(ctx, tenant.ID, false, []string{chat1.ID}, model.TenantStatusDisabled); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(revoked.keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat1.ID, SessionID: session1,
		Question: "q", Files: revoked.files,
	}); err == nil {
		t.Fatal("revoked target must not replay the stored result")
	}

	// Expired result snapshot.
	chat2, session2 := newChat("expired")
	expired := succeed(chat2.ID, session2, "expired.txt", "expired-k")
	if err := gdb.Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ?", expired.request.ConsumeID).
		Update("result_expires_at", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(expired.keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat2.ID, SessionID: session2,
		Question: "q", Files: expired.files,
	}); err == nil {
		t.Fatal("expired snapshot must not replay")
	} else {
		requireAttachmentError(t, err, 403, httperr.CodeAttachmentSnapshotExpired)
	}

	// Expired snapshot row even if the request deadline is still in the future.
	chat3, session3 := newChat("expired-row")
	expiredRow := succeed(chat3.ID, session3, "expired-row.txt", "expired-row-k")
	if err := gdb.Model(&model.AttachmentResultSnapshot{}).
		Where("consume_id = ?", expiredRow.request.ConsumeID).
		Update("expires_at", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(expiredRow.keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat3.ID, SessionID: session3,
		Question: "q", Files: expiredRow.files,
	}); err == nil {
		t.Fatal("expired snapshot row must not replay")
	} else {
		requireAttachmentError(t, err, 403, httperr.CodeAttachmentSnapshotExpired)
	}

	// Tampered snapshot content fails the digest check.
	chat4, session4 := newChat("tampered")
	tampered := succeed(chat4.ID, session4, "tampered.txt", "tampered-k")
	if err := gdb.Model(&model.AttachmentResultSnapshot{}).
		Where("consume_id = ?", tampered.request.ConsumeID).
		Update("result_json", `{"answer":"tampered"}`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(tampered.keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat4.ID, SessionID: session4,
		Question: "q", Files: tampered.files,
	}); err == nil {
		t.Fatal("tampered snapshot must not replay")
	} else {
		requireAttachmentError(t, err, 403, httperr.CodeAttachmentSnapshotUnreplayable)
	}

	// In-progress conflicts, then a failed request stays failed and cannot be
	// revived by replay or by a new key on the same consumed ticket.
	chat5, session5 := newChat("inflight")
	inflightUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat5.ID, session5, "inflight.txt", []byte("inflight"))
	inflightFiles := []map[string]interface{}{{"upload_ticket": inflightUpload.UploadTicket}}
	inflightCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "inflight-k"})
	inflightGuard, err := svc.BeginAttachmentConsume(inflightCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat5.ID, SessionID: session5, Question: "q", Files: inflightFiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BeginAttachmentConsume(inflightCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat5.ID, SessionID: session5, Question: "q", Files: inflightFiles,
	}); err == nil {
		t.Fatal("in-progress request must not be replayed")
	} else {
		requireAttachmentError(t, err, 409, httperr.CodeAttachmentInProgress)
	}
	inflightGuard.Fail(ctx, "model_failed")
	if _, err := svc.BeginAttachmentConsume(inflightCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat5.ID, SessionID: session5, Question: "q", Files: inflightFiles,
	}); err == nil {
		t.Fatal("failed request must not replay the consumed ticket")
	} else {
		requireAttachmentError(t, err, 409, httperr.CodeAttachmentPreviouslyFailed)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "inflight-new"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat5.ID, SessionID: session5, Question: "q", Files: inflightFiles,
	}); err == nil {
		t.Fatal("retry must require a fresh upload and ticket")
	}
}

type AttachmentConsumeRequestSnapshot struct {
	chatID    string
	sessionID string
	guard     *AttachmentConsumeGuard
	request   *model.AttachmentConsumeRequest
	files     []map[string]interface{}
	keyCtx    context.Context
}

func TestAttachmentAgentFailedRequestCannotReuseTicket(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "agent.txt", []byte("agent body"))
	if err != nil {
		t.Fatal(err)
	}
	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	runCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-fail-1", AgentRunID: "run-9"})
	guard, err := svc.BeginAttachmentConsume(runCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		SessionID: "agent-session", Question: "step1", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	guard.Fail(ctx, "model_failed")
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-fail-1", AgentRunID: "run-9"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		SessionID: "agent-session", Question: "step1", Files: files,
	}); err == nil {
		t.Fatal("failed agent request must not replay its consumed ticket")
	} else {
		requireAttachmentError(t, err, 409, httperr.CodeAttachmentPreviouslyFailed)
	}
	if _, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-fail-2", AgentRunID: "run-9"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		SessionID: "agent-session", Question: "step2", Files: files,
	}); err == nil {
		t.Fatal("same agent run must not reuse a ticket consumed by a failed request")
	}
}

func TestAttachmentLeaseHeartbeatLostAndExpiredRecovery(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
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

	oldInterval := attachmentLeaseHeartbeatInterval
	attachmentLeaseHeartbeatInterval = 15 * time.Millisecond
	heartbeatUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "heartbeat.txt", []byte("heartbeat"))
	heartbeatGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "heartbeat-k"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": heartbeatUpload.UploadTicket}},
	})
	if err != nil {
		attachmentLeaseHeartbeatInterval = oldInterval
		t.Fatal(err)
	}
	initial, err := svc.Store.GetAttachmentConsumeRequest(ctx, heartbeatGuard.ConsumeID)
	if err != nil || initial == nil {
		t.Fatalf("consume request missing: %v", err)
	}
	renewed := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		row, gErr := svc.Store.GetAttachmentConsumeRequest(ctx, heartbeatGuard.ConsumeID)
		if gErr != nil || row == nil {
			t.Fatal(gErr)
		}
		if row.LastHeartbeatAt.After(initial.LastHeartbeatAt) ||
			(row.LeaseExpiresAt != nil && initial.LeaseExpiresAt != nil && row.LeaseExpiresAt.After(*initial.LeaseExpiresAt)) {
			renewed = true
			break
		}
	}
	attachmentLeaseHeartbeatInterval = oldInterval
	if !renewed {
		t.Fatal("lease heartbeat did not renew the processing lease")
	}
	if err := heartbeatGuard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}

	// Losing the lease fences the late owner: Complete returns 41426 and the
	// snapshot written in the same transaction is rolled back.
	lostUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "lost.txt", []byte("lost"))
	lostGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "lost-k"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": lostUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := gdb.Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ?", lostGuard.ConsumeID).
		Update("lease_owner", "someone-else").Error; err != nil {
		t.Fatal(err)
	}
	if err := lostGuard.Complete(ctx, map[string]interface{}{"late": true}); err == nil {
		t.Fatal("late owner must be fenced after the lease was taken")
	} else {
		requireAttachmentError(t, err, 409, httperr.CodeAttachmentLeaseLost)
	}
	var snapshots int64
	if err := gdb.Model(&model.AttachmentResultSnapshot{}).Where("consume_id = ?", lostGuard.ConsumeID).Count(&snapshots).Error; err != nil {
		t.Fatal(err)
	}
	if snapshots != 0 {
		t.Fatalf("fenced Complete must roll back its snapshot, got %d rows", snapshots)
	}
	lostRow, err := svc.Store.GetAttachmentConsumeRequest(ctx, lostGuard.ConsumeID)
	if err != nil || lostRow == nil || lostRow.State != model.AttachmentConsumeStateInProgress {
		t.Fatalf("fenced owner must not change request state: %+v err=%v", lostRow, err)
	}
	lostGuard.Fail(ctx, "late_failure")
	lostRow, err = svc.Store.GetAttachmentConsumeRequest(ctx, lostGuard.ConsumeID)
	if err != nil || lostRow == nil || lostRow.State != model.AttachmentConsumeStateInProgress ||
		lostRow.LeaseOwner != "someone-else" || lostRow.FailureCode != "" {
		t.Fatalf("fenced Fail must not overwrite the current lease holder or failure: %+v err=%v", lostRow, err)
	}

	// An expired lease is failed by maintenance (never re-run) and the same key
	// reports previously failed.
	expiredUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "expired-lease.txt", []byte("expired"))
	expiredCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "expired-lease-k"})
	expiredGuard, err := svc.BeginAttachmentConsume(expiredCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": expiredUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MaintainAttachmentState(ctx); err != nil {
		t.Fatal(err)
	}
	activeRow, err := svc.Store.GetAttachmentConsumeRequest(ctx, expiredGuard.ConsumeID)
	if err != nil || activeRow == nil || activeRow.State != model.AttachmentConsumeStateInProgress {
		t.Fatalf("maintenance must not fail a request whose lease is still valid: %+v err=%v", activeRow, err)
	}
	expiredGuard.stopLeaseHeartbeat()
	if err := gdb.Model(&model.AttachmentConsumeRequest{}).
		Where("consume_id = ?", expiredGuard.ConsumeID).
		Update("lease_expires_at", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.MaintainAttachmentState(ctx); err != nil {
		t.Fatal(err)
	}
	expiredRow, err := svc.Store.GetAttachmentConsumeRequest(ctx, expiredGuard.ConsumeID)
	if err != nil || expiredRow == nil || expiredRow.State != model.AttachmentConsumeStateFailed || expiredRow.FailureCode != "lease_expired" {
		t.Fatalf("expired lease must be failed without rerun: %+v err=%v", expiredRow, err)
	}
	if _, err := svc.BeginAttachmentConsume(expiredCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": expiredUpload.UploadTicket}},
	}); err == nil {
		t.Fatal("expired lease must not be replayed")
	} else {
		requireAttachmentError(t, err, 409, httperr.CodeAttachmentPreviouslyFailed)
	}
}

func TestAttachmentMaintenanceExpirySpoolAndAudit(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
	svc.DataDir = t.TempDir()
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
	expiredUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "expired.txt", []byte("expired"))
	if err := gdb.Model(&model.AttachmentTicket{}).
		Where("tenant_id = ? AND purpose = ? AND file_id = ?", tenant.ID, model.AttachmentPurposeChat, expiredUpload.ID).
		Update("expires_at", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}

	spoolDir := attachmentSpoolDir(svc)
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	validRecord := attachmentOrphanSpoolRecord{
		FileID: "file-spool-good", TenantID: tenant.ID, ActorID: "user-1",
		Purpose: model.AttachmentPurposeChat, AppID: chat.ID, Reason: "ticket_persistence_failed",
		Error: "db down", At: time.Now().UTC().Format(time.RFC3339Nano),
	}
	validData, err := json.Marshal(validRecord)
	if err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(spoolDir, "orphan-valid.json")
	invalidPath := filepath.Join(spoolDir, "orphan-invalid.json")
	if err := os.WriteFile(validPath, validData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalidPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := svc.MaintainAttachmentState(ctx); err != nil {
		t.Fatal(err)
	}
	ticket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeChat, expiredUpload.ID)
	if err != nil || ticket == nil {
		t.Fatalf("ticket missing: %v", err)
	}
	if ticket.State != model.AttachmentTicketStateExpired || ticket.CleanupState != model.AttachmentCleanupDone {
		t.Fatalf("expired ticket should be expired and cleaned up, got %+v", ticket)
	}
	if _, err := os.Stat(validPath + ".imported"); err != nil {
		t.Fatalf("valid spool file was not archived as .imported: %v", err)
	}
	if _, err := os.Stat(invalidPath + ".invalid"); err != nil {
		t.Fatalf("invalid spool file was not quarantined as .invalid: %v", err)
	}
	if _, err := os.Stat(validPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("valid spool file should have been renamed away, err=%v", err)
	}
	orphans, err := svc.Store.ListAttachmentOrphanCleanup(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, orphan := range orphans {
		if orphan.FileID == "file-spool-good" {
			found = true
			if orphan.State != model.AttachmentOrphanStateDone {
				t.Fatalf("imported orphan should be swept with mock cleaner, got %+v", orphan)
			}
		}
	}
	if !found {
		t.Fatalf("valid spool record was not imported, got %+v", orphans)
	}
	var auditCount int64
	if err := gdb.Model(&model.AuditLog{}).Where("action = ?", "attachment.cleanup").Count(&auditCount).Error; err != nil {
		t.Fatal(err)
	}
	if auditCount == 0 {
		t.Fatal("cleanup must leave audit records")
	}
}

type failingAttachmentCleaner struct {
	ragflow.Client
	calls int
}

func (c *failingAttachmentCleaner) DeleteTemporaryAttachment(context.Context, string) error {
	c.calls++
	return errors.New("cleanup upstream failed")
}

func TestAttachmentCleanupGatesAndAttemptBound(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := svc.CreateAgent(ctx, tenant.ID, "assistant", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	agentUpload, err := svc.UploadAgentFile(ctx, tenant.ID, agent.ID, "user-1", "agent.txt", []byte("agent"))
	if err != nil {
		t.Fatal(err)
	}
	agentGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "agent-cleanup", AgentRunID: "run-cleanup"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeAgent, AppID: agent.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": agentUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agentGuard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SweepAttachmentCleanup(ctx, 100); err != nil {
		t.Fatal(err)
	}
	agentTicket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeAgent, agentUpload.ID)
	if err != nil || agentTicket == nil || agentTicket.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("agent ticket must stay retained inside its TTL: %+v err=%v", agentTicket, err)
	}

	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	chatUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "chat.txt", []byte("chat"))
	chatGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-cleanup"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": chatUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SweepAttachmentCleanup(ctx, 100); err != nil {
		t.Fatal(err)
	}
	chatTicket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeChat, chatUpload.ID)
	if err != nil || chatTicket == nil || chatTicket.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("chat ticket with active request must not be cleaned up: %+v err=%v", chatTicket, err)
	}
	if err := chatGuard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SweepAttachmentCleanup(ctx, 100); err != nil {
		t.Fatal(err)
	}
	chatTicket, err = svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeChat, chatUpload.ID)
	if err != nil || chatTicket == nil || chatTicket.CleanupState != model.AttachmentCleanupDone {
		t.Fatalf("terminal chat ticket should be cleaned up: %+v err=%v", chatTicket, err)
	}

	// A persistently failing cleaner is attempted at most AttachmentCleanupMaxAttempts
	// times and then left failed rather than retried forever.
	baseMock, ok := svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("expected mock provider, got %T", svc.RAGFlow)
	}
	failing := &failingAttachmentCleaner{Client: baseMock}
	svc.RAGFlow = failing
	maxUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "retry.txt", []byte("retry"))
	maxGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-retry"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": maxUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := maxGuard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < model.AttachmentCleanupMaxAttempts; i++ {
		if err := svc.SweepAttachmentCleanup(ctx, 100); err == nil {
			t.Fatalf("attempt %d should surface the cleaner failure", i+1)
		}
	}
	if err := svc.SweepAttachmentCleanup(ctx, 100); err != nil {
		t.Fatalf("exhausted ticket should be skipped, got %v", err)
	}
	maxTicket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeChat, maxUpload.ID)
	if err != nil || maxTicket == nil {
		t.Fatalf("ticket missing: %v", err)
	}
	if maxTicket.CleanupState != model.AttachmentCleanupFailed || maxTicket.CleanupAttempts != model.AttachmentCleanupMaxAttempts || maxTicket.CleanupLastError == "" {
		t.Fatalf("cleanup attempt bound not persisted: %+v", maxTicket)
	}
	if failing.calls != model.AttachmentCleanupMaxAttempts {
		t.Fatalf("expected %d cleaner calls, got %d", model.AttachmentCleanupMaxAttempts, failing.calls)
	}
}

func attachmentTableCount(t *testing.T, gdb *gorm.DB, table string) int64 {
	t.Helper()
	var n int64
	if err := gdb.Table(table).Count(&n).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestAttachmentDoesNotBecomeKnowledgeAsset(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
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
	tables := []string{
		"rgx_dataset_link", "rgx_logical_document", "rgx_document_version",
		"rgx_document_row_snapshot", "rgx_memory_operation", "rgx_knowledge_ops_event",
	}
	before := map[string]int64{}
	for _, table := range tables {
		before[table] = attachmentTableCount(t, gdb, table)
	}
	uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "asset.txt", []byte("must stay temporary"))
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "asset-check"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: session.ID,
		Question: "q", Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"ok": true}); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if after := attachmentTableCount(t, gdb, table); after != before[table] {
			t.Fatalf("attachment lifecycle changed knowledge asset table %s: %d -> %d", table, before[table], after)
		}
	}
}

func TestAttachmentChatSessionDeleteMarksOnlySucceededTicketsDoneAndAudits(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	okSession, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "ok-session")
	if err != nil {
		t.Fatal(err)
	}
	failSession, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "fail-session")
	if err != nil {
		t.Fatal(err)
	}
	unpersistedSession, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "unpersisted-session")
	if err != nil {
		t.Fatal(err)
	}
	secretBody := []byte("SUCCEEDED-SECRET-BODY-MUST-NOT-LEAK")
	okUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, okSession.ID, "ok.txt", secretBody)
	okClaims, err := svc.parseAgentAttachmentTicket(okUpload.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	okGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "delete-ok"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: okSession.ID,
		Question: "q-ok", Files: []map[string]interface{}{{"upload_ticket": okUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := okGuard.Complete(ctx, map[string]interface{}{"answer": "ok"}); err != nil {
		t.Fatal(err)
	}
	// Simulate the upstream session message that actually stores the descriptor;
	// only then can deleting the session remove the blob.
	if _, err := svc.RAGFlow.ChatCompletion(ctx, chat.ID, ragflow.CompletionRequest{
		SessionID: okSession.ID,
		Messages: []ragflow.Message{{Role: "user", Content: "q-ok", Files: []map[string]interface{}{
			{"id": okUpload.ID, "created_by": "user-1", "name": "ok.txt"},
		}}},
	}); err != nil {
		t.Fatal(err)
	}

	failUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, failSession.ID, "fail.txt", []byte("FAILED-SECRET-BODY-MUST-NOT-LEAK"))
	failClaims, err := svc.parseAgentAttachmentTicket(failUpload.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	failGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "delete-fail"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: failSession.ID,
		Question: "q-fail", Files: []map[string]interface{}{{"upload_ticket": failUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	failGuard.Fail(ctx, "model_failed")
	if _, err := svc.RAGFlow.ChatCompletion(ctx, chat.ID, ragflow.CompletionRequest{
		SessionID: failSession.ID,
		Messages: []ragflow.Message{{Role: "user", Content: "q-fail", Files: []map[string]interface{}{
			{"id": failUpload.ID, "created_by": "user-1", "name": "fail.txt"},
		}}},
	}); err != nil {
		t.Fatal(err)
	}

	unpersistedUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, unpersistedSession.ID, "unpersisted.txt", []byte("UNPERSISTED-SECRET-BODY-MUST-NOT-LEAK"))
	unpersistedClaims, err := svc.parseAgentAttachmentTicket(unpersistedUpload.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	unpersistedGuard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "delete-unpersisted"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID, SessionID: unpersistedSession.ID,
		Question: "q-unpersisted", Files: []map[string]interface{}{{"upload_ticket": unpersistedUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := unpersistedGuard.Complete(ctx, map[string]interface{}{"answer": "ok"}); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteChatSessions(ctx, tenant.ID, chat.ID, []string{okSession.ID, failSession.ID, unpersistedSession.ID}, false); err != nil {
		t.Fatal(err)
	}
	okRow, err := svc.Store.GetAttachmentTicket(ctx, okClaims.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if okRow == nil || okRow.CleanupState != model.AttachmentCleanupDone || okRow.CleanupLastError != "" {
		t.Fatalf("succeeded ticket with stored file descriptor must be marked cleanup done after chat session deletion: %+v", okRow)
	}
	failRow, err := svc.Store.GetAttachmentTicket(ctx, failClaims.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if failRow == nil || failRow.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("failed consume ticket must not be marked done by session deletion even if its file id was stored: %+v", failRow)
	}
	unpersistedRow, err := svc.Store.GetAttachmentTicket(ctx, unpersistedClaims.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if unpersistedRow == nil || unpersistedRow.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("succeeded ticket without a stored file descriptor in the deleted session must not be marked done: %+v", unpersistedRow)
	}

	for _, action := range []string{"attachment.upload", "attachment.consume"} {
		var count int64
		if err := gdb.Model(&model.AuditLog{}).Where("action = ? AND tenant_id = ?", action, tenant.ID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 3 {
			t.Fatalf("expected 3 %s audit rows, got %d", action, count)
		}
	}
	var cleanupAudits []model.AuditLog
	if err := gdb.Where("action = ? AND tenant_id = ?", "attachment.cleanup", tenant.ID).Find(&cleanupAudits).Error; err != nil {
		t.Fatal(err)
	}
	if len(cleanupAudits) != 1 || cleanupAudits[0].ResourceID != okClaims.TicketID ||
		!strings.Contains(cleanupAudits[0].DetailJSON, "chat_session_deleted") {
		t.Fatalf("expected one session-delete cleanup audit for the succeeded persisted ticket, got %+v", cleanupAudits)
	}
	var audits []model.AuditLog
	if err := gdb.Where("tenant_id = ?", tenant.ID).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		if strings.Contains(audit.DetailJSON, "SECRET-BODY") {
			t.Fatalf("attachment body leaked into audit detail: %s", audit.DetailJSON)
		}
	}
}

func TestAttachmentSessionDeleteCleanupMatchesConsumeWhenRequestSessionEmpty(t *testing.T) {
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
	// A new conversation sends an empty session_id; upstream creates the session
	// and only its returned id appears in stored messages and the delete call.
	uploaded := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, "", "new-session.txt", []byte("new session attachment"))
	claims, err := svc.parseAgentAttachmentTicket(uploaded.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "delete-new-session"}), AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat, AppID: chat.ID,
		Question: "q-new-session", Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"answer": "ok"}); err != nil {
		t.Fatal(err)
	}
	created, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "upstream-created-session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RAGFlow.ChatCompletion(ctx, chat.ID, ragflow.CompletionRequest{
		SessionID: created.ID,
		Messages: []ragflow.Message{{Role: "user", Content: "q-new-session", Files: []map[string]interface{}{
			{"id": uploaded.ID, "created_by": "user-1", "name": "new-session.txt"},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteChatSessions(ctx, tenant.ID, chat.ID, []string{created.ID}, false); err != nil {
		t.Fatal(err)
	}
	row, err := svc.Store.GetAttachmentTicket(ctx, claims.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.CleanupState != model.AttachmentCleanupDone {
		t.Fatalf("ticket consumed in an upstream-created session must be cleanup done after session deletion: %+v", row)
	}
}

// racingAttachmentConsumeStore simulates the exact concurrent window where two
// requests with the same Idempotency-Key both miss the pre-check and the second
// insert hits the unique constraint. The transaction callback receives the raw
// store, so the wrapper overrides WithinTransaction to keep hiding the existing
// row inside the transaction as well.
type racingAttachmentConsumeStore struct {
	repository.Store
	skipOuterLookup bool
	skipTxLookup    bool
}

func (s *racingAttachmentConsumeStore) GetAttachmentConsumeRequestByKey(ctx context.Context, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey string) (*model.AttachmentConsumeRequest, error) {
	if s.skipOuterLookup {
		s.skipOuterLookup = false
		return nil, nil
	}
	return s.Store.GetAttachmentConsumeRequestByKey(ctx, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey)
}

func (s *racingAttachmentConsumeStore) WithinTransaction(ctx context.Context, operation func(tx repository.Store) error) error {
	return s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		return operation(&racingAttachmentConsumeTx{Store: tx, skipLookup: &s.skipTxLookup})
	})
}

type racingAttachmentConsumeTx struct {
	repository.Store
	skipLookup *bool
}

func (s *racingAttachmentConsumeTx) GetAttachmentConsumeRequestByKey(ctx context.Context, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey string) (*model.AttachmentConsumeRequest, error) {
	if *s.skipLookup {
		*s.skipLookup = false
		return nil, nil
	}
	return s.Store.GetAttachmentConsumeRequestByKey(ctx, tenantID, actorID, purpose, appID, requestedSessionID, idempotencyKey)
}

func TestAttachmentConsumeMapsConcurrentUniqueConflictToReplayContract(t *testing.T) {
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
	firstUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "first.txt", []byte("first"))
	keyCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "chat-race-key"})
	first, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q1",
		Files: []map[string]interface{}{{"upload_ticket": firstUpload.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Complete(ctx, map[string]interface{}{"answer": "first"}); err != nil {
		t.Fatal(err)
	}

	secondUpload := uploadTicketFile(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "second.txt", []byte("second"))
	svc.Store = &racingAttachmentConsumeStore{
		Store: svc.Store, skipOuterLookup: true, skipTxLookup: true,
	}
	_, err = svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenant.ID, ActorID: "user-1", Purpose: model.AttachmentPurposeChat,
		AppID: chat.ID, SessionID: session.ID, Question: "q1",
		Files: []map[string]interface{}{{"upload_ticket": secondUpload.UploadTicket}},
	})
	if err == nil {
		t.Fatal("concurrent duplicate key must resolve to the replay/conflict contract")
	}
	requireAttachmentError(t, err, 409, httperr.CodeAttachmentKeyConflict)
}

func TestAttachmentReplayRechecksCitedDatasetDataScope(t *testing.T) {
	ctx := context.Background()
	svc, ds, tenantID, _ := newDataScopeKernel(t)
	nowFn := func() time.Time { return time.Now().UTC() }
	ds.Now = nowFn
	svc.dataScopeNow = nowFn
	live := newDSBusinessClient()
	live.SetChat("chat-biz-1", []string{"rag-biz-1"}, 100)
	live.SetSession("chat-biz-1", "sess-biz-1", nil)
	svc.RAGFlow = live
	actor, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-actor", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-biz-approver", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	actorID, approverID := actor.ID, approver.ID
	for _, link := range []*model.DatasetLink{
		{ID: "link-biz-1", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-1", Name: "biz-kb", Sensitivity: model.SensitivityInternal},
		{ID: "link-cited", TenantID: tenantID, RAGFlowDatasetID: "rag-cited", Name: "cited-kb", Sensitivity: model.SensitivityInternal},
	} {
		if err := svc.Store.CreateDatasetLink(ctx, link); err != nil {
			t.Fatal(err)
		}
		seedGateSensitivityOrigin(t, svc, tenantID, link.ID, model.GovernanceStateConfirmed)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-1", TenantID: tenantID, Name: "biz chat", DatasetIDs: "link-biz-1", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, actorID, approverID)
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-cited")
	dsGrantAllowForLifecycleTest(t, svc, ds, tenantID, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v err=%v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, nowFn().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")

	uploaded := uploadTicketFile(t, svc, tenantID, actorID, "chat-biz-1", "sess-biz-1", "cited.txt", []byte("cited body"))
	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	keyCtx := WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "cited-dataset-k"})
	guard, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenantID, ActorID: actorID, Purpose: model.AttachmentPurposeChat,
		AppID: "chat-biz-1", SessionID: "sess-biz-1", Question: "q", Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	guard.BindCitationSources([]model.AnswerCitation{{
		DatasetID: "rag-cited", DocumentID: "cited-doc", ChunkID: "cited-chunk",
	}})
	if err := guard.Complete(ctx, map[string]interface{}{"answer": "cited"}); err != nil {
		t.Fatal(err)
	}

	consume, err := svc.Store.GetAttachmentConsumeRequest(ctx, guard.ConsumeID)
	if err != nil || consume == nil || consume.ResultRef == "" {
		t.Fatalf("consume request missing result: %+v err=%v", consume, err)
	}
	snapshot, err := svc.Store.GetAttachmentResultSnapshot(ctx, consume.ResultRef)
	if err != nil || snapshot == nil {
		t.Fatalf("snapshot missing: %+v err=%v", snapshot, err)
	}
	var recorded []DataScopeTurnEvidenceSource
	if err := json.Unmarshal([]byte(snapshot.EvidenceSourcesJS), &recorded); err != nil {
		t.Fatal(err)
	}
	foundCited := false
	for _, source := range recorded {
		if source.Kind == TurnEvidenceSourceRetrieval && source.DatasetID == "rag-cited" &&
			source.DocumentID == "cited-doc" && source.ChunkID == "cited-chunk" {
			foundCited = true
		}
	}
	if !foundCited {
		t.Fatalf("attachment snapshot did not record the cited dataset source: %+v", recorded)
	}

	replay, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenantID, ActorID: actorID, Purpose: model.AttachmentPurposeChat,
		AppID: "chat-biz-1", SessionID: "sess-biz-1", Question: "q", Files: files,
	})
	if err != nil || replay == nil || !replay.Replayed {
		t.Fatalf("baseline replay should succeed: %+v err=%v", replay, err)
	}

	// Revoke only the cited dataset grant while the target chat and its bound
	// dataset remain authorized; replay must still fail through the snapshot.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	denyKey := DataScopeGrantKey(model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-cited", model.DataScopeEffectDeny)
	denyApproval := dsApproval(t, svc, tenantID, actorID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, denyKey)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, denyApproval, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset,
		model.DataScopeSelectorDataset, "link-cited", model.DataScopeEffectDeny)); err != nil {
		t.Fatalf("revoke cited dataset: %v", err)
	}
	if _, err := svc.BeginAttachmentConsume(keyCtx, AttachmentConsumeInput{
		TenantID: tenantID, ActorID: actorID, Purpose: model.AttachmentPurposeChat,
		AppID: "chat-biz-1", SessionID: "sess-biz-1", Question: "q", Files: files,
	}); err == nil {
		t.Fatal("replay must be refused after the cited dataset grant is revoked")
	} else if dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("replay after cited dataset revoke = %v, want 41316", err)
	}
}

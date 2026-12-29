package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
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

func TestAttachmentEvidenceSourceUsesTicketActorNotUpstreamCreator(t *testing.T) {
	row := &model.AttachmentTicket{
		TicketID: "ticket-src-1", TenantID: "tenant-1", ActorID: "actor-x",
		Purpose: model.AttachmentPurposeChat, AppID: "chat-1", FileID: "file-1",
		FileMetaJSON: `{"name":"a.txt","created_by":"ragflow-upstream-user","session_id":"session-1"}`,
		ExpiresAt:    time.Now().UTC().Add(time.Hour),
	}
	src := attachmentEvidenceSource(row, "signed-ticket", AttachmentConsumeInput{
		AppID: "chat-1", SessionID: "session-1",
	})
	if src.CreatedBy != "actor-x" {
		t.Fatalf("evidence owner = %q, want the X actor %q", src.CreatedBy, "actor-x")
	}
}

func TestAttachmentAgentRunClaimsAndBoundaries(t *testing.T) {
	ctx := context.Background()
	svc, gdb := newAttachmentPhase2Service(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	agentA, err := svc.CreateAgent(ctx, tenant.ID, "agent-a", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	agentB, err := svc.CreateAgent(ctx, tenant.ID, "agent-b", map[string]interface{}{"x": 1}, false, "agent_canvas")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.RAGFlow.CreateChatSession(ctx, chat.ID, "agent-run-session")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := svc.UploadAgentFile(ctx, tenant.ID, agentA.ID, "user-1", "agent-run.txt", []byte("agent run body"))
	if err != nil {
		t.Fatal(err)
	}
	payloadSegment := strings.SplitN(uploaded.UploadTicket, ".", 2)[0]
	payload, err := base64.RawURLEncoding.DecodeString(payloadSegment)
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]interface{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	for key := range claims {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "run") || lower == "ar" {
			t.Fatalf("upload ticket claims must not carry agent run fields, found %q in %v", key, claims)
		}
	}
	if claims["p"] != model.AttachmentPurposeAgent || claims["a"] != agentA.ID {
		t.Fatalf("unexpected agent ticket claims: %v", claims)
	}

	files := []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}}
	consume := func(key, run, actor, app, purpose, sessionID string) (*AttachmentConsumeGuard, error) {
		return svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: key, AgentRunID: run}), AttachmentConsumeInput{
			TenantID: tenant.ID, ActorID: actor, Purpose: purpose, AppID: app, SessionID: sessionID, Question: "same question", Files: files,
		})
	}
	first, err := consume("run-key-1", "run-1", "user-1", agentA.ID, model.AttachmentPurposeAgent, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Complete(ctx, map[string]interface{}{"step": 1}); err != nil {
		t.Fatal(err)
	}
	firstRequest, err := svc.Store.GetAttachmentConsumeRequest(ctx, first.ConsumeID)
	if err != nil || firstRequest == nil || firstRequest.AgentRunID != "run-1" {
		t.Fatalf("agent run must be recorded on the consume request: %+v err=%v", firstRequest, err)
	}
	firstTicket, err := svc.Store.GetAttachmentTicketByFile(ctx, tenant.ID, model.AttachmentPurposeAgent, uploaded.ID)
	if err != nil || firstTicket == nil || firstTicket.State != model.AttachmentTicketStateConsumed || firstTicket.ConsumeRequestID != first.ConsumeID {
		t.Fatalf("ticket not consumed by the first request: %+v err=%v", firstTicket, err)
	}

	sameRun, err := consume("run-key-2", "run-1", "user-1", agentA.ID, model.AttachmentPurposeAgent, session.ID)
	if err != nil {
		t.Fatalf("same run should reuse the ticket with a new key: %v", err)
	}
	if sameRun.Replayed || sameRun.ConsumeID == first.ConsumeID {
		t.Fatalf("same-run reuse must be a fresh request, got %+v", sameRun)
	}
	if err := sameRun.Complete(ctx, map[string]interface{}{"step": 2}); err != nil {
		t.Fatal(err)
	}

	var consumeCount int64
	countConsumes := func() int64 {
		t.Helper()
		if err := gdb.Model(&model.AttachmentConsumeRequest{}).Where("tenant_id = ?", tenant.ID).Count(&consumeCount).Error; err != nil {
			t.Fatal(err)
		}
		return consumeCount
	}
	if got := countConsumes(); got != 2 {
		t.Fatalf("expected 2 successful consume requests, got %d", got)
	}

	rejections := []struct {
		name      string
		key       string
		run       string
		actor     string
		app       string
		purpose   string
		sessionID string
	}{
		{"cross-run", "run-key-3", "run-2", "user-1", agentA.ID, model.AttachmentPurposeAgent, session.ID},
		{"cross-user", "run-key-4", "run-1", "user-2", agentA.ID, model.AttachmentPurposeAgent, session.ID},
		{"cross-session", "run-key-5", "run-1", "user-1", agentA.ID, model.AttachmentPurposeAgent, "other-session"},
		{"cross-app", "run-key-6", "run-1", "user-1", agentB.ID, model.AttachmentPurposeAgent, session.ID},
		{"cross-purpose", "run-key-7", "run-1", "user-1", chat.ID, model.AttachmentPurposeChat, session.ID},
	}
	for _, tc := range rejections {
		if _, err := consume(tc.key, tc.run, tc.actor, tc.app, tc.purpose, tc.sessionID); err == nil {
			t.Fatalf("%s ticket reuse must be rejected", tc.name)
		}
		if got := countConsumes(); got != 2 {
			t.Fatalf("%s rejection must not create a consume request, got %d", tc.name, got)
		}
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

type failingTicketAndOrphanStore struct {
	repository.Store
}

func (s *failingTicketAndOrphanStore) CreateAttachmentTicket(context.Context, *model.AttachmentTicket) error {
	return errors.New("ticket store unavailable")
}

func (s *failingTicketAndOrphanStore) CreateAttachmentOrphanCleanup(context.Context, *model.AttachmentOrphanCleanup) error {
	return errors.New("orphan cleanup store unavailable")
}

func waitAttachmentAlert(t *testing.T, events <-chan notify.Event, wantType string) notify.Event {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type == wantType {
				return event
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s alert", wantType)
		}
	}
}

func TestAttachmentOrphanCompensationFailureEmitsAlert(t *testing.T) {
	ctx := context.Background()
	svc, tenantID, chatID := newUploadTestService(t)
	svc.DataDir = t.TempDir()
	events := make(chan notify.Event, 4)
	hub := notify.NewHubWithNotifiers([]notify.Notifier{testNotifierFunc(func(_ context.Context, event notify.Event) error {
		events <- event
		return nil
	})}, 0)
	hub.SetSink(svc)
	notify.Set(hub)
	t.Cleanup(func() {
		hub.Shutdown()
		notify.Set(nil)
	})

	baseStore := svc.Store
	svc.Store = &failingTicketAndOrphanStore{Store: baseStore}
	_, err := svc.UploadChatFile(ctx, AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
		Filename: "orphan-alert.txt", Content: []byte("orphan alert body"),
	})
	if err == nil {
		t.Fatal("expected ticket persistence failure")
	} else if he, ok := err.(*httperr.Error); !ok || he.Status != 500 || he.Code != httperr.CodeAttachmentTicketPersistenceFailed {
		t.Fatalf("expected 500 persistence error, got %#v", err)
	}
	spoolEntries, err := os.ReadDir(attachmentSpoolDir(svc))
	if err != nil {
		t.Fatal(err)
	}
	if len(spoolEntries) == 0 {
		t.Fatal("ticket and orphan row failure must still persist the spool record")
	}
	event := waitAttachmentAlert(t, events, "attachment_orphan_unconfirmed")
	if event.TenantID != tenantID || event.Resource != "attachment_orphan" || event.Severity != "error" ||
		event.Fields["tenant_id"] != tenantID || event.Fields["file_id"] == "" ||
		event.Fields["spool_persisted"] != "true" || event.Fields["row_persisted"] != "false" {
		t.Fatalf("unexpected orphan alert: %+v", event)
	}
	alerts, total, listErr := svc.ListAlerts(ctx, tenantID, false, 1, 20, repository.AlertFilter{Type: "attachment_orphan_unconfirmed"})
	if listErr != nil || total != 1 || len(alerts) != 1 || alerts[0].ResourceID != event.ResourceID {
		t.Fatalf("orphan alert was not persisted: alerts=%+v total=%d err=%v", alerts, total, listErr)
	}

	// A spool failure is also unconfirmed even when the orphan row is durable.
	svc.Store = baseStore
	blockedDataDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedDataDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.DataDir = blockedDataDir
	svc.compensateOrphanUpload(ctx, &ragflow.UploadedFile{ID: "file-spool-failed"}, AttachmentUploadInput{
		TenantID: tenantID, ActorID: "user-1", ChatID: chatID,
	}, model.AttachmentPurposeChat, errors.New("ticket db unavailable"))
	spoolFailed := waitAttachmentAlert(t, events, "attachment_orphan_unconfirmed")
	if spoolFailed.Fields["spool_persisted"] != "false" || spoolFailed.Fields["row_persisted"] != "true" ||
		spoolFailed.Fields["file_id"] != "file-spool-failed" || spoolFailed.Fields["tenant_id"] != tenantID {
		t.Fatalf("unexpected spool-failure alert: %+v", spoolFailed)
	}
	orphans, err := baseStore.ListAttachmentOrphanCleanup(ctx, model.AttachmentOrphanStatePending, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, orphan := range orphans {
		if orphan.FileID == "file-spool-failed" && orphan.SpoolPath == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("spool-failed orphan row missing: %+v", orphans)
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

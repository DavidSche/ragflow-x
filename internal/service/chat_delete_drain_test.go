package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// drainProbeProvider embeds the provider mock and overrides the session listing,
// evidence lookup and deletion methods so delete-drain tests can control paging,
// sources, and upstream failures without changing the shared mock contract.
type drainProbeProvider struct {
	*ragflow.Mock
	mu              sync.Mutex
	sources         map[string]string // session id -> source
	listErr         error
	listFailPage    int
	listCalls       []int
	getFailSessions map[string]bool
	deleteFailBatch int // 1-based; 0 disables
	deleteErr       error
	deleteCalls     int
	deleteBatches   [][]string
}

func (p *drainProbeProvider) ListChatSessions(ctx context.Context, chatID string, opts ragflow.SessionListOptions) ([]ragflow.Session, error) {
	page, size := opts.Page, opts.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	p.mu.Lock()
	p.listCalls = append(p.listCalls, page)
	failPage := p.listFailPage
	err := p.listErr
	p.mu.Unlock()
	if failPage != 0 && page == failPage {
		return nil, errors.New("injected session list failure")
	}
	if err != nil {
		return nil, err
	}
	all, listErr := p.Mock.ListChatSessions(ctx, chatID, ragflow.SessionListOptions{})
	if listErr != nil {
		return nil, listErr
	}
	p.mu.Lock()
	for i := range all {
		if source := p.sources[all[i].ID]; source != "" {
			all[i].Source = source
		}
	}
	p.mu.Unlock()
	start := (page - 1) * size
	if start >= len(all) {
		return nil, nil
	}
	end := start + size
	if end > len(all) {
		end = len(all)
	}
	return append([]ragflow.Session(nil), all[start:end]...), nil
}

func (p *drainProbeProvider) GetChatSession(ctx context.Context, chatID, sessionID string) (*ragflow.Session, error) {
	p.mu.Lock()
	fail := p.getFailSessions[sessionID]
	p.mu.Unlock()
	if fail {
		return nil, errors.New("injected session detail read failure")
	}
	session, err := p.Mock.GetChatSession(ctx, chatID, sessionID)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if source := p.sources[session.ID]; source != "" {
		session.Source = source
	}
	p.mu.Unlock()
	return session, nil
}

func (p *drainProbeProvider) DeleteChatSessions(ctx context.Context, chatID string, sessionIDs []string) error {
	p.mu.Lock()
	p.deleteCalls++
	call := p.deleteCalls
	batch := append([]string(nil), sessionIDs...)
	p.deleteBatches = append(p.deleteBatches, batch)
	failBatch := p.deleteFailBatch
	deleteErr := p.deleteErr
	p.mu.Unlock()
	if failBatch != 0 && call == failBatch {
		return errors.New("injected session delete failure")
	}
	if deleteErr != nil {
		return deleteErr
	}
	return p.Mock.DeleteChatSessions(ctx, chatID, sessionIDs)
}

func seedPersistedAttachmentTicket(t *testing.T, svc *Service, tenantID, actorID, chatID, sessionID, filename string, body []byte) *model.AttachmentTicket {
	t.Helper()
	ctx := context.Background()
	uploaded := uploadTicketFile(t, svc, tenantID, actorID, chatID, sessionID, filename, body)
	claims, err := svc.parseAgentAttachmentTicket(uploaded.UploadTicket)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := svc.BeginAttachmentConsume(WithAttachmentRequestMeta(ctx, AttachmentRequestMeta{IdempotencyKey: "drain-" + claims.TicketID}), AttachmentConsumeInput{
		TenantID: tenantID, ActorID: actorID, Purpose: model.AttachmentPurposeChat, AppID: chatID, SessionID: sessionID,
		Question: "q-" + filename, Files: []map[string]interface{}{{"upload_ticket": uploaded.UploadTicket}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Complete(ctx, map[string]interface{}{"answer": "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RAGFlow.ChatCompletion(ctx, chatID, ragflow.CompletionRequest{
		SessionID: sessionID,
		Messages: []ragflow.Message{{Role: "user", Content: "q-" + filename, Files: []map[string]interface{}{
			{"id": uploaded.ID, "created_by": actorID, "name": filename},
		}}},
	}); err != nil {
		t.Fatal(err)
	}
	row, err := svc.Store.GetAttachmentTicket(ctx, claims.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestDeleteChatDrainsAllSessionPagesInBatchesAndSkipsEmbedWeb(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "drain-chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	sessionIDs := make([]string, 0, 205)
	for i := 0; i < 205; i++ {
		session, err := mock.CreateChatSession(ctx, chat.ID, "s")
		if err != nil {
			t.Fatal(err)
		}
		sessionIDs = append(sessionIDs, session.ID)
	}
	embedSession, err := mock.CreateChatSession(ctx, chat.ID, "embed")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := mock.ListChatSessions(ctx, chat.ID, ragflow.SessionListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sessionIDs = sessionIDs[:0]
	for _, session := range listed {
		sessionIDs = append(sessionIDs, session.ID)
	}
	firstTicket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, sessionIDs[0], "first.txt", []byte("first"))
	lastTicket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, sessionIDs[len(sessionIDs)-1], "last.txt", []byte("last"))

	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{embedSession.ID: "embed_web"}}
	svc.RAGFlow = probe
	if err := svc.DeleteChat(ctx, tenant.ID, chat.ID, false); err != nil {
		t.Fatalf("DeleteChat failed: %v", err)
	}
	if len(probe.listCalls) != 3 {
		t.Fatalf("expected 3 list pages for 206 sessions, got %v", probe.listCalls)
	}
	if len(probe.deleteBatches) != 3 {
		t.Fatalf("expected 3 delete batches, got %d: %v", len(probe.deleteBatches), probe.deleteBatches)
	}
	wantSizes := []int{100, 100, 5}
	for i, want := range wantSizes {
		if got := len(probe.deleteBatches[i]); got != want {
			t.Fatalf("batch %d size = %d, want %d", i, got, want)
		}
		for _, id := range probe.deleteBatches[i] {
			if id == embedSession.ID {
				t.Fatalf("embed_web session %s was included in delete batch %d", id, i)
			}
		}
	}
	remaining, err := mock.ListChatSessions(ctx, chat.ID, ragflow.SessionListOptions{})
	if err == nil {
		if len(remaining) != 0 {
			t.Fatalf("chat was deleted despite remaining sessions: %+v", remaining)
		}
	}
	for _, row := range []*model.AttachmentTicket{firstTicket, lastTicket} {
		stored, err := svc.Store.GetAttachmentTicket(ctx, row.TicketID)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || stored.CleanupState != model.AttachmentCleanupDone {
			t.Fatalf("ticket %s must be cleanup done after its session was deleted: %+v", row.TicketID, stored)
		}
	}
	shadow, err := svc.Store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow != nil {
		t.Fatalf("chat shadow must be deleted after drain: %+v", shadow)
	}
}

func TestDeleteChatListFailureRetainsChatAndShadow(t *testing.T) {
	ctx := context.Background()
	svc, store, mock := newChatTestService(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "list-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mock.CreateChatSession(ctx, chat.ID, "s"); err != nil {
		t.Fatal(err)
	}
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{}, listErr: errors.New("list down")}
	svc.RAGFlow = probe
	err = svc.DeleteChat(ctx, tenant.ID, chat.ID, false)
	requireAttachmentError(t, err, 502, 50242)
	shadow, err := store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow == nil {
		t.Fatal("chat shadow was deleted even though session listing failed")
	}
	if probe.deleteCalls != 0 {
		t.Fatalf("no session delete should be attempted after list failure, got %d", probe.deleteCalls)
	}
	if _, err := mock.GetChat(ctx, chat.ID); err != nil {
		t.Fatalf("upstream chat was deleted after drain list failure: %v", err)
	}
}

func TestDeleteChatListFailureOnLaterPageRetainsChat(t *testing.T) {
	ctx := context.Background()
	svc, store, mock := newChatTestService(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "list-page-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		if _, err := mock.CreateChatSession(ctx, chat.ID, "s"); err != nil {
			t.Fatal(err)
		}
	}
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{}, listFailPage: 2}
	svc.RAGFlow = probe
	err = svc.DeleteChat(ctx, tenant.ID, chat.ID, false)
	requireAttachmentError(t, err, 502, 50242)
	shadow, err := store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow == nil {
		t.Fatal("chat shadow was deleted even though a later session page failed to list")
	}
	if probe.deleteCalls != 0 {
		t.Fatalf("no session delete should be attempted before full listing succeeds, got %d", probe.deleteCalls)
	}
}

func TestDeleteChatDeleteFailureRetainsChatAndCanRetry(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "delete-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	sessionIDs := make([]string, 0, 205)
	for i := 0; i < 205; i++ {
		session, err := mock.CreateChatSession(ctx, chat.ID, "s")
		if err != nil {
			t.Fatal(err)
		}
		sessionIDs = append(sessionIDs, session.ID)
	}
	listed, err := mock.ListChatSessions(ctx, chat.ID, ragflow.SessionListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sessionIDs = sessionIDs[:0]
	for _, session := range listed {
		sessionIDs = append(sessionIDs, session.ID)
	}
	firstTicket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, sessionIDs[0], "first.txt", []byte("first"))
	lastTicket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, sessionIDs[len(sessionIDs)-1], "last.txt", []byte("last"))
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{}, deleteFailBatch: 2}
	svc.RAGFlow = probe

	err = svc.DeleteChat(ctx, tenant.ID, chat.ID, false)
	requireAttachmentError(t, err, 502, 50242)
	if len(probe.deleteBatches) != 2 {
		t.Fatalf("expected deletion to stop after failed second batch, got %d batches", len(probe.deleteBatches))
	}
	shadow, err := svc.Store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow == nil {
		t.Fatal("chat shadow was deleted despite a failed session delete batch")
	}
	if _, err := mock.GetChat(ctx, chat.ID); err != nil {
		t.Fatalf("upstream chat was deleted despite a failed session delete batch: %v", err)
	}
	remaining, err := mock.ListChatSessions(ctx, chat.ID, ragflow.SessionListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 105 {
		t.Fatalf("expected 105 remaining sessions after first batch succeeded, got %d", len(remaining))
	}
	firstRow, err := svc.Store.GetAttachmentTicket(ctx, firstTicket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if firstRow == nil || firstRow.CleanupState != model.AttachmentCleanupDone {
		t.Fatalf("ticket from the succeeded batch must stay done: %+v", firstRow)
	}
	lastRow, err := svc.Store.GetAttachmentTicket(ctx, lastTicket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if lastRow == nil || lastRow.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("ticket from the failed batch must stay pending: %+v", lastRow)
	}

	probe.mu.Lock()
	probe.deleteFailBatch = 0
	probe.deleteCalls = 0
	probe.deleteBatches = nil
	probe.mu.Unlock()
	if err := svc.DeleteChat(ctx, tenant.ID, chat.ID, false); err != nil {
		t.Fatalf("retry DeleteChat failed: %v", err)
	}
	if len(probe.deleteBatches) != 2 || len(probe.deleteBatches[0]) != 100 || len(probe.deleteBatches[1]) != 5 {
		t.Fatalf("unexpected retry batches: %v", probe.deleteBatches)
	}
	lastRow, err = svc.Store.GetAttachmentTicket(ctx, lastTicket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if lastRow == nil || lastRow.CleanupState != model.AttachmentCleanupDone {
		t.Fatalf("ticket must be done after retry deletes its session: %+v", lastRow)
	}
	shadow, err = svc.Store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow != nil {
		t.Fatalf("chat shadow must be deleted after retry: %+v", shadow)
	}
}

func TestDeleteChatWithOnlyEmbedWebSessionsDoesNotCallDeleteSessions(t *testing.T) {
	ctx := context.Background()
	svc, store, mock := newChatTestService(t)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "embed-only", nil)
	if err != nil {
		t.Fatal(err)
	}
	embedSession, err := mock.CreateChatSession(ctx, chat.ID, "embed")
	if err != nil {
		t.Fatal(err)
	}
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{embedSession.ID: "embed_web"}}
	svc.RAGFlow = probe
	if err := svc.DeleteChat(ctx, tenant.ID, chat.ID, false); err != nil {
		t.Fatalf("DeleteChat failed: %v", err)
	}
	if probe.deleteCalls != 0 {
		t.Fatalf("embed_web-only chat must not call session delete, got %d calls", probe.deleteCalls)
	}
	shadow, err := store.GetChatShadow(ctx, tenant.ID, chat.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if shadow != nil {
		t.Fatalf("chat shadow must be deleted when only read-only sessions remain: %+v", shadow)
	}
}

func TestDeleteChatSessionsEvidenceFailureStillDeletesButDoesNotMark(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "evidence-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mock.CreateChatSession(ctx, chat.ID, "s")
	if err != nil {
		t.Fatal(err)
	}
	ticket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "evidence.txt", []byte("evidence"))
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{}, getFailSessions: map[string]bool{session.ID: true}}
	svc.RAGFlow = probe
	if err := svc.DeleteChatSessions(ctx, tenant.ID, chat.ID, []string{session.ID}, false); err != nil {
		t.Fatalf("DeleteChatSessions failed: %v", err)
	}
	if probe.deleteCalls != 1 {
		t.Fatalf("expected upstream delete to proceed despite evidence read failure, got %d calls", probe.deleteCalls)
	}
	row, err := svc.Store.GetAttachmentTicket(ctx, ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("ticket must stay pending when session evidence could not be read: %+v", row)
	}
}

func TestDeleteChatSessionsUpstreamFailureKeepsTicketsPending(t *testing.T) {
	ctx := context.Background()
	svc, _ := newAttachmentPhase2Service(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	tenant, err := svc.CreateTenant(ctx, "TenantA")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := svc.CreateChat(ctx, tenant.ID, "delete-sessions-fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := mock.CreateChatSession(ctx, chat.ID, "s")
	if err != nil {
		t.Fatal(err)
	}
	ticket := seedPersistedAttachmentTicket(t, svc, tenant.ID, "user-1", chat.ID, session.ID, "pending.txt", []byte("pending"))
	probe := &drainProbeProvider{Mock: mock, sources: map[string]string{}, deleteErr: errors.New("partial session deletion (0 succeeded): upstream failure")}
	svc.RAGFlow = probe
	err = svc.DeleteChatSessions(ctx, tenant.ID, chat.ID, []string{session.ID}, false)
	requireAttachmentError(t, err, 502, 50246)
	row, err := svc.Store.GetAttachmentTicket(ctx, ticket.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.CleanupState != model.AttachmentCleanupPending {
		t.Fatalf("ticket must stay pending when upstream session delete fails: %+v", row)
	}
	remaining, err := mock.ListChatSessions(ctx, chat.ID, ragflow.SessionListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 {
		t.Fatalf("upstream session must remain after failed delete: %+v", remaining)
	}
}

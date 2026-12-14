package router_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// secondOwnerWriteFails wraps the store and fails the second chat-shadow upsert:
// the first one is the create writing the row, the second is the handler
// recording the owner (review: handler/chat.go discarded that error).
type secondOwnerWriteFails struct {
	repository.Store
	calls int32
}

func (s *secondOwnerWriteFails) UpsertChatShadow(ctx context.Context, chat *model.ChatShadow) error {
	if atomic.AddInt32(&s.calls, 1) == 2 {
		return errors.New("injected: chat shadow upsert failed")
	}
	return s.Store.UpsertChatShadow(ctx, chat)
}

// TestChatCreateDoesNotSwallowTheOwnerWrite locks the last of the doc/414
// "create → invisible" shapes: `POST /chats` created the chat, then recorded the
// owner with `_ = service.SetChatOwner(...)` while setting `cs.OwnerID` in
// memory. A failed owner write therefore answered 200 with an owner that was
// never stored — the creator's own chat, invisible to the creator.
//
// Now the failure is reported and the create is undone: an error, no chat left
// behind, instead of a success nobody can act on.
func TestChatCreateDoesNotSwallowTheOwnerWrite(t *testing.T) {
	app := newTestApp(t)
	defer app.close()
	ctx := context.Background()

	tenant, err := app.svc.CreateTenant(ctx, "chat-owner-demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.svc.CreateUser(ctx, tenant.ID, "", service.CreateUserRequest{
		Username: "chat_owner_admin", Password: "secret123", Role: model.RoleTenantAdmin,
	}); err != nil {
		t.Fatal(err)
	}
	token := app.loginAs(t, "chat_owner_admin", "secret123")

	// The happy path still records the owner and stays visible to its creator.
	resp, raw := app.doAuth(t, http.MethodPost, "/api/v1/chats", token, []byte(`{"name":"owner-happy-path"}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /chats = %d: %s", resp.StatusCode, raw)
	}

	plain := app.svc.Store
	app.svc.Store = &secondOwnerWriteFails{Store: plain}
	resp, raw = app.doAuth(t, http.MethodPost, "/api/v1/chats", token, []byte(`{"name":"owner-write-fails"}`))
	app.svc.Store = plain
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("POST /chats succeeded although the owner could not be recorded: %s", raw)
	}

	// The rollback removed the half-created chat: it must not appear in the list.
	resp, raw = app.doAuth(t, http.MethodGet, "/api/v1/chats", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /chats = %d: %s", resp.StatusCode, raw)
	}
	if containsChatName(raw, "owner-write-fails") {
		t.Fatalf("the refused create left a chat behind: %s", raw)
	}
	if !containsChatName(raw, "owner-happy-path") {
		t.Fatalf("the successful create disappeared from the list: %s", raw)
	}
}

func containsChatName(body []byte, name string) bool {
	return bytes.Contains(body, []byte(name))
}

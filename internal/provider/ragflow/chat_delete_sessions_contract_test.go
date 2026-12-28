package ragflow

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPClientDeleteChatSessionsReportsPartialFailure(t *testing.T) {
	var deletes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.EscapedPath() != "/api/v1/chats/c1/sessions" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.EscapedPath())
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"ids":["s1","s2"]`) {
			t.Fatalf("unexpected delete body: %s", body)
		}
		deletes++
		if deletes == 1 {
			writeEnvelope(t, w, map[string]interface{}{
				"success_count": 1,
				"errors":        []string{"s2: session not found"},
			})
			return
		}
		writeEnvelope(t, w, map[string]interface{}{"success_count": 2, "errors": []string{}})
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL, "key", 2*time.Second, 1)
	ctx := context.Background()
	err := client.DeleteChatSessions(ctx, "c1", []string{"s1", "s2"})
	var ragErr *Error
	if !errors.As(err, &ragErr) {
		t.Fatalf("partial session deletion must return provider business error, got %T: %v", err, err)
	}
	if ragErr.Type != ErrorTypeBusiness || ragErr.HTTPStatus != http.StatusOK {
		t.Fatalf("unexpected error classification: %+v", ragErr)
	}
	if !strings.Contains(ragErr.Message, "partial session deletion (1 succeeded)") || !strings.Contains(ragErr.Message, "s2: session not found") {
		t.Fatalf("partial error message must carry counts and upstream errors, got %q", ragErr.Message)
	}
	if err := client.DeleteChatSessions(ctx, "c1", []string{"s1", "s2"}); err != nil {
		t.Fatalf("clean deletion must succeed, got %v", err)
	}
}

func TestHTTPClientSessionParsesSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v1/chats/c1/sessions":
			writeEnvelope(t, w, []map[string]interface{}{
				{"id": "s1", "chat_id": "c1", "name": "embed", "source": "embed_web"},
				{"id": "s2", "chat_id": "c1", "name": "normal"},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v1/chats/c1/sessions/s1":
			writeEnvelope(t, w, map[string]interface{}{"id": "s1", "chat_id": "c1", "name": "embed", "source": "embed_web"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.EscapedPath())
		}
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL, "key", 2*time.Second, 1)
	ctx := context.Background()
	sessions, err := client.ListChatSessions(ctx, "c1", SessionListOptions{Page: 1, PageSize: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].Source != "embed_web" || sessions[1].Source != "" {
		t.Fatalf("session source was not parsed: %+v", sessions)
	}
	detail, err := client.GetChatSession(ctx, "c1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Source != "embed_web" {
		t.Fatalf("session detail source was not parsed: %+v", detail)
	}
}

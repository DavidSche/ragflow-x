package ragflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestMemoryMessageAcceptsFloatEncodedIDs is the 2026-12-13 live drill
// regression: on a RAGFlow 1.1.0 engine `GET /memories/<id>` answers
// `"message_id": 7.0`, and the previous int64-only decoding rejected the whole
// response — the dispatch drill then polled an empty list for 300 s and the
// product turned every memory read into an error while the rows were fine.
func TestMemoryMessageAcceptsFloatEncodedIDs(t *testing.T) {
	cases := map[string]struct {
		raw        string
		wantID     int64
		wantCreate int64
		wantErr    bool
	}{
		"integer (engine <= 1.0)":                {raw: `{"message_id":7,"create_time":1797162630727}`, wantID: 7, wantCreate: 1797162630727},
		"float (engine 1.1.0)":                   {raw: `{"message_id":7.0,"create_time":1797162630727.0}`, wantID: 7, wantCreate: 1797162630727},
		"quoted integer":                         {raw: `{"message_id":"7"}`, wantID: 7},
		"absent":                                 {raw: `{"memory_id":"mem"}`, wantID: 0},
		"null":                                   {raw: `{"message_id":null}`, wantID: 0},
		"fractional id is not an integer":        {raw: `{"message_id":7.5}`, wantErr: true},
		"non-numeric id is not silently dropped": {raw: `{"message_id":"seven"}`, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var message MemoryMessage
			err := json.Unmarshal([]byte(tc.raw), &message)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected a decode error for %s, got message_id=%d", tc.raw, message.MessageID)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode %s: %v", tc.raw, err)
			}
			if message.MessageID != tc.wantID {
				t.Fatalf("message_id = %d, want %d", message.MessageID, tc.wantID)
			}
			if message.CreateTime != tc.wantCreate {
				t.Fatalf("create_time = %d, want %d", message.CreateTime, tc.wantCreate)
			}
		})
	}
}

// TestListMemoryMessagesDecodesTheFloatShape end to end: the list and the search
// endpoints share MemoryMessage, so both must survive the 1.1.0 rendering.
func TestListMemoryMessagesDecodesTheFloatShape(t *testing.T) {
	const listing = `{"code":0,"message":"success","data":{"messages":{"message_list":[` +
		`{"agent_id":"agent-1","memory_id":"mem-1","message_id":7.0,"session_id":"s-1",` +
		`"source_id":0.0,"status":true,"user_id":"rgx:tenant:user","valid_at":"2026-12-13 19:50:30"}]}}}`
	const search = `{"code":0,"message":"success","data":[` +
		`{"agent_id":"agent-1","content":"User Input: q\nAgent Response: a","memory_id":"mem-1",` +
		`"message_id":7.0,"session_id":"s-1","status":true,"user_id":"rgx:tenant:user"}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/memories/mem-1":
			_, _ = w.Write([]byte(listing))
		case "/api/v1/messages/search":
			_, _ = w.Write([]byte(search))
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := NewHTTPClient(srv.URL, "key", 5*time.Second, 2)
	ctx := context.Background()

	messages, err := client.ListMemoryMessages(ctx, "mem-1")
	if err != nil {
		t.Fatalf("list memory messages: %v", err)
	}
	if len(messages) != 1 || messages[0].MessageID != 7 || messages[0].AgentID != "agent-1" {
		t.Fatalf("list lost the row or its id: %+v", messages)
	}

	rows, err := client.SearchMemoryMessages(ctx, "mem-1", MemorySearchParams{Query: "q", TopN: 5})
	if err != nil {
		t.Fatalf("search memory messages: %v", err)
	}
	if len(rows) != 1 || rows[0].MessageID != 7 || rows[0].Content == "" {
		t.Fatalf("search lost the row or its id: %+v", rows)
	}
}

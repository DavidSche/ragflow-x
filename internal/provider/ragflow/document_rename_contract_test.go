package ragflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The rename call is the whole of doc/411 T13 on the engine side: if this request
// is not exactly `PATCH /datasets/{id}/documents/{doc}` with a `name` body, the
// engine either renames nothing or rejects the payload, and the chunk fields
// derived from the name (docnm_kwd, title_tks) stay on the old spelling.
func TestHTTPClientRenameDocumentSendsNameOnly(t *testing.T) {
	var (
		capturedMethod string
		capturedPath   string
		capturedBody   map[string]interface{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedMethod = r.Method
		capturedPath = r.URL.EscapedPath()
		if err := json.NewDecoder(r.Body).Decode(&capturedBody); err != nil {
			t.Errorf("decode rename body: %v", err)
		}
		writeTestEnvelope(w, nil)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL, "key", 5*time.Second, 1)
	if err := client.RenameDocument(context.Background(), "ds/1", "doc?1", "  policy.md  "); err != nil {
		t.Fatalf("RenameDocument: %v", err)
	}
	if capturedMethod != http.MethodPatch {
		t.Fatalf("method = %s, want PATCH", capturedMethod)
	}
	if capturedPath != "/api/v1/datasets/ds%2F1/documents/doc%3F1" {
		t.Fatalf("path = %s", capturedPath)
	}
	if len(capturedBody) != 1 || capturedBody["name"] != "policy.md" {
		t.Fatalf("body must carry only the trimmed name, got %#v", capturedBody)
	}
}

func TestHTTPClientRenameDocumentRefusesEmptyNameLocally(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeTestEnvelope(w, nil)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL, "key", 5*time.Second, 1)
	err := client.RenameDocument(context.Background(), "ds", "doc", "   ")
	if err == nil || !strings.Contains(err.Error(), "empty name") {
		t.Fatalf("expected a local empty-name refusal, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("an empty name must not reach the engine, got %d calls", calls)
	}
}

func TestMockRenameDocumentMirrorsEngineNameRules(t *testing.T) {
	ctx := context.Background()
	mock := NewMock()
	ds, err := mock.CreateDataset(ctx, CreateDatasetRequest{Name: "Knowledge"})
	if err != nil {
		t.Fatalf("CreateDataset: %v", err)
	}
	first, err := mock.CreateDocument(ctx, ds.ID, &DocumentUpload{Name: "policy.md", Content: []byte("a")})
	if err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}
	second, err := mock.CreateDocument(ctx, ds.ID, &DocumentUpload{Name: "policy(1).md", Content: []byte("b")})
	if err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}

	// A name another document holds is refused, exactly like the engine's
	// `duplicated document name in the same dataset`.
	if err := mock.RenameDocument(ctx, ds.ID, second.ID, "policy.md"); err == nil {
		t.Fatal("expected a duplicate-name refusal")
	}
	// Freeing it first is the caller's job, and then it works.
	if err := mock.RenameDocument(ctx, ds.ID, first.ID, "policy (rev 1).md"); err != nil {
		t.Fatalf("archive rename: %v", err)
	}
	if err := mock.RenameDocument(ctx, ds.ID, second.ID, "policy.md"); err != nil {
		t.Fatalf("canonical rename: %v", err)
	}
	docs, err := mock.ListDocuments(ctx, ds.ID)
	if err != nil {
		t.Fatalf("ListDocuments: %v", err)
	}
	names := map[string]string{}
	for _, doc := range docs {
		names[doc.ID] = doc.Name
	}
	if names[first.ID] != "policy (rev 1).md" || names[second.ID] != "policy.md" {
		t.Fatalf("unexpected names after rename: %#v", names)
	}
	if err := mock.RenameDocument(ctx, ds.ID, "missing", "x.md"); err == nil {
		t.Fatal("expected an unknown-document refusal")
	}
}

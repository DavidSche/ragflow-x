package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// GET /api/v1/logical-documents/{id}/citation-impact (doc/374) must be routed, carry the
// survey in `data`, and answer 404 — not an empty survey — for a document that does not
// exist. The 404 half matters: an empty survey and an unknown document would otherwise
// render identically in the panel that consumes this.
func TestLogicalDocumentCitationImpactRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := service.New(repository.NewStore(openHandlerTestDB(t)), ragflow.NewMock(), nil, "test-encryption-key")
	tenant, err := svc.CreateTenant(t.Context(), "citation-impact-handler")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(t.Context(), tenant.ID, "Citation Impact")
	if err != nil {
		t.Fatal(err)
	}
	logical, err := svc.CreateLogicalDocument(t.Context(), tenant.ID, "admin", service.LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Policy", SourceURI: "connector:policy",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	revision := &model.DocumentVersion{
		ID: "version-active", TenantID: tenant.ID, LogicalDocumentID: logical.ID,
		RAGFlowDocumentID: "engine-doc", Version: 1, Status: model.DocumentVersionActive,
		ContentHash: "hash-1", CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateDocumentVersion(t.Context(), revision); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateCitationReference(t.Context(), &model.CitationReference{
		ID: "citation-1", TenantID: tenant.ID, ChatID: "chat-1", SessionID: "session-1",
		RequestID: "request-1", DatasetID: dataset.ID, DocumentID: "engine-doc",
		ChunkID: "chunk-1", RetrievedAt: now, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	group := router.Group("/api/v1", func(c *gin.Context) {
		c.Set("handler", New(svc))
		c.Set(middleware.ContextTenantID, tenant.ID)
		c.Set(middleware.ContextUserID, "admin")
		c.Next()
	})
	RegisterLogicalDocumentRoutes(group)

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodGet, "/api/v1/logical-documents/"+logical.ID+"/citation-impact", nil,
	))
	if recorder.Code != http.StatusOK {
		t.Fatalf("citation impact: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Code int                  `json:"code"`
		Data model.CitationImpact `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Status != model.CitationImpactComputed {
		t.Fatalf("status = %q, want %q", body.Data.Status, model.CitationImpactComputed)
	}
	if body.Data.Totals.Citations != 1 || len(body.Data.Revisions) != 1 || !body.Data.Revisions[0].IsActive {
		t.Fatalf("unexpected survey: %+v", body.Data)
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodGet, "/api/v1/logical-documents/does-not-exist/citation-impact", nil,
	))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown document: status=%d body=%s, want 404", recorder.Code, recorder.Body.String())
	}
}

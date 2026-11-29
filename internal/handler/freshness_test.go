package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// doc/306 P0a's dataset endpoints exist to be read by someone who cannot fix the
// pipeline. So the assertions here are about reachability and honesty, not about
// numbers the service tests already cover: the routes answer, a foreign tenant
// gets 404 rather than a partial page, and the filter parameters narrow the
// dimension they name.
func TestDatasetFreshnessRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := repository.NewStore(openHandlerTestDB(t))
	svc := service.New(store, ragflow.NewMock(), nil, "test-encryption-key")
	tenant, err := svc.CreateTenant(t.Context(), "freshness-routes")
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateTenant(t.Context(), "freshness-other")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(t.Context(), tenant.ID, "Routes Dataset")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if err := store.CreateIncrementalLedger(t.Context(), &model.IncrementalLedger{
		ID: "ledger-routes-1", TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: "source:kb/doc-1",
		Revision: 1, Name: "doc-1", ContentSHA256: strings.Repeat("8", 64), ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: "ragflow-routes-1",
		State: model.IncrementalStateFailed, FailureReason: "engine returned chunk_count=0",
		CreatedAt: now.Add(-2 * time.Hour),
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
	RegisterFreshnessRoutes(group)

	get := func(t *testing.T, path string) (int, []byte) {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder.Code, recorder.Body.Bytes()
	}

	code, body := get(t, "/api/v1/datasets/"+dataset.ID+"/freshness")
	if code != http.StatusOK {
		t.Fatalf("dataset freshness: code=%d body=%s", code, body)
	}
	var freshness struct {
		Data service.DatasetFreshness `json:"data"`
	}
	if err := json.Unmarshal(body, &freshness); err != nil {
		t.Fatal(err)
	}
	if freshness.Data.Summary.Publication.Failed != 1 {
		t.Fatalf("publication failed = %d, want 1 (%+v)", freshness.Data.Summary.Publication.Failed, freshness.Data.Summary)
	}
	if len(freshness.Data.NeedsAttention) != 1 ||
		freshness.Data.NeedsAttention[0].LedgerFailureReason != "engine returned chunk_count=0" {
		t.Fatalf("the failure reason must reach the response: %+v", freshness.Data.NeedsAttention)
	}
	if freshness.Data.Policy.Configured {
		t.Fatal("P0a has no policy storage, so the policy block must not claim configuration")
	}

	// A filter that matches nothing returns an empty page, not an error: "no
	// source is delayed" is an answer.
	code, body = get(t, "/api/v1/datasets/"+dataset.ID+"/freshness/sources?sync_health=delayed")
	if code != http.StatusOK {
		t.Fatalf("sources filter: code=%d body=%s", code, body)
	}
	var page struct {
		Data struct {
			Items []service.FreshnessSourceItem `json:"items"`
			Total int64                         `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	if page.Data.Total != 0 || len(page.Data.Items) != 0 {
		t.Fatalf("sync_health=delayed matched %d items, want none", page.Data.Total)
	}
	code, body = get(t, "/api/v1/datasets/"+dataset.ID+"/freshness/sources?publication=failed")
	if code != http.StatusOK {
		t.Fatalf("sources filter: code=%d body=%s", code, body)
	}
	if !strings.Contains(string(body), "source:kb/doc-1") {
		t.Fatalf("publication=failed did not return the failed source: %s", body)
	}

	// The tenant boundary is a 404, not an empty projection: a 200 with zeros
	// would confirm the dataset exists somewhere the caller cannot read.
	recorder := httptest.NewRecorder()
	foreign := gin.New()
	foreignGroup := foreign.Group("/api/v1", func(c *gin.Context) {
		c.Set("handler", New(svc))
		c.Set(middleware.ContextTenantID, other.ID)
		c.Set(middleware.ContextUserID, "admin")
		c.Next()
	})
	RegisterFreshnessRoutes(foreignGroup)
	foreign.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/datasets/"+dataset.ID+"/freshness", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant read: code=%d, want 404", recorder.Code)
	}

	code, body = get(t, "/api/v1/knowledge-freshness/overview")
	if code != http.StatusOK {
		t.Fatalf("overview: code=%d body=%s", code, body)
	}
	var overview struct {
		Data service.KnowledgeFreshnessOverview `json:"data"`
	}
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Data.Totals.Datasets != 1 || overview.Data.Totals.TotalSources != 1 {
		t.Fatalf("overview totals = %+v, want 1 dataset / 1 source", overview.Data.Totals)
	}
	if overview.Data.Totals.Publication.Failed != 1 {
		t.Fatalf("overview lost the failed source: %+v", overview.Data.Totals.Publication)
	}
}

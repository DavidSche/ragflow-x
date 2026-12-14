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

// The policy endpoints are the only writes on the freshness surface, so what they
// must never do is the assertion here: report a promise nobody made, or let a
// workspace admin's clear silently delete every dataset's own override.
func TestFreshnessPolicyRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := repository.NewStore(openHandlerTestDB(t))
	svc := service.New(store, ragflow.NewMock(), nil, "test-encryption-key")
	tenant, err := svc.CreateTenant(t.Context(), "freshness-policy-routes")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(t.Context(), tenant.ID, "Policy Dataset")
	if err != nil {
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

	call := func(t *testing.T, method, path, body string) (int, []byte) {
		t.Helper()
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		request := httptest.NewRequest(method, path, reader)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder.Code, recorder.Body.Bytes()
	}
	type settingsBody struct {
		Data service.FreshnessPolicySettings `json:"data"`
	}
	type policyBody struct {
		Data service.FreshnessPolicyView `json:"data"`
	}

	// Nothing saved yet: the settings payload must not invent four thresholds.
	code, body := call(t, http.MethodGet, "/api/v1/knowledge-freshness/policy", "")
	if code != http.StatusOK {
		t.Fatalf("read settings: code=%d body=%s", code, body)
	}
	var settings settingsBody
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Data.Tenant.Configured || len(settings.Data.Overrides) != 0 {
		t.Fatalf("settings = %+v, want nothing configured", settings.Data)
	}

	// A zero-minute threshold is refused with the field named, because `0` reads as
	// "must be observed continuously" rather than "not compared".
	code, body = call(t, http.MethodPut, "/api/v1/knowledge-freshness/policy", `{"sync_sla_minutes":0}`)
	if code != http.StatusBadRequest {
		t.Fatalf("zero-minute sync SLA: code=%d body=%s, want 400", code, body)
	}
	if !strings.Contains(string(body), `"code":41198`) || !strings.Contains(string(body), "sync_sla_minutes") {
		t.Fatalf("the refusal must carry 41198 and the field name: %s", body)
	}

	code, body = call(t, http.MethodPut, "/api/v1/knowledge-freshness/policy", `{"sync_sla_minutes":120}`)
	if code != http.StatusOK {
		t.Fatalf("save default: code=%d body=%s", code, body)
	}
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.Data.Tenant.Configured || settings.Data.Tenant.Source != model.FreshnessScopeTenant {
		t.Fatalf("saved default = %+v, want configured at tenant scope", settings.Data.Tenant)
	}

	// The dataset override wins on its own field and inherits the rest.
	code, body = call(t, http.MethodPut, "/api/v1/datasets/"+dataset.ID+"/freshness/policy", `{"publish_sla_minutes":240}`)
	if code != http.StatusOK {
		t.Fatalf("save override: code=%d body=%s", code, body)
	}
	var view policyBody
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.Data.Source != model.FreshnessScopeDataset {
		t.Fatalf("override view = %+v, want the dataset scope to answer", view.Data)
	}
	if view.Data.SyncSLAMinutes == nil || *view.Data.SyncSLAMinutes != 120 {
		t.Fatalf("the override did not inherit the default's sync SLA: %+v", view.Data)
	}
	if view.Data.PublishSLAMinutes == nil || *view.Data.PublishSLAMinutes != 240 {
		t.Fatalf("the override's own field did not win: %+v", view.Data)
	}

	// The read endpoint answers the same resolved view, not the row.
	code, body = call(t, http.MethodGet, "/api/v1/datasets/"+dataset.ID+"/freshness/policy", "")
	if code != http.StatusOK {
		t.Fatalf("read override: code=%d body=%s", code, body)
	}
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.Data.Source != model.FreshnessScopeDataset || view.Data.UpdatedBy != "admin" {
		t.Fatalf("read override = %+v, want the dataset scope last touched by admin", view.Data)
	}

	// Clearing the workspace default keeps the override: the two promises are
	// deleted separately, by two different people.
	code, body = call(t, http.MethodDelete, "/api/v1/knowledge-freshness/policy", "")
	if code != http.StatusOK {
		t.Fatalf("clear default: code=%d body=%s", code, body)
	}
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Data.Tenant.Configured {
		t.Fatalf("default after clear = %+v, want unconfigured", settings.Data.Tenant)
	}
	if len(settings.Data.Overrides) != 1 {
		t.Fatalf("overrides after clearing the default = %d, want 1", len(settings.Data.Overrides))
	}
	if settings.Data.Overrides[0].Policy.SyncSLAMinutes != nil {
		t.Fatalf("the override must stop inheriting a deleted default: %+v", settings.Data.Overrides[0].Policy)
	}

	// Clearing the override leaves nothing compared, which is `unconfigured` —
	// never a green reading.
	code, body = call(t, http.MethodDelete, "/api/v1/datasets/"+dataset.ID+"/freshness/policy", "")
	if code != http.StatusOK {
		t.Fatalf("clear override: code=%d body=%s", code, body)
	}
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.Data.Configured {
		t.Fatalf("view after clearing both = %+v, want unconfigured", view.Data)
	}

	// A dataset the caller cannot see is a 404 on both the read and the write.
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		payload := ""
		if method == http.MethodPut {
			payload = `{"sync_sla_minutes":60}`
		}
		code, body = call(t, method, "/api/v1/datasets/ds-missing/freshness/policy", payload)
		if code != http.StatusNotFound {
			t.Fatalf("%s on a missing dataset: code=%d body=%s, want 404", method, code, body)
		}
	}
}

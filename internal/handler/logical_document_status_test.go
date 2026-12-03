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

// doc/306 P0a's projection is only useful if it is reachable and if it refuses to
// answer with a healthy word when it has no data. Both halves are asserted here
// against a real store, because the failure mode this endpoint exists to expose
// (a document that looks synced and is not) lives in the assembly, not in the
// evaluators.
func TestLogicalDocumentStatusRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := repository.NewStore(openHandlerTestDB(t))
	svc := service.New(store, ragflow.NewMock(), nil, "test-encryption-key")
	tenant, err := svc.CreateTenant(t.Context(), "document-status")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(t.Context(), tenant.ID, "Status Dataset")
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
	RegisterLogicalDocumentRoutes(group)

	readStatus := func(t *testing.T, documentID string) service.DocumentStatus {
		t.Helper()
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/logical-documents/"+documentID+"/status", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status route: code=%d body=%s", recorder.Code, recorder.Body.String())
		}
		var body struct {
			Data service.DocumentStatus `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}

	// Case 1: nothing has ever been observed. Every dimension must be `unknown`
	// and the response must say which stages it cannot answer.
	empty, err := svc.CreateLogicalDocument(t.Context(), tenant.ID, "admin", service.LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Never observed",
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyStatus := readStatus(t, empty.ID)
	if emptyStatus.SyncHealth.State != model.SyncHealthUnknown {
		t.Fatalf("no binding: sync_health = %q, want unknown", emptyStatus.SyncHealth.State)
	}
	if emptyStatus.PublicationState.State != model.PublicationFreshnessUnknown {
		t.Fatalf("no observation: publication = %q, want unknown", emptyStatus.PublicationState.State)
	}
	if emptyStatus.Validity.State != model.ContentValidityUnknown {
		t.Fatalf("no validity window: content_validity = %q, want unknown", emptyStatus.Validity.State)
	}
	if emptyStatus.Publication.ProductStatus != "none" {
		t.Fatalf("product status with no revision = %q, want none", emptyStatus.Publication.ProductStatus)
	}
	if len(emptyStatus.Unavailable) == 0 {
		t.Fatal("the projection must name the stages it cannot answer, otherwise null reads as zero")
	}
	if emptyStatus.Timeline.PublishedAt != nil || emptyStatus.Timeline.DetectLagSeconds != nil {
		t.Fatal("an unmeasured timeline must stay null, not zero")
	}

	// Case 2: an active revision whose fingerprint is the observed one, fed by a
	// connector whose last run failed. Publication is up to date and Sync Health
	// is failed at the same time — the two dimensions must not be averaged.
	document, err := svc.CreateLogicalDocument(t.Context(), tenant.ID, "admin", service.LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Silently stale", SourceURI: "connector:kb",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	fingerprint := "9f2c4f0d5b1a4e6f8c0d2b4a6f8e0c2a4b6d8f0e2a4c6b8d0f2a4c6e8b0d2f4a"
	version := &model.DocumentVersion{
		ID: "ver-status-1", TenantID: tenant.ID, LogicalDocumentID: document.ID,
		RAGFlowDocumentID: "ragflow-status-1", Version: 1, Status: model.DocumentVersionActive,
		EffectiveFrom: now.Add(-48 * time.Hour), ContentHash: fingerprint,
		CreatedBy: "admin", CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-24 * time.Hour),
	}
	if err := store.CreateDocumentVersion(t.Context(), version); err != nil {
		t.Fatal(err)
	}
	observed := now.Add(-1 * time.Hour)
	verified := now.Add(-30 * time.Minute)
	if err := store.CreateIncrementalLedger(t.Context(), &model.IncrementalLedger{
		ID: "ledger-status-1", TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: "source:kb/doc-1",
		Revision: 1, Name: "Silently stale", ContentSHA256: fingerprint, ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: "ragflow-status-1", State: model.IncrementalStateActive,
		LastSeenAt: &observed, VerifiedAt: &verified, CreatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateConnector(t.Context(), &model.Connector{
		ID: "connector-status-1", TenantID: tenant.ID, Name: "kb", Provider: "local_folder",
		AdapterKind: "native", TargetDatasetID: dataset.ID, SourceOwnershipKey: "own-1",
		SpecJSON: "{}", ScheduleKind: "interval", ScheduleValue: 60, Enabled: true,
		Status: "degraded", LastRunAt: &observed, LastRunStatus: "failed",
	}); err != nil {
		t.Fatal(err)
	}

	stale := readStatus(t, document.ID)
	if stale.PublicationState.State != model.PublicationFreshnessUpToDate {
		t.Fatalf("equal fingerprints: publication = %q (%s), want up_to_date",
			stale.PublicationState.State, stale.PublicationState.Reason)
	}
	if stale.SyncHealth.State != model.SyncHealthFailed {
		t.Fatalf("a failed connector: sync_health = %q (%s), want failed",
			stale.SyncHealth.State, stale.SyncHealth.Reason)
	}
	// P1b: the published word is `published`, not the lifecycle value `active`. This
	// endpoint and the version timeline now project through the same function, so the
	// status page cannot call a revision `active` while the timeline calls it
	// `published`; the raw lifecycle value stays available as `newest_revision_status`.
	if stale.Publication.ProductStatus != model.ProductStatusPublished {
		t.Fatalf("product status = %q, want published", stale.Publication.ProductStatus)
	}
	if stale.Publication.ActiveRevision == nil || *stale.Publication.ActiveRevision != 1 {
		t.Fatalf("active revision = %v, want 1", stale.Publication.ActiveRevision)
	}
	if stale.Timeline.ObservedAt == nil || stale.Timeline.VerifiedAt == nil || stale.Timeline.PublishedAt == nil {
		t.Fatalf("timeline lost a measured stage: %+v", stale.Timeline)
	}
	if stale.Timeline.EndToEndLagSeconds == nil {
		t.Fatal("end-to-end lag is measurable here (observed and published are both known)")
	}

	// Case 3: the ledger says failed. That is the state 151 showed while every
	// surface said "synced", so the reason must reach the response verbatim.
	if err := store.UpdateIncrementalLedger(t.Context(), &model.IncrementalLedger{
		ID: "ledger-status-1", TenantID: tenant.ID, DatasetID: dataset.ID, SourceKey: "source:kb/doc-1",
		Revision: 1, Name: "Silently stale", ContentSHA256: fingerprint, ParserPolicyHash: "policy",
		EmbeddingRef: "embedding", RAGFlowDocumentID: "ragflow-status-1", State: model.IncrementalStateFailed,
		FailureReason: "engine returned chunk_count=0", LastSeenAt: &observed, VerifiedAt: &verified,
		CreatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	failed := readStatus(t, document.ID)
	if failed.PublicationState.State != model.PublicationFreshnessFailed {
		t.Fatalf("failed ledger: publication = %q, want failed", failed.PublicationState.State)
	}
	if failed.LedgerFailureReason != "engine returned chunk_count=0" {
		t.Fatalf("ledger failure reason = %q, want it surfaced verbatim", failed.LedgerFailureReason)
	}
	if failed.LedgerState != model.IncrementalStateFailed {
		t.Fatalf("ledger state = %q, want failed", failed.LedgerState)
	}
}

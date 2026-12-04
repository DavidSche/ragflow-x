package handler

// ScenarioID: SC-306-D2
//
// The two D2 routes: the dataset's evidence read and the human release of a held
// publish. Everything interesting here is a contract the client would otherwise have to
// re-derive: which query words are refused instead of silently answered empty, that the
// two buckets travel with the page, and that the two different "no" answers to a release
// are two codes a client can branch on.

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

type publishAttemptFixture struct {
	fixture          sourceGovernanceFixture
	logical          string
	engineID         string
	ragflowDatasetID string
}

func newPublishAttemptFixture(t *testing.T) publishAttemptFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := newHandlerTestService(t)
	tenant := newHandlerTestTenant(t, svc, "publish-attempts")
	dataset := newHandlerTestDataset(t, svc, tenant, "Publish Attempts")
	logical := newHandlerTestLogicalDocument(t, svc, tenant, dataset, "Held Policy")
	router := gin.New()
	group := router.Group("/api/v1", func(c *gin.Context) {
		c.Set("handler", New(svc))
		c.Set(middleware.ContextTenantID, tenant)
		c.Set(middleware.ContextUserID, "admin")
		c.Next()
	})
	RegisterPublishAttemptRoutes(group)
	datasetLink, err := svc.Store.GetDatasetLink(t.Context(), tenant, dataset)
	if err != nil || datasetLink == nil {
		t.Fatalf("load dataset: %v", err)
	}
	engineDoc, err := svc.RAGFlow.CreateDocument(t.Context(), datasetLink.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "held"})
	if err != nil {
		t.Fatalf("create engine document: %v", err)
	}
	return publishAttemptFixture{
		fixture:          sourceGovernanceFixture{router: router, svc: svc, tenant: tenant, dataset: dataset},
		logical:          logical,
		engineID:         engineDoc.ID,
		ragflowDatasetID: datasetLink.RAGFlowDatasetID,
	}
}

// heldAttempt seeds an open attempt. `state` decides what the row can prove; the
// handler tests only need the row, not the engine history behind it.
func (f publishAttemptFixture) heldAttempt(t *testing.T, state, enginePhase string, attempts int) *model.VersionPublishAttempt {
	t.Helper()
	version, _, err := f.fixture.svc.CreateDocumentVersion(t.Context(), f.fixture.tenant, f.logical, "admin", service.DocumentVersionInput{
		RAGFlowDocumentID: f.engineID,
		ContentHash:       "8888888888888888888888888888888888888888888888888888888888888888",
		ChangeSummary:     "d2", EffectiveFrom: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	attempt := &model.VersionPublishAttempt{
		ID: id.New(), TenantID: f.fixture.tenant, LogicalDocumentID: f.logical,
		NewVersionID: version.ID, State: state, EnginePhase: enginePhase, Attempts: attempts,
		SourceStatus: model.DocumentVersionDraft, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	// The two durable snapshots are what a release is checked against, so the fixture has
	// to carry them: with an empty snapshot the row would answer 502 (unprovable) and this
	// test would be measuring the decoder instead of the route.
	published := map[string]interface{}{"marker": "published"}
	if err := f.fixture.svc.RAGFlow.ReplaceDatasetDocumentMetadata(t.Context(), f.ragflowDatasetID, f.engineID, published); err != nil {
		t.Fatalf("seed engine metadata: %v", err)
	}
	desired, err := json.Marshal(map[string]map[string]interface{}{f.engineID: published})
	if err != nil {
		t.Fatalf("encode desired snapshot: %v", err)
	}
	rollback, err := json.Marshal(map[string]map[string]interface{}{f.engineID: {"marker": "previous"}})
	if err != nil {
		t.Fatalf("encode rollback snapshot: %v", err)
	}
	attempt.DesiredMetadata = string(desired)
	attempt.RollbackMetadata = string(rollback)
	// A blocked intent never reached the engine, so its revision is still a draft; a held
	// one was in flight when the worker gave up.
	if state != model.VersionPublishBlocked {
		if err := f.fixture.svc.TransitionDocumentVersion(t.Context(), f.fixture.tenant, "admin", version.ID, model.DocumentVersionPublishing, "held for review"); err != nil {
			t.Fatalf("prepare version: %v", err)
		}
	}
	if err := f.fixture.svc.Store.CreateVersionPublishAttempt(t.Context(), attempt); err != nil {
		t.Fatalf("seed attempt: %v", err)
	}
	return attempt
}

func TestPublishAttemptsReadCarriesItsBucketsAndRefusesUnknownFilters(t *testing.T) {
	fixture := newPublishAttemptFixture(t)
	fixture.heldAttempt(t, model.VersionPublishManualReview, model.VersionPublishStepNewEnabled, 1)
	base := "/api/v1/datasets/" + fixture.fixture.dataset + "/publish-attempts"

	recorder := fixture.fixture.do(t, http.MethodGet, base, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data service.PublishAttemptList `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.Totals.Open != 1 || body.Data.Totals.Resolvable != 1 || len(body.Data.Items) != 1 {
		t.Fatalf("unexpected list: %+v", body.Data)
	}
	if !body.Data.Items[0].CanResolve {
		t.Fatalf("a manual_review row must be offered for release: %+v", body.Data.Items[0])
	}
	if body.Data.Items[0].Version == 0 {
		t.Fatalf("the row must carry its revision number: %+v", body.Data.Items[0])
	}
	if body.Data.Page != 1 || body.Data.PageSize != 20 {
		t.Fatalf("paging defaults = %d/%d", body.Data.Page, body.Data.PageSize)
	}

	// Both closed-set query words are refused: an empty page would tell the operator the
	// dataset is clear while their own filter is what is wrong.
	for _, query := range []string{"?resolvable=yes", "?state=committed"} {
		refused := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", query, refused.Code, refused.Body.String())
		}
		var failure struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil {
			t.Fatalf("decode failure: %v", err)
		}
		if failure.Code != 40090 {
			t.Fatalf("%s: code = %d, want 40090", query, failure.Code)
		}
	}
}

func TestResolvePublishAttemptAnswersTwoDifferentNos(t *testing.T) {
	fixture := newPublishAttemptFixture(t)
	held := fixture.heldAttempt(t, model.VersionPublishManualReview, model.VersionPublishStepNewEnabled, 1)
	resolutionPath := "/api/v1/logical-documents/" + fixture.logical + "/publish-attempts/" + held.ID + "/resolution"

	recorder := fixture.fixture.do(t, http.MethodPost, resolutionPath, service.PublishAttemptResolutionInput{
		Resolution: service.PublishResolutionApplied, Reason: "RAGFlow shows the new metadata",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("release: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data service.PublishAttemptResolution `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.Resolution != service.PublishResolutionApplied || body.Data.Attempt.State != model.VersionPublishCommitted {
		t.Fatalf("unexpected release payload: %+v", body.Data)
	}
	if body.Data.ObservedEnginePhase != model.VersionPublishEngineApplied {
		t.Fatalf("observed phase = %q, want what the release verified", body.Data.ObservedEnginePhase)
	}
	// The envelope echoes the audit's actor and time, so the console can print the name the
	// system recorded (D5) rather than the one it assumes.
	if body.Data.ReleasedBy == "" || body.Data.ResolvedAt.IsZero() {
		t.Fatalf("release payload = %+v, want the audited actor and moment", body.Data)
	}

	// The same route on a row that is not waiting for a human: 41196, and the message
	// names the door that does exist.
	blocked := fixture.heldAttempt(t, model.VersionPublishBlocked, "", 0)
	refused := fixture.fixture.do(t, http.MethodPost,
		"/api/v1/logical-documents/"+fixture.logical+"/publish-attempts/"+blocked.ID+"/resolution",
		service.PublishAttemptResolutionInput{Resolution: service.PublishResolutionNotApplied, Reason: "nothing was sent"},
	)
	if refused.Code != http.StatusConflict {
		t.Fatalf("blocked release: status=%d body=%s", refused.Code, refused.Body.String())
	}
	var failure struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode failure: %v", err)
	}
	if failure.Code != 41196 || failure.Message == "" {
		t.Fatalf("blocked release failure = %+v, want 41196 with a sentence", failure)
	}

	// An attempt id that belongs to nothing is a 404, not a 41196: "not yours" and
	// "never existed" are different answers.
	missing := fixture.fixture.do(t, http.MethodPost,
		"/api/v1/logical-documents/"+fixture.logical+"/publish-attempts/missing/resolution",
		service.PublishAttemptResolutionInput{Resolution: service.PublishResolutionApplied, Reason: "x"},
	)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing attempt: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

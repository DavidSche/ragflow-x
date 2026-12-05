package handler

// ScenarioID: SC-306-P1B
//
// The two P1b endpoints: the dataset's staging queue and the decision on a refused
// publish intent. The interesting assertions are the ones a client would otherwise
// re-derive: 202 + Location means "recorded, not published", the filter refuses an
// unknown closed-set value instead of answering an empty page, and the decision
// refuses the two different kinds of "no" with two different codes.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

type publishIntentFixture struct {
	fixture  sourceGovernanceFixture
	logical  string
	engineID string
}

func newPublishIntentFixture(t *testing.T) publishIntentFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := newHandlerTestService(t)
	tenant := newHandlerTestTenant(t, svc, "publish-intents")
	dataset := newHandlerTestDataset(t, svc, tenant, "Publish Intents")
	logical := newHandlerTestLogicalDocument(t, svc, tenant, dataset, "Gated Policy")
	router := gin.New()
	group := router.Group("/api/v1", func(c *gin.Context) {
		c.Set("handler", New(svc))
		c.Set(middleware.ContextTenantID, tenant)
		c.Set(middleware.ContextUserID, "admin")
		c.Next()
	})
	RegisterPublishIntentRoutes(group)
	RegisterLogicalDocumentRoutes(group)
	datasetLink, err := svc.Store.GetDatasetLink(t.Context(), tenant, dataset)
	if err != nil || datasetLink == nil {
		t.Fatalf("load dataset: %v", err)
	}
	engineDoc, err := svc.RAGFlow.CreateDocument(t.Context(), datasetLink.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "gated"})
	if err != nil {
		t.Fatalf("create engine document: %v", err)
	}
	return publishIntentFixture{
		fixture:  sourceGovernanceFixture{router: router, svc: svc, tenant: tenant, dataset: dataset},
		logical:  logical,
		engineID: engineDoc.ID,
	}
}

// draftVersion creates a revision ready to enter the queue. The stage is the knob
// the gate reads, so the caller sets it explicitly — an empty stage publishes.
func (f publishIntentFixture) draftVersion(t *testing.T, hash, stage string) *model.DocumentVersion {
	t.Helper()
	version, _, err := f.fixture.svc.CreateDocumentVersion(t.Context(), f.fixture.tenant, f.logical, "admin", service.DocumentVersionInput{
		RAGFlowDocumentID: f.engineID, ContentHash: hash, ChangeSummary: "p1b",
		EffectiveFrom: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	persisted, err := f.fixture.svc.Store.GetDocumentVersion(t.Context(), f.fixture.tenant, version.ID)
	if err != nil || persisted == nil {
		t.Fatalf("reload version: %v", err)
	}
	persisted.ProcessingStage = stage
	if err := f.fixture.svc.Store.UpdateDocumentVersion(t.Context(), persisted); err != nil {
		t.Fatalf("set stage: %v", err)
	}
	return persisted
}

// seedParsedText gives the fixture's engine document a parse that produced text. The
// structural gate refuses a `ready`/`needs_review` revision whose chunks are missing or
// empty (doc/306 §8.4), so a test about the *stage* refusal has to start from a document
// that parsed: otherwise it would be measuring the wrong refusal.
func (f publishIntentFixture) seedParsedText(t *testing.T, contents ...string) {
	t.Helper()
	link, err := f.fixture.svc.Store.GetDatasetLink(t.Context(), f.fixture.tenant, f.fixture.dataset)
	if err != nil || link == nil {
		t.Fatalf("load dataset link: %v", err)
	}
	mock, ok := f.fixture.svc.RAGFlow.(*ragflow.Mock)
	if !ok {
		t.Fatalf("fixture needs the mock engine, got %T", f.fixture.svc.RAGFlow)
	}
	for index, content := range contents {
		mock.SeedDocumentChunk(link.RAGFlowDatasetID, f.engineID, fmt.Sprintf("chunk-%d", index+1), content, true)
	}
}

func TestSupersedeAnswersTwoHundredTwoWhenTheGateRefuses(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	fixture.seedParsedText(t, "Retention is thirty days.")
	version := fixture.draftVersion(t, "1111111111111111111111111111111111111111111111111111111111111111", model.DocumentStageNeedsReview)

	recorder := fixture.fixture.do(t, http.MethodPost, "/api/v1/logical-documents/"+fixture.logical+"/supersede", service.SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "publish the reviewed revision",
	})
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("gated publish: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data model.VersionPublishAttempt `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.State != model.VersionPublishBlocked || body.Data.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("unexpected intent: %+v", body.Data)
	}
	// 202 without Location would leave the caller holding a decision they cannot
	// address; the header is part of the contract, not a convenience.
	if location := recorder.Header().Get("Location"); location != "/api/v1/logical-documents/"+fixture.logical+"/publish-intents/"+body.Data.ID {
		t.Fatalf("Location = %q", location)
	}
}

func TestPublishQueueRefusesAnUnknownFilterInsteadOfAnsweringEmpty(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	fixture.seedParsedText(t, "Retention is thirty days.")
	fixture.draftVersion(t, "2222222222222222222222222222222222222222222222222222222222222222", model.DocumentStageReady)
	base := "/api/v1/datasets/" + fixture.fixture.dataset + "/publish-queue"

	recorder := fixture.fixture.do(t, http.MethodGet, base, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("queue: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data service.PublishQueue `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.Totals.Total != 1 || body.Data.Totals.Ready != 1 || len(body.Data.Items) != 1 {
		t.Fatalf("unexpected queue: %+v", body.Data)
	}
	if body.Data.Items[0].DocumentName == "" || !body.Data.Items[0].CanPublish {
		t.Fatalf("ready row must carry its name and be publishable: %+v", body.Data.Items[0])
	}
	if body.Data.Items[0].ProductStatus != model.ProductStatusUnpublished {
		t.Fatalf("a staged revision's product word = %q", body.Data.Items[0].ProductStatus)
	}

	for _, query := range []string{"?stage=published", "?reason=looks_fine", "?blocked=yes"} {
		refused := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", query, refused.Code, refused.Body.String())
		}
	}
}

func TestDecidePublishIntentUsesTwoCodesForTwoDifferentNos(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	version := fixture.draftVersion(t, "3333333333333333333333333333333333333333333333333333333333333333", model.DocumentStageParsing)
	recorder := fixture.fixture.do(t, http.MethodPost, "/api/v1/logical-documents/"+fixture.logical+"/supersede", service.SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "publish while parsing",
	})
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("gated publish: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var intent struct {
		Data model.VersionPublishAttempt `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &intent); err != nil {
		t.Fatalf("decode intent: %v", err)
	}
	decisionPath := "/api/v1/logical-documents/" + fixture.logical + "/publish-intents/" + intent.Data.ID + "/decision"

	refused := fixture.fixture.do(t, http.MethodPost, decisionPath, service.PublishIntentDecisionInput{
		Decision: service.PublishDecisionApprove, Reason: "looks fine to me",
	})
	if refused.Code != http.StatusConflict {
		t.Fatalf("approving a hard reason: status=%d body=%s", refused.Code, refused.Body.String())
	}
	var failure struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode failure: %v", err)
	}
	if failure.Code != 41194 {
		t.Fatalf("hard reason code = %d, want 41194", failure.Code)
	}

	rejected := fixture.fixture.do(t, http.MethodPost, decisionPath, service.PublishIntentDecisionInput{
		Decision: service.PublishDecisionReject, Reason: "withdraw it",
	})
	if rejected.Code != http.StatusOK {
		t.Fatalf("reject: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	closed := fixture.fixture.do(t, http.MethodPost, decisionPath, service.PublishIntentDecisionInput{
		Decision: service.PublishDecisionApprove, Reason: "second thoughts",
	})
	if closed.Code != http.StatusConflict {
		t.Fatalf("deciding a closed intent: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := json.Unmarshal(closed.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode closed failure: %v", err)
	}
	if failure.Code != 41195 {
		t.Fatalf("closed intent code = %d, want 41195", failure.Code)
	}
}

func TestDocumentStatusSurfacesTheBlockedReason(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	fixture.seedParsedText(t, "Retention is thirty days.")
	version := fixture.draftVersion(t, "4444444444444444444444444444444444444444444444444444444444444444", model.DocumentStageNeedsReview)
	if _, err := fixture.fixture.svc.SupersedeDocumentVersion(t.Context(), fixture.fixture.tenant, "admin", fixture.logical, service.SupersedeDocumentVersionInput{
		VersionID: version.ID, Reason: "publish the reviewed revision",
	}); err != nil {
		t.Fatalf("request publish: %v", err)
	}
	status, err := fixture.fixture.svc.GetDocumentStatus(t.Context(), fixture.fixture.tenant, fixture.logical)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Publication.ProductStatus != model.ProductStatusBlocked {
		t.Fatalf("product status = %q, want blocked", status.Publication.ProductStatus)
	}
	if status.Publication.BlockedReason != model.PublishBlockedNeedsReview {
		t.Fatalf("blocked reason = %q", status.Publication.BlockedReason)
	}
	if status.Publication.RequestedBy != "admin" || status.Publication.OpenAttemptState != model.VersionPublishBlocked {
		t.Fatalf("status must name who asked and which intent is open: %+v", status.Publication)
	}
}

// doc/377 (D7): the order is a query parameter of the same read, and it is validated
// the same way the filters are. Two answers a client cannot tell apart are refused
// here rather than served: a silently ignored `order` (the screen says "by name" and
// is "oldest first") and a silently replaced one.
func TestPublishQueueRefusesAnUnknownOrderAndHonoursAKnownOne(t *testing.T) {
	fixture := newPublishIntentFixture(t)
	base := "/api/v1/datasets/" + fixture.fixture.dataset + "/publish-queue"
	// Two documents whose names sort differently from their creation order: `Zulu`
	// first, `alpha` second. Under the default (oldest first) the queue starts with
	// `Zulu`; by name it must start with `alpha`. Without the second document, a
	// handler that dropped `order` on the floor would still look correct.
	alpha := newHandlerTestLogicalDocument(t, fixture.fixture.svc, fixture.fixture.tenant, fixture.fixture.dataset, "alpha")
	for index, logical := range []string{fixture.logical, alpha} {
		if _, _, err := fixture.fixture.svc.CreateDocumentVersion(t.Context(), fixture.fixture.tenant, logical, "admin", service.DocumentVersionInput{
			ContentHash:       fmt.Sprintf("%064d", 71+index),
			ChangeSummary:     "d7",
			EffectiveFrom:     time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			RAGFlowDocumentID: fixture.engineID,
		}); err != nil {
			t.Fatalf("create version %d: %v", index, err)
		}
	}

	names := func(query string) []string {
		t.Helper()
		recorder := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", query, recorder.Code, recorder.Body.String())
		}
		var body struct {
			Data service.PublishQueue `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", query, err)
		}
		out := make([]string, 0, len(body.Data.Items))
		for _, item := range body.Data.Items {
			out = append(out, item.DocumentName)
		}
		return out
	}

	if got := names(""); len(got) != 2 || got[0] != "Gated Policy" {
		t.Fatalf("default order = %v, want the first-staged document first", got)
	}
	if got := names("?order=" + model.PublishQueueOrderDocumentName); len(got) != 2 || got[0] != "alpha" {
		t.Fatalf("name order = %v, want alpha first", got)
	}
	if got := names("?order=" + model.PublishQueueOrderNewestFirst); len(got) != 2 || got[0] != "alpha" {
		// `alpha` is staged second, so newest first agrees with name order here — the
		// assertion that matters is that the parameter reached the service at all.
		t.Fatalf("newest order = %v, want alpha first", got)
	}
	for _, query := range []string{"?order=name", "?order=" + model.PublishQueueOrderDocumentName + "-ish"} {
		refused := fixture.fixture.do(t, http.MethodGet, base+query, nil)
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d body=%s", query, refused.Code, refused.Body.String())
		}
		var failure struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil {
			t.Fatalf("decode failure for %s: %v", query, err)
		}
		if failure.Code != 40090 {
			t.Fatalf("%s: code = %d, want 40090", query, failure.Code)
		}
	}
}

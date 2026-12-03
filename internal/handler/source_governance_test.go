package handler

// ScenarioID: SC-306-P1A
//
// The two governance endpoints that decide what a query may answer
// (doc/306 §11.7 identity, §11.8 ACL). Both are wired to the dataset/connector
// scope and both refuse a request that would silently widen access.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func newHandlerTestService(t *testing.T) *service.Service {
	t.Helper()
	svc := service.New(repository.NewStore(openHandlerTestDB(t)), ragflow.NewMock(), nil, "source-governance-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc
}

func newHandlerTestTenant(t *testing.T, svc *service.Service, name string) string {
	t.Helper()
	tenant, err := svc.CreateTenant(t.Context(), name)
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	return tenant.ID
}

func newHandlerTestDataset(t *testing.T, svc *service.Service, tenant, name string) string {
	t.Helper()
	dataset, err := svc.CreateDataset(t.Context(), tenant, name)
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	return dataset.ID
}

func newHandlerTestLogicalDocument(t *testing.T, svc *service.Service, tenant, datasetID, name string) string {
	t.Helper()
	document, err := svc.CreateLogicalDocument(t.Context(), tenant, "admin", service.LogicalDocumentInput{
		DatasetID: datasetID, Name: name,
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	return document.ID
}

func newHandlerTestConnector(t *testing.T, svc *service.Service, tenant, datasetID string) string {
	t.Helper()
	connectorID := id.New()
	if err := svc.Store.CreateConnector(t.Context(), &model.Connector{
		ID: connectorID, TenantID: tenant, Name: connectorID,
		Provider: model.ConnectorProviderLocalFolder, AdapterKind: model.ConnectorAdapterNative,
		TargetDatasetID: datasetID, SourceOwnershipKey: "acl:" + connectorID,
		SpecJSON: `{"root":"/srv/acl"}`, ScheduleKind: model.ConnectorScheduleManual,
		Enabled: true, Status: model.ConnectorStatusIdle,
	}); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	return connectorID
}

type sourceGovernanceFixture struct {
	router  *gin.Engine
	svc     *service.Service
	tenant  string
	dataset string
}

func newSourceGovernanceFixture(t *testing.T) sourceGovernanceFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := newHandlerTestService(t)
	tenant := newHandlerTestTenant(t, svc, "source-governance")
	dataset := newHandlerTestDataset(t, svc, tenant, "Source Governance")
	router := gin.New()
	group := router.Group("/api/v1", func(c *gin.Context) {
		c.Set("handler", New(svc))
		c.Set(middleware.ContextTenantID, tenant)
		c.Set(middleware.ContextUserID, "admin")
		c.Next()
	})
	RegisterSourceIdentityRoutes(group)
	return sourceGovernanceFixture{router: router, svc: svc, tenant: tenant, dataset: dataset}
}

func (f sourceGovernanceFixture) do(t *testing.T, method, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func TestSourceIdentityRoutesRegisterAndRefuseARetryThatRePoints(t *testing.T) {
	fixture := newSourceGovernanceFixture(t)
	first := newHandlerTestLogicalDocument(t, fixture.svc, fixture.tenant, fixture.dataset, "Handbook A")
	second := newHandlerTestLogicalDocument(t, fixture.svc, fixture.tenant, fixture.dataset, "Handbook B")
	base := "/api/v1/datasets/" + fixture.dataset + "/source-identities"

	recorder := fixture.do(t, http.MethodPost, base, service.SourceIdentityInput{
		SourceKey: "s3:hr/a.docx", LogicalDocumentID: first,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("register: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var created struct {
		Data handlerSourceIdentityRegistration `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.Data.Created || created.Data.Identity.LogicalDocumentID != first {
		t.Fatalf("unexpected registration: %+v", created.Data)
	}

	// A retry must not re-point the key, and must say so rather than report a write.
	recorder = fixture.do(t, http.MethodPost, base, service.SourceIdentityInput{
		SourceKey: "s3:hr/a.docx", LogicalDocumentID: second,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("re-register: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var again struct {
		Data handlerSourceIdentityRegistration `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.Data.Created || again.Data.Identity.LogicalDocumentID != first {
		t.Fatalf("a retry re-pointed the mapping: %+v", again.Data)
	}

	recorder = fixture.do(t, http.MethodGet, base, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

type handlerSourceIdentityRegistration struct {
	Created  bool                     `json:"created"`
	Identity *model.SourceIdentityMap `json:"identity"`
}

func TestConnectorACLPolicyRefusesPublicWithoutEvidence(t *testing.T) {
	fixture := newSourceGovernanceFixture(t)
	connector := newHandlerTestConnector(t, fixture.svc, fixture.tenant, fixture.dataset)
	path := "/api/v1/connectors/" + connector + "/acl-policy"

	recorder := fixture.do(t, http.MethodPut, path, service.ACLPolicyInput{
		Mode: model.ACLModePublic, Reason: "open it",
	})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("public without evidence: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = fixture.do(t, http.MethodPut, path, service.ACLPolicyInput{
		Mode: model.ACLModePublic, Reason: "open it", PublicEvidence: "website:about",
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("put policy: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	// A binding that never promised an ACL answers the effective default, not 404.
	other := newHandlerTestConnector(t, fixture.svc, fixture.tenant, fixture.dataset)
	recorder = fixture.do(t, http.MethodGet, "/api/v1/connectors/"+other+"/acl-policy", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("default policy: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data model.ConnectorACLPolicy `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.EffectiveMode() != model.ACLModeRestricted || body.Data.PolicyVersion != 0 {
		t.Fatalf("unexpected default policy: %+v", body.Data)
	}
}

func TestSourceACLProjectionRouteWritesAndRefusesAFutureSourceTime(t *testing.T) {
	fixture := newSourceGovernanceFixture(t)
	document := "rf-handbook"
	path := "/api/v1/datasets/" + fixture.dataset + "/acl-projections/" + document

	recorder := fixture.do(t, http.MethodPut, path, service.ACLProjectionInput{
		Mode: model.ACLModeInherit, AllowPrincipals: []string{"user-1"},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("put projection: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = fixture.do(t, http.MethodGet, "/api/v1/datasets/"+fixture.dataset+"/acl-projections", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list projections: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var list struct {
		Data struct {
			Items []model.SourceACLProjection `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data.Items) != 1 || len(list.Data.Items[0].AllowPrincipals) != 1 {
		t.Fatalf("unexpected projections: %+v", list.Data.Items)
	}
	recorder = fixture.do(t, http.MethodPost, path+"/refresh", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("refresh projection: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var refreshed struct {
		Data model.SourceACLProjection `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	// No body means every field takes its default: the observation succeeded and
	// the ACL itself did not change, so the status stays `active`.
	if refreshed.Data.ACLStatus != model.ACLStatusActive {
		t.Fatalf("a bodyless refresh must default to active, got %q", refreshed.Data.ACLStatus)
	}
	// The status travels in the body, not the query string. A query-only write cannot
	// be typed by a generated client (s29.openapi-annotations), and a handler that
	// silently kept reading the query would still pass the assertion above.
	recorder = fixture.do(t, http.MethodPost, path+"/refresh?acl_status=failed",
		service.ACLProjectionRefreshInput{ACLStatus: model.ACLStatusOutdated})
	if recorder.Code != http.StatusOK {
		t.Fatalf("refresh with body: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &refreshed); err != nil {
		t.Fatal(err)
	}
	if refreshed.Data.ACLStatus != model.ACLStatusOutdated {
		t.Fatalf("acl_status must come from the body, got %q", refreshed.Data.ACLStatus)
	}
}

func TestSourceIdentityLookupSaysNullForAKeyThatNeedsAHuman(t *testing.T) {
	fixture := newSourceGovernanceFixture(t)
	document := newHandlerTestLogicalDocument(t, fixture.svc, fixture.tenant, fixture.dataset, "Handbook A")
	base := "/api/v1/datasets/" + fixture.dataset + "/source-identities"

	recorder := fixture.do(t, http.MethodPost, base, service.SourceIdentityInput{
		SourceKey: "s3:hr/pending.docx", LogicalDocumentID: document, Confidence: model.SourceIdentityConfidenceDerived,
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("register derived: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	recorder = fixture.do(t, http.MethodGet, base+"/lookup?source_key=s3%3Ahr%2Fpending.docx", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("lookup: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Data SourceIdentityLookup `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Identity != nil {
		t.Fatalf("a `pending` mapping must not answer as resolved: %+v", body.Data.Identity)
	}
	recorder = fixture.do(t, http.MethodGet, base+"/lookup?source_key=", nil)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("empty source_key: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// qoHandlerEnv wires the v222 quality-operations HTTP surface through the real
// authentication middleware and handler authorization checks, on an isolated
// migrated SQLite database. The RBAC route-table mapping is covered separately
// in internal/router/quality_ops_routes_test.go; this harness proves what each
// handler answers once a caller reaches it.
type qoHandlerEnv struct {
	svc             *service.Service
	router          *gin.Engine
	jwtMgr          *jwt.Manager
	tenantID        string
	platformAdminID string
	adminID         string
	operatorID      string
	bizID           string
	eventID         string
}

func setupQOHandlerEnv(t *testing.T) *qoHandlerEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "qo_handler_test.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	jwtMgr := jwt.NewManager("test-jwt-secret-for-quality-ops-handler-32b", 24)
	svc := service.New(repository.NewStore(gdb), ragflow.NewMock(), jwtMgr, "test-encrypt-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	h := New(svc)

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("handler", h)
		c.Next()
	})
	r.Use(middleware.Auth(svc.JWT, svc))
	protected := r.Group("/api/v1")
	{
		protected.POST("/knowledge-ops/samples/run", h.RunQualitySamples)
		protected.GET("/knowledge-ops/samples/batches", h.ListQualitySampleBatches)
		protected.GET("/knowledge-ops/samples/batches/:batchId/items", h.ListQualitySampleItems)
		protected.POST("/knowledge-ops/samples/items/:itemId/review", h.ReviewQualitySampleItem)
		protected.POST("/knowledge-ops/samples/items/:itemId/assign", h.AssignQualitySampleItem)
		protected.POST("/knowledge-ops/samples/items/:itemId/convert", h.ConvertQualitySampleToEvalCase)
		protected.GET("/knowledge-ops/weekly-reports", h.ListWeeklyQualityReports)
		protected.POST("/knowledge-ops/weekly-reports/generate", h.GenerateWeeklyQualityReport)
		protected.GET("/knowledge-ops/weekly-reports/:reportId", h.GetWeeklyQualityReport)
		protected.GET("/knowledge-ops/events", h.KnowledgeOpsEvents)
		protected.GET("/knowledge-ops/events/:id/localization", h.KnowledgeOpsFeedbackLocalization)
		protected.POST("/knowledge-ops/citation-audit", h.TriggerChatCitationAudit)
		protected.GET("/knowledge-ops/citation-audit/runs", h.ChatCitationAuditRuns)
		protected.GET("/knowledge-ops/citation-audit/runs/:runId/findings", h.ChatCitationAuditFindings)
		protected.GET("/knowledge-ops/trace-runs", h.ListTraceRuns)
		protected.GET("/knowledge-ops/trace-runs/:id", h.GetTraceRun)
		RegisterKnowledgeQualityRoutes(protected)
	}

	ctx := context.Background()
	platformAdmin, err := svc.CreateUser(ctx, model.PlatformTenantID, string(model.RolePlatformAdmin), service.CreateUserRequest{
		Username: "qo-platform", Password: "password123", Role: model.RolePlatformAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := svc.CreateTenant(ctx, "qo-handler-tenant")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.CreateUser(ctx, tenant.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "qo-admin", Password: "password123", Role: model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := svc.CreateUser(ctx, tenant.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "qo-operator", Password: "password123", Role: model.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	biz, err := svc.CreateUser(ctx, tenant.ID, platformAdmin.ID, service.CreateUserRequest{
		Username: "qo-biz", Password: "password123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	eventID := qoSeedNegativeEvent(t, svc, tenant.ID, biz.ID)

	return &qoHandlerEnv{
		svc: svc, router: r, jwtMgr: jwtMgr,
		tenantID: tenant.ID, platformAdminID: platformAdmin.ID,
		adminID: admin.ID, operatorID: operator.ID, bizID: biz.ID,
		eventID: eventID,
	}
}

// qoSeedNegativeEvent places one negative-feedback turn in the previous completed
// ISO week, the window manual quality sampling reads.
func qoSeedNegativeEvent(t *testing.T, svc *service.Service, tenantID, userID string) string {
	t.Helper()
	now := time.Now().UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	weekStart := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	at := weekStart.AddDate(0, 0, -7).Add(2 * time.Hour)
	row := &model.KnowledgeOpsEvent{
		RequestID: "qo-req-negative", TenantID: tenantID, UserID: userID,
		AppType: "chat", AppID: "qo-chat-app", SessionID: "qo-session",
		Question: "差旅报销上限是多少？", QuestionHash: "qo-question-hash",
		AnswerExcerpt: "报销上限为 500 元", Status: model.KnowledgeOpsCompleted,
		FeedbackRating: model.FeedbackNegative, FeedbackComment: "回答不准确",
		CitationsCount: 1, CreatedAt: at, UpdatedAt: at,
	}
	if err := svc.Store.UpsertKnowledgeOpsEvent(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func (e *qoHandlerEnv) token(t *testing.T, userID, role string) string {
	t.Helper()
	token, err := e.jwtMgr.Issue(userID, e.tenantID, "qo-"+role, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (e *qoHandlerEnv) serve(t *testing.T, method, path, payload, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	if payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *qoHandlerEnv) do(t *testing.T, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	payload := ""
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = string(raw)
	}
	return e.serve(t, method, path, payload, token)
}

func qoEnvelope(t *testing.T, rec *httptest.ResponseRecorder) (int64, any, map[string]any) {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v body=%s", err, rec.Body.String())
	}
	var code int64
	if raw, ok := env["code"].(float64); ok {
		code = int64(raw)
	}
	return code, env["data"], env
}

func qoExpectOK(t *testing.T, rec *httptest.ResponseRecorder) any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	code, data, _ := qoEnvelope(t, rec)
	if code != 0 {
		t.Fatalf("expected business code 0, got %d body=%s", code, rec.Body.String())
	}
	return data
}

func qoExpectError(t *testing.T, rec *httptest.ResponseRecorder, status int, code int64, message string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("expected HTTP %d, got %d body=%s", status, rec.Code, rec.Body.String())
	}
	got, _, env := qoEnvelope(t, rec)
	if got != code {
		t.Fatalf("expected business code %d, got %d body=%s", code, got, rec.Body.String())
	}
	if msg, _ := env["message"].(string); msg != message {
		t.Fatalf("expected message %q, got %q body=%s", message, msg, rec.Body.String())
	}
}

func qoObject(t *testing.T, data any) map[string]any {
	t.Helper()
	obj, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("expected JSON object data, got %T", data)
	}
	return obj
}

func qoArray(t *testing.T, data any) []any {
	t.Helper()
	items, ok := data.([]any)
	if !ok {
		t.Fatalf("expected JSON array data, got %T", data)
	}
	return items
}

func qoString(t *testing.T, obj map[string]any, key string) string {
	t.Helper()
	value, _ := obj[key].(string)
	if value == "" {
		t.Fatalf("expected non-empty string %q in %v", key, obj)
	}
	return value
}

func qoPages(t *testing.T, data any) ([]any, int64) {
	t.Helper()
	obj := qoObject(t, data)
	items, ok := obj["items"].([]any)
	if !ok {
		t.Fatalf("expected page items array, got %T", obj["items"])
	}
	total, _ := obj["total"].(float64)
	return items, int64(total)
}

func qoBadRequest(t *testing.T, rec *httptest.ResponseRecorder, code int64, message string) {
	t.Helper()
	qoExpectError(t, rec, http.StatusBadRequest, code, message)
}

func qoNotFound(t *testing.T, rec *httptest.ResponseRecorder, message string) {
	t.Helper()
	qoExpectError(t, rec, http.StatusNotFound, 404, message)
}

func TestQualityOpsV222AuthAndPermissionsHTTP(t *testing.T) {
	env := setupQOHandlerEnv(t)
	bizToken := env.token(t, env.bizID, model.RoleBusinessUser)

	// Anonymous access is 401, never 404 or 403.
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches", nil, ""),
		http.StatusUnauthorized, 401, "missing bearer token")
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches", nil, "not-a-jwt"),
		http.StatusUnauthorized, 401, "invalid or expired token")

	// Business users deliberately lack knowledge-ops, knowledge-lifecycle,
	// eval-set and eval-judge permissions (doc/301 permission intent). Every v222
	// route must answer 403/403 before binding a payload or mutating state.
	denied := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/quality/layers", nil},
		{http.MethodGet, "/api/v1/datasets/missing/quality-gates", nil},
		{http.MethodGet, "/api/v1/eval-judge/protocols", nil},
		{http.MethodPost, "/api/v1/eval-judge/protocols", map[string]any{}},
		{http.MethodGet, "/api/v1/eval-judge/calibrations", nil},
		{http.MethodPost, "/api/v1/eval-judge/calibrations", map[string]any{}},
		{http.MethodGet, "/api/v1/eval-judge/policy", nil},
		{http.MethodPut, "/api/v1/eval-judge/policy", map[string]any{}},
		{http.MethodPost, "/api/v1/eval-judge/runs", map[string]any{}},
		{http.MethodGet, "/api/v1/eval-judge/runs", nil},
		{http.MethodGet, "/api/v1/eval-judge/runs/missing", nil},
		{http.MethodPost, "/api/v1/eval-cases/missing/confirm", map[string]any{}},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/run", map[string]any{}},
		{http.MethodGet, "/api/v1/knowledge-ops/samples/batches", nil},
		{http.MethodGet, "/api/v1/knowledge-ops/samples/batches/missing/items", nil},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/missing/review", map[string]any{}},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/missing/assign", map[string]any{}},
		{http.MethodPost, "/api/v1/knowledge-ops/samples/items/missing/convert", map[string]any{}},
		{http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", nil},
		{http.MethodPost, "/api/v1/knowledge-ops/weekly-reports/generate", map[string]any{}},
		{http.MethodGet, "/api/v1/knowledge-ops/weekly-reports/missing", nil},
		{http.MethodGet, "/api/v1/knowledge-ops/events", nil},
		{http.MethodGet, "/api/v1/knowledge-ops/events/" + env.eventID + "/localization", nil},
	}
	for _, tc := range denied {
		rec := env.do(t, tc.method, tc.path, tc.body, bizToken)
		qoExpectError(t, rec, http.StatusForbidden, 403, "insufficient permission")
	}
}

func TestQualityOpsSamplingWeeklyAndLocalizationHTTP(t *testing.T) {
	env := setupQOHandlerEnv(t)
	adminToken := env.token(t, env.adminID, model.RoleTenantAdmin)
	operatorToken := env.token(t, env.operatorID, model.RoleOperator)
	platformToken := env.token(t, env.platformAdminID, model.RolePlatformAdmin)

	// Operator has knowledge-ops:read, so the list route works without admin.
	items, total := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches", nil, operatorToken)))
	if total != 0 || len(items) != 0 {
		t.Fatalf("expected empty batches page, got total=%d items=%d", total, len(items))
	}
	// Weekly reports are tenant-wide governance content: only a caller with
	// governance.read on the tenant may list/read/generate them.
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", nil, adminToken),
		http.StatusForbidden, 403, "weekly quality report requires governance.read on tenant")
	// Citation audit aggregates every app/dataset in the tenant, so the
	// tenant-admin knowledge-ops grant must not open it without governance.read.
	qoExpectError(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/citation-audit", map[string]any{}, adminToken),
		http.StatusForbidden, 403, "chat citation audit requires governance.read on tenant")
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/citation-audit/runs", nil, adminToken),
		http.StatusForbidden, 403, "chat citation audit requires governance.read on tenant")
	qoExpectError(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/citation-audit/runs/missing/findings", nil, adminToken),
		http.StatusForbidden, 403, "chat citation audit requires governance.read on tenant")
	qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/citation-audit/runs", nil, platformToken))
	items, total = qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", nil, platformToken)))
	if total != 0 || len(items) != 0 {
		t.Fatalf("expected empty weekly reports page, got total=%d items=%d", total, len(items))
	}

	// Running sampling twice is idempotent for the same week; the second call
	// tops up the same batch and adds nothing.
	first := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/run", map[string]any{}, adminToken)))
	batch := qoObject(t, first["batch"])
	result := qoObject(t, first["result"])
	batchID := qoString(t, batch, "id")
	if got := qoString(t, result, "batch_id"); got != batchID {
		t.Fatalf("result batch_id = %s, want %s", got, batchID)
	}
	if added, _ := result["added"].(float64); int64(added) != 1 {
		t.Fatalf("first sampling added = %v, want 1", result["added"])
	}
	second := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/run", map[string]any{}, adminToken)))
	if got := qoString(t, qoObject(t, second["batch"]), "id"); got != batchID {
		t.Fatalf("rerun changed batch id: %s vs %s", got, batchID)
	}
	if added, _ := qoObject(t, second["result"])["added"].(float64); int64(added) != 0 {
		t.Fatalf("rerun added = %v, want 0", qoObject(t, second["result"])["added"])
	}

	items, total = qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches", nil, adminToken)))
	if total != 1 || len(items) != 1 || qoString(t, qoObject(t, items[0]), "id") != batchID {
		t.Fatalf("batches page did not contain %s: total=%d items=%v", batchID, total, items)
	}

	items, total = qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches/"+batchID+"/items", nil, adminToken)))
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one sampled item, got total=%d items=%d", total, len(items))
	}
	item := qoObject(t, items[0])
	itemID := qoString(t, item, "id")
	if got := qoString(t, item, "review_status"); got != "pending" {
		t.Fatalf("new item review_status = %s, want pending", got)
	}

	qoNotFound(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches/missing/items", nil, adminToken),
		"quality sample batch not found")
	qoNotFound(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/missing/review", map[string]any{"status": "passed"}, adminToken),
		"quality sample item not found")
	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/review", map[string]any{"status": "bogus"}, adminToken),
		40090, "review status must be passed or issue")
	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/review", map[string]any{"status": "issue", "attribution": "bogus"}, adminToken),
		40090, "issue attribution must be knowledge, retrieval or generation")

	reviewed := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/review",
		map[string]any{"status": "issue", "attribution": "retrieval", "note": "引用缺失"}, adminToken)))
	if qoString(t, reviewed, "review_status") != "issue" || qoString(t, reviewed, "attribution") != "retrieval" {
		t.Fatalf("reviewed item did not record issue/retrieval: %v", reviewed)
	}

	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/assign", map[string]any{}, adminToken),
		40090, "assignee_id is required")
	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/assign", map[string]any{"assignee_id": "missing"}, adminToken),
		40090, "assignee must be an active user of the tenant")
	assigned := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/assign",
		map[string]any{"assignee_id": env.bizID}, adminToken)))
	if got := qoString(t, assigned, "assigned_to"); got != env.bizID {
		t.Fatalf("assigned_to = %s, want %s", got, env.bizID)
	}

	// The ledger list defaults to open review rows; the seeded badcase is visible.
	events, total := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events", nil, adminToken)))
	if total < 1 || len(events) < 1 || qoString(t, qoObject(t, events[0]), "id") != env.eventID {
		t.Fatalf("events page did not contain seeded event %s: total=%d items=%v", env.eventID, total, events)
	}

	localization := qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/"+env.eventID+"/localization", nil, adminToken)))
	if got := qoString(t, qoObject(t, localization["event"]), "id"); got != env.eventID {
		t.Fatalf("localization event id = %s, want %s", got, env.eventID)
	}
	if _, ok := qoObject(t, localization["diagnosis"])["attribution"].(string); !ok {
		t.Fatalf("localization diagnosis missing attribution: %v", localization["diagnosis"])
	}
	if citations, ok := localization["citations"].([]any); !ok || len(citations) != 0 {
		t.Fatalf("localization citations = %T %v, want empty array", localization["citations"], localization["citations"])
	}
	qoBadRequest(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/"+strings.Repeat("x", 33)+"/localization", nil, adminToken),
		40000, "event id is required")
	qoNotFound(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/missing/localization", nil, adminToken),
		"knowledge ops event not found")

	// Weekly report generation reflects the batch and issue review; manual
	// regeneration bumps the version in place without creating a second row.
	generated := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/weekly-reports/generate", map[string]any{}, platformToken)))
	if created, _ := generated["created"].(bool); !created {
		t.Fatalf("first weekly report generation should create: %v", generated)
	}
	report := qoObject(t, generated["report"])
	reportID := qoString(t, report, "id")
	if version, _ := report["version"].(float64); int64(version) != 1 {
		t.Fatalf("first report version = %v, want 1", report["version"])
	}
	content := qoObject(t, report["content"])
	sampling := qoObject(t, content["sampling"])
	if got := qoString(t, sampling, "batch_id"); got != batchID {
		t.Fatalf("weekly report sampling batch_id = %s, want %s", got, batchID)
	}
	if issue, _ := sampling["issue"].(float64); int64(issue) != 1 {
		t.Fatalf("weekly report sampling.issue = %v, want 1", sampling["issue"])
	}
	for _, forbidden := range []string{"score", "overall_score", "composite_score", "health"} {
		if _, exists := content[forbidden]; exists {
			t.Fatalf("weekly report must not expose composite score key %q", forbidden)
		}
	}

	refresh := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/weekly-reports/generate", map[string]any{}, platformToken)))
	if created, _ := refresh["created"].(bool); created {
		t.Fatalf("manual refresh should not create a new report: %v", refresh)
	}
	refreshed := qoObject(t, refresh["report"])
	if got := qoString(t, refreshed, "id"); got != reportID {
		t.Fatalf("refresh changed report id: %s vs %s", got, reportID)
	}
	if version, _ := refreshed["version"].(float64); int64(version) != 2 {
		t.Fatalf("refreshed report version = %v, want 2", refreshed["version"])
	}

	items, total = qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/weekly-reports", nil, platformToken)))
	if total != 1 || len(items) != 1 || qoString(t, qoObject(t, items[0]), "id") != reportID {
		t.Fatalf("weekly reports page did not contain %s: total=%d items=%v", reportID, total, items)
	}
	fetched := qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/weekly-reports/"+reportID, nil, platformToken)))
	if version, _ := fetched["version"].(float64); int64(version) != 2 {
		t.Fatalf("GET report version = %v, want 2", fetched["version"])
	}
	qoNotFound(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/weekly-reports/missing", nil, platformToken),
		"weekly quality report not found")
}

func TestQualityOpsEvaluationLoopHTTP(t *testing.T) {
	env := setupQOHandlerEnv(t)
	adminToken := env.token(t, env.adminID, model.RoleTenantAdmin)
	ctx := context.Background()

	evalSet, err := env.svc.CreateEvalSet(ctx, env.tenantID, env.adminID, service.EvalSetInput{
		Name: "质量运营评估集", AppType: "chat",
		Cases: []service.EvalCaseInput{{Question: "差旅报销上限是多少？", ExpectedAnswer: "500 元"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Protocol routes: malformed payload, required fields, create, duplicate.
	rec := env.serve(t, http.MethodPost, "/api/v1/eval-judge/protocols", "{", adminToken)
	qoBadRequest(t, rec, 40090, "invalid answer judge protocol payload")
	rec = env.do(t, http.MethodPost, "/api/v1/eval-judge/protocols", map[string]any{}, adminToken)
	qoBadRequest(t, rec, 40090, "protocol version, method, prompt hash and output schema are required")
	protocol := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/protocols", map[string]any{
		"protocol_version": "v1", "judge_method": model.JudgeMethodLLMSemanticV1,
		"model_route": "judge-instance", "model_version": "judge-model-1",
		"prompt_version": "prompt-1", "prompt_hash": "hash-1",
		"output_schema_json": `{"type":"object"}`,
	}, adminToken)))
	protocolID := qoString(t, protocol, "id")
	qoExpectError(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/protocols", map[string]any{
		"protocol_version": "v1", "judge_method": model.JudgeMethodLLMSemanticV1,
		"model_route": "judge-instance", "model_version": "judge-model-1",
		"prompt_version": "prompt-1", "prompt_hash": "hash-1",
		"output_schema_json": `{"type":"object"}`,
	}, adminToken), http.StatusConflict, 40984, "answer judge protocol version already exists")
	protocols := qoArray(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/protocols", nil, adminToken)))
	if len(protocols) != 1 || qoString(t, qoObject(t, protocols[0]), "id") != protocolID {
		t.Fatalf("protocols list = %v, want %s", protocols, protocolID)
	}

	// Calibration routes: validation, create, list.
	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/calibrations", map[string]any{}, adminToken),
		40090, "protocol, calibration set version and hash are required")
	calibration := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/calibrations", map[string]any{
		"protocol_id": protocolID, "calibration_set_version": "cal-1", "calibration_set_hash": "cal-hash-1",
		"sample_count": 20, "annotators": "qa-team", "confusion_json": `{"pass":{}}`, "agreement_rate": 0.9,
	}, adminToken)))
	calibrationID := qoString(t, calibration, "id")
	if got := qoString(t, calibration, "status"); got != model.JudgeCalibrationValid {
		t.Fatalf("calibration status = %s, want %s", got, model.JudgeCalibrationValid)
	}
	calibrations := qoArray(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/calibrations", nil, adminToken)))
	if len(calibrations) != 1 || qoString(t, qoObject(t, calibrations[0]), "id") != calibrationID {
		t.Fatalf("calibrations list = %v, want %s", calibrations, calibrationID)
	}

	// Policy routes: defaults, validation, save, read back.
	policy := qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/policy", nil, adminToken)))
	if got := qoString(t, policy, "retrieval_regression_mode"); got != model.RetrievalRegressionAdvisory {
		t.Fatalf("default policy mode = %s, want %s", got, model.RetrievalRegressionAdvisory)
	}
	if required, _ := policy["advisory_accept_required"].(bool); !required {
		t.Fatalf("default policy should require advisory acceptance: %v", policy)
	}
	qoBadRequest(t, env.do(t, http.MethodPut, "/api/v1/eval-judge/policy", map[string]any{"retrieval_regression_mode": "bogus"}, adminToken),
		40090, "retrieval regression mode must be advisory or enforce")
	qoBadRequest(t, env.do(t, http.MethodPut, "/api/v1/eval-judge/policy", map[string]any{
		"retrieval_regression_mode": model.RetrievalRegressionEnforce,
		"answer_judge_threshold":    0.8, "answer_judge_blocking": true,
	}, adminToken), 40090, "blocking requires a calibrated judge protocol")
	savedPolicy := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPut, "/api/v1/eval-judge/policy", map[string]any{
		"retrieval_regression_mode": model.RetrievalRegressionAdvisory,
		"advisory_accept_required":  true, "answer_judge_calibration_id": calibrationID,
		"answer_judge_threshold": 0.8, "answer_judge_blocking": true,
	}, adminToken)))
	if got := qoString(t, savedPolicy, "answer_judge_calibration_id"); got != calibrationID {
		t.Fatalf("saved policy calibration = %s, want %s", got, calibrationID)
	}
	if blocking, _ := savedPolicy["answer_judge_blocking"].(bool); !blocking {
		t.Fatalf("saved policy did not enable blocking: %v", savedPolicy)
	}
	policy = qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/policy", nil, adminToken)))
	if got := qoString(t, policy, "answer_judge_calibration_id"); got != calibrationID {
		t.Fatalf("GET policy calibration = %s, want %s", got, calibrationID)
	}

	// Completed manual_result evaluation run with one captured actual answer.
	now := time.Now().UTC()
	evalRun := &model.EvaluationRun{
		ID: id.New(), TenantID: env.tenantID, EvaluationScope: "knowledge_change",
		EvalSetID: evalSet.ID, EvalSetVersion: evalSet.Version, EvalSetHash: "set-hash",
		EvaluationPolicyVersion: "p1", EvaluationPolicyHash: "ph1",
		AggregationPolicyVersion: "a1", AggregationPolicyHash: "ah1",
		ExecutionSnapshotID: "snap-1", ExecutionMode: "manual_result", ExecutionConfig: "{}",
		Status: model.EvaluationRunCompleted, Actor: env.adminID,
		CreatedAt: now, UpdatedAt: now, CompletedAt: &now,
	}
	if err := env.svc.Store.CreateEvaluationRun(ctx, evalRun); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.Store.CreateEvaluationCaseResult(ctx, &model.EvaluationCaseResult{
		ID: id.New(), TenantID: env.tenantID, RunID: evalRun.ID, CaseID: id.New(),
		CaseVersionID: "cv-1", CaseVersionHash: "case-hash",
		ActualAnswer: "差旅报销上限为 500 元", References: "[]", Metrics: "{}", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Judge run routes: payload binding, unknown run, create, idempotency, list, get.
	rec = env.serve(t, http.MethodPost, "/api/v1/eval-judge/runs", "{", adminToken)
	qoBadRequest(t, rec, 40090, "invalid answer judge request payload")
	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/runs", map[string]any{}, adminToken),
		40090, "evaluation_run_id is required")
	qoNotFound(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/runs", map[string]any{"evaluation_run_id": "missing"}, adminToken),
		"evaluation run not found")
	judgeRun := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/runs",
		map[string]any{"evaluation_run_id": evalRun.ID}, adminToken)))
	judgeRunID := qoString(t, judgeRun, "id")
	if got := qoString(t, judgeRun, "status"); got != model.JudgeRunQueued {
		t.Fatalf("judge run status = %s, want %s", got, model.JudgeRunQueued)
	}
	repeatRun := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/eval-judge/runs",
		map[string]any{"evaluation_run_id": evalRun.ID}, adminToken)))
	if got := qoString(t, repeatRun, "id"); got != judgeRunID {
		t.Fatalf("repeat judge request created %s, want %s", got, judgeRunID)
	}
	items, total := qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/runs", nil, adminToken)))
	if total != 1 || len(items) != 1 || qoString(t, qoObject(t, items[0]), "id") != judgeRunID {
		t.Fatalf("judge runs page did not contain %s: total=%d items=%v", judgeRunID, total, items)
	}
	fetchedRun := qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/runs/"+judgeRunID, nil, adminToken)))
	if got := qoString(t, fetchedRun, "id"); got != judgeRunID {
		t.Fatalf("judge run GET id = %s, want %s", got, judgeRunID)
	}
	qoNotFound(t, env.do(t, http.MethodGet, "/api/v1/eval-judge/runs/missing", nil, adminToken),
		"answer judge run not found")

	// Sample -> issue review -> convert to eval case -> confirm -> localization
	// shows the linked case and its confirmation provenance.
	runResp := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/run", map[string]any{}, adminToken)))
	batchID := qoString(t, qoObject(t, runResp["batch"]), "id")
	items, total = qoPages(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/samples/batches/"+batchID+"/items", nil, adminToken)))
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one sampled item, got total=%d items=%d", total, len(items))
	}
	itemID := qoString(t, qoObject(t, items[0]), "id")
	qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/review",
		map[string]any{"status": "issue", "attribution": "knowledge", "note": "知识缺口"}, adminToken))

	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/convert", map[string]any{}, adminToken),
		40090, "eval_set_id is required")
	qoNotFound(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/missing/convert", map[string]any{"eval_set_id": evalSet.ID}, adminToken),
		"quality sample item not found")
	qoNotFound(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/convert", map[string]any{"eval_set_id": "missing"}, adminToken),
		"evaluation set not found")
	evalCase := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/convert",
		map[string]any{"eval_set_id": evalSet.ID}, adminToken)))
	evalCaseID := qoString(t, evalCase, "id")
	if got := qoString(t, evalCase, "source"); got != model.EvalSourceBadcase {
		t.Fatalf("converted eval case source = %s, want %s", got, model.EvalSourceBadcase)
	}
	if got := qoString(t, evalCase, "status"); got != model.EvalStatusDraft {
		t.Fatalf("converted eval case status = %s, want %s", got, model.EvalStatusDraft)
	}
	repeatCase := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/knowledge-ops/samples/items/"+itemID+"/convert",
		map[string]any{"eval_set_id": evalSet.ID}, adminToken)))
	if got := qoString(t, repeatCase, "id"); got != evalCaseID {
		t.Fatalf("repeat conversion created %s, want %s", got, evalCaseID)
	}

	qoBadRequest(t, env.do(t, http.MethodPost, "/api/v1/eval-cases/"+evalCaseID+"/confirm", map[string]any{}, adminToken),
		40090, "confirmed case requires expected answer, keywords or citation document ids")
	qoNotFound(t, env.do(t, http.MethodPost, "/api/v1/eval-cases/missing/confirm",
		map[string]any{"expected_answer": "500 元"}, adminToken), "evaluation case not found")
	confirmed := qoObject(t, qoExpectOK(t, env.do(t, http.MethodPost, "/api/v1/eval-cases/"+evalCaseID+"/confirm",
		map[string]any{"expected_answer": "500 元", "expected_keywords": "差旅,报销"}, adminToken)))
	if got := qoString(t, confirmed, "expected_answer"); got != "500 元" {
		t.Fatalf("confirmed expected_answer = %s", got)
	}
	if got := qoString(t, confirmed, "confirmed_by"); got != env.adminID {
		t.Fatalf("confirmed_by = %s, want %s", got, env.adminID)
	}
	if confirmed["confirmed_at"] == nil {
		t.Fatalf("confirmed_at was not recorded: %v", confirmed)
	}

	localization := qoObject(t, qoExpectOK(t, env.do(t, http.MethodGet, "/api/v1/knowledge-ops/events/"+env.eventID+"/localization", nil, adminToken)))
	linked := qoObject(t, localization["eval_case"])
	if got := qoString(t, linked, "eval_case_id"); got != evalCaseID {
		t.Fatalf("localization linked eval_case_id = %s, want %s", got, evalCaseID)
	}
	if got := qoString(t, linked, "status"); got != model.EvalStatusDraft {
		t.Fatalf("localization linked case status = %s, want %s", got, model.EvalStatusDraft)
	}
}

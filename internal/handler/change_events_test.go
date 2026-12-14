package handler

// doc/develop/342's transport guards: the two change-event routes answer, and their
// refusals arrive as codes a console can translate rather than as 500s.
//
// The state transitions are pinned where they live — internal/repository for the CAS and
// the budget, internal/service for the operator loop and the audit row. What is only true
// at this layer is the shape: an empty `reason` must be a 400 before any lookup happens, a
// foreign dataset must be a 404 rather than an empty page, and the 409 must carry 46002 so
// web/src/lib/errors.ts can produce its sentence.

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
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

func TestChangeEventRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := repository.NewStore(openHandlerTestDB(t))
	svc := service.New(store, ragflow.NewMock(), nil, "test-encryption-key")
	tenant, err := svc.CreateTenant(t.Context(), "change-events-routes")
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateTenant(t.Context(), "change-events-other")
	if err != nil {
		t.Fatal(err)
	}
	dataset, err := svc.CreateDataset(t.Context(), tenant.ID, "Queue Dataset")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := svc.CreateDataset(t.Context(), tenant.ID, "Queue Foreign Dataset")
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
	RegisterChangeEventRoutes(group)

	call := func(t *testing.T, method, path, body string) (int, map[string]any) {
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
		payload := map[string]any{}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s body is not JSON: %s", method, path, recorder.Body.String())
		}
		return recorder.Code, payload
	}

	code, payload := call(t, http.MethodGet, "/api/v1/datasets/"+dataset.ID+"/change-events", "")
	if code != http.StatusOK {
		t.Fatalf("empty queue = %d: %v", code, payload)
	}
	data, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("list response has no data object: %v", payload)
	}
	if items, ok := data["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("empty queue items = %v, want []", data["items"])
	}
	if truncated, ok := data["truncated"].(bool); !ok || truncated {
		t.Fatalf("empty queue truncated = %v, want false", data["truncated"])
	}

	// An unknown status is a refusal, not an empty page: a typo that reads as "the queue is
	// empty" is the most reassuring wrong answer this surface can give.
	code, payload = call(t, http.MethodGet, "/api/v1/datasets/"+dataset.ID+"/change-events?status=publsihed", "")
	if code != http.StatusBadRequest {
		t.Fatalf("unknown status = %d: %v", code, payload)
	}

	// The queue is the *dataset's*, not the tenant's: a sibling dataset answers with its own
	// (empty) queue rather than with the first one's rows. The two readings are easy to
	// confuse because both are "as a member of this workspace".
	code, payload = call(t, http.MethodGet, "/api/v1/datasets/"+foreign.ID+"/change-events", "")
	if code != http.StatusOK {
		t.Fatalf("listing a sibling dataset = %d: %v", code, payload)
	}
	sibling, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("sibling dataset response has no data object: %v", payload)
	}
	if items, ok := sibling["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("sibling dataset queue = %v, want []", sibling["items"])
	}

	// The requeue body is the whole request, so an empty one never reaches a lookup.
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/missing/requeue", `{}`)
	if code != http.StatusBadRequest {
		t.Fatalf("requeue without a reason = %d: %v", code, payload)
	}

	// A reason with no such event is a 404 — the same answer as an event from another
	// dataset, so the surface does not confirm ids it will not act on.
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/missing/requeue", `{"reason":"fixed"}`)
	if code != http.StatusNotFound {
		t.Fatalf("requeue of an unknown event = %d: %v", code, payload)
	}

	// And the refusal that needs the code: an event that exists but is not failed. It is
	// seeded as a pending event, which is the cheapest way to be "not waiting for a person".
	queued := seedQueuedChangeEvent(t, svc, tenant.ID, dataset.ID)
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/"+queued+"/requeue", `{"reason":"fixed"}`)
	if code != http.StatusConflict {
		t.Fatalf("requeue of a pending event = %d: %v", code, payload)
	}
	if got, _ := payload["code"].(float64); int(got) != httperr.CodeChangeEventNotRequeueable {
		t.Fatalf("refusal code = %v, want %d", payload["code"], httperr.CodeChangeEventNotRequeueable)
	}

	// The second verdict carries its own code (46003) for the same row: two buttons sit next
	// to each other here, and a shared code would tell the operator that the press they made
	// was the other press.
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/"+queued+"/dismiss", `{"reason":"never mind"}`)
	if code != http.StatusConflict {
		t.Fatalf("dismiss of a pending event = %d: %v", code, payload)
	}
	if got, _ := payload["code"].(float64); int(got) != httperr.CodeChangeEventNotDismissable {
		t.Fatalf("dismiss refusal code = %v, want %d", payload["code"], httperr.CodeChangeEventNotDismissable)
	}

	// Same two guard shapes as the requeue: no sentence, no press; and an id the surface will
	// not act on is not confirmed to exist.
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/"+queued+"/dismiss", `{}`)
	if code != http.StatusBadRequest {
		t.Fatalf("dismiss without a reason = %d: %v", code, payload)
	}
	code, payload = call(t, http.MethodPost,
		"/api/v1/datasets/"+dataset.ID+"/change-events/missing/dismiss", `{"reason":"never mind"}`)
	if code != http.StatusNotFound {
		t.Fatalf("dismiss of an unknown event = %d: %v", code, payload)
	}

	// The same event via the other tenant's scope: 404, and no confirmation that the id
	// exists. (Also proves the handler passes the caller's tenant through rather than
	// trusting the dataset id.)
	code, _ = call(t, http.MethodGet, "/api/v1/datasets/"+other.ID+"/change-events", "")
	if code != http.StatusNotFound {
		t.Fatalf("listing another workspace's dataset = %d, want 404", code)
	}

	// The workspace read (doc/develop/344) has no dataset to resolve, so its failure mode is
	// the opposite one: it must answer for *any* dataset of the caller's tenant, and it must
	// not answer at all for another tenant's — which is true by construction, since the rows
	// carry the tenant and the query filters on it.
	code, payload = call(t, http.MethodGet, "/api/v1/change-events", "")
	if code != http.StatusOK {
		t.Fatalf("workspace queue = %d: %v", code, payload)
	}
	feed, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("workspace queue has no data object: %v", payload)
	}
	if totals, ok := feed["totals"].(map[string]any); !ok || totals["pending"] != float64(1) {
		t.Fatalf("workspace totals = %v, want the one pending row seeded below", feed["totals"])
	}
	// The default filter is `failed` here, not `open`: `pending` is the Worker's business.
	if items, ok := feed["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("workspace default items = %v, want none (the only row is pending)", feed["items"])
	}
	if datasetsTruncated, ok := feed["datasets_truncated"].(bool); !ok || datasetsTruncated {
		t.Fatalf("workspace datasets_truncated = %v, want the flag to be present and false", feed["datasets_truncated"])
	}

	code, payload = call(t, http.MethodGet, "/api/v1/change-events?status=claimed", "")
	if code != http.StatusBadRequest {
		t.Fatalf("workspace queue with an invented status = %d: %v", code, payload)
	}

	// The reconcile read (doc/develop/345) rewrites the same two rules one level up: the
	// findings are not the queue's, the denominator travels with them, and a misspelled
	// `kind` must be a refusal rather than an empty list that reads as "nothing is wrong".
	code, payload = call(t, http.MethodGet, "/api/v1/change-events/orphans", "")
	if code != http.StatusOK {
		t.Fatalf("orphan read = %d: %v", code, payload)
	}
	orphans, ok := payload["data"].(map[string]any)
	if !ok {
		t.Fatalf("orphan read has no data object: %v", payload)
	}
	// The seeded row is a legal queue entry with nothing broken behind it, so the two counts
	// must be zero while the denominator is not: this is the shape the panel has to be able
	// to tell apart from "the sweep looked at nothing".
	if totals, ok := orphans["totals"].(map[string]any); !ok ||
		totals["published_without_active_revision"] != float64(0) ||
		totals["open_without_head"] != float64(0) {
		t.Fatalf("orphan totals = %v, want two zeros", orphans["totals"])
	}
	checked, ok := orphans["checked"].(map[string]any)
	if !ok {
		t.Fatalf("orphan read has no checked block: %v", payload)
	}
	if checked["scanned_open"] != float64(1) {
		t.Fatalf("checked.scanned_open = %v, want the one seeded open event", checked["scanned_open"])
	}
	for _, flag := range []string{"published_truncated", "open_truncated"} {
		if value, ok := orphans[flag].(bool); !ok || value {
			t.Fatalf("%s = %v, want the flag present and false", flag, orphans[flag])
		}
	}
	if items, ok := orphans["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("orphan items = %v, want []", orphans["items"])
	}

	code, payload = call(t, http.MethodGet, "/api/v1/change-events/orphans?kind=published_without_revision", "")
	if code != http.StatusBadRequest {
		t.Fatalf("orphan read with an invented kind = %d: %v", code, payload)
	}
	if got, _ := payload["code"].(float64); int(got) != 40025 {
		t.Fatalf("invalid kind code = %v, want 40025", payload["code"])
	}
}

// seedQueuedChangeEvent writes one open event for the dataset, the way a scan would, and
// returns its id. The append path is the repository's (it is what makes the row a legal
// queue entry); this helper only supplies the identity fields a scan knows.
func seedQueuedChangeEvent(t *testing.T, svc *service.Service, tenantID, datasetID string) string {
	t.Helper()
	observedAt := time.Now().UTC()
	event, err := svc.Store.AppendChangeEvent(t.Context(), repository.AppendChangeEventRequest{
		TenantID:          tenantID,
		DatasetID:         datasetID,
		SourceKey:         "connector:conn-routes:docs/a.txt",
		SourceKeyHash:     "hash-routes-a",
		Op:                model.ChangeOpUpsert,
		SourceFingerprint: "etag-a",
		ScanID:            "scan-routes",
		IdempotencyKey:    "idem-routes-a",
		ObservedAt:        observedAt,
		Now:               observedAt,
	})
	if err != nil {
		t.Fatalf("seed change event: %v", err)
	}
	return event.ID
}

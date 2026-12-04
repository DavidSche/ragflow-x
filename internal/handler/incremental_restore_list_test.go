package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/service"
)

// seedRemovedSource writes one removed ledger row directly. The endpoint under test is the read
// side: it must report the verdict the service computed, so these tests are about the payload
// shape (and the three states that separate the verdicts), not about how a row got removed.
func (e *testEnv) seedRemovedSource(t *testing.T, datasetID, sourceKey, state string, purgeAfter *time.Time) string {
	t.Helper()
	row := &model.IncrementalLedger{
		ID: id.New(), TenantID: e.tenantID, DatasetID: datasetID,
		SourceKey: sourceKey, Revision: 4, Name: "policy.md",
		ContentSHA256: "sha", ParserPolicyHash: "policy", EmbeddingRef: "embedding",
		RAGFlowDocumentID: id.New(), State: state,
		TombstonedAt: &[]time.Time{time.Now().UTC().Add(-time.Hour)}[0],
		PurgeAfterAt: purgeAfter,
	}
	if err := e.svc.Store.CreateIncrementalLedger(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	return row.ID
}

// TestRemovedSourceListEndpointCarriesOneVerdictPerRow pins that the read endpoint is the *same*
// judgement as the write endpoint, not a second one: two tombstones with different windows come
// back with two different refusal words, and the live row is not in the list at all. A panel that
// re-derived this from `state == "tombstone"` would show two identical buttons, and one of them
// could only answer 41174.
func TestRemovedSourceListEndpointCarriesOneVerdictPerRow(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	created, err := env.svc.CreateDataset(t.Context(), env.tenantID, "removed list "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}

	closed := time.Now().UTC().Add(-time.Minute)
	open := time.Now().UTC().Add(6 * 24 * time.Hour)
	// A live row in the same table: the list is about removals only.
	live := env.seedRemovedSource(t, created.ID, "connector:live:1", model.IncrementalStateActive, nil)
	// Inside the window, but with no revision bound to the engine document: a legacy/public
	// source, whose only repair is a re-scan.
	env.seedRemovedSource(t, created.ID, "connector:norev:1", model.IncrementalStateTombstone, &open)
	// Past the window: the document is a purge candidate, so a restore would answer "restored" to
	// knowledge that is about to stop existing.
	env.seedRemovedSource(t, created.ID, "connector:closed:1", model.IncrementalStateTombstone, &closed)

	resp := env.doRequest(t, http.MethodGet, "/api/v1/datasets/"+created.ID+"/incremental/removed", nil, token)
	if resp.Code != http.StatusOK {
		t.Fatalf("list removed sources: %d %s", resp.Code, resp.Body.String())
	}
	payload := jsonResponse(t, resp)
	data := payload["data"].(map[string]any)
	items := data["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("only removals are listed, got %d: %s", len(items), resp.Body.String())
	}
	totals := data["totals"].(map[string]any)
	if totals["removed"] != float64(2) || totals["restorable"] != float64(0) || totals["expired"] != float64(2) {
		t.Fatalf("totals = %v, want 2/0/2", totals)
	}

	byKey := map[string]map[string]any{}
	for _, entry := range items {
		item := entry.(map[string]any)
		byKey[item["source_key"].(string)] = item
	}
	if _, ok := byKey["connector:live:1"]; ok {
		t.Fatalf("a live source must not be listed: %s", resp.Body.String())
	}
	// Two different refusals, and neither of them is a button.
	noRevision := byKey["connector:norev:1"]
	if noRevision["can_restore"] != false || noRevision["restore_refusal"] != "revision_missing" {
		t.Fatalf("no-revision row = %v", noRevision)
	}
	if detail, _ := noRevision["restore_detail"].(string); detail == "" {
		t.Fatalf("a refusal must carry a sentence: %v", noRevision)
	}
	expired := byKey["connector:closed:1"]
	if expired["can_restore"] != false || expired["restore_refusal"] != model.IncrementalRestoreBlockedWindowClosed {
		t.Fatalf("expired row = %v", expired)
	}
	// The revision the row carries is the ledger's, which is the number the receipt and the audit
	// row both use.
	if noRevision["revision"] != float64(4) || noRevision["restorable_version"] != float64(0) {
		t.Fatalf("revision fields = %v", noRevision)
	}
	_ = live
}

// TestRemovedSourceListEndpointIsScopedToTheCallersTenant is the read side's containment: the
// dataset id is a lookup key, not a capability, so a caller from another workspace must not learn
// that this dataset (or its removed sources) exists.
func TestRemovedSourceListEndpointIsScopedToTheCallersTenant(t *testing.T) {
	env := setupTestEnv(t)
	owner := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	created, err := env.svc.CreateDataset(t.Context(), env.tenantID, "removed scope "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}
	env.seedRemovedSource(t, created.ID, "connector:scoped:1", model.IncrementalStateTombstone, nil)

	path := "/api/v1/datasets/" + created.ID + "/incremental/removed"
	if resp := env.doRequest(t, http.MethodGet, path, nil, owner); resp.Code != http.StatusOK {
		t.Fatalf("owner read: %d %s", resp.Code, resp.Body.String())
	}

	// A workspace admin somewhere else: allowed to read documents, just not these ones. The list
	// must answer "no such dataset" (404) rather than describe the removals and let the ids leak.
	other, err := env.svc.CreateTenant(t.Context(), "other "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := env.svc.CreateUser(t.Context(), other.ID, env.platformID, service.CreateUserRequest{
		Username: "stranger-" + id.New()[:8],
		Password: "password123",
		Role:     model.RoleTenantAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	strangerToken := env.tokenFor(t, stranger.ID, other.ID, model.RoleTenantAdmin)
	resp := env.doRequest(t, http.MethodGet, path, nil, strangerToken)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("a foreign dataset must be 404, not %d: %s", resp.Code, resp.Body.String())
	}
	if payload := jsonResponse(t, resp); payload["code"] != float64(404) {
		t.Fatalf("foreign read code = %v, want 404 (not found, not forbidden)", payload["code"])
	}
	if strings.Contains(resp.Body.String(), "connector:scoped:1") {
		t.Fatalf("a refused read must not describe the removals: %s", resp.Body.String())
	}
}

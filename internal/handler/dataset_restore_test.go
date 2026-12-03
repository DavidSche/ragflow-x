package handler

import (
	"net/http"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// seedLiveSources creates `count` live ledger rows directly. The handlers below are
// about the request shape and the confirmation flag, so the rows only need to be
// live and unique — no engine document is involved until a batch retires them.
func (e *testEnv) seedLiveSources(t *testing.T, datasetID string, count int) []string {
	t.Helper()
	keys := make([]string, 0, count)
	for index := 0; index < count; index++ {
		key := "connector:policy:" + id.New()[:8]
		if err := e.svc.Store.CreateIncrementalLedger(t.Context(), &model.IncrementalLedger{
			ID: id.New(), TenantID: e.tenantID, DatasetID: datasetID,
			SourceKey: key, Revision: 1, Name: "policy.md",
			ContentSHA256: "sha", ParserPolicyHash: "policy", EmbeddingRef: "embedding",
			RAGFlowDocumentID: id.New(), State: model.IncrementalStateActive,
		}); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

// TestIncrementalScanRequiresConfirmationForMassRemoval pins that the flag on the
// wire is not decorative: the same body is refused once and accepted once, and the
// only difference is `mass_removal_approved`.
func TestIncrementalScanRequiresConfirmationForMassRemoval(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	created, err := env.svc.CreateDataset(t.Context(), env.tenantID, "mass removal "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}
	env.seedLiveSources(t, created.ID, 5)

	path := "/api/v1/datasets/" + created.ID + "/incremental/scan"
	resp := env.doRequest(t, http.MethodPost, path, map[string]any{"events": []any{}, "snapshot": true}, token)
	if resp.Code != http.StatusConflict {
		t.Fatalf("unconfirmed mass removal must be refused with 409, got %d: %s", resp.Code, resp.Body.String())
	}
	if payload := jsonResponse(t, resp); payload["code"] != float64(41173) {
		t.Fatalf("refusal code = %v, want 41173", payload["code"])
	}

	resp = env.doRequest(t, http.MethodPost, path,
		map[string]any{"events": []any{}, "snapshot": true, "mass_removal_approved": true}, token)
	if resp.Code != http.StatusOK {
		t.Fatalf("confirmed mass removal must be applied, got %d: %s", resp.Code, resp.Body.String())
	}
}

// TestRestoreIncrementalSourceEndpointRejectsAnUnnamedRestore pins the two things a
// restore must never be able to skip: which source, and why. Both are request-level
// facts, and both answers have to be distinguishable from "the source is not
// restorable" (409), which is a decision the service makes.
func TestRestoreIncrementalSourceEndpointRejectsAnUnnamedRestore(t *testing.T) {
	env := setupTestEnv(t)
	token := env.tokenFor(t, env.adminID, env.tenantID, model.RolePlatformAdmin)
	created, err := env.svc.CreateDataset(t.Context(), env.tenantID, "restore "+id.New()[:6])
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/datasets/" + created.ID + "/incremental/restore"

	resp := env.doRequest(t, http.MethodPost, path, map[string]any{"source_key": "connector:policy:1", "reason": ""}, token)
	if resp.Code != http.StatusBadRequest || jsonResponse(t, resp)["code"] != float64(40090) {
		t.Fatalf("an unnamed restore must be a 400: %d %s", resp.Code, resp.Body.String())
	}
	resp = env.doRequest(t, http.MethodPost, path, map[string]any{"source_key": "", "reason": "we put the file back"}, token)
	if resp.Code != http.StatusBadRequest || jsonResponse(t, resp)["code"] != float64(40295) {
		t.Fatalf("a restore without a source key must be a 400: %d %s", resp.Code, resp.Body.String())
	}
	resp = env.doRequest(t, http.MethodPost, path, map[string]any{"source_key": "connector:policy:missing", "reason": "we put the file back"}, token)
	if resp.Code != http.StatusNotFound {
		t.Fatalf("an unknown source must be 404, got %d: %s", resp.Code, resp.Body.String())
	}
}

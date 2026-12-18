package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/requestid"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestRecordConnectorAuditCarriesActorTraceAndResult pins the G4 audit shape:
// the actor handed down from the handler lands in AuditLog.UserID, the request
// correlation id reaches TraceID, an empty actor falls back to system, and the
// result is the uppercase word the other services already use.
func TestRecordConnectorAuditCarriesActorTraceAndResult(t *testing.T) {
	svc := newConnectorSyncTestService(t)
	ctx := requestid.NewContext(context.Background(), "trace-connector-audit")

	svc.recordConnectorAudit(ctx, "tenant-audit", "", "connector.sync", "conn-1", "", `{"trigger":"scheduled"}`)
	svc.recordConnectorAudit(ctx, "tenant-audit", "user-7", "connector.update", "conn-1", "FAILURE", "bad input")

	logs, _, err := svc.Store.ListAudits(ctx, "tenant-audit", 1, 10, repository.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 {
		t.Fatalf("audit rows = %d, want 2", len(logs))
	}
	byAction := map[string]model.AuditLog{}
	for _, row := range logs {
		byAction[row.Action] = row
	}
	syncRow, ok := byAction["connector.sync"]
	if !ok {
		t.Fatal("connector.sync audit row missing")
	}
	if syncRow.UserID != connectorActorSystem {
		t.Fatalf("empty actor = %q, want %q", syncRow.UserID, connectorActorSystem)
	}
	if syncRow.TraceID != "trace-connector-audit" {
		t.Fatalf("trace id = %q, want trace-connector-audit", syncRow.TraceID)
	}
	if syncRow.Result != "SUCCESS" || syncRow.Resource != "connector" || syncRow.ResourceID != "conn-1" {
		t.Fatalf("sync audit row = %+v", syncRow)
	}
	updateRow, ok := byAction["connector.update"]
	if !ok {
		t.Fatal("connector.update audit row missing")
	}
	if updateRow.UserID != "user-7" || updateRow.Result != "FAILURE" {
		t.Fatalf("actor/result not preserved: %+v", updateRow)
	}
}

// TestScheduledConnectorRunWritesOneTerminalAudit pins that a scheduled sync
// (triggeredBy empty, no HTTP request) still ends in a single connector.sync
// audit row with the system actor, a SUCCESS result and the run id/status/trigger
// detail, and that the request trace id survives into the terminal write.
func TestScheduledConnectorRunWritesOneTerminalAudit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`))
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	c := seedPreviewS3Connector(t, svc, srv.URL, "")
	ctx := requestid.NewContext(context.Background(), "trace-scheduled-run")
	run, err := svc.runConnectorSync(ctx, c, model.ConnectorRunTriggerScheduled, "")
	if err != nil {
		t.Fatalf("scheduled sync: %v", err)
	}
	if run.Status != model.ConnectorRunStatusSucceeded {
		// The returned run is the pre-terminate struct; the stored row is the truth.
		stored, gerr := svc.Store.GetConnectorRun(ctx, c.TenantID, run.ID)
		if gerr != nil || stored == nil || stored.Status != model.ConnectorRunStatusSucceeded {
			t.Fatalf("stored run = %+v err=%v", stored, gerr)
		}
	}

	logs, _, err := svc.Store.ListAudits(ctx, c.TenantID, 1, 10, repository.AuditFilter{Action: "connector.sync"})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("connector.sync audit rows = %d, want exactly 1", len(logs))
	}
	row := logs[0]
	if row.UserID != connectorActorSystem || row.Result != "SUCCESS" || row.TraceID != "trace-scheduled-run" {
		t.Fatalf("scheduled audit row = %+v", row)
	}
	var detail map[string]string
	if err := json.Unmarshal([]byte(row.DetailJSON), &detail); err != nil {
		t.Fatalf("audit detail is not JSON: %q: %v", row.DetailJSON, err)
	}
	if detail["trigger"] != model.ConnectorRunTriggerScheduled || detail["run_id"] != run.ID || detail["status"] != model.ConnectorRunStatusSucceeded {
		t.Fatalf("audit detail = %v, want scheduled/%s/succeeded", detail, run.ID)
	}
}

// TestFailedConnectorRunAuditsFailureUppercase pins the failure branch: a
// provider error ends in Result FAILURE (not "failed") and still records the
// actor who triggered the run.
func TestFailedConnectorRunAuditsFailureUppercase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	svc := newConnectorSyncTestService(t)
	c := seedPreviewS3Connector(t, svc, srv.URL, "")
	run, err := svc.runConnectorSync(context.Background(), c, model.ConnectorRunTriggerManual, "operator-9")
	if err == nil {
		// A list failure is a failed run; if the provider somehow tolerated it,
		// the terminal status still must be failed for this fixture.
		if run != nil {
			stored, gerr := svc.Store.GetConnectorRun(context.Background(), c.TenantID, run.ID)
			if gerr != nil || stored == nil || stored.Status != model.ConnectorRunStatusFailed {
				t.Fatalf("expected failed run, got stored=%+v err=%v", stored, gerr)
			}
		}
	}
	logs, _, lerr := svc.Store.ListAudits(context.Background(), c.TenantID, 1, 10, repository.AuditFilter{Action: "connector.sync"})
	if lerr != nil {
		t.Fatal(lerr)
	}
	if len(logs) != 1 {
		t.Fatalf("connector.sync audit rows = %d, want 1", len(logs))
	}
	if logs[0].UserID != "operator-9" || logs[0].Result != "FAILURE" {
		t.Fatalf("failed audit row = %+v", logs[0])
	}
}

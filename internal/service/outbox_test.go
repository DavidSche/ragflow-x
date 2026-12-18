package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func TestProcessOutboxEventsClaimsAndMarksPublished(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: SystemTenantID, EventType: model.EventTypeDocumentVersionPublished,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload:    `{"logical_document_id":"logical-1","new_version_id":"version-1","publish_attempt_id":"attempt-1","new_version":2}`,
		OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("process outbox events: %v", err)
	}
	if events, err := svc.Store.ClaimOutboxEvents(ctx, 10, now, time.Minute); err != nil || len(events) != 0 {
		t.Fatalf("published event must not be reclaimed: events=%d err=%v", len(events), err)
	}
}

func TestProcessOutboxEventsRetriesInvalidPayload(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: SystemTenantID, EventType: model.EventTypeDocumentVersionPublished,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload: `{`, OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err == nil {
		t.Fatal("invalid payload must fail dispatch")
	}
	if events, err := svc.Store.ClaimOutboxEvents(ctx, 10, now, time.Minute); err != nil || len(events) != 0 {
		t.Fatalf("retrying event must not be immediately reclaimable: events=%d err=%v", len(events), err)
	}
}

func TestProcessOutboxEventsRetriesInvalidActivatedPayload(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: SystemTenantID, EventType: model.EventTypeDocumentVersionActivated,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload: `{"logical_document_id":"logical-1"}`, OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err == nil {
		t.Fatal("an activated payload without its ledger citation must fail dispatch")
	}
	if events, err := svc.Store.ClaimOutboxEvents(ctx, 10, now, time.Minute); err != nil || len(events) != 0 {
		t.Fatalf("retrying activated event must not be immediately reclaimable: events=%d err=%v", len(events), err)
	}
	views, total, err := svc.ListOutboxEvents(ctx, SystemTenantID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 10)
	if err != nil || total != 1 || views[0].Status != repository.OutboxEventStatusRetrying || views[0].Attempts != 1 {
		t.Fatalf("invalid activated event must be recorded as retrying: total=%d views=%+v err=%v", total, views, err)
	}
}

func TestProcessOutboxEventsStalesMatchingEvidence(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	tenantID, evalCaseID, logicalDocumentID := createEvidenceSnapshotFixture(t, svc)
	created, err := svc.CreateEvidenceSnapshot(ctx, tenantID, "tester", evidenceSnapshotInput(
		evalCaseID, logicalDocumentID,
	))
	if err != nil {
		t.Fatalf("create evidence snapshot: %v", err)
	}
	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: tenantID, EventType: model.EventTypeDocumentVersionPublished,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload:    `{"logical_document_id":"` + logicalDocumentID + `","new_version_id":"version-1","publish_attempt_id":"attempt-1","new_version":2}`,
		OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("process outbox events: %v", err)
	}
	bundle, err := svc.Store.GetEvidenceSnapshotBundle(ctx, tenantID, created.Snapshot.ID)
	if err != nil || bundle == nil || bundle.Evidence.StaleStatus != model.EvidenceStatusStale ||
		bundle.Evidence.StaleDetectedAt == nil {
		t.Fatalf("matching evidence was not staled: bundle=%+v err=%v", bundle, err)
	}
	events, err := svc.Store.ClaimOutboxEvents(ctx, 10, now.Add(time.Minute), time.Minute)
	if err != nil || len(events) != 0 {
		t.Fatalf("published event must not be reclaimed: events=%d err=%v", len(events), err)
	}
}

func TestProcessOutboxEventsDoesNotStaleCrossTenantEvidence(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	tenantID, evalCaseID, logicalDocumentID := createEvidenceSnapshotFixture(t, svc)
	created, err := svc.CreateEvidenceSnapshot(ctx, tenantID, "tester", evidenceSnapshotInput(
		evalCaseID, logicalDocumentID,
	))
	if err != nil {
		t.Fatalf("create evidence snapshot: %v", err)
	}
	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: id.New(), EventType: model.EventTypeDocumentVersionPublished,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload:    `{"logical_document_id":"` + logicalDocumentID + `","new_version_id":"version-1","publish_attempt_id":"attempt-1","new_version":2}`,
		OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("process outbox events: %v", err)
	}
	bundle, err := svc.Store.GetEvidenceSnapshotBundle(ctx, tenantID, created.Snapshot.ID)
	if err != nil || bundle == nil || bundle.Evidence.StaleStatus != model.EvidenceStatusFresh ||
		bundle.Evidence.StaleDetectedAt != nil {
		t.Fatalf("cross-tenant event changed evidence: bundle=%+v err=%v", bundle, err)
	}
}

func TestSetupWorkerSchedulesOutboxDispatchForActivatedEvents(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	cfg := fastWorkerConfig()
	// Keep the test free of background heartbeat/requeue writes after Stop; the
	// assertions need neither.
	cfg.HeartbeatInterval = 0
	cfg.RequeueInterval = time.Hour
	runner := svc.SetupWorker(cfg)

	worker, registered := runner.workers[model.JobKindOutboxDispatch]
	if !registered {
		t.Fatal("SetupWorker must register the outbox_dispatch worker")
	}
	if _, ok := worker.(*outboxDispatchWorker); !ok {
		t.Fatalf("outbox_dispatch worker type = %T", worker)
	}
	jobs, total, err := svc.Store.ListJobs(ctx, SystemTenantID, model.JobKindOutboxDispatch, "", 1, 20)
	if err != nil || total != 1 || len(jobs) != 1 {
		t.Fatalf("SetupWorker must arm one periodic outbox_dispatch job: total=%d jobs=%+v err=%v", total, jobs, err)
	}
	if jobs[0].Status != model.JobStatusQueued {
		t.Fatalf("periodic outbox_dispatch job status = %q, want queued", jobs[0].Status)
	}
	if delay := time.Until(jobs[0].RunAfter); delay <= 0 || delay > time.Minute+30*time.Second {
		t.Fatalf("periodic outbox_dispatch delay = %s, want roughly one minute", delay)
	}

	sourceKey := "connector:policy:periodic-outbox"
	if _, err := svc.UploadDocumentWithSourceKey(
		ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("first bytes"),
	); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync activation: %v", err)
	}
	views, eventTotal, err := svc.ListOutboxEvents(ctx, tenant.ID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 10)
	if err != nil || eventTotal != 1 || len(views) != 1 || views[0].Status != repository.OutboxEventStatusPending {
		t.Fatalf("activation must create one pending event: total=%d views=%+v err=%v", eventTotal, views, err)
	}

	// The production cadence is one minute; enqueue an immediate job of the same
	// kind so the test observes the registered worker's real execution path
	// without waiting out the schedule.
	inserted, err := runner.Enqueue(ctx, model.JobKindOutboxDispatch,
		"outbox_dispatch:test-immediate", SystemTenantID, "", time.Time{}, 0)
	if err != nil || !inserted {
		t.Fatalf("enqueue immediate dispatch job: inserted=%v err=%v", inserted, err)
	}
	runner.Start(context.Background())
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = runner.Stop(stopCtx)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		view, err := svc.GetOutboxEvent(ctx, tenant.ID, views[0].ID)
		if err != nil {
			t.Fatalf("read activation event: %v", err)
		}
		if view.Status == repository.OutboxEventStatusPublished {
			if status, _ := view.Result["status"].(string); status != "activated" {
				t.Fatalf("published activated event result = %+v", view.Result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("periodic outbox worker did not publish activated event: %+v", view)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestActivatedDispatchFailureLogsLocatorFieldsWithoutPayloadLeak(t *testing.T) {
	svc := newRunnerSvc(t)
	ctx := context.Background()
	originalWarn := outboxWarn
	defer func() { outboxWarn = originalWarn }()
	var loggedMsg string
	var loggedArgs []any
	outboxWarn = func(msg string, args ...any) {
		loggedMsg = msg
		loggedArgs = append([]any(nil), args...)
	}

	now := time.Now().UTC()
	event := &model.OutboxEvent{
		ID: id.New(), TenantID: SystemTenantID, EventType: model.EventTypeDocumentVersionActivated,
		AggregateType: model.AggregateTypeDocumentVersion, AggregateID: id.New(),
		Payload:    `{"logical_document_id":"logical-1","secret":"payload-leak-sentinel"}`,
		OccurredAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateOutboxEvent(ctx, event); err != nil {
		t.Fatalf("create outbox event: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err == nil {
		t.Fatal("an activated payload without its ledger citation must fail dispatch")
	}
	if loggedMsg != "outbox event dispatch failed" {
		t.Fatalf("failure log message = %q", loggedMsg)
	}
	fields := make(map[string]any, len(loggedArgs)/2)
	for i := 0; i+1 < len(loggedArgs); i += 2 {
		key, ok := loggedArgs[i].(string)
		if !ok {
			t.Fatalf("log argument %d is not a field key: %#v", i, loggedArgs[i])
		}
		fields[key] = loggedArgs[i+1]
	}
	if fields["event_id"] != event.ID || fields["tenant_id"] != event.TenantID {
		t.Fatalf("failure log lacks locator fields: %+v", fields)
	}
	cause, ok := fields["error"].(error)
	if !ok || cause == nil || !strings.Contains(cause.Error(), "invalid document version activated payload") {
		t.Fatalf("failure log error = %#v", fields["error"])
	}
	if fields["event_type"] != model.EventTypeDocumentVersionActivated {
		t.Fatalf("failure log event_type = %#v", fields["event_type"])
	}
	if strings.Contains(fmt.Sprint(loggedArgs...), "payload-leak-sentinel") {
		t.Fatalf("failure log must not project payload content: %#v", loggedArgs)
	}

	view, err := svc.GetOutboxEvent(ctx, event.TenantID, event.ID)
	if err != nil || view == nil {
		t.Fatalf("read event view: view=%+v err=%v", view, err)
	}
	if view.Status != repository.OutboxEventStatusRetrying || view.Attempts != 1 {
		t.Fatalf("failed event must stay retrying with one attempt: %+v", view)
	}
	projected, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	for _, forbidden := range []string{"payload-leak-sentinel", "invalid document version activated payload", "last_error"} {
		if strings.Contains(string(projected), forbidden) {
			t.Fatalf("outbox view leaked %q: %s", forbidden, projected)
		}
	}
	claimed, err := svc.Store.ClaimOutboxEvents(ctx, 10, now.Add(nextOutboxRetryDelay(0)+time.Second), time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].ID != event.ID {
		t.Fatalf("claim due retrying event: events=%+v err=%v", claimed, err)
	}
	if claimed[0].LastError != "invalid document version activated payload" {
		t.Fatalf("stored last_error = %q", claimed[0].LastError)
	}
	if strings.Contains(claimed[0].LastError, "payload-leak-sentinel") {
		t.Fatalf("stored last_error leaked payload: %q", claimed[0].LastError)
	}
}

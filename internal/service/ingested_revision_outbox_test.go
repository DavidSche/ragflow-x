package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestIngestedRevisionActivationStalesEvaluationEvidence walks the whole ingestion
// path a changed source takes: upload registers a draft, the scan activates it and
// writes the activation event in the same transaction, and the outbox consumer
// stales the evaluation evidence that depends on the logical document. The revision
// must not gain a publish attempt along the way — the ledger row is the citation.
func TestIngestedRevisionActivationStalesEvaluationEvidence(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:impact"
	document, err := svc.UploadDocumentWithSourceKey(
		ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("first bytes"),
	)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	logicalID := logicalDocumentForSource(t, svc, ctx, tenant.ID, dataset.ID, sourceKey)
	version := registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.Status != model.DocumentVersionDraft {
		t.Fatalf("an upload must leave a draft revision: %+v", version)
	}

	evalCaseID := id.New()
	now := time.Now().UTC()
	if err := svc.Store.CreateEvalCases(ctx, tenant.ID, []model.EvalCase{{
		ID: evalCaseID, TenantID: tenant.ID, EvalSetID: "eval-set", Question: "question",
		Status: model.EvalStatusPublished, CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}}); err != nil {
		t.Fatalf("create eval case: %v", err)
	}
	input := evidenceSnapshotInput(evalCaseID, logicalID)
	input.DatasetIDs = []string{dataset.ID}
	snapshot, err := svc.CreateEvidenceSnapshot(ctx, tenant.ID, "admin", input)
	if err != nil {
		t.Fatalf("create evidence snapshot: %v", err)
	}
	if snapshot.Evidence.StaleStatus != model.EvidenceStatusFresh {
		t.Fatalf("new evidence must start fresh: %+v", snapshot.Evidence)
	}

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync scan: %v", err)
	}
	version = registeredRevision(t, svc, ctx, tenant.ID, document.ID)
	if version.Status != model.DocumentVersionActive {
		t.Fatalf("the verified revision must be active: %+v", version)
	}
	attempts, err := svc.Store.CountVersionPublishAttempts(ctx, tenant.ID, version.ID)
	if err != nil || attempts != 0 {
		t.Fatalf("ingestion must not invent a publish attempt: attempts=%d err=%v", attempts, err)
	}
	views, total, err := svc.ListOutboxEvents(ctx, tenant.ID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 20)
	if err != nil || total != 1 || len(views) != 1 {
		t.Fatalf("activation must write one outbox event: total=%d views=%+v err=%v", total, views, err)
	}
	if views[0].Status != repository.OutboxEventStatusPending || views[0].AggregateID != version.ID {
		t.Fatalf("unexpected activation event view: %+v", views[0])
	}

	ledgerRows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil || len(ledgerRows) != 1 {
		t.Fatalf("read ledger: rows=%+v err=%v", ledgerRows, err)
	}
	ledger := ledgerRows[0]
	if ledger.Revision <= 0 {
		t.Fatalf("ledger row has no revision to cite: %+v", ledger)
	}

	claimed, err := svc.Store.ClaimOutboxEvents(ctx, 10, time.Now().UTC(), time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim activation event: events=%d err=%v", len(claimed), err)
	}
	var payload DocumentVersionActivatedPayload
	if err := json.Unmarshal([]byte(claimed[0].Payload), &payload); err != nil {
		t.Fatalf("decode activation payload: %v", err)
	}
	if payload.LogicalDocumentID != logicalID || payload.NewVersionID != version.ID ||
		payload.NewVersion != version.Version || payload.PreviousVersionID != nil || payload.PreviousVersion != nil ||
		payload.LedgerID != ledger.ID || payload.LedgerRevision != ledger.Revision ||
		payload.SourceKey != sourceKey || payload.ContentHash != version.ContentHash {
		t.Fatalf("activation payload does not cite the ledger row and revision: %+v", payload)
	}
	if err := svc.Store.RetryOutboxEvent(
		ctx, claimed[0].ID, claimed[0].Attempts, time.Now().UTC().Add(-time.Second), "test release claim",
	); err != nil {
		t.Fatalf("release claim: %v", err)
	}
	if bundle, err := svc.Store.GetEvidenceSnapshotBundle(ctx, tenant.ID, snapshot.Snapshot.ID); err != nil ||
		bundle == nil || bundle.Evidence.StaleStatus != model.EvidenceStatusFresh {
		t.Fatalf("evidence must stay fresh until the event is dispatched: bundle=%+v err=%v", bundle, err)
	}

	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("dispatch activation event: %v", err)
	}
	bundle, err := svc.Store.GetEvidenceSnapshotBundle(ctx, tenant.ID, snapshot.Snapshot.ID)
	if err != nil || bundle == nil || bundle.Evidence.StaleStatus != model.EvidenceStatusStale ||
		bundle.Evidence.StaleDetectedAt == nil {
		t.Fatalf("activation must stale matching evidence: bundle=%+v err=%v", bundle, err)
	}
	staleAt := *bundle.Evidence.StaleDetectedAt
	view, err := svc.GetOutboxEvent(ctx, tenant.ID, views[0].ID)
	if err != nil || view == nil || view.Status != repository.OutboxEventStatusPublished {
		t.Fatalf("activation event must be published: view=%+v err=%v", view, err)
	}
	if status, ok := view.Result["status"].(string); !ok || status != "activated" {
		t.Fatalf("unexpected activation result status: %+v", view.Result)
	}
	if affected, ok := view.Result["affected_eval_case_dependencies"].(float64); !ok || affected != 1 {
		t.Fatalf("unexpected affected dependency count: %+v", view.Result)
	}

	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("second dispatch pass: %v", err)
	}
	bundle, err = svc.Store.GetEvidenceSnapshotBundle(ctx, tenant.ID, snapshot.Snapshot.ID)
	if err != nil || bundle == nil || bundle.Evidence.StaleDetectedAt == nil ||
		!bundle.Evidence.StaleDetectedAt.Equal(staleAt) {
		t.Fatalf("a second pass must not reprocess the published event: bundle=%+v err=%v", bundle, err)
	}
	if _, total, err = svc.ListOutboxEvents(ctx, tenant.ID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 20); err != nil || total != 1 {
		t.Fatalf("a second pass must not add an activation event: total=%d err=%v", total, err)
	}
}

// TestSecondIngestedRevisionCitesPreviousVersionAndEmitsOnce pins the replacement
// citation: the superseding revision's event names the revision it replaced, and a
// rescan of the already-active source adds no further event.
func TestSecondIngestedRevisionCitesPreviousVersionAndEmitsOnce(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:successor"
	first, err := svc.UploadDocumentWithSourceKey(
		ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("first bytes"),
	)
	if err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync first revision: %v", err)
	}
	previous := registeredRevision(t, svc, ctx, tenant.ID, first.ID)
	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("dispatch first activation event: %v", err)
	}

	second, err := svc.UploadDocumentWithSourceKey(
		ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("second bytes"),
	)
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync second revision: %v", err)
	}
	current := registeredRevision(t, svc, ctx, tenant.ID, second.ID)
	if current.Status != model.DocumentVersionActive || current.Version <= previous.Version {
		t.Fatalf("the changed revision must be the new active one: current=%+v previous=%+v", current, previous)
	}
	previous = registeredRevision(t, svc, ctx, tenant.ID, first.ID)
	if previous.Status != model.DocumentVersionSuperseded {
		t.Fatalf("the replaced revision must be superseded: %+v", previous)
	}

	views, total, err := svc.ListOutboxEvents(ctx, tenant.ID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 20)
	if err != nil || total != 2 || len(views) != 2 {
		t.Fatalf("each activated revision must write one event: total=%d views=%+v err=%v", total, views, err)
	}
	claimed, err := svc.Store.ClaimOutboxEvents(ctx, 10, time.Now().UTC(), time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("only the replacement event should be pending: events=%d err=%v", len(claimed), err)
	}
	var payload DocumentVersionActivatedPayload
	if err := json.Unmarshal([]byte(claimed[0].Payload), &payload); err != nil {
		t.Fatalf("decode replacement payload: %v", err)
	}
	if payload.NewVersionID != current.ID || payload.PreviousVersionID == nil ||
		*payload.PreviousVersionID != previous.ID || payload.PreviousVersion == nil ||
		*payload.PreviousVersion != previous.Version {
		t.Fatalf("replacement payload must cite the previous revision: payload=%+v previous=%+v current=%+v", payload, previous, current)
	}
	ledgerRows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	foundLedger := false
	for _, row := range ledgerRows {
		if row.RAGFlowDocumentID != second.ID {
			continue
		}
		foundLedger = true
		if payload.LedgerID != row.ID || payload.LedgerRevision != row.Revision || payload.SourceKey != sourceKey {
			t.Fatalf("replacement payload cites the wrong ledger row: payload=%+v row=%+v", payload, row)
		}
	}
	if !foundLedger {
		t.Fatalf("no ledger row cites the replacement engine document %s: rows=%+v", second.ID, ledgerRows)
	}
	if err := svc.Store.RetryOutboxEvent(
		ctx, claimed[0].ID, claimed[0].Attempts, time.Now().UTC().Add(-time.Second), "test release claim",
	); err != nil {
		t.Fatalf("release claim: %v", err)
	}
	if err := svc.ProcessOutboxEvents(ctx, 10); err != nil {
		t.Fatalf("dispatch replacement event: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("rescan active source: %v", err)
	}
	if _, total, err = svc.ListOutboxEvents(ctx, tenant.ID, repository.OutboxEventFilter{
		EventType: model.EventTypeDocumentVersionActivated,
	}, 1, 20); err != nil || total != 2 {
		t.Fatalf("rescanning an active source must not add an activation event: total=%d err=%v", total, err)
	}
}

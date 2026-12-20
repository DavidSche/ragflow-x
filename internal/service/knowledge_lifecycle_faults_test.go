package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// seedLifecycleCase inserts a case row directly so a fault test can start from a
// mid-flow state (publish_pending, published) without replaying the whole flow.
func seedLifecycleCase(t *testing.T, svc *Service, tenantID, assetType, assetID, changeType, state string, mutate func(*model.KnowledgeChangeCase)) *model.KnowledgeChangeCase {
	t.Helper()
	now := time.Now().UTC()
	item := &model.KnowledgeChangeCase{
		ID: id.New(), TenantID: tenantID, AssetType: assetType, AssetID: assetID,
		ChangeType: changeType, State: state,
		ImpactLevel: "low", ImpactIndexStatus: model.ImpactIndexComplete,
		ImpactIndexReasons: "[]",
		CreatedBy:          "admin", UpdatedBy: "admin", CreatedAt: now, UpdatedAt: now,
		RowVersion: 1,
	}
	if !isTerminalCaseState(state) {
		open := "open"
		item.OpenMarker = &open
	}
	if mutate != nil {
		mutate(item)
	}
	if err := svc.Store.CreateChangeCase(context.Background(), item); err != nil {
		t.Fatalf("seed change case: %v", err)
	}
	return item
}

func auditActions(t *testing.T, svc *Service, tenantID, resource, resourceID string) []string {
	t.Helper()
	rows, _, err := svc.Store.ListAuditLogsForResource(context.Background(), tenantID, resource, resourceID, 100)
	if err != nil {
		t.Fatalf("read audit timeline: %v", err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Action+"|"+row.Result)
	}
	return out
}

// Fault class 3 (doc/develop/430 §7.1): a published case whose previous engine
// document could not be disabled must show the post-commit debt, and the debt
// must clear only after the existing publish cleanup sweep settles the attempt.
func TestKnowledgeLifecycleDetailShowsPublishDebtUntilCleanupSettles(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = true
	result := fixture.publish(t)
	if !result.OldCleanupPending {
		t.Fatal("fixture must leave old_cleanup_pending debt")
	}
	seeded := seedLifecycleCase(t, fixture.svc, fixture.tenant.ID,
		model.LifecycleAssetTypeLogicalDocument, fixture.logical.ID,
		model.ChangeTypeUpdate, model.CaseStatePublished, func(item *model.KnowledgeChangeCase) {
			item.TargetVersionID = fixture.next.ID
			item.TargetVersionLabel = "v2"
			item.PublishAttemptID = result.PublishAttemptID
		})
	if err := fixture.svc.RecordAudit(fixture.ctx, &model.AuditLog{
		TenantID: fixture.tenant.ID, UserID: "admin", Action: "knowledge_change_case.publish",
		Resource: "knowledge-change-case", ResourceID: seeded.ID, Result: "SUCCESS", DetailJSON: "{}",
	}); err != nil {
		t.Fatalf("record audit: %v", err)
	}

	detail, err := fixture.svc.GetKnowledgeChangeCaseDetail(fixture.ctx, fixture.tenant.ID, seeded.ID)
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	if detail.Case == nil || detail.Case.ID != seeded.ID {
		t.Fatalf("detail case = %+v", detail.Case)
	}
	if detail.PublishDebt == nil || !detail.PublishDebt.DebtPending {
		t.Fatalf("expected pending publish debt, got %+v", detail.PublishDebt)
	}
	if detail.PublishDebt.EnginePhase != model.VersionPublishStepOldCleanupPending {
		t.Fatalf("debt engine phase = %q", detail.PublishDebt.EnginePhase)
	}
	if detail.PublishDebt.AttemptID != result.PublishAttemptID {
		t.Fatalf("debt attempt = %q, want %q", detail.PublishDebt.AttemptID, result.PublishAttemptID)
	}
	if detail.TimelineStatus != LifecycleDetailSectionAvailable || len(detail.Timeline) == 0 {
		t.Fatalf("timeline must show the case audit rows: status=%q rows=%d", detail.TimelineStatus, len(detail.Timeline))
	}
	if detail.ControlsStatus != LifecycleDetailSectionEmpty || len(detail.Controls) != 0 {
		t.Fatalf("a published logical document without a retirement control must be empty: %q %d", detail.ControlsStatus, len(detail.Controls))
	}

	fixture.engine.failDisable[fixture.old.RAGFlowDocumentID] = false
	if err := fixture.svc.ProcessVersionPublishCleanup(fixture.ctx, 10); err != nil {
		t.Fatalf("cleanup sweep: %v", err)
	}
	settled, err := fixture.svc.GetKnowledgeChangeCaseDetail(fixture.ctx, fixture.tenant.ID, seeded.ID)
	if err != nil {
		t.Fatalf("detail after cleanup: %v", err)
	}
	if settled.PublishDebt == nil || settled.PublishDebt.DebtPending {
		t.Fatalf("debt must clear after the cleanup sweep: %+v", settled.PublishDebt)
	}
	if settled.PublishDebt.EnginePhase != model.VersionPublishStepOldDisabled {
		t.Fatalf("settled engine phase = %q", settled.PublishDebt.EnginePhase)
	}
}

// Fault class 2 (doc/develop/430 §7.1): a failed publish keeps the case in
// publish_pending, records the error and the publish attempt, and a retry bumps
// the attempt count without losing the earlier evidence or changing state.
func TestKnowledgeLifecyclePublishFailureStaysPublishPendingWithEvidence(t *testing.T) {
	fixture := createPublishEngineFixture(t)
	seeded := seedLifecycleCase(t, fixture.svc, fixture.tenant.ID,
		model.LifecycleAssetTypeLogicalDocument, fixture.logical.ID,
		model.ChangeTypeUpdate, model.CaseStatePublishPending, func(item *model.KnowledgeChangeCase) {
			item.TargetVersionID = fixture.next.ID
			item.TargetVersionLabel = "v2"
		})
	fixture.engine.status[fixture.next.RAGFlowDocumentID] = "0"
	fixture.engine.failEnable[fixture.next.RAGFlowDocumentID] = true

	if _, err := fixture.svc.ExecuteKnowledgeChangePublish(fixture.ctx, fixture.tenant.ID, "admin", seeded.ID, seeded.RowVersion, "ship the new revision"); err == nil {
		t.Fatal("expected publish to fail when the engine refuses to enable the target")
	}
	failed, err := fixture.svc.Store.GetChangeCase(fixture.ctx, fixture.tenant.ID, seeded.ID)
	if err != nil || failed == nil {
		t.Fatalf("reload case: %v", err)
	}
	if failed.State != model.CaseStatePublishPending {
		t.Fatalf("state = %q, want publish_pending", failed.State)
	}
	if failed.AttemptCount != 1 || failed.LastError == "" {
		t.Fatalf("failure evidence missing: attempts=%d last_error=%q", failed.AttemptCount, failed.LastError)
	}
	if failed.RowVersion != 2 {
		t.Fatalf("row_version = %d, want 2", failed.RowVersion)
	}
	if failed.PublishAttemptID == "" {
		t.Fatal("the failed publish must link the publish attempt it created")
	}
	firstAttempt := failed.PublishAttemptID

	actions := auditActions(t, fixture.svc, fixture.tenant.ID, "knowledge-change-case", seeded.ID)
	if len(actions) == 0 {
		t.Fatal("publish failure must be audited")
	}
	// A retry without touching row_version is a stale conflict, not a silent drop.
	if _, err := fixture.svc.ExecuteKnowledgeChangePublish(fixture.ctx, fixture.tenant.ID, "admin", seeded.ID, seeded.RowVersion, "retry"); err == nil {
		t.Fatal("stale row_version retry must be refused")
	}
	if _, err := fixture.svc.ExecuteKnowledgeChangePublish(fixture.ctx, fixture.tenant.ID, "admin", seeded.ID, failed.RowVersion, "retry"); err == nil {
		t.Fatal("expected the retry to fail again while the engine refuses")
	}
	second, err := fixture.svc.Store.GetChangeCase(fixture.ctx, fixture.tenant.ID, seeded.ID)
	if err != nil || second == nil {
		t.Fatalf("reload after retry: %v", err)
	}
	if second.State != model.CaseStatePublishPending || second.AttemptCount != 2 {
		t.Fatalf("retry must keep publish_pending and bump attempts: state=%q attempts=%d", second.State, second.AttemptCount)
	}
	if second.PublishAttemptID == "" || second.PublishAttemptID == firstAttempt {
		// Either a new attempt replaces the link or the same open attempt is
		// re-linked; what is forbidden is losing the link.
		if second.PublishAttemptID == "" {
			t.Fatal("retry lost the publish attempt link")
		}
	}
}

// Fault classes 4, 5, 6 (doc/develop/430 §7.1) plus the restore cross-check
// (§7.2): interrupted retirement cleanup is reclaimed idempotently, duplicate
// retirement clicks reuse the case and its single control, concurrent writes
// get 41180 with an audited conflict, and a restored snapshot's stale
// `verified` cleanup mark is re-verified against the engine.
func TestKnowledgeLifecycleRetirementFaultsAndRestoreReverification(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "fault-ds")
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.svc.Store.GetDatasetLink(ctx, f.tenantID, ds.ID)
	if err != nil || link == nil {
		t.Fatalf("dataset link missing: %v", err)
	}
	if _, err := f.svc.IndexAssetDependencies(ctx, f.tenantID); err != nil {
		t.Fatal(err)
	}

	retireInput := knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID,
		SourceEventID: "evt-retire-1", IdempotencyKey: "retire-click-1",
	}
	retire, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, retireInput)
	if err != nil {
		t.Fatal(err)
	}
	if retire.State != model.CaseStateRetirementPending || retire.RetirementRequestID == "" {
		t.Fatalf("unexpected retirement case: %+v", retire)
	}
	// Duplicate click with the same idempotency key: same case, same single
	// control, no second block sequence.
	replay, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, retireInput)
	if err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	if replay.ID != retire.ID || replay.RetirementRequestID != retire.RetirementRequestID {
		t.Fatalf("replay changed the retirement identity: %+v vs %+v", replay, retire)
	}
	controls, err := f.svc.Store.ListRetrievalControlsByAsset(ctx, f.tenantID, model.LifecycleAssetTypeDataset, ds.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(controls) != 1 {
		t.Fatalf("duplicate retirement click created %d controls, want 1", len(controls))
	}
	// A second request without an idempotency key is refused by the open-case
	// unique constraint instead of starting a parallel retirement.
	if _, err := f.svc.StartKnowledgeChangeRetirement(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, SourceEventID: "evt-retire-2",
	}); err == nil {
		t.Fatal("a second open retirement for the same asset must be refused")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41195 {
		t.Fatalf("expected 41195, got %v", err)
	}

	// Fault 4: engine cleanup fails on the first pass. The case must stay
	// retirement_pending, confirm must be refused, and the failure is audited.
	baseClient := f.svc.RAGFlow
	failing := &failingListDocumentsClient{Client: baseClient, failingDatasetID: link.RAGFlowDatasetID}
	f.svc.RAGFlow = failing
	if processed, err := f.svc.ReconcilePendingKnowledgeRetirements(ctx, f.tenantID); err != nil || processed != 1 {
		t.Fatalf("reconcile failed pass: processed=%d err=%v", processed, err)
	}
	failedControl, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || failedControl == nil {
		t.Fatalf("reload control: %v", err)
	}
	if failedControl.CleanupState != model.CleanupFailed || failedControl.CleanupAttempts != 1 || failedControl.CleanupError == "" {
		t.Fatalf("cleanup failure not recorded: %+v", failedControl)
	}
	if _, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, retire.RowVersion); err == nil {
		t.Fatal("confirm must be refused while cleanup is failed")
	}
	if got := auditActions(t, f.svc, f.tenantID, "knowledge-change-case", retire.ID); !containsAudit(got, "knowledge_change_case.cleanup_attempt|FAILED") {
		t.Fatalf("cleanup failure must be audited: %v", got)
	}

	// Restart/retry pass with a healthy engine verifies cleanup; confirm is
	// still an explicit decision, not an automatic transition.
	f.svc.RAGFlow = baseClient
	if processed, err := f.svc.ReconcilePendingKnowledgeRetirements(ctx, f.tenantID); err != nil || processed != 1 {
		t.Fatalf("reconcile healthy pass: processed=%d err=%v", processed, err)
	}
	verified, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || verified == nil {
		t.Fatalf("reload verified control: %v", err)
	}
	if verified.CleanupState != model.CleanupVerified || verified.CleanupAttempts != 2 || verified.CleanupError != "" {
		t.Fatalf("verified control unexpected: %+v", verified)
	}
	if got := auditActions(t, f.svc, f.tenantID, "knowledge-change-case", retire.ID); !containsAudit(got, "knowledge_change_case.cleanup_attempt|SUCCESS") {
		t.Fatalf("cleanup success must be audited: %v", got)
	}

	// Restore cross-check (§7.2): the database still says verified, but the
	// engine no longer agrees. Reverify must not trust the stale mark.
	f.svc.RAGFlow = failing
	if processed, err := f.svc.ReverifyBlockedKnowledgeRetirementsForTenant(ctx, f.tenantID); err != nil || processed != 1 {
		t.Fatalf("reverify: processed=%d err=%v", processed, err)
	}
	reverified, err := f.svc.Store.GetRetrievalControl(ctx, f.tenantID, retire.RetirementRequestID)
	if err != nil || reverified == nil {
		t.Fatalf("reload reverified control: %v", err)
	}
	if reverified.CleanupState != model.CleanupFailed || reverified.CleanupAttempts != 3 {
		t.Fatalf("stale verified mark must be re-verified against the engine: %+v", reverified)
	}
	current, err := f.svc.Store.GetChangeCase(ctx, f.tenantID, retire.ID)
	if err != nil || current == nil {
		t.Fatalf("reload case: %v", err)
	}
	if _, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, current.RowVersion); err == nil {
		t.Fatal("confirm must be refused after reverify found the engine disagreeing")
	}
	if got := auditActions(t, f.svc, f.tenantID, "knowledge-change-case", retire.ID); !containsAudit(got, "knowledge_change_case.cleanup_attempt|FAILED") {
		t.Fatalf("reverify failure must be audited: %v", got)
	}

	// Manual cleanup retry after the reverify failure succeeds and is audited
	// with the retry trigger.
	f.svc.RAGFlow = baseClient
	retried, err := f.svc.RetryKnowledgeRetirementCleanup(ctx, f.tenantID, f.adminID, retire.ID)
	if err != nil {
		t.Fatalf("cleanup retry: %v", err)
	}
	if retried.CleanupState != model.CleanupVerified || retried.CleanupAttempts != 4 {
		t.Fatalf("retried control unexpected: %+v", retried)
	}
	current, err = f.svc.Store.GetChangeCase(ctx, f.tenantID, retire.ID)
	if err != nil || current == nil {
		t.Fatalf("reload case before confirm: %v", err)
	}
	confirmed, err := f.svc.ConfirmKnowledgeRetirement(ctx, f.tenantID, f.adminID, retire.ID, current.RowVersion)
	if err != nil {
		t.Fatalf("confirm after verified cleanup: %v", err)
	}
	if confirmed.State != model.CaseStateRetired {
		t.Fatalf("confirmed state = %q", confirmed.State)
	}
	// A retry after retirement is closed must not re-open or re-run anything.
	if _, err := f.svc.RetryKnowledgeRetirementCleanup(ctx, f.tenantID, f.adminID, retire.ID); err == nil {
		t.Fatal("cleanup retry on a retired case must be refused")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41195 {
		t.Fatalf("expected 41195 for retired case retry, got %v", err)
	}
}

// Fault class 6: two admins acting on the same row_version — the second gets
// 41180, the case state does not change, and the rejected attempt is audited.
func TestKnowledgeLifecycleConcurrentAdminsConflictAudited(t *testing.T) {
	f := newGovernanceTestFixture(t)
	ctx := context.Background()
	ds, err := f.svc.CreateDatasetWithActor(ctx, f.tenantID, f.adminID, "conflict-ds")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.IndexAssetDependencies(ctx, f.tenantID); err != nil {
		t.Fatal(err)
	}
	created, err := f.svc.OpenKnowledgeChangeCase(ctx, f.tenantID, f.adminID, knowledgeLifecycleCaseInput{
		AssetType: model.LifecycleAssetTypeDataset, AssetID: ds.ID, ChangeType: model.ChangeTypeUpdate,
		IdempotencyKey: "conflict-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, created.RowVersion)
	if err != nil {
		t.Fatalf("first analyze: %v", err)
	}
	if first.RowVersion != created.RowVersion+1 {
		t.Fatalf("row_version after first analyze = %d, want %d", first.RowVersion, created.RowVersion+1)
	}
	if _, err := f.svc.AnalyzeKnowledgeChangeCase(ctx, f.tenantID, f.adminID, created.ID, created.RowVersion); err == nil {
		t.Fatal("second concurrent analyze must be refused")
	} else if hErr, ok := err.(*httperr.Error); !ok || hErr.Code != 41180 {
		t.Fatalf("expected 41180, got %v", err)
	}
	after, err := f.svc.Store.GetChangeCase(ctx, f.tenantID, created.ID)
	if err != nil || after == nil {
		t.Fatalf("reload case: %v", err)
	}
	if after.State != model.CaseStateImpactPending || after.RowVersion != first.RowVersion || after.AnalysisSeq != 1 {
		t.Fatalf("rejected concurrent write changed the case: %+v", after)
	}
	got := auditActions(t, f.svc, f.tenantID, "knowledge-change-case", created.ID)
	if !containsAudit(got, "knowledge_change_case.analyze|CONFLICT") {
		t.Fatalf("rejected concurrent attempt must be audited as CONFLICT: %v", got)
	}
}

func containsAudit(rows []string, want string) bool {
	for _, row := range rows {
		if row == want || strings.HasPrefix(row, want) {
			return true
		}
	}
	return false
}

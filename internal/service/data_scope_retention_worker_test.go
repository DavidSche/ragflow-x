package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestDataScopeFactCleanupScheduleAndConfig(t *testing.T) {
	svc, _, _, _ := newDataScopeKernel(t)
	ctx := context.Background()

	svc.SetDataScopePolicy(config.DataScope{FactCleanupEnabled: false})
	if queued, err := svc.ScheduleDataScopeFactCleanup(ctx, ""); err != nil || queued {
		t.Fatalf("disabled schedule = queued %v err %v, want false nil", queued, err)
	}
	summary, err := svc.RunDataScopeFactCleanup(ctx)
	if err != nil || summary == nil || summary.Enabled || summary.Tenants != 0 {
		t.Fatalf("disabled cleanup = %+v, %v", summary, err)
	}

	svc.SetupWorker(DefaultWorkerConfig())
	svc.SetupDataScopeFactCleanup(config.DataScope{FactCleanupEnabled: true, FactCleanupIntervalSec: 1})
	queued, err := svc.ScheduleDataScopeFactCleanup(ctx, "")
	if err != nil || !queued {
		t.Fatalf("first schedule = queued %v err %v, want true nil", queued, err)
	}
	queuedAgain, err := svc.ScheduleDataScopeFactCleanup(ctx, "")
	if err != nil || queuedAgain {
		t.Fatalf("duplicate schedule = queued %v err %v, want false nil", queuedAgain, err)
	}
	active, err := svc.Store.CountActiveJobsExcept(ctx, model.JobKindDataScopeFactCleanup, SystemTenantID, "")
	if err != nil || active != 1 {
		t.Fatalf("active cleanup jobs = %d, %v; want 1", active, err)
	}
	if got := svc.dataScopeFactCleanupInterval(); got != time.Second {
		t.Fatalf("fact cleanup interval = %v, want 1s", got)
	}

	svc.SetDataScopePolicy(config.DataScope{FactCleanupEnabled: false})
	summary, err = svc.RunDataScopeFactCleanup(ctx)
	if err != nil || summary == nil || summary.Enabled {
		t.Fatalf("re-disabled cleanup = %+v, %v", summary, err)
	}
}

// ScenarioID: SC-DS-26, SC-DS-31
// The recurring cleanup removes expired grant facts per active tenant, writes
// an immutable expired_purged audit event with a version bump, skips tenants
// without a DataScope state, and never needs evaluation to wait for cleanup:
// expired grants are already denied before the job runs.
func TestDataScopeFactCleanupPurgesExpiredGrantsWithAudit(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-cleanup-user", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, user.ID, "approver-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	exp := now.Add(24 * time.Hour)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-cleanup", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, user.ID, ap, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-cleanup", model.DataScopeEffectAllow)
	req.ExpiresAt = &exp
	g, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateTenant(ctx, "data-scope-cleanup-idle"); err != nil {
		t.Fatal(err)
	}
	// Advance the service clock past expiry. Evaluation already denies the
	// grant at expires_at even before the cleanup job runs.
	svc.dataScopeNow = func() time.Time { return exp.Add(time.Minute) }
	evalDS := svc.DataScope()
	res, err := evalDS.Evaluate(ctx, DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset,
		ResourceID: "ds-cleanup", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-cleanup"},
	})
	if err != nil || res.Allowed || res.ReasonCode != model.DataScopeReasonExpired {
		t.Fatalf("evaluation before cleanup = %+v, %v; want expired deny", res, err)
	}

	svc.SetupWorker(DefaultWorkerConfig())
	svc.SetupDataScopeFactCleanup(config.DataScope{FactCleanupEnabled: true, FactCleanupIntervalSec: 3600})
	summary, err := svc.RunDataScopeFactCleanup(ctx)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !summary.Enabled || summary.Tenants != 3 || summary.Active != 1 || summary.Skipped != 2 || summary.Purged != 1 || summary.Failed != 0 {
		t.Fatalf("cleanup summary = %+v, want tenants=3 active=1 skipped=2 purged=1 (system + idle tenant skipped)", summary)
	}
	if got, _ := svc.Store.GetDataScopeGrantByID(ctx, tenantID, g.ID); got != nil {
		t.Fatalf("expired grant still present after cleanup: %+v", got)
	}
	ev, err := svc.Store.LatestDataScopeAuditEvent(ctx, tenantID)
	if err != nil || ev == nil || ev.EventType != "data_scope.expired_purged" || ev.ActorID != "system" || ev.AggregateID != g.ID {
		t.Fatalf("purge audit event = %+v, %v", ev, err)
	}
	after, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if after.PolicyVersion != ev.NewPolicyVersion || ev.NewPolicyVersion != ev.OldPolicyVersion+1 {
		t.Fatalf("policy version after cleanup = %+v, audit = %+v", after, ev)
	}
	// A second pass is a no-op: no expired facts remain and active tenants are
	// still counted while idle tenants stay skipped.
	summary, err = svc.RunDataScopeFactCleanup(ctx)
	if err != nil || summary.Active != 1 || summary.Skipped != 2 || summary.Purged != 0 {
		t.Fatalf("second cleanup = %+v, %v; want purged=0", summary, err)
	}
}

// The worker re-arms the next durable run after a successful pass so a crash
// resumes the cadence instead of ending cleanup permanently.
func TestDataScopeFactCleanupWorkerReschedules(t *testing.T) {
	svc, _, _, _ := newDataScopeKernel(t)
	ctx := context.Background()
	svc.SetupWorker(DefaultWorkerConfig())
	svc.SetupDataScopeFactCleanup(config.DataScope{FactCleanupEnabled: true, FactCleanupIntervalSec: 3600})
	worker := &dataScopeFactCleanupWorker{svc: svc}
	if worker.Kind() != model.JobKindDataScopeFactCleanup {
		t.Fatalf("worker kind = %q", worker.Kind())
	}
	if err := worker.Run(ctx, &model.Job{ID: "cleanup-running-job"}); err != nil {
		t.Fatalf("worker run: %v", err)
	}
	active, err := svc.Store.CountActiveJobsExcept(ctx, model.JobKindDataScopeFactCleanup, SystemTenantID, "")
	if err != nil || active != 1 {
		t.Fatalf("rescheduled cleanup jobs = %d, %v; want 1", active, err)
	}
}

// ScenarioID: SC-DS-31
// Purging an expired grant fact must not break historical reconstruction: the
// audit chain carries the full grant snapshot and the purge's BeforeJSON, so a
// decision at the pre-purge version still allows while the version after purge
// denies even when evaluated at an earlier asOf instant.
func TestDataScopeFactCleanupReplayPreservesHistoryAfterFactDeletion(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-replay-purge", Password: "secret123", Role: model.RoleBusinessUser})
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, user.ID, "approver-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	exp := now.Add(24 * time.Hour)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-replay-purge", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, user.ID, ap, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-replay-purge", model.DataScopeEffectAllow)
	req.ExpiresAt = &exp
	g, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	beforeCleanup, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	grantVersion := beforeCleanup.PolicyVersion

	svc.dataScopeNow = func() time.Time { return exp.Add(time.Minute) }
	svc.SetupWorker(DefaultWorkerConfig())
	svc.SetupDataScopeFactCleanup(config.DataScope{FactCleanupEnabled: true, FactCleanupIntervalSec: 3600})
	summary, err := svc.RunDataScopeFactCleanup(ctx)
	if err != nil || summary.Purged != 1 {
		t.Fatalf("cleanup = %+v, %v", summary, err)
	}
	if got, _ := svc.Store.GetDataScopeGrantByID(ctx, tenantID, g.ID); got != nil {
		t.Fatalf("expired grant fact still present: %+v", got)
	}
	afterPurge, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	purgeVersion := afterPurge.PolicyVersion
	if purgeVersion != grantVersion+1 {
		t.Fatalf("purge version = %d, want %d", purgeVersion, grantVersion+1)
	}

	evalReq := DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset,
		ResourceID: "ds-replay-purge", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-replay-purge"},
	}
	// Evaluate at a still-valid asOf instant: the old version allowed, the
	// post-purge version no longer has the fact even though asOf is before expiry.
	replayBefore, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, grantVersion, evalReq, now)
	if err != nil || !replayBefore.Allowed || replayBefore.MatchedAllowID != g.ID {
		t.Fatalf("pre-purge replay = %+v, %v", replayBefore, err)
	}
	replayAfter, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, purgeVersion, evalReq, now)
	if err != nil || replayAfter.Allowed || replayAfter.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("post-purge replay = %+v, %v", replayAfter, err)
	}
	if replayBefore.Reconstructed != true || replayAfter.Reconstructed != true {
		t.Fatalf("replay flags = %v/%v", replayBefore.Reconstructed, replayAfter.Reconstructed)
	}
}

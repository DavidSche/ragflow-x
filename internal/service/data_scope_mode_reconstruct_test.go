package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func dsEvalDataset(tenantID, userID, datasetID string) DataScopeEvaluateRequest {
	return DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: userID, ResourceType: model.DataScopeResourceDataset, ResourceID: datasetID,
		Selectors: map[string]string{model.DataScopeSelectorTenant: tenantID, model.DataScopeSelectorDataset: datasetID},
	}
}

func dsWaitAlert(t *testing.T, ch <-chan notify.Event, typ string) notify.Event {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == typ {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for data-scope alert %q", typ)
		}
	}
}

func dsInstallAlertHub(t *testing.T) <-chan notify.Event {
	t.Helper()
	events := make(chan notify.Event, 32)
	hub := notify.NewHubWithNotifiers([]notify.Notifier{testNotifierFunc(func(_ context.Context, event notify.Event) error {
		select {
		case events <- event:
		default:
		}
		return nil
	})}, 0)
	hub.SetSink(nil)
	notify.Set(hub)
	t.Cleanup(func() {
		hub.Shutdown()
		notify.Set(nil)
	})
	return events
}

// ScenarioID: SC-DS-27
func TestDataScopeRestrictedModeEmergencyAndDiagnostics(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-rm-user", Password: "secret123", Role: "business_user"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-rm-ap", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, user.ID, approver.ID)
	events := dsInstallAlertHub(t)

	// Pre-activation diagnostics are explicit before activation.
	otherTenant, err := svc.CreateTenant(ctx, "data-scope-unactivated")
	if err != nil {
		t.Fatal(err)
	}
	preDiag, err := ds.GetDiagnostics(ctx, otherTenant.ID)
	if err != nil || preDiag.Activated || !preDiag.PreActivation || preDiag.EffectiveMode != "pre_activation" || preDiag.PreActivationWarning == "" {
		t.Fatalf("pre-activation diagnostics = %+v, %v", preDiag, err)
	}

	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	grant, err := ds.GrantDataScope(ctx, grantReq(tenantID, user.ID, ap, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow))
	if err != nil {
		t.Fatal(err)
	}
	res, err := ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-1"))
	if err != nil || !res.Allowed || res.MatchedAllowID != grant.ID {
		t.Fatalf("baseline allow = %+v, %v", res, err)
	}

	// Entering restricted mode requires a reason and optimistic policy version.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if _, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: " "}); err == nil {
		t.Fatalf("empty restricted reason must be rejected")
	}
	stale := state.PolicyVersion + 5
	if _, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "incident-secret-token", ExpectedPolicyVersion: &stale}); dsErrCode(err) != httperr.CodeDataScopePolicyStale {
		t.Fatalf("stale enter = %v, want 41302", err)
	}
	expected := state.PolicyVersion
	restricted, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "incident-secret-token", ExpectedPolicyVersion: &expected})
	if err != nil {
		t.Fatal(err)
	}
	if restricted.Mode != model.DataScopeModeRestricted || restricted.PolicyVersion != state.PolicyVersion+1 || restricted.RestrictedAt == nil {
		t.Fatalf("restricted state = %+v", restricted)
	}
	// Idempotent re-entry does not bump version or mint another audit row.
	same, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "retry"})
	if err != nil || same.PolicyVersion != restricted.PolicyVersion {
		t.Fatalf("idempotent enter = %+v, %v", same, err)
	}
	last, _ := svc.Store.LatestDataScopeAuditEvent(ctx, tenantID)
	if last == nil || last.EventType != "data_scope.restricted_mode_entered" || last.OldPolicyVersion != state.PolicyVersion || last.NewPolicyVersion != restricted.PolicyVersion || last.BeforeJSON == "{}" {
		t.Fatalf("restricted audit event = %+v", last)
	}
	alert := dsWaitAlert(t, events, "data_scope.restricted_mode.entered")
	if alert.Severity != "critical" || alert.TenantID != tenantID || alert.ObjectType != "data-scope" || alert.Action != "restricted" {
		t.Fatalf("restricted alert = %+v", alert)
	}

	// Restricted mode denies affected business, invalidates projections and
	// diagnostics expose no free-text reason/content.
	res, err = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-1"))
	if err != nil || res.Allowed || res.ReasonCode != model.DataScopeReasonRestrictedMode || res.Explanation["mode"] != model.DataScopeModeRestricted {
		t.Fatalf("restricted evaluation = %+v, %v", res, err)
	}
	if _, err := svc.authorizationProjectionBoundary(ctx, tenantID, user.ID, "", []string{"ds-1"}, restricted, []DataScopeSubjectRef{{Type: model.DataScopeSubjectUser, ID: user.ID}}, now, map[string]string{}); dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("projection boundary under restricted mode = %v, want 41314", err)
	}
	diag, err := ds.GetDiagnostics(ctx, tenantID)
	if err != nil || !diag.Restricted || diag.EffectiveMode != model.DataScopeModeRestricted || diag.PersistedMode != model.DataScopeModeRestricted ||
		!diag.RestrictedReasonPresent || !diag.NoBusinessContent || diag.RestrictedAt == nil {
		t.Fatalf("restricted diagnostics = %+v, %v", diag, err)
	}
	encoded, _ := json.Marshal(diag)
	if strings.Contains(string(encoded), "incident-secret-token") {
		t.Fatalf("diagnostics leaked free-text reason: %s", encoded)
	}

	// Recovery requires precheck evidence; missing evidence fails. Exit bumps
	// version, audits, alerts and restores enforcement.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if _, err := ds.ExitRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "recovered"}); err == nil {
		t.Fatalf("exit without precheck evidence must be rejected")
	}
	expected = state.PolicyVersion
	recovered, err := ds.ExitRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "recovered", PrecheckEvidence: "security regression suite #77 green", ExpectedPolicyVersion: &expected})
	if err != nil || recovered.Mode != model.DataScopeModeEnforcing || recovered.PolicyVersion != state.PolicyVersion+1 || recovered.RestrictedAt != nil {
		t.Fatalf("recovered state = %+v, %v", recovered, err)
	}
	last, _ = svc.Store.LatestDataScopeAuditEvent(ctx, tenantID)
	if last == nil || last.EventType != "data_scope.restricted_mode_exited" || last.OldPolicyVersion != state.PolicyVersion || last.NewPolicyVersion != recovered.PolicyVersion {
		t.Fatalf("restricted exit audit = %+v", last)
	}
	alert = dsWaitAlert(t, events, "data_scope.restricted_mode.exited")
	if alert.Severity != "info" || alert.Fields["precheck_evidence"] == "" {
		t.Fatalf("restricted exit alert = %+v", alert)
	}
	res, err = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-1"))
	if err != nil || !res.Allowed || res.ReasonCode != model.DataScopeReasonAllowed {
		t.Fatalf("post-recovery evaluation = %+v, %v", res, err)
	}

	// Emergency exceptions: cross-object approval is refused; approval missing
	// fails closed; approved in-scope exception overrides a no-allow default,
	// but a later explicit deny still wins and expiry auto-restores enforcing.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-2", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: "missing-approval-id", Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}); dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("missing approval emergency = %v, want 41310", err)
	}
	passAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, DataScopePassthroughExceptionObjectID("ds-2", "ag-x"))
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-2", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: passAP, Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}); dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("cross-object emergency approval = %v, want 41310", err)
	}
	wrongScopeAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-other"))
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-2", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: wrongScopeAP, Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}); dsErrCode(err) != httperr.CodeDataScopeExceptionScopeMismatch {
		t.Fatalf("wrong-scope emergency approval = %v, want 41313", err)
	}
	emAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-2"))
	em, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-2", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: emAP, Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	alert = dsWaitAlert(t, events, "data_scope.emergency_exception.created")
	if alert.Severity != "critical" || alert.Fields["scope_type"] != model.DataScopeSelectorDataset || alert.Fields["scope_id"] != "ds-2" {
		t.Fatalf("emergency alert = %+v", alert)
	}
	res, err = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-2"))
	if err != nil || !res.Allowed || res.ReasonCode != model.DataScopeReasonEmergencyException || res.Explanation["mode"] != model.DataScopeModeEmergencyException || res.Explanation["emergency_exception_id"] != em.ID {
		t.Fatalf("emergency evaluation = %+v, %v", res, err)
	}
	diag, err = ds.GetDiagnostics(ctx, tenantID)
	if err != nil || diag.EffectiveMode != model.DataScopeModeEmergencyException || len(diag.ActiveEmergencyExceptions) != 1 {
		t.Fatalf("emergency diagnostics = %+v, %v", diag, err)
	}

	// R4: explicit deny added while an exception is active still wins.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	em3AP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-3"))
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-3", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: em3AP, Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}); err != nil {
		t.Fatal(err)
	}
	dsWaitAlert(t, events, "data_scope.emergency_exception.created")
	res, _ = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-3"))
	if !res.Allowed || res.ReasonCode != model.DataScopeReasonEmergencyException {
		t.Fatalf("ds-3 emergency allow = %+v", res)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	denyKey := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-3", model.DataScopeEffectDeny)
	denyAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, denyKey)
	deny, err := ds.GrantDataScope(ctx, grantReq(tenantID, user.ID, denyAP, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-3", model.DataScopeEffectDeny))
	if err != nil {
		t.Fatal(err)
	}
	res, _ = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-3"))
	if res.Allowed || res.ReasonCode != model.DataScopeReasonExplicitDeny || res.WinningDenyID != deny.ID {
		t.Fatalf("explicit deny must beat emergency exception: %+v", res)
	}

	// Expiry restores enforcing automatically without a cleanup job or version bump.
	stateBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	ds.Now = func() time.Time { return now.Add(2 * time.Hour) }
	res, err = ds.Evaluate(ctx, dsEvalDataset(tenantID, user.ID, "ds-2"))
	if err != nil || res.Allowed || res.ReasonCode != model.DataScopeReasonNoAllow || res.Explanation["mode"] != model.DataScopeModeEnforcing {
		t.Fatalf("expired emergency must auto-restore enforcing: %+v, %v", res, err)
	}
	diag, err = ds.GetDiagnostics(ctx, tenantID)
	if err != nil || diag.EffectiveMode != model.DataScopeModeEnforcing || len(diag.ActiveEmergencyExceptions) != 0 {
		t.Fatalf("post-expiry diagnostics = %+v, %v", diag, err)
	}
	stateAfter, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if stateAfter.PolicyVersion != stateBefore.PolicyVersion {
		t.Fatalf("emergency expiry must not need a version bump: %d -> %d", stateBefore.PolicyVersion, stateAfter.PolicyVersion)
	}
}

// ScenarioID: SC-DS-31
func TestDataScopeDecisionRebuildAtPolicyVersion(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-rb-user", Password: "secret123", Role: "business_user"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-rb-ap", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, user.ID, approver.ID)

	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	key1 := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)
	ap1 := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key1)
	g1, err := ds.GrantDataScope(ctx, grantReq(tenantID, user.ID, ap1, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow))
	if err != nil {
		t.Fatal(err)
	}
	evalV2 := dsEvalDataset(tenantID, user.ID, "ds-1")
	resV2, err := ds.Evaluate(ctx, evalV2)
	if err != nil || !resV2.Allowed || resV2.PolicyVersion != 2 || resV2.MatchedAllowID != g1.ID {
		t.Fatalf("v2 evaluate = %+v, %v", resV2, err)
	}
	// The persisted decision explanation carries subjects/selectors/mode and
	// ACL version/digest/status reference (DS-31).
	stored, err := ds.ExplainDataScopeDecision(ctx, tenantID, resV2.RequestID, true)
	if err != nil || stored == nil {
		t.Fatalf("stored decision = %+v, %v", stored, err)
	}
	for _, token := range []string{`"subjects"`, `"selectors"`, `"mode":"enforcing"`, `"policy_version":2`, `"acl_reference"`, `"status":"missing"`, `"matched_allow"`} {
		if !strings.Contains(stored.ExplanationJSON, token) {
			t.Fatalf("stored explanation missing %s: %s", token, stored.ExplanationJSON)
		}
	}

	// Rebuild v2 while the fact exists.
	rebuild, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 2, evalV2, now)
	if err != nil || !rebuild.Allowed || rebuild.ReasonCode != model.DataScopeReasonAllowed || rebuild.MatchedAllowID != g1.ID || !rebuild.Reconstructed || rebuild.PolicyVersion != 2 {
		t.Fatalf("rebuild v2 = %+v, %v", rebuild, err)
	}
	if rebuild.Explanation["mode"] != model.DataScopeModeEnforcing || rebuild.Explanation["subjects"] == nil || rebuild.Explanation["selectors"] == nil {
		t.Fatalf("rebuild v2 explanation = %+v", rebuild.Explanation)
	}

	// Revoke the allow at v2 -> v3. Live evaluation denies, but v2 remains
	// explainable from audit snapshots and v3 reflects revocation.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	revokeAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, g1.ID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{TenantID: tenantID, ActorID: user.ID, GrantID: g1.ID, Reason: "rotate", ApprovalID: revokeAP, ExpectedPolicyVersion: &state.PolicyVersion}); err != nil {
		t.Fatal(err)
	}
	resV3, err := ds.Evaluate(ctx, evalV2)
	if err != nil || resV3.Allowed || resV3.ReasonCode != model.DataScopeReasonNoAllow || resV3.PolicyVersion != 3 {
		t.Fatalf("v3 live evaluate = %+v, %v", resV3, err)
	}
	rebuildV2AfterRevoke, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 2, evalV2, now)
	if err != nil || !rebuildV2AfterRevoke.Allowed || rebuildV2AfterRevoke.MatchedAllowID != g1.ID {
		t.Fatalf("v2 rebuild after revoke = %+v, %v", rebuildV2AfterRevoke, err)
	}
	rebuildV3, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 3, evalV2, now)
	if err != nil || rebuildV3.Allowed || rebuildV3.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("v3 rebuild after revoke = %+v, %v", rebuildV3, err)
	}
	// Stored decision row for v2 still references old policy version and grant.
	if stored.ActorID != user.ID || stored.ResourceID != "ds-1" || stored.Decision != "allow" {
		t.Fatalf("stored decision identity = %+v", stored)
	}

	// Expired grant purge at v5: v4 (before purge) remains rebuildable; expiry
	// is still evaluated at asOf; v5 shows purged state.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	exp := now.Add(time.Hour)
	key2 := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-2", model.DataScopeEffectAllow)
	ap2 := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key2)
	req2 := grantReq(tenantID, user.ID, ap2, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-2", model.DataScopeEffectAllow)
	req2.ExpiresAt = &exp
	g2, err := ds.GrantDataScope(ctx, req2)
	if err != nil {
		t.Fatal(err)
	}
	ds.Now = func() time.Time { return now.Add(2 * time.Hour) }
	purged, err := ds.PurgeExpiredDataScopeFacts(ctx, tenantID)
	if err != nil || purged != 1 {
		t.Fatalf("purge expired = %d, %v", purged, err)
	}
	evalDs2 := dsEvalDataset(tenantID, user.ID, "ds-2")
	rb4, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 4, evalDs2, now.Add(30*time.Minute))
	if err != nil || !rb4.Allowed || rb4.MatchedAllowID != g2.ID {
		t.Fatalf("v4 rebuild before expiry = %+v, %v", rb4, err)
	}
	rb4Expired, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 4, evalDs2, now.Add(2*time.Hour))
	if err != nil || rb4Expired.Allowed || rb4Expired.ReasonCode != model.DataScopeReasonExpired {
		t.Fatalf("v4 rebuild at expiry = %+v, %v", rb4Expired, err)
	}
	rb5, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 5, evalDs2, now.Add(30*time.Minute))
	if err != nil || rb5.Allowed || rb5.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("v5 rebuild after purge = %+v, %v", rb5, err)
	}

	// Restricted mode transitions are versioned and rebuildable; exiting does
	// not retroactively change what v6 said.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	expected := state.PolicyVersion
	if _, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "rebuild test", ExpectedPolicyVersion: &expected}); err != nil {
		t.Fatal(err)
	}
	rb6, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 6, evalV2, now.Add(2*time.Hour))
	if err != nil || rb6.Allowed || rb6.ReasonCode != model.DataScopeReasonRestrictedMode {
		t.Fatalf("v6 rebuild restricted = %+v, %v", rb6, err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	expected = state.PolicyVersion
	if _, err := ds.ExitRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approver.ID, Reason: "restored", PrecheckEvidence: "precheck #9", ExpectedPolicyVersion: &expected}); err != nil {
		t.Fatal(err)
	}
	rb6AfterExit, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 6, evalV2, now.Add(2*time.Hour))
	if err != nil || rb6AfterExit.Allowed || rb6AfterExit.ReasonCode != model.DataScopeReasonRestrictedMode {
		t.Fatalf("v6 rebuild after exit must stay restricted: %+v, %v", rb6AfterExit, err)
	}
	rb7, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 7, evalV2, now.Add(2*time.Hour))
	if err != nil || rb7.Allowed || rb7.PolicyVersion != 7 || rb7.ReasonCode == model.DataScopeReasonRestrictedMode {
		t.Fatalf("v7 rebuild after exit = %+v, %v", rb7, err)
	}

	// Validations fail closed / reject impossible targets.
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 0, evalV2, now); err == nil {
		t.Fatalf("version 0 reconstruction must be rejected")
	}
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 99, evalV2, now); dsErrCode(err) != httperr.CodeDataScopePolicyStale {
		t.Fatalf("future version reconstruction = %v, want 41302", err)
	}
	// Deny override is rebuildable and stays visible after the deny fact row is
	// revoked: v9 (allow + deny) and v10 (allow only) replay different outcomes.
	dsGrantForTest(t, svc, ds, tenantID, user.ID, model.DataScopeSubjectUser, user.ID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-4", model.DataScopeEffectAllow)
	dsGrantForTest(t, svc, ds, tenantID, user.ID, model.DataScopeSubjectUser, user.ID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-4", model.DataScopeEffectDeny)
	evalDs4 := dsEvalDataset(tenantID, user.ID, "ds-4")
	rb9, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 9, evalDs4, now.Add(2*time.Hour))
	if err != nil || rb9.Allowed || rb9.ReasonCode != model.DataScopeReasonExplicitDeny || rb9.WinningDenyID == "" || rb9.Explanation["winning_deny"] == nil {
		t.Fatalf("v9 deny override rebuild = %+v, %v", rb9, err)
	}
	var denyID string
	for _, g := range rb9.Explanation["candidates"].([]dataScopeGrantCandidate) {
		if g.Grant.Effect == model.DataScopeEffectDeny {
			denyID = g.Grant.ID
		}
	}
	if denyID != rb9.WinningDenyID {
		t.Fatalf("v9 winning deny %q not found in replayed candidates %q", rb9.WinningDenyID, denyID)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	revokeDenyAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, denyID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{TenantID: tenantID, ActorID: user.ID, GrantID: denyID, Reason: "lift deny", ApprovalID: revokeDenyAP, ExpectedPolicyVersion: &state.PolicyVersion}); err != nil {
		t.Fatal(err)
	}
	rb9AfterRevoke, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 9, evalDs4, now.Add(2*time.Hour))
	if err != nil || rb9AfterRevoke.Allowed || rb9AfterRevoke.WinningDenyID != denyID || rb9AfterRevoke.ReasonCode != model.DataScopeReasonExplicitDeny {
		t.Fatalf("v9 rebuild after deny revoke = %+v, %v", rb9AfterRevoke, err)
	}
	rb10, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, 10, evalDs4, now.Add(2*time.Hour))
	if err != nil || !rb10.Allowed || rb10.ReasonCode != model.DataScopeReasonAllowed || rb10.WinningDenyID != "" {
		t.Fatalf("v10 rebuild after deny revoke = %+v, %v", rb10, err)
	}

	auditDays, factDays, decisionDays := RetentionPolicy()
	if auditDays != 365 || factDays != 90 || decisionDays != 90 {
		t.Fatalf("retention policy = %d/%d/%d, want 365/90/90", auditDays, factDays, decisionDays)
	}
}

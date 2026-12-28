package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

type allowAllBindings struct{}

func (allowAllBindings) VerifySubject(context.Context, string, string, string) error { return nil }
func (allowAllBindings) VerifyTarget(context.Context, string, string, string) error  { return nil }

func dsErrCode(err error) int {
	var ae *httperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return 0
}

func newDataScopeKernel(t *testing.T) (*Service, *DataScopeService, string, time.Time) {
	t.Helper()
	svc := newAuthzSvc(t)
	tenant, err := svc.CreateTenant(context.Background(), "data-scope-tenant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	ds := NewDataScopeService(svc.Store)
	ds.Bindings = allowAllBindings{}
	ds.Now = func() time.Time { return now }
	svc.dataScopeNow = ds.Now
	return svc, ds, tenant.ID, now
}

func dsApproval(t *testing.T, svc *Service, tenantID, requesterID string, objectType, action, objectID string) string {
	t.Helper()
	now := time.Now().UTC()
	a := &model.Approval{
		ID: id.New(), TenantID: tenantID, RequestNo: "APR-DS-" + id.New()[:8],
		ObjectType: objectType, ObjectID: objectID, Action: action,
		Title: "data-scope governance approval", Status: model.ApprovalStatusApproved,
		PolicyID: "policy-ds", PolicyVersion: 1, CurrentStep: 1, RequesterID: requesterID,
		IdempotencyKey: "idem-" + id.New(), PayloadJSON: "{}", SnapshotJSON: "{}",
		ExpiresAt: now.Add(48 * time.Hour), SubmittedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateApprovalWithAudit(context.Background(), a, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func activateDS(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, approverID string) *model.DataScopeState {
	t.Helper()
	approvalID := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|"+tenantID)
	st, err := ds.InitializeTenantPolicy(context.Background(), DataScopeInitRequest{
		TenantID: tenantID, ActorID: actorID, ApproverID: approverID, ApprovalID: approvalID,
	})
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	return st
}

func grantReq(tenantID, actorID, approvalID string, expected int64, subjectType, subjectID, resourceType, selectorType, selectorID, effect string) DataScopeGrantRequest {
	return DataScopeGrantRequest{
		TenantID: tenantID, ActorID: actorID, ApprovalID: approvalID,
		SubjectType: subjectType, SubjectID: subjectID, ResourceType: resourceType,
		SelectorType: selectorType, SelectorID: selectorID, Effect: effect,
		Reason: "test grant", ExpectedPolicyVersion: &expected,
	}
}

func TestDataScopeMissingStateFailsClosed(t *testing.T) {
	svc, ds, tenantID, _ := newDataScopeKernel(t)
	user, err := svc.CreateUser(context.Background(), tenantID, "", CreateUserRequest{Username: "ds-user", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ds.Evaluate(context.Background(), DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-1",
		Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed || res.ReasonCode != model.DataScopeReasonStateMissing {
		t.Fatalf("missing state must fail closed, got %+v", res)
	}
	if res.DecisionID == "" {
		t.Fatalf("deny must persist an explanation row")
	}
}

func TestDataScopeActivationGrantDenyAndAudit(t *testing.T) {
	svc, ds, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-u1", Password: "secret123", Role: "business_user"})
	deniedUser, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-u2", Password: "secret123", Role: "business_user"})
	// Activation approval must be bound to activate|<tenant> and approver != actor.
	bad := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|other")
	if _, err := ds.InitializeTenantPolicy(ctx, DataScopeInitRequest{TenantID: tenantID, ActorID: user.ID, ApproverID: deniedUser.ID, ApprovalID: bad}); dsErrCode(err) != httperr.CodeDataScopeExceptionScopeMismatch {
		t.Fatalf("wrong activation approval must be refused, got %v", err)
	}
	st := activateDS(t, svc, ds, tenantID, user.ID, deniedUser.ID)
	if st.PolicyVersion != 1 || st.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		t.Fatalf("activation state = %+v", st)
	}

	// Grant approval object must be data-scope-grant|grant bound to the scope key.
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)
	apID := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, user.ID, apID, 1, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)
	g, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if g.PolicyVersion != 2 {
		t.Fatalf("grant must bump policy version to 2, got %d", g.PolicyVersion)
	}
	// Identical resubmit is idempotent (still version 2, same id).
	again, err := ds.GrantDataScope(ctx, req)
	if err != nil || again.ID != g.ID {
		t.Fatalf("idempotent resubmit = %+v, %v", again, err)
	}
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if state.PolicyVersion != 2 {
		t.Fatalf("idempotent resubmit must not bump version: %d", state.PolicyVersion)
	}
	// Same key with different metadata is a 409 conflict.
	diff := req
	diff.ExpectedPolicyVersion = &state.PolicyVersion
	diff.Reason = "different reason"
	if _, err := ds.GrantDataScope(ctx, diff); dsErrCode(err) != httperr.CodeDataScopeGrantConflict {
		t.Fatalf("same key different metadata = %v, want 41303", err)
	}

	res, err := ds.Evaluate(ctx, DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-1",
		Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-1"},
	})
	if err != nil || !res.Allowed || res.ReasonCode != model.DataScopeReasonAllowed {
		t.Fatalf("allow evaluate = %+v, %v", res, err)
	}

	// Winning deny overrides allow, deterministically.
	denyKey := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectDeny)
	denyAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, denyKey)
	denyReq := grantReq(tenantID, user.ID, denyAP, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectDeny)
	deny, err := ds.GrantDataScope(ctx, denyReq)
	if err != nil {
		t.Fatal(err)
	}
	res, _ = ds.Evaluate(ctx, DataScopeEvaluateRequest{TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-1", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-1"}})
	if res.Allowed || res.ReasonCode != model.DataScopeReasonExplicitDeny || res.WinningDenyID != deny.ID {
		t.Fatalf("deny wins = %+v", res)
	}

	// Revocation deletes the fact and writes an immutable audit snapshot.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	revokeAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, deny.ID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{TenantID: tenantID, ActorID: user.ID, GrantID: deny.ID, Reason: "test revoke", ApprovalID: revokeAP, ExpectedPolicyVersion: &state.PolicyVersion}); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Store.GetDataScopeGrantByID(ctx, tenantID, deny.ID)
	if got != nil {
		t.Fatalf("revoked grant must be deleted from fact table")
	}
	events, _ := svc.Store.ListDataScopeAuditEvents(ctx, tenantID, 100)
	sawRevoke := false
	for _, ev := range events {
		if ev.EventType == "data_scope.revoked" && ev.AggregateID == deny.ID && ev.BeforeJSON != "{}" {
			sawRevoke = true
		}
	}
	if !sawRevoke {
		t.Fatalf("revocation audit snapshot missing, events=%d", len(events))
	}
	res, _ = ds.Evaluate(ctx, DataScopeEvaluateRequest{TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-1", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-1"}})
	if !res.Allowed {
		t.Fatalf("allow should be effective after deny revoked: %+v", res)
	}
}

func TestDataScopeExpiryReviewAndPurge(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-exp", Password: "secret123", Role: "business_user"})
	activateDS(t, svc, ds, tenantID, user.ID, "approver-1")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	exp := now.Add(24 * time.Hour)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-exp", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, user.ID, ap, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-exp", model.DataScopeEffectAllow)
	req.ExpiresAt = &exp
	g, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// At exactly expires_at, the grant is expired (<= now).
	ds.Now = func() time.Time { return exp }
	res, _ := ds.Evaluate(ctx, DataScopeEvaluateRequest{TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-exp", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-exp"}})
	if res.Allowed || res.ReasonCode != model.DataScopeReasonExpired {
		t.Fatalf("expiry boundary must deny expired: %+v", res)
	}
	// Delayed purge: evaluation already denied before purge; purge deletes + audits.
	purged, err := ds.PurgeExpiredDataScopeFacts(ctx, tenantID)
	if err != nil || purged != 1 {
		t.Fatalf("purge = %d, %v", purged, err)
	}
	got, _ := svc.Store.GetDataScopeGrantByID(ctx, tenantID, g.ID)
	if got != nil {
		t.Fatalf("expired grant must be purged")
	}
	// Same-key replay after expiry writes a new grant with a new id after purge audit.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	req.ExpiresAt = nil
	req.ExpectedPolicyVersion = &state.PolicyVersion
	newG, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if newG.ID == g.ID {
		t.Fatalf("re-grant must use a new id")
	}
	// Review overdue: active grant past review_due_at is not an allow.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	reviewDue := exp.Add(-time.Hour)
	req.ExpectedPolicyVersion = &state.PolicyVersion
	req.ReviewDueAt = &reviewDue
	// same key existing active with metadata diff -> conflict; revoke first
	revokeAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, newG.ID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{TenantID: tenantID, ActorID: user.ID, GrantID: newG.ID, Reason: "rotate", ApprovalID: revokeAP, ExpectedPolicyVersion: &state.PolicyVersion}); err != nil {
		t.Fatal(err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	reviewDue = now.Add(48 * time.Hour)
	req.ReviewDueAt = &reviewDue
	req.ExpiresAt = nil
	req.ExpectedPolicyVersion = &state.PolicyVersion
	rv, err := ds.GrantDataScope(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if rv.ReviewDueAt == nil {
		t.Fatalf("review_due_at not stored")
	}
	ds.Now = func() time.Time { return now.Add(49 * time.Hour) }
	res, _ = ds.Evaluate(ctx, DataScopeEvaluateRequest{TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-exp", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-exp"}})
	if res.Allowed || res.ReasonCode != model.DataScopeReasonReviewOverdue {
		t.Fatalf("review overdue must deny with review_overdue: %+v", res)
	}
}

func TestDataScopeExceptionsCapabilityAndEvidence(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-ex", Password: "secret123", Role: "business_user"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-ap", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, user.ID, approver.ID)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)

	// Default off: no declaration and no exception => not eligible.
	el, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-p", "ag-1")
	if err != nil || el.Eligible || el.ResidualRisk {
		t.Fatalf("default eligibility = %+v, %v", el, err)
	}
	// Capability declaration requires evidence 1-256 and approval of its own object.
	capAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeCapability, model.ApprovalActionGrant, "ds-p")
	valid := now.Add(24 * time.Hour)
	_, err = ds.DeclareDataScopeCapability(ctx, DataScopeCapabilityRequest{
		TenantID: tenantID, DatasetID: "ds-p", ConnectorID: "conn-1", Capability: "dataset_only", Evidence: " ",
		DeclaredBy: user.ID, ApprovedBy: approver.ID, ApprovalID: capAP, ValidUntil: valid, ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err == nil {
		t.Fatalf("empty evidence must be rejected")
	}
	decl, err := ds.DeclareDataScopeCapability(ctx, DataScopeCapabilityRequest{
		TenantID: tenantID, DatasetID: "ds-p", ConnectorID: "conn-1", Capability: "dataset_only", Evidence: "connector ACL probe #42",
		DeclaredBy: user.ID, ApprovedBy: approver.ID, ApprovalID: capAP, ValidUntil: valid, ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil || decl.Version != 1 {
		t.Fatalf("capability declare = %+v, %v", decl, err)
	}

	// G1-03 emergency approval cannot be used for G1-05 (distinct objects, DS-27).
	emergencyObjectID := DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-p")
	emergencyAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, emergencyObjectID)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	_, err = ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-p", AssistantID: "ag-1", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: emergencyAP, Reason: "r", ResidualRiskNotice: "doc-level risk remains", ExpiresAt: now.Add(2 * time.Hour),
		ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("emergency approval must not authorize passthrough exception: %v", err)
	}
	passAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, DataScopePassthroughExceptionObjectID("ds-p", "ag-1"))
	_, err = ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-p", AssistantID: "ag-1", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: passAP, Reason: "time-boxed pilot", ResidualRiskNotice: "document-level narrowing cannot be enforced", ExpiresAt: now.Add(2 * time.Hour),
		ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	el, err = ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-p", "ag-1")
	if err != nil || !el.Eligible || !el.ResidualRisk || el.ReasonCode != "passthrough_exception" {
		t.Fatalf("approved exception eligibility = %+v, %v", el, err)
	}

	// Emergency exception refuses when an explicit deny covers the scope.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	denyKey := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorProject, "p-1", model.DataScopeEffectDeny)
	denyAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, denyKey)
	// selector project verify is bypassed by allowAllBindings
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, user.ID, denyAP, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorProject, "p-1", model.DataScopeEffectDeny)); err != nil {
		t.Fatal(err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	emergencyAP2 := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorProject, "p-1"))
	_, err = ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorProject, ScopeID: "p-1", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: emergencyAP2, Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if dsErrCode(err) != httperr.CodeDataScopeEmergencyExceptionDenied {
		t.Fatalf("emergency must not override explicit deny: %v", err)
	}

	// DS-31: unauthorized explanation is a generic non-enumerating denial.
	_, err = ds.ExplainDataScopeDecision(ctx, tenantID, "does-not-exist", false)
	if dsErrCode(err) != httperr.CodeDataScopeExplanationForbidden {
		t.Fatalf("explain without permission = %v", err)
	}
}

func TestDataScopeRelationDriftAndTurnEvidence(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-rel", Password: "secret123", Role: "business_user"})
	activateDS(t, svc, ds, tenantID, user.ID, "approver-rel")
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	hash := DataScopeRelationHash([]string{"ds-b", "ds-a", "ds-a"})
	rel, err := ds.BindAssistantRelation(ctx, DataScopeAssistantRelationRequest{
		TenantID: tenantID, AssistantID: "ag-1", Source: "agent-dsl", RelationHash: hash,
		RelationValidUntil: now.Add(time.Hour), ActorID: user.ID, ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil || rel.RelationHash != hash {
		t.Fatalf("bind relation = %+v, %v", rel, err)
	}
	// Observed hash mismatch fails closed.
	res, _ := ds.Evaluate(ctx, DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: user.ID, ResourceType: model.DataScopeResourceAssistant, ResourceID: "ag-1",
		Selectors: map[string]string{"tenant": tenantID, "assistant": "ag-1"}, AssistantID: "ag-1", ObservedRelationHash: "deadbeef",
	})
	if res.Allowed || res.ReasonCode != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("relation hash mismatch must fail closed: %+v", res)
	}
	// Drift bumps policy generation in the same transaction.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	newHash := DataScopeRelationHash([]string{"ds-a", "ds-c"})
	rel2, err := ds.BindAssistantRelation(ctx, DataScopeAssistantRelationRequest{
		TenantID: tenantID, AssistantID: "ag-1", Source: "agent-dsl", RelationHash: newHash,
		RelationValidUntil: now.Add(2 * time.Hour), ActorID: user.ID, ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil || rel2.RelationHash != newHash {
		t.Fatalf("drift bind = %+v, %v", rel2, err)
	}
	state2, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if state2.PolicyVersion != state.PolicyVersion+1 {
		t.Fatalf("drift must bump version %d -> %d", state.PolicyVersion, state2.PolicyVersion)
	}

	// Turn evidence: recorded at current version, invalidated by next policy bump.
	ev, err := ds.RecordTurnEvidence(ctx, DataScopeTurnEvidenceRequest{
		TenantID: tenantID, ConversationID: "c-1", TurnID: "t-1", ActorID: user.ID,
		DatasetIDs: []string{"ds-a"}, InputHash: "input-hash", ValidUntil: now.Add(time.Hour),
	})
	if err != nil || ev.PolicyVersion != state2.PolicyVersion {
		t.Fatalf("record evidence = %+v, %v", ev, err)
	}
	ok, reason, err := ds.VerifyTurnEvidence(ctx, tenantID, "c-1", "t-1", user.ID, []string{"ds-a"}, "input-hash")
	if err != nil || !ok || reason != model.DataScopeReasonAllowed {
		t.Fatalf("verify evidence = %v %s %v", ok, reason, err)
	}
	if _, err := ds.NotifyPolicyInputChanged(ctx, tenantID, user.ID, "ACL probe changed", "test"); err != nil {
		t.Fatal(err)
	}
	ok, reason, err = ds.VerifyTurnEvidence(ctx, tenantID, "c-1", "t-1", user.ID, []string{"ds-a"}, "input-hash")
	if err != nil || ok || reason != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("policy bump must invalidate old evidence: %v %s %v", ok, reason, err)
	}
}

func TestDataScopeRetentionPolicy(t *testing.T) {
	audit, cleanup, decision := RetentionPolicy()
	if audit != 365 || cleanup != 90 || decision != 90 {
		t.Fatalf("retention = %d/%d/%d, want 365/90/90", audit, cleanup, decision)
	}
}

func TestDataScopePublicACLPassthroughAndRiskMarker(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-pub-u", Password: "secret123", Role: "business_user"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-pub-a", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, user.ID, approver.ID)
	connID := dsInstallConnectorACLFixture(t, svc, tenantID, "ds-pub", "conn-pub", user.ID, now)
	pubPolicy := func(connectorID, mode string) *model.ConnectorACLPolicy {
		t.Helper()
		if err := svc.Store.UpsertConnectorACLPolicy(ctx, &model.ConnectorACLPolicy{
			ID: id.New(), TenantID: tenantID, ConnectorID: connectorID, Mode: mode,
			MaxStaleSeconds: 60, PublicEvidence: "public:open-source-register", UpdatedBy: user.ID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("upsert pub acl policy: %v", err)
		}
		rows, err := svc.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{"ds-pub"})
		if err != nil {
			t.Fatalf("read pub acl policy: %v", err)
		}
		for i := range rows {
			if rows[i].ConnectorID == connectorID {
				return &rows[i]
			}
		}
		t.Fatalf("pub acl policy %s not listed", connectorID)
		return nil
	}

	// DS-28 path 3: explicit public policy + fresh active public projections
	// with evidence prove no document-level narrowing. No capability declaration
	// is needed on this path.
	policy := pubPolicy(connID, model.ACLModePublic)
	dsPutACLProjection(t, svc, tenantID, "ds-pub", "doc-pub-1", model.ACLModePublic, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-5*time.Second), policy.PolicyVersion)
	el, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-pub", "ag-pub")
	if err != nil || !el.Eligible || el.ReasonCode != "public_proven" || el.ResidualRisk {
		t.Fatalf("public eligibility = %+v, %v", el, err)
	}
	// Any principal narrowing field or missing projection evidence removes the proof.
	dsPutACLProjection(t, svc, tenantID, "ds-pub", "doc-pub-1", model.ACLModePublic, model.ACLStatusActive,
		`["alice"]`, `[]`, now.Add(-5*time.Second), policy.PolicyVersion)
	el, err = ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-pub", "ag-pub")
	if err != nil || el.Eligible {
		t.Fatalf("narrowed public eligibility = %+v, %v", el, err)
	}
	// A second connector on the same dataset with a non-public policy keeps it closed.
	dsPutACLProjection(t, svc, tenantID, "ds-pub", "doc-pub-1", model.ACLModePublic, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-5*time.Second), policy.PolicyVersion)
	conn2 := dsInstallConnectorACLFixture(t, svc, tenantID, "ds-pub", "conn-pub-2", user.ID, now)
	pubPolicy(conn2, model.ACLModeInherit)
	el, err = ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-pub", "ag-pub")
	if err != nil || el.Eligible {
		t.Fatalf("mixed policy eligibility = %+v, %v", el, err)
	}

	// Passthrough exception creation emits an alert and exposes the active scope
	// with its residual risk statement through diagnostics.
	events := dsInstallAlertHub(t)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	passAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, DataScopePassthroughExceptionObjectID("ds-pub", "ag-pub"))
	ex, err := ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-pub", AssistantID: "ag-pub", RequestedBy: user.ID, ApprovedBy: approver.ID,
		ApprovalID: passAP, Reason: "time-boxed pilot", ResidualRiskNotice: "document-level narrowing cannot be enforced",
		ExpiresAt: now.Add(2 * time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	alert := dsWaitAlert(t, events, "data_scope.passthrough_exception.created")
	if alert.Severity != "warning" || alert.TenantID != tenantID || alert.ApprovalID != passAP ||
		alert.Fields["dataset_id"] != "ds-pub" || alert.Fields["residual_risk_notice"] != "document-level narrowing cannot be enforced" {
		t.Fatalf("passthrough alert = %+v", alert)
	}
	diag, err := ds.GetDiagnostics(ctx, tenantID)
	if err != nil || diag.ActivePassthroughException != 1 || len(diag.ActivePassthroughExceptions) != 1 ||
		diag.ActivePassthroughExceptions[0].ResidualRiskNotice != "document-level narrowing cannot be enforced" {
		t.Fatalf("diagnostics active passthrough = %+v, %v", diag, err)
	}
	// The request-scoped capture records the marker used by response headers.
	var seen []DataScopeRiskMarker
	riskCtx, capture := WithDataScopeRiskCapture(ctx, func(markers []DataScopeRiskMarker) {
		seen = append([]DataScopeRiskMarker(nil), markers...)
	})
	svc.markDataScopeRisk(riskCtx, tenantID, "ds-pub", "ag-pub", ex.ID, "document-level narrowing cannot be enforced")
	markers := capture.Markers()
	if len(markers) != 1 || markers[0].DatasetID != "ds-pub" || markers[0].ExceptionID != ex.ID ||
		markers[0].ResidualRiskNotice == "" || len(seen) != 1 {
		t.Fatalf("risk markers = %+v, callback = %+v", markers, seen)
	}
}

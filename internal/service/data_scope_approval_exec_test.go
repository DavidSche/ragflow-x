package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func dsApprovalWithStatus(t *testing.T, svc *Service, tenantID, requesterID, objectType, action, objectID, status string) string {
	t.Helper()
	now := time.Now().UTC()
	a := &model.Approval{
		ID: id.New(), TenantID: tenantID, RequestNo: "APR-DS-" + id.New()[:8],
		ObjectType: objectType, ObjectID: objectID, Action: action,
		Title: "data-scope executing approval", Status: status,
		PolicyID: "policy-ds", PolicyVersion: 1, CurrentStep: 1, RequesterID: requesterID,
		IdempotencyKey: "idem-" + id.New(), PayloadJSON: "{}", SnapshotJSON: "{}",
		ExpiresAt: now.Add(48 * time.Hour), SubmittedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := svc.Store.CreateApprovalWithAudit(context.Background(), a, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// ScenarioID: SC-DS-30
// The shared approval executor transitions an approval to executing before it
// invokes the DataScope executor. The DataScope kernel must accept that
// in-flight state (it is reachable only through the executor) while still
// rejecting pending approvals.
func TestDataScopeActivationAcceptsExecutingApprovalButRejectsPending(t *testing.T) {
	svc, ds, tenantID, _ := newDataScopeKernel(t)
	actor, err := svc.CreateUser(context.Background(), tenantID, "", CreateUserRequest{Username: "ds-exec-actor", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(context.Background(), tenantID, "", CreateUserRequest{Username: "ds-exec-approver", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	objectID := "activate|" + tenantID
	pendingID := dsApprovalWithStatus(t, svc, tenantID, actor.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, objectID, model.ApprovalStatusPendingApproval)
	if _, err := ds.InitializeTenantPolicy(context.Background(), DataScopeInitRequest{
		TenantID: tenantID, ActorID: actor.ID, ApproverID: approver.ID, ApprovalID: pendingID,
	}); err == nil {
		t.Fatal("pending approval must not activate DataScope")
	}
	executingID := dsApprovalWithStatus(t, svc, tenantID, actor.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, objectID, model.ApprovalStatusExecuting)
	st, err := ds.InitializeTenantPolicy(context.Background(), DataScopeInitRequest{
		TenantID: tenantID, ActorID: actor.ID, ApproverID: approver.ID, ApprovalID: executingID,
	})
	if err != nil {
		t.Fatalf("executing approval activation: %v", err)
	}
	if st == nil || st.PolicyVersion != 1 {
		t.Fatalf("unexpected state: %+v", st)
	}
}

// ScenarioID: SC-DS-28
// A passthrough exception is created while the shared executor holds the
// approval in "executing"; afterwards the executor transitions it to
// "completed". Eligibility must keep recognizing that completed approval,
// while an approval that did not succeed must never make the exception usable.
func TestDataScopePassthroughEligibilityKeepsCompletedApproval(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	actor, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-pass-actor", Password: "secret123", Role: "tenant_admin"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-pass-approver", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, actor.ID, approver.ID)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	objectID := DataScopePassthroughExceptionObjectID("ds-p", "ag-1")
	apID := dsApprovalWithStatus(t, svc, tenantID, actor.ID,
		model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException,
		objectID, model.ApprovalStatusExecuting)
	if _, err := ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-p", AssistantID: "ag-1", RequestedBy: actor.ID, ApprovedBy: approver.ID,
		ApprovalID: apID, Reason: "time-boxed pilot", ResidualRiskNotice: "document-level narrowing cannot be enforced",
		ExpiresAt: now.Add(2 * time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}); err != nil {
		t.Fatalf("create passthrough exception with executing approval: %v", err)
	}
	if _, err := svc.Store.TransitionApproval(ctx, tenantID, apID, model.ApprovalStatusExecuting, model.ApprovalStatusCompleted, nil); err != nil {
		t.Fatalf("complete approval: %v", err)
	}
	el, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "ds-p", "ag-1")
	if err != nil || !el.Eligible || el.ReasonCode != "passthrough_exception" || !el.ResidualRisk {
		t.Fatalf("completed approval eligibility = %+v, %v", el, err)
	}
	if dataScopeApprovalSucceeded(&model.Approval{Status: model.ApprovalStatusRejected}) ||
		dataScopeApprovalSucceeded(&model.Approval{Status: model.ApprovalStatusExecutionFailed}) ||
		dataScopeApprovalSucceeded(&model.Approval{Status: model.ApprovalStatusPendingApproval}) ||
		dataScopeApprovalSucceeded(nil) {
		t.Fatal("non-succeeded approval states must not count as successful")
	}
}

// ScenarioID: SC-DS-27
// Emergency exceptions are created while the shared executor holds the
// approval in "executing" and remain active after the executor transitions it
// to "completed". Mutation flows must still reject replayed completed
// approvals.
func TestDataScopeEmergencyExceptionKeepsCompletedApproval(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	actor, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-em-actor", Password: "secret123", Role: "tenant_admin"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-em-approver", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, actor.ID, approver.ID)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	apID := dsApprovalWithStatus(t, svc, tenantID, actor.ID,
		model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException,
		DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-em"),
		model.ApprovalStatusExecuting)
	req := DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-em",
		RequestedBy: actor.ID, ApprovedBy: approver.ID, ApprovalID: apID, Reason: "incident",
		ExpiresAt: now.Add(2 * time.Hour), ExpectedPolicyVersion: &state.PolicyVersion,
	}
	if _, err := ds.CreateEmergencyException(ctx, req); err != nil {
		t.Fatalf("create emergency exception with executing approval: %v", err)
	}
	if _, err := svc.Store.TransitionApproval(ctx, tenantID, apID, model.ApprovalStatusExecuting, model.ApprovalStatusCompleted, nil); err != nil {
		t.Fatalf("complete approval: %v", err)
	}
	res, err := ds.Evaluate(ctx, dsEvalDataset(tenantID, actor.ID, "ds-em"))
	if err != nil || !res.Allowed || res.ReasonCode != model.DataScopeReasonEmergencyException || res.Explanation["mode"] != model.DataScopeModeEmergencyException {
		t.Fatalf("completed approval emergency evaluation = %+v, %v", res, err)
	}
	diag, err := ds.GetDiagnostics(ctx, tenantID)
	if err != nil || diag.EffectiveMode != model.DataScopeModeEmergencyException || len(diag.ActiveEmergencyExceptions) != 1 {
		t.Fatalf("completed approval emergency diagnostics = %+v, %v", diag, err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	req.ExpectedPolicyVersion = &state.PolicyVersion
	if _, err := ds.CreateEmergencyException(ctx, req); dsErrCode(err) != 41310 {
		t.Fatalf("replayed completed approval must stay rejected for mutations, got %v", err)
	}
}

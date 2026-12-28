package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// ScenarioID: SC-DS-27
func TestDataScopePreActivationApprovalTargetAndExecutor(t *testing.T) {
	svc, _, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	requester, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-window-requester", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-window-approver", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	if got := approvalAuthorizationResource(model.ApprovalObjectDataScopePreActivation); got != "data-scope" {
		t.Fatalf("authorization resource = %q, want data-scope", got)
	}
	if _, ok := svc.approvalExecutorRegistry().Get(model.ApprovalObjectDataScopePreActivation + "." + model.ApprovalActionException); !ok {
		t.Fatal("pre-activation exception executor is not registered")
	}
	deadline := now.Add(48 * time.Hour)
	objectID := DataScopePreActivationWindowObjectID(tenantID)
	payload := map[string]any{
		"tenant_id": tenantID, "owner": "e4-owner", "deadline": deadline.Format(time.RFC3339), "reason": "release window",
	}

	target, attrs, snapshot, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, requester.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation,
		Action: model.ApprovalActionException, ObjectID: objectID, Payload: payload,
	})
	if err != nil || target == nil || snapshot == nil {
		t.Fatalf("resolve pre-activation target = %v, %v", snapshot, err)
	}
	if attrs["scope_type"] != "pre_activation" || attrs["tenant_id"] != tenantID ||
		snapshot["owner"] != "e4-owner" || snapshot["deadline"] != deadline.Format(time.RFC3339) ||
		snapshot["pre_activation"] != true {
		t.Fatalf("target attrs/snapshot = %+v / %+v", attrs, snapshot)
	}
	if state, _ := svc.Store.GetDataScopeState(ctx, tenantID); state != nil {
		t.Fatal("resolving a window target must not activate the tenant")
	}

	// Object id, action, deadline and tenant binding are all enforced before
	// the approval can enter the shared workflow.
	for _, req := range []ApprovalSubmitRequest{
		{TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation, Action: model.ApprovalActionException, ObjectID: "pre_activation|other", Payload: payload},
		{TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation, Action: model.ApprovalActionGrant, ObjectID: objectID, Payload: payload},
		{TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation, Action: model.ApprovalActionException, ObjectID: objectID,
			Payload: map[string]any{"tenant_id": tenantID, "owner": "e4-owner", "deadline": now.Add(-time.Hour).Format(time.RFC3339)}},
		{TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation, Action: model.ApprovalActionException, ObjectID: objectID,
			Payload: map[string]any{"tenant_id": "other", "owner": "e4-owner", "deadline": deadline.Format(time.RFC3339)}},
	} {
		if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, requester.ID, req); err == nil {
			t.Fatalf("invalid pre-activation approval accepted: %+v", req)
		}
	}

	approval := dsWiringApproval(t, svc, tenantID, requester.ID, approver.ID,
		model.ApprovalObjectDataScopePreActivation, model.ApprovalActionException, objectID,
		DataScopePreActivationWindowRequest{TenantID: tenantID, Owner: "e4-owner", Deadline: deadline, Reason: "release window"}, true)
	if err := validateDataScopePreActivationApproval(ctx, svc, approval); err != nil {
		t.Fatal(err)
	}
	out, err := executeDataScopePreActivationApproval(ctx, svc, approval)
	if err != nil {
		t.Fatal(err)
	}
	if out["persisted"] != true || out["owner"] != "e4-owner" || out["approval_id"] != approval.ID {
		t.Fatalf("executor output = %+v", out)
	}
	window, err := svc.Store.GetDataScopePreActivationWindow(ctx, tenantID)
	if err != nil || window == nil {
		t.Fatalf("persisted window = %+v, %v", window, err)
	}
	if window.Owner != "e4-owner" || !window.Deadline.Equal(deadline) || window.ApprovalID != approval.ID ||
		window.CreatedBy != requester.ID || window.UpdatedBy != requester.ID || window.Reason != "release window" {
		t.Fatalf("window row = %+v", window)
	}
	if state, _ := svc.Store.GetDataScopeState(ctx, tenantID); state != nil {
		t.Fatal("declaring a pre-activation window must not activate the tenant")
	}

	// The release checklist now accepts the persisted window with no flags.
	report, err := EvaluateDataScopeReleaseAcceptance([]DataScopeReleaseTenantInput{{
		TenantID: tenantID, Name: "Tenant", Status: model.TenantStatusActive, Activated: false,
		PreActivationOwner: window.Owner, PreActivationDeadline: &window.Deadline, PreActivationApprovalID: window.ApprovalID,
	}}, DataScopeReleaseAcceptanceOptions{Now: now})
	if err != nil || report.Ready || report.OverdueCount != 0 || report.Findings[0].Finding != "pre_activation" {
		t.Fatalf("release checklist with persisted window = %+v, %v", report, err)
	}

	// Re-declaring through a new approval updates the window while preserving
	// its creation metadata.
	nextDeadline := now.Add(72 * time.Hour)
	second := dsWiringApproval(t, svc, tenantID, requester.ID, approver.ID,
		model.ApprovalObjectDataScopePreActivation, model.ApprovalActionException, objectID,
		DataScopePreActivationWindowRequest{TenantID: tenantID, Owner: "owner-2", Deadline: nextDeadline, Reason: "extended"}, true)
	if _, err := executeDataScopePreActivationApproval(ctx, svc, second); err != nil {
		t.Fatal(err)
	}
	updated, _ := svc.Store.GetDataScopePreActivationWindow(ctx, tenantID)
	if updated == nil || updated.Owner != "owner-2" || !updated.Deadline.Equal(nextDeadline) || updated.ApprovalID != second.ID {
		t.Fatalf("updated window = %+v", updated)
	}
	if !updated.CreatedAt.Equal(window.CreatedAt) || updated.CreatedBy != window.CreatedBy {
		t.Fatalf("window creation metadata not preserved: first=%+v updated=%+v", window, updated)
	}

	// An approval without a recorded approver step fails closed.
	noStep := dsWiringApproval(t, svc, tenantID, requester.ID, approver.ID,
		model.ApprovalObjectDataScopePreActivation, model.ApprovalActionException, objectID,
		DataScopePreActivationWindowRequest{TenantID: tenantID, Owner: "owner-3", Deadline: nextDeadline}, false)
	if _, err := executeDataScopePreActivationApproval(ctx, svc, noStep); dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("no-step execution = %v, want 41310", err)
	}

	// A different approval object type/action can never satisfy the window.
	wrongApproval := dsWiringApproval(t, svc, tenantID, requester.ID, approver.ID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|"+tenantID, nil, true)
	if _, err := svc.DataScope().DeclarePreActivationWindow(ctx, DataScopePreActivationWindowDeclareRequest{
		TenantID: tenantID, Owner: "owner-3", Deadline: nextDeadline,
		ActorID: requester.ID, ApprovalID: wrongApproval.ID,
	}); dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("cross-object approval = %v, want 41310", err)
	}

	// Once a tenant is activated, no pre-activation window may be declared.
	activateDS(t, svc, svc.DataScope(), tenantID, requester.ID, approver.ID)
	if err := validateDataScopePreActivationApproval(ctx, svc, approval); dsErrStatus(err) != 409 {
		t.Fatalf("activated tenant validation = %v, want 409", err)
	}
	if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, requester.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopePreActivation,
		Action: model.ApprovalActionException, ObjectID: objectID, Payload: payload,
	}); dsErrStatus(err) != 409 {
		t.Fatalf("activated tenant target resolution = %v, want 409", err)
	}
}

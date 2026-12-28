package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func dsWiringApproval(t *testing.T, svc *Service, tenantID, requesterID, approverID, objectType, action, objectID string, payload any, withStep bool) *model.Approval {
	t.Helper()
	now := time.Now().UTC()
	raw := []byte("{}")
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	a := &model.Approval{
		ID: id.New(), TenantID: tenantID, RequestNo: "APR-DS-" + id.New()[:8],
		ObjectType: objectType, ObjectID: objectID, Action: action,
		Title: "data-scope wiring test", Status: model.ApprovalStatusApproved,
		PolicyID: "policy-ds", PolicyVersion: 1, CurrentStep: 1, RequesterID: requesterID,
		IdempotencyKey: "idem-" + id.New(), PayloadJSON: string(raw), SnapshotJSON: "{}",
		ExpiresAt: now.Add(48 * time.Hour), SubmittedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	var steps []model.ApprovalStep
	if withStep {
		due := now.Add(48 * time.Hour)
		steps = []model.ApprovalStep{{
			ID: id.New(), TenantID: tenantID, ApprovalID: a.ID, StepNo: 1, Name: "approve",
			ApproverType: "user", ApproverValue: approverID, Status: model.ApprovalStepApproved,
			ActedBy: &approverID, DueAt: &due, CreatedAt: now, UpdatedAt: now,
		}}
	}
	if err := svc.Store.CreateApprovalWithAudit(context.Background(), a, steps, nil, nil); err != nil {
		t.Fatal(err)
	}
	return a
}

func dsErrStatus(err error) int {
	var ae *httperr.Error
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func TestDataScopeApprovalTargetResolution(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	admin, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-target-admin", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-target-user", Password: "secret123", Role: "business_user"})
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{ID: "ds-target-1", TenantID: tenantID, RAGFlowDatasetID: "rf-ds-target-1", Name: "target dataset"}); err != nil {
		t.Fatal(err)
	}
	expected := int64(1)
	grant := DataScopeGrantRequest{
		SubjectType: model.DataScopeSubjectUser, SubjectID: user.ID,
		ResourceType: model.DataScopeResourceDataset, SelectorType: model.DataScopeSelectorDataset,
		SelectorID: "ds-target-1", Effect: model.DataScopeEffectAllow, Reason: "wiring test",
		ExpectedPolicyVersion: &expected,
	}
	key, err := DataScopeGrantApprovalObjectID(tenantID, grant.SubjectType, grant.SubjectID, grant.ResourceType, grant.SelectorType, grant.SelectorID, grant.Effect)
	if err != nil {
		t.Fatal(err)
	}

	// Tenant admin may resolve a valid grant approval target.
	target, attrs, snapshot, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, admin.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopeGrant, Action: model.ApprovalActionGrant,
		ObjectID: key, Payload: map[string]any{
			"subject_type": grant.SubjectType, "subject_id": grant.SubjectID,
			"resource_type": grant.ResourceType, "selector_type": grant.SelectorType,
			"selector_id": grant.SelectorID, "effect": grant.Effect, "reason": grant.Reason,
			"expected_policy_version": expected,
		},
	})
	if err != nil || target == nil || snapshot == nil {
		t.Fatalf("valid grant target = %v, %v", snapshot, err)
	}
	if attrs["scope_type"] != "grant" || attrs["resource_type"] != model.DataScopeResourceDataset {
		t.Fatalf("grant attrs = %+v", attrs)
	}
	if snapshot["selector_id"] != "ds-target-1" || snapshot["expected_policy_version"] != "1" {
		t.Fatalf("grant snapshot = %+v", snapshot)
	}

	// Object id must match the server-derived grant key.
	if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, admin.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopeGrant, Action: model.ApprovalActionGrant,
		ObjectID: "wrong-key", Payload: map[string]any{
			"subject_type": grant.SubjectType, "subject_id": grant.SubjectID,
			"resource_type": grant.ResourceType, "selector_type": grant.SelectorType,
			"selector_id": grant.SelectorID, "effect": grant.Effect, "reason": grant.Reason,
			"expected_policy_version": expected,
		},
	}); dsErrCode(err) != 40000 {
		t.Fatalf("mismatched grant object id = %v, want 40000", err)
	}

	// Activation object id is tenant-bound.
	if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, admin.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopeGrant, Action: model.ApprovalActionGrant,
		ObjectID: "activate|other-tenant", Payload: map[string]any{},
	}); dsErrCode(err) != 40000 {
		t.Fatalf("wrong activation object id = %v, want 40000", err)
	}

	// Resolving a non-existent grant revoke returns (not a leaked 400).
	if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, admin.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: model.ApprovalObjectDataScopeGrant, Action: model.ApprovalActionRevoke,
		ObjectID: "missing-grant", Payload: map[string]any{"grant_id": "missing-grant"},
	}); err == nil || dsErrStatus(err) != 404 {
		t.Fatalf("missing revoke target = %v, want 404", err)
	}

	// Unknown object types remain unsupported.
	if _, _, _, err := svc.resolveDataScopeApprovalTarget(ctx, tenantID, admin.ID, ApprovalSubmitRequest{
		TenantID: tenantID, ObjectType: "unknown-object", Action: model.ApprovalActionGrant,
	}); dsErrCode(err) != 40094 {
		t.Fatalf("unknown object type = %v, want 40094", err)
	}
}

func TestDataScopeApprovalExecutorRoundTrip(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	actor, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-exec-actor", Password: "secret123", Role: "tenant_admin"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-exec-approver", Password: "secret123", Role: "tenant_admin"})
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{ID: "ds-exec-1", TenantID: tenantID, RAGFlowDatasetID: "rf-ds-exec-1", Name: "exec dataset"}); err != nil {
		t.Fatal(err)
	}

	activation := dsWiringApproval(t, svc, tenantID, actor.ID, approver.ID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|"+tenantID, nil, true)
	if err := validateDataScopeGrantApproval(ctx, svc, activation); err != nil {
		t.Fatal(err)
	}
	out, err := executeDataScopeGrantApproval(ctx, svc, activation)
	if err != nil {
		t.Fatal(err)
	}
	if out["activated"] != true || out["policy_version"] != int64(1) {
		t.Fatalf("activation executor output = %+v", out)
	}

	expected := int64(1)
	grant := DataScopeGrantRequest{
		SubjectType: model.DataScopeSubjectUser, SubjectID: actor.ID,
		ResourceType: model.DataScopeResourceDataset, SelectorType: model.DataScopeSelectorDataset,
		SelectorID: "ds-exec-1", Effect: model.DataScopeEffectAllow, Reason: "executor grant",
		ExpectedPolicyVersion: &expected,
	}
	key, err := DataScopeGrantApprovalObjectID(tenantID, grant.SubjectType, grant.SubjectID, grant.ResourceType, grant.SelectorType, grant.SelectorID, grant.Effect)
	if err != nil {
		t.Fatal(err)
	}
	grantApproval := dsWiringApproval(t, svc, tenantID, actor.ID, approver.ID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key, grant, true)
	if err := validateDataScopeGrantApproval(ctx, svc, grantApproval); err != nil {
		t.Fatal(err)
	}
	grantOut, err := executeDataScopeGrantApproval(ctx, svc, grantApproval)
	if err != nil {
		t.Fatal(err)
	}
	grantID, _ := grantOut["grant_id"].(string)
	if grantID == "" || grantOut["policy_version"] != int64(2) {
		t.Fatalf("grant executor output = %+v", grantOut)
	}

	revokeVersion := int64(2)
	revoke := DataScopeRevokeRequest{GrantID: grantID, Reason: "executor revoke", ExpectedPolicyVersion: &revokeVersion}
	revokeApproval := dsWiringApproval(t, svc, tenantID, actor.ID, approver.ID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, grantID, revoke, true)
	if err := validateDataScopeRevokeApproval(ctx, svc, revokeApproval); err != nil {
		t.Fatal(err)
	}
	revokeOut, err := executeDataScopeRevokeApproval(ctx, svc, revokeApproval)
	if err != nil {
		t.Fatal(err)
	}
	if revokeOut["revoked"] != true || revokeOut["grant_id"] != grantID {
		t.Fatalf("revoke executor output = %+v", revokeOut)
	}
	got, _ := svc.Store.GetDataScopeGrantByID(ctx, tenantID, grantID)
	if got != nil {
		t.Fatalf("revoked grant still present")
	}

	// An approved approval with no recorded approver must fail closed.
	noStep := dsWiringApproval(t, svc, tenantID, actor.ID, approver.ID,
		model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|"+tenantID, nil, false)
	if _, err := dataScopeApprovalApprover(ctx, svc, noStep); dsErrCode(err) != httperr.CodeDataScopeApprovalRequired {
		t.Fatalf("missing approver step = %v, want 41310", err)
	}
}

func TestDataScopeObservabilityExecutorsValidateBindings(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	if err := validateDataScopeCapabilityApproval(ctx, svc, &model.Approval{
		TenantID: tenantID, ObjectID: "wrong-dataset", PayloadJSON: `{"dataset_id":"ds-capacity-1","capability":"dataset_only"}`,
	}); dsErrCode(err) != 40000 {
		t.Fatalf("capability object mismatch = %v, want 40000", err)
	}
	if err := validateDataScopePassthroughApproval(ctx, svc, &model.Approval{
		TenantID: tenantID, ObjectID: "ds-1|wrong-assistant", PayloadJSON: `{"dataset_id":"ds-1","assistant_id":"a-1"}`,
	}); dsErrCode(err) != 40000 {
		t.Fatalf("passthrough object mismatch = %v, want 40000", err)
	}
	if err := validateDataScopeEmergencyApproval(ctx, svc, &model.Approval{
		TenantID: tenantID, ObjectID: "wrong-scope", PayloadJSON: `{"scope_type":"dataset","scope_id":"ds-1"}`,
	}); dsErrCode(err) != 40000 {
		t.Fatalf("emergency object mismatch = %v, want 40000", err)
	}
	if _, err := approvalPayloadAs[DataScopeGrantRequest](&model.Approval{PayloadJSON: `{"subject_type":42}`}); dsErrCode(err) != 40000 {
		t.Fatalf("invalid payload = %v, want 40000", err)
	}
}

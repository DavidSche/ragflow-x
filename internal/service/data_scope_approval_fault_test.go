package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// approvalFaultStore injects storage failures into approval reads, including
// reads performed inside a transaction (the DataScope mutation paths verify the
// shared approval through tx, not through the outer store).
type approvalFaultStore struct {
	repository.Store
	failGet   error
	failSteps error
}

func (s *approvalFaultStore) GetApproval(ctx context.Context, tenantID, approvalID string) (*model.Approval, error) {
	if s.failGet != nil {
		return nil, s.failGet
	}
	return s.Store.GetApproval(ctx, tenantID, approvalID)
}

func (s *approvalFaultStore) ListApprovalSteps(ctx context.Context, tenantID, approvalID string) ([]model.ApprovalStep, error) {
	if s.failSteps != nil {
		return nil, s.failSteps
	}
	return s.Store.ListApprovalSteps(ctx, tenantID, approvalID)
}

func (s *approvalFaultStore) WithinTransaction(ctx context.Context, operation func(tx repository.Store) error) error {
	return s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		return operation(&approvalFaultStore{Store: tx, failGet: s.failGet, failSteps: s.failSteps})
	})
}

// ScenarioID: SC-DS-27
// DS-27 requires approval-engine unavailability (including storage failure) to
// fail closed: no activation, grant, revoke or exception may commit without a
// verified approval, and no partial audit/version side effect may survive.
func TestDataScopeApprovalStorageFailureFailsClosed(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	user, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-fault-u", Password: "secret123", Role: "business_user"})
	approver, _ := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-fault-a", Password: "secret123", Role: "tenant_admin"})
	activateDS(t, svc, ds, tenantID, user.ID, approver.ID)

	// One healthy grant exists so revocation can be proven to keep the fact when
	// approval storage is down.
	keepKey := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-keep", model.DataScopeEffectAllow)
	keepAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, keepKey)
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	existing, err := ds.GrantDataScope(ctx, grantReq(tenantID, user.ID, keepAP, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-keep", model.DataScopeEffectAllow))
	if err != nil {
		t.Fatal(err)
	}

	secondTenant, err := svc.CreateTenant(ctx, "ds-fault-pre")
	if err != nil {
		t.Fatal(err)
	}
	secondUser, _ := svc.CreateUser(ctx, secondTenant.ID, "", CreateUserRequest{Username: "ds-fault-u2", Password: "secret123", Role: "business_user"})
	activateAP := dsApproval(t, svc, secondTenant.ID, secondUser.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, "activate|"+secondTenant.ID)

	newKey := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-new", model.DataScopeEffectAllow)
	newAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, newKey)
	revokeAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, existing.ID)
	emAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException, DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "ds-em"))
	passAP := dsApproval(t, svc, tenantID, user.ID, model.ApprovalObjectDataScopePassthroughException, model.ApprovalActionException, DataScopePassthroughExceptionObjectID("ds-pass", "ag-pass"))

	healthy := svc.Store
	stateBefore, _ := healthy.GetDataScopeState(ctx, tenantID)
	auditsBefore, _ := healthy.ListDataScopeAuditEvents(ctx, tenantID, 100)
	newGrantReq := grantReq(tenantID, user.ID, newAP, stateBefore.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-new", model.DataScopeEffectAllow)

	errApprovalDown := errors.New("approval storage unavailable")
	ds.Store = &approvalFaultStore{Store: healthy, failGet: errApprovalDown}

	// Activation must not create state or its first audit row.
	if _, err := ds.InitializeTenantPolicy(ctx, DataScopeInitRequest{
		TenantID: secondTenant.ID, ActorID: secondUser.ID, ApproverID: approver.ID, ApprovalID: activateAP,
	}); !errors.Is(err, errApprovalDown) {
		t.Fatalf("activation under approval outage = %v, want storage error", err)
	}
	if st, _ := healthy.GetDataScopeState(ctx, secondTenant.ID); st != nil {
		t.Fatalf("activation must not commit under approval outage: %+v", st)
	}
	if events, _ := healthy.ListDataScopeAuditEvents(ctx, secondTenant.ID, 100); len(events) != 0 {
		t.Fatalf("activation must not write audit under approval outage: %+v", events)
	}

	// Grant must not create the fact, bump version, or append audit.
	if _, err := ds.GrantDataScope(ctx, newGrantReq); !errors.Is(err, errApprovalDown) {
		t.Fatalf("grant under approval outage = %v, want storage error", err)
	}
	if g, _ := healthy.GetDataScopeGrantByKey(ctx, tenantID, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-new", model.DataScopeEffectAllow); g != nil {
		t.Fatalf("grant must not commit under approval outage: %+v", g)
	}

	// Revocation must leave the existing grant in place.
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{
		TenantID: tenantID, ActorID: user.ID, GrantID: existing.ID, Reason: "fault drill",
		ApprovalID: revokeAP, ExpectedPolicyVersion: &stateBefore.PolicyVersion,
	}); !errors.Is(err, errApprovalDown) {
		t.Fatalf("revoke under approval outage = %v, want storage error", err)
	}
	if g, _ := healthy.GetDataScopeGrantByID(ctx, tenantID, existing.ID); g == nil {
		t.Fatal("revoke must not delete the grant under approval outage")
	}

	// Both exception classes must fail closed, with no fact row.
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-em",
		RequestedBy: user.ID, ApprovedBy: approver.ID, ApprovalID: emAP,
		Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &stateBefore.PolicyVersion,
	}); !errors.Is(err, errApprovalDown) {
		t.Fatalf("emergency exception under approval outage = %v, want storage error", err)
	}
	if exs, _ := healthy.ListDataScopeEmergencyExceptions(ctx, tenantID); len(exs) != 0 {
		t.Fatalf("emergency exception must not commit under approval outage: %+v", exs)
	}
	if _, err := ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-pass", AssistantID: "ag-pass",
		RequestedBy: user.ID, ApprovedBy: approver.ID, ApprovalID: passAP,
		Reason: "pilot", ResidualRiskNotice: "document-level risk remains",
		ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &stateBefore.PolicyVersion,
	}); !errors.Is(err, errApprovalDown) {
		t.Fatalf("passthrough exception under approval outage = %v, want storage error", err)
	}
	if exs, _ := healthy.ListDataScopePassthroughExceptions(ctx, tenantID); len(exs) != 0 {
		t.Fatalf("passthrough exception must not commit under approval outage: %+v", exs)
	}
	if st, _ := healthy.GetDataScopeState(ctx, tenantID); st.PolicyVersion != stateBefore.PolicyVersion {
		t.Fatalf("policy version changed under approval outage: %d -> %d", stateBefore.PolicyVersion, st.PolicyVersion)
	}
	if events, _ := healthy.ListDataScopeAuditEvents(ctx, tenantID, 100); len(events) != len(auditsBefore) {
		t.Fatalf("audit rows changed under approval outage: %d -> %d", len(auditsBefore), len(events))
	}

	// Listing approval steps can fail independently after the approval row was
	// read; that path must fail closed too.
	errStepsDown := errors.New("approval steps unavailable")
	ds.Store = &approvalFaultStore{Store: healthy, failSteps: errStepsDown}
	if _, err := ds.GrantDataScope(ctx, newGrantReq); !errors.Is(err, errStepsDown) {
		t.Fatalf("grant under approval step outage = %v, want storage error", err)
	}
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-em",
		RequestedBy: user.ID, ApprovedBy: approver.ID, ApprovalID: emAP,
		Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &stateBefore.PolicyVersion,
	}); !errors.Is(err, errStepsDown) {
		t.Fatalf("emergency under approval step outage = %v, want storage error", err)
	}
	if st, _ := healthy.GetDataScopeState(ctx, tenantID); st.PolicyVersion != stateBefore.PolicyVersion {
		t.Fatalf("policy version changed under approval step outage: %d -> %d", stateBefore.PolicyVersion, st.PolicyVersion)
	}

	// Recovery: the same pending approvals now commit cleanly, proving the
	// outage left no half-applied state that blocks retries.
	ds.Store = healthy
	if _, err := ds.InitializeTenantPolicy(ctx, DataScopeInitRequest{
		TenantID: secondTenant.ID, ActorID: secondUser.ID, ApproverID: approver.ID, ApprovalID: activateAP,
	}); err != nil {
		t.Fatalf("activation after recovery: %v", err)
	}
	if _, err := ds.GrantDataScope(ctx, newGrantReq); err != nil {
		t.Fatalf("grant after recovery: %v", err)
	}
	stateAfter, _ := healthy.GetDataScopeState(ctx, tenantID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{
		TenantID: tenantID, ActorID: user.ID, GrantID: existing.ID, Reason: "fault drill recovered",
		ApprovalID: revokeAP, ExpectedPolicyVersion: &stateAfter.PolicyVersion,
	}); err != nil {
		t.Fatalf("revoke after recovery: %v", err)
	}
	stateAfter, _ = healthy.GetDataScopeState(ctx, tenantID)
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "ds-em",
		RequestedBy: user.ID, ApprovedBy: approver.ID, ApprovalID: emAP,
		Reason: "incident", ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &stateAfter.PolicyVersion,
	}); err != nil {
		t.Fatalf("emergency after recovery: %v", err)
	}
	stateAfter, _ = healthy.GetDataScopeState(ctx, tenantID)
	if _, err := ds.CreatePassthroughException(ctx, DataScopePassthroughExceptionRequest{
		TenantID: tenantID, DatasetID: "ds-pass", AssistantID: "ag-pass",
		RequestedBy: user.ID, ApprovedBy: approver.ID, ApprovalID: passAP,
		Reason: "pilot", ResidualRiskNotice: "document-level risk remains",
		ExpiresAt: now.Add(time.Hour), ExpectedPolicyVersion: &stateAfter.PolicyVersion,
	}); err != nil {
		t.Fatalf("passthrough after recovery: %v", err)
	}
}

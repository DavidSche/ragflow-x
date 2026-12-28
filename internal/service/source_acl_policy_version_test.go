package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// TestSourceACLProjectionStampsCurrentPolicyVersion closes the live wiring gap
// between the connector ACL policy writer and the passthrough eligibility proof:
// a projection written through the service must carry the current connector
// policy generation, and a later policy edit must leave it fail-closed until it
// is rewritten.
func TestSourceACLProjectionStampsCurrentPolicyVersion(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	now := ds.Now()
	connID := dsInstallConnectorACLFixture(t, svc, tenantID, "link-biz-1", "conn-ds28-ver", actorID, now)

	// No policy row yet: the projection still writes, under generation 0, and
	// cannot prove eligibility.
	if _, err := svc.PutSourceACLProjection(ctx, tenantID, actorID, "link-biz-1", "rag-doc-1", ACLProjectionInput{
		Mode: model.ACLModeRestricted, ACLStatus: model.ACLStatusActive, Reason: "pre-policy projection",
	}); err != nil {
		t.Fatalf("put pre-policy projection: %v", err)
	}
	before, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || before.Eligible || before.ReasonCode != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("pre-policy eligibility = %+v, %v", before, err)
	}

	policy, err := svc.PutConnectorACLPolicy(ctx, tenantID, actorID, connID, ACLPolicyInput{
		Mode: model.ACLModeRestricted, MaxStaleSeconds: 60, Reason: "restrict connector ACL",
	})
	if err != nil || policy == nil || policy.PolicyVersion == 0 {
		t.Fatalf("put policy: %+v, %v", policy, err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeCapability, model.ApprovalActionGrant, DataScopeCapabilityApprovalObjectID("link-biz-1"))
	version := state.PolicyVersion
	if _, err := ds.DeclareDataScopeCapability(ctx, DataScopeCapabilityRequest{
		TenantID: tenantID, DatasetID: "link-biz-1", ConnectorID: connID,
		Capability: "dataset_only", Evidence: "source grants only dataset-level membership",
		DeclaredBy: actorID, ApprovedBy: approverID, ApprovalID: ap,
		ValidUntil: now.Add(24 * time.Hour), ExpectedPolicyVersion: &version,
	}); err != nil {
		t.Fatalf("declare capability: %v", err)
	}

	projection, err := svc.PutSourceACLProjection(ctx, tenantID, actorID, "link-biz-1", "rag-doc-1", ACLProjectionInput{
		Mode: model.ACLModeRestricted, ACLStatus: model.ACLStatusActive, Reason: "project under current policy",
	})
	if err != nil {
		t.Fatalf("put projection: %v", err)
	}
	if projection.PolicyVersion != policy.PolicyVersion {
		t.Fatalf("projection policy version = %d, want current policy generation %d", projection.PolicyVersion, policy.PolicyVersion)
	}
	eligible, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || !eligible.Eligible || eligible.ReasonCode != "dataset_only_proven" {
		t.Fatalf("positive eligibility = %+v, %v", eligible, err)
	}

	next, err := svc.PutConnectorACLPolicy(ctx, tenantID, actorID, connID, ACLPolicyInput{
		Mode: model.ACLModeRestricted, MaxStaleSeconds: 120, Reason: "tighten stale window",
	})
	if err != nil || next == nil || next.PolicyVersion <= policy.PolicyVersion {
		t.Fatalf("bump policy: %+v, %v", next, err)
	}
	stale, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || stale.Eligible || stale.ReasonCode != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("stale eligibility = %+v, %v", stale, err)
	}
	if _, err := ds.RequirePassthroughEligible(ctx, tenantID, "link-biz-1", ""); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
		t.Fatalf("stale RequirePassthroughEligible = %v", err)
	}

	rewritten, err := svc.PutSourceACLProjection(ctx, tenantID, actorID, "link-biz-1", "rag-doc-1", ACLProjectionInput{
		Mode: model.ACLModeRestricted, ACLStatus: model.ACLStatusActive, Reason: "rewrite under new policy",
	})
	if err != nil {
		t.Fatalf("rewrite projection: %v", err)
	}
	if rewritten.PolicyVersion != next.PolicyVersion {
		t.Fatalf("rewritten projection policy version = %d, want %d", rewritten.PolicyVersion, next.PolicyVersion)
	}
	after, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || !after.Eligible {
		t.Fatalf("rewritten eligibility = %+v, %v", after, err)
	}
}

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func dsInstallConnectorACLFixture(t *testing.T, svc *Service, tenantID, datasetID, connectorID, actorID string, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	if err := svc.Store.CreateConnector(ctx, &model.Connector{
		ID: connectorID, TenantID: tenantID, Name: "ds-acl-connector", Provider: "postgres",
		AdapterKind: "native", TargetDatasetID: datasetID, SourceOwnershipKey: "own-" + connectorID,
		SpecJSON: "{}", ScheduleKind: "manual",
	}); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	return connectorID
}

func dsPutACLPolicy(t *testing.T, svc *Service, tenantID, connectorID, mode string, maxStale int, actorID string, now time.Time) *model.ConnectorACLPolicy {
	t.Helper()
	ctx := context.Background()
	if err := svc.Store.UpsertConnectorACLPolicy(ctx, &model.ConnectorACLPolicy{
		ID: id.New(), TenantID: tenantID, ConnectorID: connectorID, Mode: mode,
		MaxStaleSeconds: maxStale, PublicEvidence: "policy:row-level-security",
		UpdatedBy: actorID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("upsert acl policy: %v", err)
	}
	rows, err := svc.Store.ListConnectorACLPolicyByDataset(ctx, tenantID, []string{"link-biz-1"})
	if err != nil || len(rows) == 0 {
		t.Fatalf("read acl policy: %+v, %v", rows, err)
	}
	for i := range rows {
		if rows[i].ConnectorID == connectorID {
			return &rows[i]
		}
	}
	t.Fatalf("acl policy %s not listed", connectorID)
	return nil
}

func dsPutACLProjection(t *testing.T, svc *Service, tenantID, datasetID, docID, mode, status, allow, deny string, observed time.Time, policyVersion int) {
	t.Helper()
	ctx := context.Background()
	now := observed.Add(time.Second)
	if err := svc.Store.UpsertSourceACLProjection(ctx, &model.SourceACLProjection{
		ID: id.New(), TenantID: tenantID, DatasetID: datasetID, RAGFlowDocumentID: docID,
		ACLHash: "aclhash-" + docID, Mode: mode, AllowPrincipalsJSON: allow, DenyPrincipalsJSON: deny,
		ACLObservedAt: observed, ACLProjectedAt: now, ACLEffectiveAt: now,
		ACLStatus: status, PublicEvidence: "policy:row-level-security",
		PolicyVersion: policyVersion, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("upsert acl projection: %v", err)
	}
}

// TestDataScopeNativeRetrievalEvidenceReportsDegradation closes the DS-25
// evidence half: a native retrieval page keeps its fail-open delivery, but any
// unavailable/dropped ACL evidence is explicitly degraded and never reported
// as complete. A fully verified clean page is the only non-degraded output.
func TestDataScopeNativeRetrievalEvidenceReportsDegradation(t *testing.T) {
	svc, _, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	connID := dsInstallConnectorACLFixture(t, svc, tenantID, "link-biz-1", "conn-ds25", actorID, time.Now().UTC())

	// No inherit/public policy: restricted membership-only ACL is clean.
	degraded := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if degraded.Completeness != TurnEvidenceComplete || degraded.Degraded || !degraded.ACLVerified || len(degraded.Sources) != 1 {
		t.Fatalf("restricted clean evidence = %+v", degraded)
	}

	now := time.Now().UTC()
	if policy := dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 60, actorID, now); policy == nil {
		t.Fatal("missing policy")
	}
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`["`+actorID+`"]`, `[]`, now.Add(-10*time.Second), 1)
	clean := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if clean.Completeness != TurnEvidenceComplete || clean.Degraded || clean.ACLDropped != 0 || len(clean.Sources) != 1 {
		t.Fatalf("verified inherit evidence = %+v", clean)
	}

	// Denied principal is filtered by source ACL and must mark the page degraded.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`[]`, `["`+actorID+`"]`, now.Add(-10*time.Second), 1)
	denied := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if denied.Completeness != TurnEvidencePartial || !denied.Degraded || denied.ACLDropped != 1 || len(denied.Sources) != 0 {
		t.Fatalf("denied evidence = %+v", denied)
	}

	// Unavailable ACL status fails closed at chunk level and is degraded.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusUnavailable,
		`["`+actorID+`"]`, `[]`, now.Add(-10*time.Second), 1)
	unavailable := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if unavailable.Completeness != TurnEvidencePartial || !unavailable.Degraded || unavailable.ACLDropped != 1 {
		t.Fatalf("unavailable evidence = %+v", unavailable)
	}

	// A stale observation only blocks an `outdated` projection (an `active`
	// projection is server-observed and has no stale window); either way it is
	// degraded evidence.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusOutdated,
		`["`+actorID+`"]`, `[]`, now.Add(-2*time.Minute), 1)
	stale := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if stale.Completeness != TurnEvidencePartial || !stale.Degraded || stale.ACLDropped != 1 {
		t.Fatalf("stale evidence = %+v", stale)
	}
	dsPutACLPolicy(t, svc, tenantID, connID, "not-a-mode", 60, actorID, now)
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`["`+actorID+`"]`, `[]`, now.Add(-10*time.Second), 1)
	unknownMode := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1", "chunk_id": "chunk-1"}})
	if unknownMode.Completeness != TurnEvidencePartial || !unknownMode.Degraded || unknownMode.ACLDropped != 1 {
		t.Fatalf("unknown mode evidence = %+v", unknownMode)
	}

	// Missing chunk identity is partial degraded even if ACL is clean.
	dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 60, actorID, now)
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`["`+actorID+`"]`, `[]`, now.Add(-10*time.Second), 1)
	missingChunk := svc.buildNativeRetrievalEvidence(ctx, tenantID, actorID, "link-biz-1", "rag-biz-1",
		[]map[string]interface{}{{"document_id": "rag-doc-1"}})
	if missingChunk.Completeness != TurnEvidencePartial || !missingChunk.Degraded || !missingChunk.ACLVerified {
		t.Fatalf("missing chunk identity evidence = %+v", missingChunk)
	}
}

// TestDataScopePassthroughEligibilityFailClosedMatrix closes DS-28: passthrough
// eligibility needs a live capability declaration and a fresh active projection
// with no unresolved ACL principals; missing policy/projection or any negative
// fact refuses passthrough with 41312 rather than 41311/allow.
func TestDataScopePassthroughEligibilityFailClosedMatrix(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()

	missing, err := ds.EvaluatePassthroughEligibility(ctx, "tenant-without-state", "link-biz-1", "")
	if err != nil || missing.ReasonCode != model.DataScopeReasonStateMissing {
		t.Fatalf("missing state eligibility = %+v, %v", missing, err)
	}
	if _, err := ds.RequirePassthroughEligible(ctx, "tenant-without-state", "link-biz-1", ""); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
		t.Fatalf("missing state RequirePassthroughEligible = %v", err)
	}

	now := ds.Now()
	connID := dsInstallConnectorACLFixture(t, svc, tenantID, "link-biz-1", "conn-ds28", actorID, now)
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

	// Capability alone is not enough: missing policy row is not proof.
	noPolicy, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || noPolicy.Eligible || noPolicy.ReasonCode != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("no policy eligibility = %+v, %v", noPolicy, err)
	}
	if _, err := ds.RequirePassthroughEligible(ctx, tenantID, "link-biz-1", ""); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
		t.Fatalf("no policy Require = %v", err)
	}

	// inherit mode without a projection/max stale is not proof. The first
	// upsert creates the row (DB default stale window), the second explicitly
	// sets max_stale_seconds=0 through the conflict-update path.
	dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 60, actorID, now)
	policy := dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 0, actorID, now)
	if policy == nil || policy.MaxStaleSeconds != 0 {
		t.Fatalf("setup inherit zero-stale policy = %+v", policy)
	}
	zeroStale, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || zeroStale.Eligible || zeroStale.ReasonCode != model.DataScopeReasonEvidenceUnverified {
		t.Fatalf("zero stale eligibility = %+v, %v", zeroStale, err)
	}

	policy = dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeRestricted, 60, actorID, now)
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
	eligible, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || !eligible.Eligible || eligible.ReasonCode != "dataset_only_proven" || eligible.ResidualRisk {
		t.Fatalf("positive eligibility = %+v, %v", eligible, err)
	}
	if _, err := ds.RequirePassthroughEligible(ctx, tenantID, "link-biz-1", ""); err != nil {
		t.Fatalf("positive Require = %v", err)
	}

	negativeCases := []struct {
		name   string
		mutate func() *model.ConnectorACLPolicy
	}{
		{"allow principals", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
				`["alice"]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
			return policy
		}},
		{"deny principals", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
				`[]`, `["bob"]`, now.Add(-10*time.Second), policy.PolicyVersion)
			return policy
		}},
		{"projection inherit", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
				`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
			return policy
		}},
		{"projection outdated", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusOutdated,
				`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
			return policy
		}},
		{"projection unavailable", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusUnavailable,
				`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
			return policy
		}},
		{"projection stale", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
				`[]`, `[]`, now.Add(-2*time.Minute), policy.PolicyVersion)
			return policy
		}},
		{"projection policy version mismatch", func() *model.ConnectorACLPolicy {
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
				`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion-1)
			return policy
		}},
		{"policy inherit", func() *model.ConnectorACLPolicy {
			p := dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 60, actorID, now)
			dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
				`[]`, `[]`, now.Add(-10*time.Second), p.PolicyVersion)
			return p
		}},
		{"projection missing", func() *model.ConnectorACLPolicy {
			return dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeRestricted, 60, actorID, now)
		}},
	}
	for _, tc := range negativeCases {
		current := tc.mutate()
		got, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
		if err != nil || got.Eligible || got.ReasonCode != model.DataScopeReasonEvidenceUnverified {
			t.Fatalf("%s eligibility = %+v, %v (policy=%+v)", tc.name, got, err, current)
		}
		if _, err := ds.RequirePassthroughEligible(ctx, tenantID, "link-biz-1", ""); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
			t.Fatalf("%s Require = %v", tc.name, err)
		}
	}

	// Restricted tenant mode refuses even a previously positive declaration.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeRestricted, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-10*time.Second), policy.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	expected := state.PolicyVersion
	if _, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approverID, Reason: "ds28 restricted", ExpectedPolicyVersion: &expected}); err != nil {
		t.Fatalf("enter restricted: %v", err)
	}
	restricted, err := ds.EvaluatePassthroughEligibility(ctx, tenantID, "link-biz-1", "")
	if err != nil || restricted.Eligible || restricted.ReasonCode != model.DataScopeReasonRestrictedMode {
		t.Fatalf("restricted eligibility = %+v, %v", restricted, err)
	}
	if _, err := ds.RequirePassthroughEligible(ctx, tenantID, "link-biz-1", ""); dsErrCode(err) != httperr.CodeDataScopePassthroughIneligible {
		t.Fatalf("restricted Require = %v", err)
	}
}

// TestDataScopePolicyInputsInvalidateOldProjectionAndBoundary closes DS-25
// semantic upgrade and DS-29 boundary clamping: policy input changes invalidate
// a previously sealed projection, and valid_until is clamped to the earliest
// readable time-bearing fact (role/tenant grants, emergency exception, ACL
// observation window). Unavailable or restricted facts refuse sealing.
func TestDataScopePolicyInputsInvalidateOldProjectionAndBoundary(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	now := ds.Now()
	state, _ := svc.Store.GetDataScopeState(ctx, tenantID)

	role := &model.Role{ID: id.New(), TenantID: tenantID, Name: "ds-boundary-role", Scope: model.RoleScopeTenant, Status: model.RoleStatusActive}
	if err := svc.Store.CreateRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.AssignUserRole(ctx, actorID, role.ID); err != nil {
		t.Fatal(err)
	}
	roleExpiry := now.Add(90 * time.Second)
	roleKey := DataScopeGrantKey(model.DataScopeSubjectRole, role.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	roleAP := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, roleKey)
	roleReq := grantReq(tenantID, actorID, roleAP, state.PolicyVersion, model.DataScopeSubjectRole, role.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	roleReq.ExpiresAt = &roleExpiry
	if _, err := ds.GrantDataScope(ctx, roleReq); err != nil {
		t.Fatal(err)
	}

	boundary := func(input map[string]string) (string, bool) {
		t.Helper()
		subjects, err := svc.dataScopeSubjects(ctx, tenantID, actorID)
		if err != nil {
			t.Fatal(err)
		}
		state, err := svc.Store.GetDataScopeState(ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		if input == nil {
			input = map[string]string{}
		}
		until, err := svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "", []string{"link-biz-1"}, state, subjects, now, input)
		if err != nil {
			if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
				t.Fatalf("boundary error = %v, want 41314", err)
			}
			return err.Error(), false
		}
		return until.Format(time.RFC3339), true
	}

	if got, ok := boundary(nil); !ok || got != roleExpiry.UTC().Format(time.RFC3339) {
		t.Fatalf("role expiry boundary = %s (%v), want %s", got, ok, roleExpiry)
	}

	// A tenant-scope grant expiry earlier than the role expiry wins.
	tenantExpiry := now.Add(70 * time.Second)
	tenantKey := DataScopeGrantKey(model.DataScopeSubjectTenant, tenantID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	tenantAP := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, tenantKey)
	tenantReq := grantReq(tenantID, actorID, tenantAP, state.PolicyVersion+1, model.DataScopeSubjectTenant, tenantID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	tenantReq.ExpiresAt = &tenantExpiry
	if _, err := ds.GrantDataScope(ctx, tenantReq); err != nil {
		t.Fatal(err)
	}
	if got, ok := boundary(nil); !ok || got != tenantExpiry.UTC().Format(time.RFC3339) {
		t.Fatalf("tenant grant boundary = %s (%v), want %s", got, ok, tenantExpiry)
	}

	// An emergency exception expiry earlier than every grant wins as well.
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	emergencyExpiry := now.Add(30 * time.Second)
	emergencyAP := dsApproval(t, svc, tenantID, actorID,
		model.ApprovalObjectDataScopeEmergencyException, model.ApprovalActionException,
		DataScopeEmergencyExceptionObjectID(model.DataScopeSelectorDataset, "link-biz-1"))
	ev := state.PolicyVersion
	if _, err := ds.CreateEmergencyException(ctx, DataScopeEmergencyExceptionRequest{
		TenantID: tenantID, ScopeType: model.DataScopeSelectorDataset, ScopeID: "link-biz-1",
		RequestedBy: actorID, ApprovedBy: approverID, ApprovalID: emergencyAP,
		Reason: "boundary test", ExpiresAt: emergencyExpiry, ExpectedPolicyVersion: &ev,
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok := boundary(nil); !ok || got != emergencyExpiry.UTC().Format(time.RFC3339) {
		t.Fatalf("emergency boundary = %s (%v), want %s", got, ok, emergencyExpiry)
	}

	// Source ACL observation + strictest max_stale clamps the boundary and is
	// fingerprinted in policyInput; a projection change invalidates the hash.
	connID := dsInstallConnectorACLFixture(t, svc, tenantID, "link-biz-1", "conn-boundary", actorID, now)
	policy := dsPutACLPolicy(t, svc, tenantID, connID, model.ACLModeInherit, 60, actorID, now)
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-50*time.Second), policy.PolicyVersion)
	input := map[string]string{}
	got, ok := boundary(input)
	aclExpiry := now.Add(10 * time.Second).UTC().Format(time.RFC3339)
	if !ok || got != aclExpiry {
		t.Fatalf("acl boundary = %s (%v), want %s", got, ok, aclExpiry)
	}
	if input["data_scope_mode"] != model.DataScopeModeEnforcing || !strings.Contains(input["source_acl_summary"], "projection:link-biz-1:rag-doc-1") {
		t.Fatalf("policy input = %+v", input)
	}
	firstHash := input["source_acl_summary"]
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusOutdated,
		`["alice"]`, `[]`, now.Add(-50*time.Second), policy.PolicyVersion)
	if errOrUntil, ok := boundary(input); !ok {
		t.Fatalf("outdated fresh ACL should still seal a bounded projection: %s", errOrUntil)
	}
	if input["source_acl_summary"] == firstHash {
		t.Fatalf("ACL change did not invalidate source_acl_summary fingerprint: %s", firstHash)
	}

	// Unavailable ACL evidence refuses to seal.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusUnavailable,
		`[]`, `[]`, now.Add(-50*time.Second), policy.PolicyVersion)
	if msg, ok := boundary(nil); ok || !strings.Contains(msg, "authorization projection ACL status is unavailable") {
		t.Fatalf("unavailable ACL boundary = %s (%v)", msg, ok)
	}

	// A policy that promises document ACL with no projection refuses to seal.
	if err := svc.Store.DeleteSourceACLProjection(ctx, tenantID, "link-biz-1", "rag-doc-1"); err != nil {
		t.Fatal(err)
	}
	if msg, ok := boundary(nil); ok || !strings.Contains(msg, "authorization projection ACL evidence is missing") {
		t.Fatalf("missing ACL projection boundary = %s (%v)", msg, ok)
	}

	// Restricted mode refuses sealing after all ACL facts are readable again.
	dsPutACLProjection(t, svc, tenantID, "link-biz-1", "rag-doc-1", model.ACLModeInherit, model.ACLStatusActive,
		`[]`, `[]`, now.Add(-50*time.Second), policy.PolicyVersion)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	expected := state.PolicyVersion
	if _, err := ds.EnterRestrictedMode(ctx, DataScopeModeChangeRequest{TenantID: tenantID, ActorID: approverID, Reason: "boundary restricted", ExpectedPolicyVersion: &expected}); err != nil {
		t.Fatal(err)
	}
	if msg, ok := boundary(nil); ok || !strings.Contains(msg, "tenant DataScope is in restricted mode") {
		t.Fatalf("restricted boundary = %s (%v)", msg, ok)
	}
}

func TestAuthorizationProjectionInvalidatedByRuleSemanticsVersion(t *testing.T) {
	svc, _, tenantID, _ := newDataScopeKernel(t)
	ctx := context.Background()
	now := time.Now().UTC()
	snapshot := projectionTestSnapshot(t, svc, tenantID, "", "req-ds25", "[]")
	snapshotID := snapshot.ID
	legacy := &model.AuthorizationProjection{
		ID: id.New(), TenantID: tenantID, AnswerSnapshotID: snapshotID, PrincipalID: "user-1",
		Channel: "api", PolicyVersion: "authorization.v1", PolicySchemaVersion: "authorization.v1",
		PolicyEvaluatedAt: now.Add(-time.Minute), PolicyInputHash: "legacy-input",
		DecisionHash: "legacy-decision", AnswerVisibility: "visible", ContentVisibility: "visible",
		CitationVisibility: "visible", ArtifactVisibility: "visible", ExecutionVisibility: "visible",
		MetadataVisibility: "visible", ActionsVisibility: "visible", RedactionReasonsJSON: "[]",
		CreatedAt: now.Add(-time.Minute),
	}
	if err := svc.Store.CreateAuthorizationProjection(ctx, legacy); err != nil {
		t.Fatalf("create legacy projection: %v", err)
	}
	fresh, err := svc.ensureAuthorizationProjection(ctx, "user-1", tenantID, snapshotID, "user-1", "api")
	if err != nil {
		t.Fatalf("ensure projection: %v", err)
	}
	if fresh.ID == legacy.ID || fresh.PolicyVersion != model.AnswerPolicyVersion || fresh.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
		t.Fatalf("fresh projection = %+v, legacy = %+v", fresh, legacy)
	}
	storedLegacy, err := svc.Store.GetAuthorizationProjectionAny(ctx, tenantID, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if storedLegacy.ID != fresh.ID {
		t.Fatalf("newest projection = %+v, want fresh %s (legacy immutable %s)", storedLegacy, fresh.ID, legacy.ID)
	}
	if _, err := svc.ensureAuthorizationProjection(ctx, "user-1", tenantID, snapshotID, "user-1", "api"); err != nil {
		t.Fatalf("reuse fresh projection: %v", err)
	}
}

// TestDataScopeDecisionRebuildRejectsTamperedAuditEvent closes the DS-31
// tamper negative: mutating an audit row breaks the hash chain and rebuild
// refuses with 41314 rather than replaying forged evidence.
func TestDataScopeDecisionRebuildRejectsTamperedAuditEvent(t *testing.T) {
	ctx := context.Background()
	dsn := testSQLiteDSN(t, "ds-rebuild.db")
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	store := repository.NewStore(gdb)
	svc := New(store, ragflow.NewMock(), jwt.NewManager("secret", 24), "key")
	if err := svc.BootstrapAdmin(ctx, "admin", "admin123"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tenant, err := svc.CreateTenant(ctx, "ds-tamper-tenant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	ds := NewDataScopeService(store)
	ds.Bindings = allowAllBindings{}
	ds.Now = func() time.Time { return now }
	user, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "ds-tamper-user", Password: "secret123", Role: "business_user"})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenant.ID, "", CreateUserRequest{Username: "ds-tamper-ap", Password: "secret123", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenant.ID, user.ID, approver.ID)
	state, _ := store.GetDataScopeState(ctx, tenant.ID)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenant.ID, user.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenant.ID, user.ID, ap, state.PolicyVersion, model.DataScopeSubjectUser, user.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-1", model.DataScopeEffectAllow)); err != nil {
		t.Fatal(err)
	}
	eval := dsEvalDataset(tenant.ID, user.ID, "ds-1")
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenant.ID, 2, eval, now); err != nil {
		t.Fatalf("clean rebuild: %v", err)
	}
	dsGrantForTest(t, svc, ds, tenant.ID, user.ID, model.DataScopeSubjectUser, user.ID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-2", model.DataScopeEffectAllow)
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenant.ID, 3, eval, now); err != nil {
		t.Fatalf("clean v3 rebuild: %v", err)
	}
	if err := gdb.Exec("UPDATE rgx_data_scope_audit_event SET reason = ? WHERE tenant_id = ? AND new_policy_version = ?",
		"tampered reason", tenant.ID, 2).Error; err != nil {
		t.Fatalf("tamper audit row: %v", err)
	}
	rebuilt, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenant.ID, 2, eval, now)
	if err == nil || rebuilt != nil || dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("tampered rebuild = %+v, %v (want 41314)", rebuilt, err)
	}
	// The same tamper also breaks rebuilding a later version because the chain
	// carries forward.
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenant.ID, 3, eval, now); err == nil || dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("later rebuild over tampered chain = %v (want 41314)", err)
	}
}

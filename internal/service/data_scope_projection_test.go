package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

func projectionTestSnapshot(t *testing.T, svc *Service, tenantID, assistantID, requestID, citationsJSON string) *model.AnswerSnapshot {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	run := &model.AnswerRun{
		ID: id.New(), TenantID: tenantID, SessionID: "ds-projection-session",
		AssistantID: assistantID, QuestionRef: "question", RequestID: requestID,
		LifecycleState: model.AnswerLifecycleCompleted, AnswerStatus: model.AnswerStatusAnswered,
		CompletionReason: model.CompletionReasonNormal, CreatedAt: now, CompletedAt: &now,
	}
	if err := svc.Store.CreateAnswerRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	snapshot := &model.AnswerSnapshot{
		ID: id.New(), TenantID: tenantID, AnswerRunID: run.ID,
		AnswerSchemaVersion: model.AnswerSchemaVersion,
		LifecycleState:      model.AnswerLifecycleCompleted,
		AnswerStatus:        model.AnswerStatusAnswered,
		CompletionReason:    model.CompletionReasonNormal,
		ReasonCode:          "ANSWER_DELIVERED", UserMessage: "question",
		Content: "answer", CitationsJSON: citationsJSON,
		ArtifactsJSON: "[]", ExecutionJSON: "{}", LimitationsJSON: "[]", ActionsJSON: "[]",
		CanonicalHash: id.New(), HashAlgorithm: model.AnswerHashAlgorithm,
		BindingStatus: "unbound", CreatedAt: now, CompletedAt: &now,
	}
	if err := svc.Store.CreateAnswerSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	return snapshot
}

func TestAuthorizationProjectionBoundaryClampsGrantCapabilityAndRelation(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	grantExpiry := fixedNow.Add(4 * time.Minute)
	reviewDue := fixedNow.Add(6 * time.Hour)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	approvalID := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, actorID, approvalID, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	req.ExpiresAt = &grantExpiry
	req.ReviewDueAt = &reviewDue
	if _, err := ds.GrantDataScope(ctx, req); err != nil {
		t.Fatalf("grant: %v", err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	subjects, err := svc.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		t.Fatal(err)
	}

	// DS-29: valid_until may not exceed the earliest time-bearing fact.
	boundary, err := svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "", []string{"link-biz-1"}, state, subjects, fixedNow, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !boundary.Equal(grantExpiry) {
		t.Fatalf("boundary = %s, want earliest grant expiry %s", boundary, grantExpiry)
	}

	// Grants on other resource types (project/assistant selectors) also carry
	// expires_at/review_due_at and must clamp the same boundary.
	projectExpiry := fixedNow.Add(2 * time.Minute)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	projectKey := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceProject, model.DataScopeSelectorProject, "proj-1", model.DataScopeEffectAllow)
	projectApproval := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, projectKey)
	projectReq := grantReq(tenantID, actorID, projectApproval, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceProject, model.DataScopeSelectorProject, "proj-1", model.DataScopeEffectAllow)
	projectReq.ExpiresAt = &projectExpiry
	if _, err := ds.GrantDataScope(ctx, projectReq); err != nil {
		t.Fatalf("project grant: %v", err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	boundary, err = svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "", []string{"link-biz-1"}, state, subjects, fixedNow, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !boundary.Equal(projectExpiry) {
		t.Fatalf("boundary = %s, want project grant expiry %s", boundary, projectExpiry)
	}

	// Source capability expiry clamps earlier than either grant.
	capUntil := fixedNow.Add(90 * time.Second)
	if err := svc.Store.UpsertDataScopeCapability(ctx, &model.DataScopeCapabilityDeclaration{
		ID: id.New(), TenantID: tenantID, DatasetID: "link-biz-1", ConnectorID: "conn-1",
		Capability: "dataset_only", Evidence: "test", DeclaredBy: actorID, ApprovedBy: actorID,
		ApprovalID: "ap-cap", Version: 1, ValidUntil: capUntil,
		PolicyVersion: state.PolicyVersion, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		CreatedAt: fixedNow, UpdatedAt: fixedNow,
	}); err != nil {
		t.Fatalf("capability: %v", err)
	}
	boundary, err = svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "", []string{"link-biz-1"}, state, subjects, fixedNow, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !boundary.Equal(capUntil) {
		t.Fatalf("boundary = %s, want capability expiry %s", boundary, capUntil)
	}

	// Assistant relation verification validity clamps even earlier.
	relationUntil := fixedNow.Add(30 * time.Second)
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, relationUntil, []string{"rag-biz-1"})
	boundary, err = svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "chat-biz-1", []string{"link-biz-1"}, state, subjects, fixedNow, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !boundary.Equal(relationUntil) {
		t.Fatalf("boundary = %s, want relation expiry %s", boundary, relationUntil)
	}

	// An expired relation must refuse to seal a projection (DS-29/DS-32).
	rel, err := svc.Store.GetDataScopeAssistantRelation(ctx, tenantID, "chat-biz-1")
	if err != nil {
		t.Fatal(err)
	}
	rel.RelationValidUntil = fixedNow.Add(-time.Second)
	if err := svc.Store.UpsertDataScopeAssistantRelation(ctx, rel); err != nil {
		t.Fatal(err)
	}
	_, err = svc.authorizationProjectionBoundary(ctx, tenantID, actorID, "chat-biz-1", []string{"link-biz-1"}, state, subjects, fixedNow, map[string]string{})
	if dsErrCode(err) != httperr.CodeDataScopeEvidenceUnverifiable {
		t.Fatalf("expired relation boundary = %v, want 41314", err)
	}
}

func TestAuthorizationProjectionReusableRequiresVersionSchemaBoundaryAndHash(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	future := now.Add(time.Minute)
	past := now.Add(-time.Second)
	base := &model.AuthorizationProjection{
		PolicyVersion: model.AnswerPolicyVersion, PolicySchemaVersion: model.DataScopePolicySchemaVersion,
		PolicyRevision: 4, PolicyValidUntil: &future, PolicyInputHash: "in", DecisionHash: "dec",
		CitationVisibility: model.AuthorizationVisibilityVisible, RedactionReasonsJSON: "[]",
	}
	fresh := *base
	cases := []struct {
		name   string
		mutate func(existing *model.AuthorizationProjection)
		want   bool
	}{
		{name: "reusable", mutate: func(*model.AuthorizationProjection) {}, want: true},
		{name: "missing valid_until", mutate: func(p *model.AuthorizationProjection) { p.PolicyValidUntil = nil }},
		{name: "expired valid_until", mutate: func(p *model.AuthorizationProjection) { p.PolicyValidUntil = &past }},
		{name: "old authorization v1", mutate: func(p *model.AuthorizationProjection) { p.PolicyVersion = "authorization.v1" }},
		{name: "schema mismatch", mutate: func(p *model.AuthorizationProjection) { p.PolicySchemaVersion = "" }},
		{name: "revision mismatch", mutate: func(p *model.AuthorizationProjection) { p.PolicyRevision = 3 }},
		{name: "input hash mismatch", mutate: func(p *model.AuthorizationProjection) { p.PolicyInputHash = "other" }},
		{name: "decision hash mismatch", mutate: func(p *model.AuthorizationProjection) { p.DecisionHash = "other" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			existing := *base
			tc.mutate(&existing)
			if got := authorizationProjectionReusable(&existing, &fresh, now); got != tc.want {
				t.Fatalf("reusable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEnsureAuthorizationProjectionAppendsReplacementWhenStale(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-proj-1", TenantID: tenantID, RAGFlowDatasetID: "rag-proj-1", Name: "proj-kb", Sensitivity: "internal",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	grantExpiry := now.Add(10 * time.Minute)
	key := DataScopeGrantKey(model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-proj-1", model.DataScopeEffectAllow)
	approvalID := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	req := grantReq(tenantID, actorID, approvalID, state.PolicyVersion,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-proj-1", model.DataScopeEffectAllow)
	req.ExpiresAt = &grantExpiry
	if _, err := ds.GrantDataScope(ctx, req); err != nil {
		t.Fatalf("grant: %v", err)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	dsBindRelation(t, svc, ds, tenantID, actorID, "assistant-ds", state.PolicyVersion, now.Add(3*time.Minute), []string{"rag-biz-1"})
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)

	citationJSON, _ := json.Marshal([]model.AnswerCitation{{
		ID: "c1", DatasetID: "link-proj-1", ChunkID: "chunk-1", CitationLocator: "doc#L1",
	}})
	snapshot := projectionTestSnapshot(t, svc, tenantID, "assistant-ds", "req-ds-projection-1", string(citationJSON))

	first, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	if first.PolicyRevision != state.PolicyVersion || first.PolicySchemaVersion != model.DataScopePolicySchemaVersion ||
		first.PolicyValidUntil == nil || !first.PolicyValidUntil.After(now) {
		t.Fatalf("projection version/boundary missing: %+v", first)
	}
	if first.PolicyValidUntil.After(now.Add(3 * time.Minute)) {
		t.Fatalf("projection boundary %s exceeds relation validity", first.PolicyValidUntil)
	}

	// Same inputs within valid_until reuse the existing immutable row.
	reused, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if reused.ID != first.ID {
		t.Fatalf("valid projection was not reused: %s vs %s", reused.ID, first.ID)
	}

	// Simulate an expired persisted projection (or one with no valid_until):
	// ensure must append a fresh projection, never return the stale row.
	stale := *first
	stale.ID = id.New()
	expired := time.Now().UTC().Add(-time.Second)
	stale.PolicyValidUntil = &expired
	stale.CreatedAt = time.Now().UTC()
	if err := svc.Store.CreateAuthorizationProjection(ctx, &stale); err != nil {
		t.Fatalf("insert stale projection: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	recomputed, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("recompute: %v", err)
	}
	if recomputed.ID == stale.ID {
		t.Fatalf("expired projection was reused: %+v", recomputed)
	}
	if recomputed.PolicyValidUntil == nil || !recomputed.PolicyValidUntil.After(time.Now().UTC()) {
		t.Fatalf("recomputed projection lacks a live boundary: %+v", recomputed)
	}

	// Old authorization.v1 rows must never be returned as trusted projections.
	legacy := *recomputed
	legacy.ID = id.New()
	legacy.PolicyVersion = "authorization.v1"
	legacy.PolicySchemaVersion = ""
	legacy.CreatedAt = time.Now().UTC()
	if err := svc.Store.CreateAuthorizationProjection(ctx, &legacy); err != nil {
		t.Fatalf("insert legacy projection: %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	migrated, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, snapshot.ID, actorID, "web")
	if err != nil {
		t.Fatalf("legacy recompute: %v", err)
	}
	if migrated.ID == legacy.ID || migrated.PolicyVersion != model.AnswerPolicyVersion {
		t.Fatalf("legacy v1 projection was reused: %+v", migrated)
	}

	// Missing snapshot still reports not found rather than fabricating a row.
	if _, err := svc.ensureAuthorizationProjection(ctx, actorID, tenantID, "missing-snapshot", actorID, "web"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing snapshot error = %v", err)
	}
}

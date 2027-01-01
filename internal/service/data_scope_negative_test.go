package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

// dsGrantForTest performs one approved grant at the tenant's current policy
// version so tests can compose several subjects without repeating boilerplate.
func dsGrantForTest(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, subjectType, subjectID, resourceType, selectorType, selectorID, effect string) {
	t.Helper()
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(subjectType, subjectID, resourceType, selectorType, selectorID, effect)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	if _, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		subjectType, subjectID, resourceType, selectorType, selectorID, effect)); err != nil {
		t.Fatalf("grant %s %s %s %s/%s: %v", subjectType, subjectID, effect, selectorType, selectorID, err)
	}
}

// TestDataScopeActivatedNoGrantDeniesListAndDirectAccess closes DS-01: an
// activated tenant with a state row but no grant must return an empty dataset
// list and refuse every direct business entry point.
func TestDataScopeActivatedNoGrantDeniesListAndDirectAccess(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	if state.PolicyVersion == 0 {
		t.Fatalf("activated state must carry a policy version: %+v", state)
	}

	items, err := svc.FilterDatasetsForActor(ctx, actorID, []DatasetSummary{
		{ID: "link-biz-1", TenantID: tenantID, Name: "biz-kb"},
	})
	if err != nil {
		t.Fatalf("filter datasets: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("list with no grant = %+v, want empty", items)
	}
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-biz-1"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("direct dataset access with no grant = %v, want 41316", err)
	}

	// Even with a verified assistant relation, an unbound grant list denies the
	// assistant entry rather than falling back to compatibility mode.
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	if _, err := svc.enforceBusinessTargetByID(ctx, tenantID, actorID, "chat", "chat-biz-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("direct assistant access with no grant = %v, want 41316", err)
	}
}

// TestDataScopeDirectRouteBRefusedBeforeEngine closes DS-02: with only A
// granted, every direct B entry point is refused and the engine mock never
// receives B's dataset id.
func TestDataScopeDirectRouteBRefusedBeforeEngine(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	scope := TenantScope{Kind: TenantScopeCurrent, ActorTenantID: tenantID, AllowedTenantIDs: []string{tenantID}}
	live := svc.RAGFlow.(*dsBusinessClient)

	// 检索: B is refused before the provider call; A reaches the provider with
	// only A's engine id.
	if _, err := svc.TestDatasetRetrieval(ctx, actorID, scope, "link-biz-2", DatasetRetrievalTestInput{Question: "q"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("retrieval on ungranted B = %v, want 41316", err)
	}
	if got := live.LastRetrievalTestingRequest(); got != nil {
		t.Fatalf("ungranted retrieval reached provider: %+v", got)
	}
	if _, err := svc.TestDatasetRetrieval(ctx, actorID, scope, "link-biz-1", DatasetRetrievalTestInput{Question: "q"}); err != nil {
		t.Fatalf("retrieval on granted A = %v", err)
	}
	got := live.LastRetrievalTestingRequest()
	if got == nil || len(got.DatasetIDs) != 1 || got.DatasetIDs[0] != "rag-biz-1" {
		t.Fatalf("provider retrieval ids = %+v, want only rag-biz-1", got)
	}

	// 引用: chunk read against B is refused.
	if _, err := svc.GetChatChunk(ctx, tenantID, actorID, "rag-biz-2", "doc-b", "chunk-b", false); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("citation on ungranted B = %v, want 41316", err)
	}
	// 预览: preview against B is refused before reading document content.
	if _, _, err := svc.GetDocumentContentForScope(ctx, scope, actorID, "link-biz-2", "doc-b"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("preview on ungranted B = %v, want 41316", err)
	}
	// 导出: answer snapshot export and dataset CSV export both omit/refuse B.
	snapshot := &model.AnswerSnapshot{
		ID: id.New(), TenantID: tenantID,
		AnswerSchemaVersion: model.AnswerSchemaVersion, LifecycleState: "delivered",
		AnswerStatus: model.AnswerStatusAnswered, CompletionReason: model.CompletionReasonNormal,
		ReasonCode: "TEST_ANSWERED", Content: "answer", CitationsJSON: `[{"dataset_id":"link-biz-2"}]`,
		CanonicalHash: id.New() + id.New(), HashAlgorithm: "sha256", BindingStatus: "unbound",
	}
	if err := svc.Store.CreateAnswerSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateAuditExportForAnswer(ctx, approverID, tenantID, AuditExportInput{
		AnswerSnapshotID: snapshot.ID, IdempotencyKey: "ds-neg-export-1", TraceID: "trace-neg-export",
	}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("answer export citing ungranted B = %v, want 41316", err)
	}
	rows, data, err := svc.ExportDatasetsForActor(ctx, scope, actorID)
	if err != nil {
		t.Fatalf("dataset export: %v", err)
	}
	if rows != 1 || !strings.Contains(string(data), "link-biz-1") || strings.Contains(string(data), "link-biz-2") || strings.Contains(string(data), "rag-biz-2") {
		t.Fatalf("dataset export rows=%d data=%q, want only A", rows, string(data))
	}
}

// TestDataScopeAssistantWithTwoDatasetsOnlyOneGranted closes DS-03: a chat
// bound to A+B is hidden and refuses direct invocation when only A is granted;
// no partial answer is produced for the ungranted dataset.
func TestDataScopeAssistantWithTwoDatasetsOnlyOneGranted(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	shadow, err := svc.Store.GetChatShadow(ctx, tenantID, "chat-biz-1", false)
	if err != nil || shadow == nil {
		t.Fatalf("chat shadow: %+v, %v", shadow, err)
	}
	shadow.DatasetIDs = "link-biz-1,link-biz-2"
	if err := svc.Store.UpsertChatShadow(ctx, shadow); err != nil {
		t.Fatal(err)
	}
	live := svc.RAGFlow.(*dsBusinessClient)
	live.SetChat("chat-biz-1", []string{"rag-biz-1", "rag-biz-2"}, 100)

	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1", model.DataScopeEffectAllow)
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1", "rag-biz-2"})

	items, total, err := svc.ListConversationAssistants(ctx, actorID, tenantID, "", nil, 1, 50)
	if err != nil {
		t.Fatalf("list assistants: %v", err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("assistant bound to A+B must be hidden while B is not granted: total=%d items=%+v", total, items)
	}

	beforeCalls := live.ChatCompletionCalls()
	key := &model.APIKey{TenantID: tenantID, UserID: actorID}
	if _, err := svc.ChatAppCompletion(ctx, key, "chat-biz-1", "", []byte(`{"messages":[{"role":"user","content":"q"}]}`), "req-ds-03"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("chat invocation with ungranted B = %v, want 41316", err)
	}
	if live.ChatCompletionCalls() != beforeCalls {
		t.Fatalf("partial answer path reached provider: calls %d -> %d", beforeCalls, live.ChatCompletionCalls())
	}

	// Once B is also granted and every bound dataset has a passthrough proof,
	// the same assistant becomes visible, confirming the filter is grant-driven.
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2", model.DataScopeEffectAllow)
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-2", "chat-biz-1")
	items, total, err = svc.ListConversationAssistants(ctx, actorID, tenantID, "", nil, 1, 50)
	if err != nil {
		t.Fatalf("list assistants after grants: %v", err)
	}
	if total != 1 || len(items) != 1 || items[0].ID != "chat-biz-1" {
		t.Fatalf("assistant after A+B grants: total=%d items=%+v", total, items)
	}
}

// TestDataScopeMultiRoleUnionAndDenyPrecedence closes DS-04: two roles each
// contribute an allow, and a role/user deny for A beats the union while B
// remains allowed.
func TestDataScopeMultiRoleUnionAndDenyPrecedence(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-biz-2", TenantID: tenantID, RAGFlowDatasetID: "rag-biz-2", Name: "biz-kb-2",
	}); err != nil {
		t.Fatal(err)
	}
	roleA := &model.Role{ID: id.New(), TenantID: tenantID, Name: "ds-role-a", Scope: model.RoleScopeTenant, Status: model.RoleStatusActive}
	roleB := &model.Role{ID: id.New(), TenantID: tenantID, Name: "ds-role-b", Scope: model.RoleScopeTenant, Status: model.RoleStatusActive}
	if err := svc.Store.CreateRole(ctx, roleA); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateRole(ctx, roleB); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.AssignUserRole(ctx, actorID, roleA.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.AssignUserRole(ctx, actorID, roleB.ID); err != nil {
		t.Fatal(err)
	}
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectRole, roleA.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectRole, roleB.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2", model.DataScopeEffectAllow)

	subjects, err := svc.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		t.Fatal(err)
	}
	eval := func(resourceID string) *DataScopeDecisionResult {
		t.Helper()
		res, err := ds.Evaluate(ctx, DataScopeEvaluateRequest{
			TenantID: tenantID, ActorID: actorID, Subjects: subjects,
			ResourceType: model.DataScopeResourceDataset, ResourceID: resourceID,
			Selectors: map[string]string{model.DataScopeSelectorDataset: resourceID}, RequestID: id.New(),
		})
		if err != nil {
			t.Fatalf("evaluate %s: %v", resourceID, err)
		}
		return res
	}
	if res := eval("link-biz-1"); !res.Allowed || res.MatchedAllowID == "" {
		t.Fatalf("role A allow for link-biz-1 = %+v", res)
	}
	if res := eval("link-biz-2"); !res.Allowed {
		t.Fatalf("role B allow for link-biz-2 = %+v", res)
	}

	// A role-level deny on A wins over the other role's allow, and B is untouched.
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectRole, roleB.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectDeny)
	if res := eval("link-biz-1"); res.Allowed || res.ReasonCode != model.DataScopeReasonExplicitDeny || res.WinningDenyID == "" {
		t.Fatalf("role deny for link-biz-1 = %+v, want explicit_deny", res)
	}
	if res := eval("link-biz-2"); !res.Allowed {
		t.Fatalf("unrelated allow link-biz-2 after deny = %+v", res)
	}
	if items, err := svc.FilterDatasetsForActor(ctx, actorID, []DatasetSummary{
		{ID: "link-biz-1", TenantID: tenantID, Name: "biz-kb"},
		{ID: "link-biz-2", TenantID: tenantID, Name: "biz-kb-2"},
	}); err != nil {
		t.Fatal(err)
	} else if len(items) != 1 || items[0].ID != "link-biz-2" {
		t.Fatalf("filtered list = %+v, want only link-biz-2", items)
	}

	// A user-level deny also overrides the role union (R4).
	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-2", model.DataScopeEffectDeny)
	if res := eval("link-biz-2"); res.Allowed || res.ReasonCode != model.DataScopeReasonExplicitDeny {
		t.Fatalf("user deny for link-biz-2 = %+v, want explicit_deny", res)
	}
}

// TestDataScopeTenantAdminAndOwnerStillNeedGrant closes DS-05: management role
// or resource ownership never substitutes for a DataScope grant.
func TestDataScopeTenantAdminAndOwnerStillNeedGrant(t *testing.T) {
	svc, _, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	link, err := svc.Store.GetDatasetLink(ctx, tenantID, "link-biz-1")
	if err != nil || link == nil {
		t.Fatalf("dataset link: %+v, %v", link, err)
	}
	link.OwnerID = actorID
	if err := svc.Store.UpsertDatasetLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	if err := svc.Authorize(ctx, approverID, "read", "dataset"); err != nil {
		t.Fatalf("tenant admin should have RBAC read dataset: %v", err)
	}
	if _, err := svc.ListDocumentsForUser(ctx, tenantID, "link-biz-1", approverID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("tenant admin without DataScope = %v, want 41316", err)
	}
	if _, err := svc.ListDocumentsForUser(ctx, tenantID, "link-biz-1", actorID); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("resource owner without DataScope = %v, want 41316", err)
	}
	scope := TenantScope{Kind: TenantScopeCurrent, ActorTenantID: tenantID, AllowedTenantIDs: []string{tenantID}}
	if _, _, err := svc.GetDocumentContentForScope(ctx, scope, approverID, "link-biz-1", "doc-1"); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("tenant admin preview without DataScope = %v, want 41316", err)
	}
}

// TestDataScopeParentRoleGrantDoesNotExpandToChild closes DS-06: a child role
// inherits the parent's RBAC permission but not the parent's DataScope grant.
func TestDataScopeParentRoleGrantDoesNotExpandToChild(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	parent := &model.Role{ID: id.New(), TenantID: tenantID, Name: "ds-parent", Scope: model.RoleScopeTenant, Status: model.RoleStatusActive}
	child := &model.Role{ID: id.New(), TenantID: tenantID, Name: "ds-child", Scope: model.RoleScopeTenant, Status: model.RoleStatusActive, ParentID: parent.ID}
	if err := svc.Store.CreateRole(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateRole(ctx, child); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.SetPermissions(ctx, parent.ID, []model.Permission{{
		Action: "read", Resource: "dataset", Effect: model.PermissionEffectAllow,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.RemoveUserRoles(ctx, actorID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.AssignUserRole(ctx, actorID, child.ID); err != nil {
		t.Fatal(err)
	}

	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectRole, parent.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1", model.DataScopeEffectAllow)

	// RBAC capability is inherited from the parent role...
	if err := svc.Authorize(ctx, actorID, "read", "dataset"); err != nil {
		t.Fatalf("child role should inherit parent RBAC permission: %v", err)
	}
	// ...but DataScope subjects only include explicitly assigned roles.
	subjects, err := svc.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range subjects {
		if sub.Type == model.DataScopeSubjectRole && sub.ID == parent.ID {
			t.Fatalf("parent role leaked into DataScope subjects: %+v", subjects)
		}
	}
	res, err := ds.Evaluate(ctx, DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: actorID, Subjects: subjects,
		ResourceType: model.DataScopeResourceDataset, ResourceID: "link-biz-1",
		Selectors: map[string]string{model.DataScopeSelectorDataset: "link-biz-1"}, RequestID: id.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Allowed || res.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("child inherited parent DataScope grant: %+v", res)
	}
	if items, err := svc.FilterDatasetsForActor(ctx, actorID, []DatasetSummary{
		{ID: "link-biz-1", TenantID: tenantID, Name: "biz-kb"},
	}); err != nil {
		t.Fatal(err)
	} else if len(items) != 0 {
		t.Fatalf("child list = %+v, want empty", items)
	}
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-biz-1"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("child direct access = %v, want 41316", err)
	}
}

// TestDataScopeCrossProjectRequiresExplicitGrant closes DS-07: membership in
// P1 does not grant a dataset bound to P2; explicit project grants authorize
// exactly their own project.
func TestDataScopeCrossProjectRequiresExplicitGrant(t *testing.T) {
	svc, ds, tenantID, actorID, _ := dsBusinessFixture(t)
	ctx := context.Background()
	p1 := &model.Project{ID: id.New(), TenantID: tenantID, Name: "project-p1"}
	p2 := &model.Project{ID: id.New(), TenantID: tenantID, Name: "project-p2"}
	if err := svc.Store.CreateProjectWithMember(ctx, p1, actorID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateProject(ctx, p2); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-p1", TenantID: tenantID, RAGFlowDatasetID: "rag-p1", Name: "p1-kb", ProjectID: p1.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.CreateDatasetLink(ctx, &model.DatasetLink{
		ID: "link-p2", TenantID: tenantID, RAGFlowDatasetID: "rag-p2", Name: "p2-kb", ProjectID: p2.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// Project membership alone is not a DataScope grant.
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-p1"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("P1 member without grant = %v, want 41316", err)
	}
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-p2"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("P1 member on P2 dataset = %v, want 41316", err)
	}

	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorProject, p1.ID, model.DataScopeEffectAllow)
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-p1"}); err != nil {
		t.Fatalf("explicit P1 grant on P1 dataset = %v", err)
	}
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-p2"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("P1 grant must not authorize P2 dataset: %v", err)
	}

	dsGrantForTest(t, svc, ds, tenantID, actorID,
		model.DataScopeSubjectUser, actorID, model.DataScopeResourceDataset, model.DataScopeSelectorProject, p2.ID, model.DataScopeEffectAllow)
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-p2"}); err != nil {
		t.Fatalf("explicit P2 grant on P2 dataset = %v", err)
	}
}

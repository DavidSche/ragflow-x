package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func dsGrantAllowForRecentTest(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, approverID, subjectType, subjectID, resource, selector, value string) string {
	t.Helper()
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	key := DataScopeGrantKey(subjectType, subjectID, resource, selector, value, model.DataScopeEffectAllow)
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
	grant, err := ds.GrantDataScope(ctx, grantReq(tenantID, actorID, ap, state.PolicyVersion,
		subjectType, subjectID, resource, selector, value, model.DataScopeEffectAllow))
	if err != nil {
		t.Fatalf("grant %s/%s: %v", resource, value, err)
	}
	return grant.ID
}

func dsRevokeForRecentTest(t *testing.T, svc *Service, ds *DataScopeService, tenantID, actorID, grantID string) {
	t.Helper()
	ctx := context.Background()
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state: %+v, %v", state, err)
	}
	ap := dsApproval(t, svc, tenantID, actorID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionRevoke, grantID)
	if err := ds.RevokeDataScopeGrant(ctx, DataScopeRevokeRequest{
		TenantID: tenantID, ActorID: actorID, GrantID: grantID,
		Reason: "revoke for recent-sessions test", ApprovalID: ap,
		ExpectedPolicyVersion: &state.PolicyVersion,
	}); err != nil {
		t.Fatalf("revoke grant %s: %v", grantID, err)
	}
}

// ScenarioID: SC-DS-17
// Recent sessions are narrowed to the calling actor in SQL before LIMIT, so a
// second authorized user's activity neither leaks into nor starves the scan
// window; revoking an assistant grant removes already recorded sessions.
func TestRecentSessionsIsolateActorsAndRevokedAssistants(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	other, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{
		Username: "ds-biz-other", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "biz chat 2", DatasetIDs: "link-biz-2", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatal(err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsAllowPassthrough(t, svc, ds, tenantID, actorID, approverID, "link-biz-1", "chat-biz-1")
	for _, userID := range []string{actorID, other.ID} {
		dsGrantAllowForRecentTest(t, svc, ds, tenantID, userID, approverID, model.DataScopeSubjectUser, userID,
			model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
		dsGrantAllowForRecentTest(t, svc, ds, tenantID, userID, approverID, model.DataScopeSubjectUser, userID,
			model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")
	}

	now := time.Now().UTC()
	seed := func(requestID, userID, appID, sessionID, question string, createdAt time.Time) {
		t.Helper()
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, &model.KnowledgeOpsEvent{
			ID: "ev-" + requestID, RequestID: requestID, TenantID: tenantID, UserID: userID,
			AttributionSource: model.AttributionSourceActor, AppType: "chat", AppID: appID, SessionID: sessionID, Question: question,
			QuestionHash: "h-" + requestID, Status: model.KnowledgeOpsCompleted,
			CreatedAt: createdAt, UpdatedAt: createdAt,
		}); err != nil {
			t.Fatalf("seed %s: %v", requestID, err)
		}
	}
	seed("req-actor", actorID, "chat-biz-1", "session-actor", "actor private question", now.Add(-time.Hour))
	seed("req-other", other.ID, "chat-biz-1", "session-other", "other secret question", now.Add(-30*time.Minute))
	seed("req-hidden", actorID, "chat-biz-2", "session-hidden", "hidden app question", now.Add(-20*time.Minute))
	// More events than the 400-row scan window, all owned by the other actor:
	// with the SQL actor predicate the caller's own older event still surfaces.
	for index := 0; index < recentSessionScanSize+3; index++ {
		seed(fmt.Sprintf("req-window-%03d", index), other.ID, "chat-biz-1", fmt.Sprintf("session-window-%03d", index),
			"window noise", now.Add(time.Duration(index)*time.Second))
	}

	actorSessions, err := svc.ListRecentCrossAppSessions(ctx, actorID, "", 20)
	if err != nil {
		t.Fatalf("actor recent sessions: %v", err)
	}
	if len(actorSessions) != 1 {
		t.Fatalf("actor recent sessions = %d, want 1 (own event only, window noise excluded): %+v", len(actorSessions), actorSessions)
	}
	got := actorSessions[0]
	if got.TargetID != "chat-biz-1" || got.ContextID != "session-actor" || got.RequestID != "req-actor" || got.Title != "actor private question" {
		t.Fatalf("actor recent session leaked or starved: %+v", got)
	}

	otherSessions, err := svc.ListRecentCrossAppSessions(ctx, other.ID, "", 5)
	if err != nil {
		t.Fatalf("other recent sessions: %v", err)
	}
	if len(otherSessions) != 5 {
		t.Fatalf("other recent sessions = %d, want 5 limited own rows", len(otherSessions))
	}
	for _, session := range otherSessions {
		if session.TargetID != "chat-biz-1" || session.ContextID == "session-actor" || session.Title == "actor private question" {
			t.Fatalf("other actor saw a foreign or hidden session: %+v", session)
		}
	}

	// Revoking the assistant grant hides already recorded sessions on the next call.
	grants, err := svc.Store.ListDataScopeGrants(ctx, tenantID, model.DataScopeResourceAssistant)
	if err != nil {
		t.Fatal(err)
	}
	assistantGrant := ""
	for _, grant := range grants {
		if grant.SubjectType == model.DataScopeSubjectUser && grant.SubjectID == actorID && grant.SelectorID == "chat-biz-1" {
			assistantGrant = grant.ID
		}
	}
	if assistantGrant == "" {
		t.Fatalf("actor assistant grant not found in %+v", grants)
	}
	dsRevokeForRecentTest(t, svc, ds, tenantID, actorID, assistantGrant)
	actorSessions, err = svc.ListRecentCrossAppSessions(ctx, actorID, "", 20)
	if err != nil {
		t.Fatalf("actor recent sessions after revoke: %v", err)
	}
	if len(actorSessions) != 0 {
		t.Fatalf("revoked assistant sessions leaked: %+v", actorSessions)
	}
	otherSessions, err = svc.ListRecentCrossAppSessions(ctx, other.ID, "", 5)
	if err != nil || len(otherSessions) != 5 {
		t.Fatalf("other actor should retain its sessions after actor's revoke: %d, %v", len(otherSessions), err)
	}
}

// ScenarioID: SC-DS-20
// The paginated total is computed from the authorized WHERE clause for the
// calling principal; low-privilege paging returns zero rather than reusing a
// higher-privilege page or count.
func TestDataScopePaginationTotalComparesPrivilegeAndUsers(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	low, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{
		Username: "ds-biz-low", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store.UpsertChatShadow(ctx, &model.ChatShadow{
		ID: "chat-biz-2", TenantID: tenantID, Name: "biz chat 2", DatasetIDs: "link-biz-2", OwnerID: actorID, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatal(err)
	}
	dsBindRelation(t, svc, ds, tenantID, actorID, "chat-biz-1", state.PolicyVersion, ds.Now().Add(24*time.Hour), []string{"rag-biz-1"})
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID, model.DataScopeSubjectUser, actorID,
		model.DataScopeResourceAssistant, model.DataScopeSelectorAssistant, "chat-biz-1")

	seed := func(index int, appID string) {
		t.Helper()
		if err := svc.Store.UpsertKnowledgeOpsEvent(ctx, &model.KnowledgeOpsEvent{
			ID: fmt.Sprintf("ev-page-%02d", index), RequestID: fmt.Sprintf("req-page-%02d", index),
			TenantID: tenantID, UserID: actorID, AppType: "chat", AppID: appID,
			Question: "q", QuestionHash: fmt.Sprintf("h-%02d", index), Status: model.KnowledgeOpsCompleted,
		}); err != nil {
			t.Fatalf("seed event %d: %v", index, err)
		}
	}
	for index := 0; index < 3; index++ {
		seed(index, "chat-biz-1")
	}
	for index := 3; index < 5; index++ {
		seed(index, "chat-biz-2")
	}

	highPage1, highTotal1, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 1, repository.KnowledgeOpsFilter{}, actorID)
	if err != nil {
		t.Fatalf("high page 1: %v", err)
	}
	highPage2, highTotal2, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 2, 1, repository.KnowledgeOpsFilter{}, actorID)
	if err != nil {
		t.Fatalf("high page 2: %v", err)
	}
	if highTotal1 != 3 || highTotal2 != 3 || len(highPage1) != 1 || len(highPage2) != 1 || highPage1[0].ID == highPage2[0].ID {
		t.Fatalf("high pagination = total %d/%d rows %+v / %+v, want total 3 distinct pages", highTotal1, highTotal2, highPage1, highPage2)
	}
	for _, row := range append(append([]model.KnowledgeOpsEvent{}, highPage1...), highPage2...) {
		if row.AppID != "chat-biz-1" {
			t.Fatalf("high pagination leaked unauthorized app event: %+v", row)
		}
	}

	// Sequential calls as a different, lower-privilege principal must not reuse
	// the prior response or aggregate count.
	lowPage1, lowTotal1, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 1, repository.KnowledgeOpsFilter{}, low.ID)
	if err != nil {
		t.Fatalf("low page 1: %v", err)
	}
	highAgain, highTotalAgain, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 1, 1, repository.KnowledgeOpsFilter{}, actorID)
	if err != nil {
		t.Fatalf("high again: %v", err)
	}
	lowAgain, lowTotalAgain, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, false, 2, 1, repository.KnowledgeOpsFilter{}, low.ID)
	if err != nil {
		t.Fatalf("low again: %v", err)
	}
	if lowTotal1 != 0 || len(lowPage1) != 0 || lowTotalAgain != 0 || len(lowAgain) != 0 {
		t.Fatalf("low principal saw rows/total: page=%+v total=%d again=%+v/%d", lowPage1, lowTotal1, lowAgain, lowTotalAgain)
	}
	if highTotalAgain != 3 || len(highAgain) != 1 || highAgain[0].AppID != "chat-biz-1" {
		t.Fatalf("high principal page changed after low call: %+v total=%d", highAgain, highTotalAgain)
	}
	_, allTotal, err := svc.ListKnowledgeOpsEvents(ctx, tenantID, true, 1, 50, repository.KnowledgeOpsFilter{}, actorID)
	if err != nil || allTotal != 5 {
		t.Fatalf("governance total = %d, %v; want 5", allTotal, err)
	}
}

// ScenarioID: SC-DS-08
// Quarantining a role stops its DataScope grants from applying to later
// requests, and role/user lifecycle changes leave governance audit events.
func TestDataScopeQuarantinedRoleAndDeletedObjectAudit(t *testing.T) {
	svc, ds, tenantID, actorID, approverID := dsBusinessFixture(t)
	ctx := context.Background()
	role, err := svc.CreateRole(ctx, approverID, model.RoleTenantAdmin, CreateRoleRequest{
		Name: "ds-role-subject", Scope: model.RoleScopeTenant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AssignRole(ctx, tenantID, model.RoleTenantAdmin, actorID, role.ID); err != nil {
		t.Fatal(err)
	}
	dsGrantAllowForRecentTest(t, svc, ds, tenantID, actorID, approverID,
		model.DataScopeSubjectRole, role.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "link-biz-1")
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-biz-1"}); err != nil {
		t.Fatalf("active role subject grant = %v, want allowed", err)
	}

	platform, err := svc.Store.GetUserByUsername(ctx, "admin")
	if err != nil || platform == nil {
		t.Fatalf("bootstrap platform admin missing: %v", err)
	}
	quarantined := model.RoleStatusQuarantined
	if _, err := svc.UpdateRole(ctx, platform.ID, model.RolePlatformAdmin, role.ID, UpdateRoleRequest{Status: &quarantined}); err != nil {
		t.Fatalf("quarantine role: %v", err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.role_updated", role.ID, platform.ID, model.RoleStatusQuarantined)
	if err := svc.enforceBusinessDatasetDataScope(ctx, tenantID, actorID, []string{"link-biz-1"}); dsErrCode(err) != httperr.CodeDataScopeAccessDenied {
		t.Fatalf("quarantined role subject grant = %v, want 41316", err)
	}
	subjects, err := svc.dataScopeSubjects(ctx, tenantID, actorID)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range subjects {
		if subject.Type == model.DataScopeSubjectRole && subject.ID == role.ID {
			t.Fatalf("quarantined role is still a DataScope subject: %+v", subjects)
		}
	}

	victimRole, err := svc.CreateRole(ctx, approverID, model.RoleTenantAdmin, CreateRoleRequest{
		Name: "ds-role-delete", Scope: model.RoleScopeTenant,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteRole(ctx, approverID, model.RoleTenantAdmin, victimRole.ID); err != nil {
		t.Fatalf("delete role: %v", err)
	}
	delEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.role_deleted", victimRole.ID, approverID)
	if !strings.Contains(delEv.BeforeJSON, victimRole.Name) || !strings.Contains(delEv.BeforeJSON, model.RoleStatusActive) {
		t.Fatalf("role_deleted before snapshot = %s, want name and active status", delEv.BeforeJSON)
	}

	target, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{
		Username: "ds-status-target", Password: "secret123", Role: model.RoleBusinessUser,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUserStatusAs(ctx, approverID, tenantID, model.RoleTenantAdmin, target.ID, model.UserStatusDisabled); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_status_changed", target.ID, approverID, model.UserStatusDisabled)
}

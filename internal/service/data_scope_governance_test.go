package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func dsGovLastEvent(t *testing.T, svc *Service, tenantID string) *model.DataScopeAuditEvent {
	t.Helper()
	ev, err := svc.Store.LatestDataScopeAuditEvent(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil {
		t.Fatalf("missing DataScope audit event")
	}
	return ev
}

func dsGovExpectEvent(t *testing.T, svc *Service, tenantID, eventType, aggregateID, actorID string, wantAfter ...string) *model.DataScopeAuditEvent {
	t.Helper()
	ev := dsGovLastEvent(t, svc, tenantID)
	if ev.EventType != eventType || ev.AggregateID != aggregateID {
		t.Fatalf("audit event = %s/%s, want %s/%s", ev.EventType, ev.AggregateID, eventType, aggregateID)
	}
	if ev.ActorID != actorID {
		t.Fatalf("audit actor = %q, want %q", ev.ActorID, actorID)
	}
	if ev.EventHash == "" || ev.NewPolicyVersion != ev.OldPolicyVersion+1 {
		t.Fatalf("audit event version/hash invalid: %+v", ev)
	}
	if strings.TrimSpace(ev.BeforeJSON) == "" || strings.TrimSpace(ev.AfterJSON) == "" {
		t.Fatalf("audit event snapshots missing: before=%q after=%q", ev.BeforeJSON, ev.AfterJSON)
	}
	for _, s := range wantAfter {
		if !strings.Contains(ev.AfterJSON, s) {
			t.Fatalf("audit after snapshot %s does not contain %q", ev.AfterJSON, s)
		}
	}
	return ev
}

// ScenarioID: SC-DS-31
func TestDataScopeRBACGovernanceAuditAndReplay(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	admin, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov-admin", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov-approver", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	target, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov-target", Password: "secret123", Role: model.RoleBusinessUser})
	if err != nil {
		t.Fatal(err)
	}
	team, err := svc.CreateTeam(ctx, tenantID, "ds-gov-team", target.ID)
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, admin.ID, approver.ID)
	state, err := svc.Store.GetDataScopeState(ctx, tenantID)
	if err != nil || state == nil {
		t.Fatalf("state = %+v, %v", state, err)
	}
	startVersion := state.PolicyVersion

	// Role lifecycle: create parent, child with parent (inheritance), permissions,
	// update. Each mutation appends exactly one immutable versioned audit event.
	parent, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov-parent", Scope: model.RoleScopeTenant})
	if err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.role_created", parent.ID, admin.ID, parent.ID, "ds-gov-parent")
	child, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov-child", Scope: model.RoleScopeTenant, ParentID: parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.role_created", child.ID, admin.ID, child.ID, parent.ID)
	if err := svc.SetRolePermissions(ctx, admin.ID, admin.Role, child.ID, []PermissionSpec{{Action: "read", Resource: "dataset", Effect: "allow"}}); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.role_permissions_replaced", child.ID, admin.ID, child.ID, `"resource":"dataset"`, `"action":"read"`)
	if _, err := svc.UpdateRole(ctx, admin.ID, admin.Role, child.ID, UpdateRoleRequest{Description: "governed child role"}); err != nil {
		t.Fatal(err)
	}
	updatedEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.role_updated", child.ID, admin.ID, child.ID, "governed child role")
	if !strings.Contains(updatedEv.BeforeJSON, "ds-gov-child") || strings.Contains(updatedEv.BeforeJSON, "governed child role") {
		t.Fatalf("role_updated before snapshot = %s", updatedEv.BeforeJSON)
	}

	// User-role membership change: assigning the child role replaces the user's
	// role set and records before (old roles) and after (new role).
	if err := svc.AssignRoleAs(ctx, admin.ID, tenantID, admin.Role, target.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_roles_replaced", target.ID, admin.ID, child.ID, target.ID)

	// Grant DataScope allow to the role and prove live/subject replay parity.
	grantToRole := func(expected int64) *model.DataScopeGrant {
		key := DataScopeGrantKey(model.DataScopeSubjectRole, child.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-gov-role", model.DataScopeEffectAllow)
		ap := dsApproval(t, svc, tenantID, admin.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, key)
		g, gerr := ds.GrantDataScope(ctx, grantReq(tenantID, admin.ID, ap, expected, model.DataScopeSubjectRole, child.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-gov-role", model.DataScopeEffectAllow))
		if gerr != nil {
			t.Fatal(gerr)
		}
		return g
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	roleGrant := grantToRole(state.PolicyVersion)
	vRoleGrant := state.PolicyVersion + 1
	live := dsEvalDataset(tenantID, target.ID, "ds-gov-role")
	live.Subjects = []DataScopeSubjectRef{
		{Type: model.DataScopeSubjectTenant, ID: tenantID},
		{Type: model.DataScopeSubjectUser, ID: target.ID},
		{Type: model.DataScopeSubjectRole, ID: child.ID},
	}
	res, err := ds.Evaluate(ctx, live)
	if err != nil || !res.Allowed || res.MatchedAllowID != roleGrant.ID {
		t.Fatalf("live role grant evaluate = %+v, %v", res, err)
	}
	replayReq := DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: target.ID,
		ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-gov-role",
		Selectors: map[string]string{model.DataScopeSelectorTenant: tenantID, model.DataScopeSelectorDataset: "ds-gov-role"},
		Subjects:  []DataScopeSubjectRef{{Type: model.DataScopeSubjectTenant, ID: tenantID}},
	}
	reb, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vRoleGrant, replayReq, now)
	if err != nil || !reb.Allowed || reb.MatchedAllowID != roleGrant.ID {
		t.Fatalf("replay role grant at v%d = %+v, %v", vRoleGrant, reb, err)
	}
	if reb.Explanation["subject_source"] != "audit_replay" {
		t.Fatalf("replay subject_source = %v", reb.Explanation["subject_source"])
	}
	rr, _ := reb.Explanation["role_relationships"].(map[string]any)
	if rr == nil {
		t.Fatalf("replay missing role_relationships: %+v", reb.Explanation)
	}
	if roles, _ := rr["roles"].([]string); len(roles) != 1 || roles[0] != child.ID {
		t.Fatalf("replay roles = %#v, want [%s]", rr["roles"], child.ID)
	}
	chains, _ := rr["role_chains"].(map[string][]string)
	if len(chains[child.ID]) != 2 || chains[child.ID][0] != child.ID || chains[child.ID][1] != parent.ID {
		t.Fatalf("replay role chain = %#v, want [%s %s]", chains[child.ID], child.ID, parent.ID)
	}
	if reb.Explanation["subjects"] == nil {
		t.Fatalf("replay explanation subjects missing")
	}
	// The audit chain is contiguous and role snapshots are immutable JSON facts.
	events, err := svc.Store.ListDataScopeAuditEventsUpToVersion(ctx, tenantID, vRoleGrant)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(events)) != vRoleGrant {
		t.Fatalf("audit events count = %d, want %d", len(events), vRoleGrant)
	}
	for i := range events {
		if events[i].OldPolicyVersion != int64(i) || events[i].NewPolicyVersion != int64(i+1) || events[i].EventHash == "" {
			t.Fatalf("non-contiguous audit event %d: %+v", i, events[i])
		}
		if i > 0 && events[i].PrevHash != events[i-1].EventHash {
			t.Fatalf("audit hash chain broken at %d", i)
		}
	}
	foundRoleDeletedStyle := false
	for _, ev := range events {
		if ev.EventType == "data_scope.user_roles_replaced" {
			var snap dataScopeUserSnapshot
			if err := json.Unmarshal([]byte(ev.AfterJSON), &snap); err != nil || snap.UserID != target.ID || len(snap.Roles) != 1 || snap.Roles[0] != child.ID {
				t.Fatalf("user role snapshot = %+v (%v), raw=%s", snap, err, ev.AfterJSON)
			}
			foundRoleDeletedStyle = true
		}
	}
	if !foundRoleDeletedStyle {
		t.Fatalf("missing user role audit event")
	}

	// Disabling the user revokes effective membership immediately, while the
	// earlier version remains reconstructable with the role subject present.
	if err := svc.SetUserStatusAs(ctx, admin.ID, tenantID, admin.Role, target.ID, model.UserStatusDisabled); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_status_changed", target.ID, admin.ID, model.UserStatusDisabled)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	vDisabled := state.PolicyVersion
	rebBefore, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vRoleGrant, replayReq, now)
	if err != nil || !rebBefore.Allowed {
		t.Fatalf("replay before disable must remain allowed: %+v, %v", rebBefore, err)
	}
	rebDisabled, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vDisabled, replayReq, now)
	if err != nil || rebDisabled.Allowed || rebDisabled.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("replay disabled user = %+v, %v", rebDisabled, err)
	}
	rr, _ = rebDisabled.Explanation["role_relationships"].(map[string]any)
	if rr == nil || rr["status"] != model.UserStatusDisabled {
		t.Fatalf("disabled replay role_relationships = %#v", rr)
	}
	if err := svc.SetUserStatusAs(ctx, admin.ID, tenantID, admin.Role, target.ID, model.UserStatusActive); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_status_changed", target.ID, admin.ID, model.UserStatusActive)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	vEnabled := state.PolicyVersion
	rebDisabledAgain, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vDisabled, replayReq, now)
	if err != nil || rebDisabledAgain.Allowed {
		t.Fatalf("replay disabled version after re-enable must stay denied: %+v, %v", rebDisabledAgain, err)
	}
	rebEnabled, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vEnabled, replayReq, now)
	if err != nil || !rebEnabled.Allowed {
		t.Fatalf("replay re-enabled version = %+v, %v", rebEnabled, err)
	}

	// Team membership: add, grant to the team, remove; replay reflects each
	// version independently.
	if err := svc.AddUserToTeamAs(ctx, admin.ID, tenantID, team.ID, target.ID); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.team_member_added", team.ID, admin.ID, target.ID, team.ID)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	teamKey := DataScopeGrantKey(model.DataScopeSubjectTeam, team.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-gov-team", model.DataScopeEffectAllow)
	teamAP := dsApproval(t, svc, tenantID, admin.ID, model.ApprovalObjectDataScopeGrant, model.ApprovalActionGrant, teamKey)
	teamGrant, err := ds.GrantDataScope(ctx, grantReq(tenantID, admin.ID, teamAP, state.PolicyVersion, model.DataScopeSubjectTeam, team.ID, model.DataScopeResourceDataset, model.DataScopeSelectorDataset, "ds-gov-team", model.DataScopeEffectAllow))
	if err != nil {
		t.Fatal(err)
	}
	vTeamGrant := state.PolicyVersion + 1
	teamEval := dsEvalDataset(tenantID, target.ID, "ds-gov-team")
	teamEval.Subjects = []DataScopeSubjectRef{
		{Type: model.DataScopeSubjectTenant, ID: tenantID},
		{Type: model.DataScopeSubjectUser, ID: target.ID},
		{Type: model.DataScopeSubjectTeam, ID: team.ID},
	}
	res, err = ds.Evaluate(ctx, teamEval)
	if err != nil || !res.Allowed || res.MatchedAllowID != teamGrant.ID {
		t.Fatalf("live team grant evaluate = %+v, %v", res, err)
	}
	teamReplayReq := DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: target.ID,
		ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-gov-team",
		Selectors: map[string]string{model.DataScopeSelectorTenant: tenantID, model.DataScopeSelectorDataset: "ds-gov-team"},
		Subjects:  []DataScopeSubjectRef{{Type: model.DataScopeSubjectTenant, ID: tenantID}},
	}
	rebTeam, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamGrant, teamReplayReq, now)
	if err != nil || !rebTeam.Allowed || rebTeam.MatchedAllowID != teamGrant.ID {
		t.Fatalf("replay team grant = %+v, %v", rebTeam, err)
	}
	rr, _ = rebTeam.Explanation["role_relationships"].(map[string]any)
	if teams, _ := rr["teams"].([]string); len(teams) != 1 || teams[0] != team.ID {
		t.Fatalf("replay teams = %#v, want [%s]", rr["teams"], team.ID)
	}
	if err := svc.RemoveUserFromTeamAs(ctx, admin.ID, tenantID, team.ID, target.ID); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.team_member_removed", team.ID, admin.ID, target.ID, team.ID)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	vTeamRemoved := state.PolicyVersion
	teamEval.Subjects = []DataScopeSubjectRef{
		{Type: model.DataScopeSubjectTenant, ID: tenantID},
		{Type: model.DataScopeSubjectUser, ID: target.ID},
	}
	res, err = ds.Evaluate(ctx, teamEval)
	if err != nil || res.Allowed {
		t.Fatalf("removed team member must be denied: %+v, %v", res, err)
	}
	rebTeamBefore, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamGrant, teamReplayReq, now)
	if err != nil || !rebTeamBefore.Allowed {
		t.Fatalf("replay team grant before removal = %+v, %v", rebTeamBefore, err)
	}
	rebTeamAfter, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamRemoved, teamReplayReq, now)
	if err != nil || rebTeamAfter.Allowed || rebTeamAfter.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("replay team removal = %+v, %v", rebTeamAfter, err)
	}

	// Remove the user's custom role and delete the now-unassigned child role;
	// earlier versions remain explainable and the current version denies.
	if err := svc.AssignRoleAs(ctx, admin.ID, tenantID, admin.Role, target.ID, model.RoleBusinessUser); err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_roles_replaced", target.ID, admin.ID)
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	vRoleRemoved := state.PolicyVersion
	live.Subjects = []DataScopeSubjectRef{
		{Type: model.DataScopeSubjectTenant, ID: tenantID},
		{Type: model.DataScopeSubjectUser, ID: target.ID},
	}
	res, err = ds.Evaluate(ctx, live)
	if err != nil || res.Allowed {
		t.Fatalf("removed role must be denied: %+v, %v", res, err)
	}
	rebRoleBefore, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vRoleGrant, replayReq, now)
	if err != nil || !rebRoleBefore.Allowed {
		t.Fatalf("replay role grant before removal = %+v, %v", rebRoleBefore, err)
	}
	rebRoleAfter, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vRoleRemoved, replayReq, now)
	if err != nil || rebRoleAfter.Allowed || rebRoleAfter.ReasonCode != model.DataScopeReasonNoAllow {
		t.Fatalf("replay role removal = %+v, %v", rebRoleAfter, err)
	}
	if err := svc.DeleteRole(ctx, admin.ID, admin.Role, child.ID); err != nil {
		t.Fatal(err)
	}
	delEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.role_deleted", child.ID, admin.ID)
	if !strings.Contains(delEv.BeforeJSON, child.ID) || !strings.Contains(delEv.BeforeJSON, "ds-gov-child") {
		t.Fatalf("role_deleted before snapshot = %s", delEv.BeforeJSON)
	}
	state, _ = svc.Store.GetDataScopeState(ctx, tenantID)
	if state.PolicyVersion != vRoleRemoved+1 || state.PolicyVersion < startVersion {
		t.Fatalf("role delete did not bump policy version: %+v", state)
	}
	rebRoleDeleted, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, state.PolicyVersion, replayReq, now)
	if err != nil || rebRoleDeleted.Allowed {
		t.Fatalf("replay after role delete = %+v, %v", rebRoleDeleted, err)
	}

	// Pre-activation operations must not accumulate DataScope audit rows.
	otherTenant, err := svc.CreateTenant(ctx, "ds-gov-pre-activation")
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := svc.CreateUser(ctx, otherTenant.ID, "", CreateUserRequest{Username: "ds-gov-pre-admin", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateRole(ctx, otherAdmin.ID, otherAdmin.Role, CreateRoleRequest{Name: "ds-gov-pre-role", Scope: model.RoleScopeTenant}); err != nil {
		t.Fatal(err)
	}
	otherEvents, err := svc.Store.ListDataScopeAuditEventsUpToVersion(ctx, otherTenant.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherEvents) != 0 {
		t.Fatalf("pre-activation governance mutated audit trail: %+v", otherEvents)
	}
}

// ScenarioID: SC-DS-31
func TestDataScopeGovernanceTeamProjectProfileAndDeleteAudit(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	admin, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov2-admin", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov2-approver", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, admin.ID, approver.ID)

	// User creation after activation records a full snapshot.
	target, err := svc.CreateUserAs(ctx, admin.ID, tenantID, admin.Role, CreateUserRequest{Username: "ds-gov2-target", Password: "secret123", Role: model.RoleBusinessUser})
	if err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_created", target.ID, admin.ID, target.ID, model.RoleBusinessUser, model.UserStatusActive)
	other, err := svc.CreateUserAs(ctx, admin.ID, tenantID, admin.Role, CreateUserRequest{Username: "ds-gov2-other", Password: "secret123", Role: model.RoleBusinessUser})
	if err != nil {
		t.Fatal(err)
	}
	dsGovExpectEvent(t, svc, tenantID, "data_scope.user_created", other.ID, admin.ID, other.ID)

	// Profile role change uses the identity.user.update source and records both
	// snapshots; a username-only edit does not create a policy event.
	role, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov2-role", Scope: model.RoleScopeTenant})
	if err != nil {
		t.Fatal(err)
	}
	beforeCount := dsGovEventCount(t, svc, tenantID)
	if err := svc.UpdateUserProfileAs(ctx, admin.ID, tenantID, admin.Role, target.ID, "ds-gov2-target-renamed", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := dsGovEventCount(t, svc, tenantID); got != beforeCount {
		t.Fatalf("username-only profile edit appended %d audit events", got-beforeCount)
	}
	if err := svc.UpdateUserProfileAs(ctx, admin.ID, tenantID, admin.Role, target.ID, "", "", role.ID, ""); err != nil {
		t.Fatal(err)
	}
	profEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.user_roles_replaced", target.ID, admin.ID, role.ID)
	if profEv.Source != "identity.user.update" || !strings.Contains(profEv.BeforeJSON, model.RoleBusinessUser) {
		t.Fatalf("profile role audit = source=%s before=%s", profEv.Source, profEv.BeforeJSON)
	}

	// Team creation records the owner team_admin grant for replay.
	team, err := svc.CreateTeamAs(ctx, admin.ID, tenantID, "ds-gov2-team", target.ID)
	if err != nil {
		t.Fatal(err)
	}
	teamCreatedEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.team_created", team.ID, admin.ID, team.ID, target.ID, model.RoleTeamAdmin)
	vTeamCreated := teamCreatedEv.NewPolicyVersion
	replayReq := DataScopeEvaluateRequest{
		TenantID: tenantID, ActorID: target.ID,
		ResourceType: model.DataScopeResourceDataset, ResourceID: "ds-gov2-team-probe",
		Selectors: map[string]string{model.DataScopeSelectorTenant: tenantID, model.DataScopeSelectorDataset: "ds-gov2-team-probe"},
	}
	rebTeamCreated, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamCreated, replayReq, now)
	if err != nil {
		t.Fatal(err)
	}
	rr, _ := rebTeamCreated.Explanation["role_relationships"].(map[string]any)
	if roles, _ := rr["roles"].([]string); !dsGovHasString(roles, model.RoleTeamAdmin) || !dsGovHasString(roles, role.ID) {
		t.Fatalf("team_created replay roles = %#v, want team_admin and %s", rr["roles"], role.ID)
	}
	if teams, _ := rr["teams"].([]string); len(teams) != 0 {
		t.Fatalf("team_created replay teams = %#v, want none (owner is not a member until added)", rr["teams"])
	}

	// Rename and owner transfer: before snapshot keeps the old name; replay
	// transfers team_admin from the old owner to the new one.
	if _, err := svc.UpdateTeamAs(ctx, admin.ID, tenantID, team.ID, "ds-gov2-team-renamed", other.ID); err != nil {
		t.Fatal(err)
	}
	renamedEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.team_updated", team.ID, admin.ID, "ds-gov2-team-renamed", other.ID)
	if !strings.Contains(renamedEv.BeforeJSON, `"ds-gov2-team"`) || strings.Contains(renamedEv.BeforeJSON, "ds-gov2-team-renamed") {
		t.Fatalf("team_updated before snapshot = %s", renamedEv.BeforeJSON)
	}
	if !strings.Contains(renamedEv.AfterJSON, `"user_id":"`+other.ID+`"`) || !strings.Contains(renamedEv.AfterJSON, `"action":"revoke_if_unused"`) {
		t.Fatalf("team_updated after snapshot missing role changes: %s", renamedEv.AfterJSON)
	}
	vTeamUpdated := renamedEv.NewPolicyVersion
	rebOldOwner, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamUpdated, replayReq, now)
	if err != nil {
		t.Fatal(err)
	}
	rr, _ = rebOldOwner.Explanation["role_relationships"].(map[string]any)
	if roles, _ := rr["roles"].([]string); dsGovHasString(roles, model.RoleTeamAdmin) {
		t.Fatalf("old owner kept team_admin after transfer: %#v", rr["roles"])
	}
	newOwnerReq := replayReq
	newOwnerReq.ActorID = other.ID
	rebNewOwner, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vTeamUpdated, newOwnerReq, now)
	if err != nil {
		t.Fatal(err)
	}
	rr, _ = rebNewOwner.Explanation["role_relationships"].(map[string]any)
	if roles, _ := rr["roles"].([]string); !dsGovHasString(roles, model.RoleTeamAdmin) {
		t.Fatalf("new owner missing team_admin after transfer: %#v", rr["roles"])
	}

	// Project binding change and project deletion snapshots.
	project, err := svc.CreateProject(ctx, tenantID, admin.ID, "ds-gov2-project", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetTeamProjects(ctx, tenantID, admin.ID, team.ID, []string{project.ID}); err != nil {
		t.Fatal(err)
	}
	bindEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.team_project_binding_changed", team.ID, admin.ID, team.ID, project.ID)
	if !strings.Contains(bindEv.BeforeJSON, `"project_ids":[]`) || !strings.Contains(bindEv.AfterJSON, project.ID) {
		t.Fatalf("team project binding snapshots = before=%s after=%s", bindEv.BeforeJSON, bindEv.AfterJSON)
	}
	vBind := bindEv.NewPolicyVersion
	if err := svc.DeleteProjectAs(ctx, admin.ID, tenantID, project.ID); err != nil {
		t.Fatal(err)
	}
	delProjEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.project_deleted", project.ID, admin.ID)
	if !strings.Contains(delProjEv.BeforeJSON, team.ID) {
		t.Fatalf("project_deleted before snapshot = %s", delProjEv.BeforeJSON)
	}
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, delProjEv.NewPolicyVersion, replayReq, now); err != nil {
		t.Fatalf("replay project deletion: %v", err)
	}
	if _, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, vBind, replayReq, now); err != nil {
		t.Fatalf("replay team project binding: %v", err)
	}

	// Team deletion and user deletion remain explainable at prior versions and
	// deny/reject at the deletion version.
	if err := svc.DeleteTeamAs(ctx, admin.ID, tenantID, team.ID); err != nil {
		t.Fatal(err)
	}
	delTeamEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.team_deleted", team.ID, admin.ID)
	if !strings.Contains(delTeamEv.BeforeJSON, other.ID) || !strings.Contains(delTeamEv.BeforeJSON, team.ID) {
		t.Fatalf("team_deleted before snapshot = %s", delTeamEv.BeforeJSON)
	}
	rebTeamDeleted, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, delTeamEv.NewPolicyVersion, newOwnerReq, now)
	if err != nil {
		t.Fatal(err)
	}
	rr, _ = rebTeamDeleted.Explanation["role_relationships"].(map[string]any)
	if teams, _ := rr["teams"].([]string); len(teams) != 0 {
		t.Fatalf("team_deleted replay teams = %#v, want none", teams)
	}
	if err := svc.DeleteUserAs(ctx, admin.ID, tenantID, admin.Role, other.ID); err != nil {
		t.Fatal(err)
	}
	delUserEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.user_deleted", other.ID, admin.ID)
	if !strings.Contains(delUserEv.BeforeJSON, other.ID) {
		t.Fatalf("user_deleted before snapshot = %s", delUserEv.BeforeJSON)
	}
	rebUserDeleted, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, delUserEv.NewPolicyVersion, newOwnerReq, now)
	if err != nil {
		t.Fatal(err)
	}
	rr, _ = rebUserDeleted.Explanation["role_relationships"].(map[string]any)
	if rr["status"] != "deleted" {
		t.Fatalf("user_deleted replay status = %#v", rr["status"])
	}
	if rebUserDeleted.Allowed {
		t.Fatalf("deleted user replay must not allow")
	}
}

func dsGovEventCount(t *testing.T, svc *Service, tenantID string) int {
	t.Helper()
	ev, err := svc.Store.LatestDataScopeAuditEvent(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil {
		return 0
	}
	return int(ev.Seq)
}

func dsGovHasString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// ScenarioID: SC-DS-31
// Role parent changes and permission replacements are replayed from snapshot
// audit events and keep each historical hierarchy version explainable.
func TestDataScopeRoleHierarchyUpdateReplay(t *testing.T) {
	svc, ds, tenantID, now := newDataScopeKernel(t)
	ctx := context.Background()
	admin, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov3-admin", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	approver, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov3-approver", Password: "secret123", Role: model.RoleTenantAdmin})
	if err != nil {
		t.Fatal(err)
	}
	target, err := svc.CreateUser(ctx, tenantID, "", CreateUserRequest{Username: "ds-gov3-target", Password: "secret123", Role: model.RoleBusinessUser})
	if err != nil {
		t.Fatal(err)
	}
	activateDS(t, svc, ds, tenantID, admin.ID, approver.ID)

	parentA, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov3-parent-a", Scope: model.RoleScopeTenant})
	if err != nil {
		t.Fatal(err)
	}
	parentB, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov3-parent-b", Scope: model.RoleScopeTenant})
	if err != nil {
		t.Fatal(err)
	}
	child, err := svc.CreateRole(ctx, admin.ID, admin.Role, CreateRoleRequest{Name: "ds-gov3-child", Scope: model.RoleScopeTenant, ParentID: parentA.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AssignRoleAs(ctx, admin.ID, tenantID, admin.Role, target.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetRolePermissions(ctx, admin.ID, admin.Role, child.ID, []PermissionSpec{{Action: "read", Resource: "dataset", Effect: "allow"}}); err != nil {
		t.Fatal(err)
	}
	chainAt := func(version int64) []string {
		t.Helper()
		reb, err := ds.ReconstructDataScopeDecisionAtVersion(ctx, tenantID, version, DataScopeEvaluateRequest{
			TenantID: tenantID, ActorID: target.ID, ResourceType: model.DataScopeResourceDataset,
			ResourceID: "ds-gov3-none", Selectors: map[string]string{"tenant": tenantID, "dataset": "ds-gov3-none"},
		}, now)
		if err != nil {
			t.Fatalf("replay v%d: %v", version, err)
		}
		rr, _ := reb.Explanation["role_relationships"].(map[string]any)
		chains, _ := rr["role_chains"].(map[string][]string)
		return chains[child.ID]
	}
	vBefore, _ := svc.Store.GetDataScopeState(ctx, tenantID)
	if got := chainAt(vBefore.PolicyVersion); len(got) != 2 || got[0] != child.ID || got[1] != parentA.ID {
		t.Fatalf("replay before parent change = %#v, want [child parentA]", got)
	}
	upd, err := svc.UpdateRole(ctx, admin.ID, admin.Role, child.ID, UpdateRoleRequest{ParentID: parentB.ID})
	if err != nil {
		t.Fatal(err)
	}
	if upd.ParentID != parentB.ID {
		t.Fatalf("updated parent = %s, want %s", upd.ParentID, parentB.ID)
	}
	updEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.role_updated", child.ID, admin.ID, parentB.ID)
	if !strings.Contains(updEv.BeforeJSON, parentA.ID) || !strings.Contains(updEv.AfterJSON, parentB.ID) {
		t.Fatalf("role_updated hierarchy snapshots = before=%s after=%s", updEv.BeforeJSON, updEv.AfterJSON)
	}
	if got := chainAt(vBefore.PolicyVersion); len(got) != 2 || got[1] != parentA.ID {
		t.Fatalf("historical replay changed after parent update = %#v", got)
	}
	if got := chainAt(updEv.NewPolicyVersion); len(got) != 2 || got[0] != child.ID || got[1] != parentB.ID {
		t.Fatalf("replay after parent change = %#v, want [child parentB]", got)
	}
	// A role_updated audit snapshot must be replayable even when permissions
	// were replaced earlier; the permissions event remains in the chain.
	if err := svc.SetRolePermissions(ctx, admin.ID, admin.Role, child.ID, []PermissionSpec{{Action: "manage", Resource: "dataset", Effect: "allow"}}); err != nil {
		t.Fatal(err)
	}
	permEv := dsGovExpectEvent(t, svc, tenantID, "data_scope.role_permissions_replaced", child.ID, admin.ID, `"resource":"dataset"`, `"action":"manage"`)
	if got := chainAt(permEv.NewPolicyVersion); len(got) != 2 || got[1] != parentB.ID {
		t.Fatalf("replay after permissions change = %#v, want [child parentB]", got)
	}
}

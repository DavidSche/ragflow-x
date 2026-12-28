package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
)

type dataScopeModeAuditSnapshot struct {
	PolicyVersion    int64      `json:"policy_version"`
	PolicySchema     string     `json:"policy_schema_version"`
	Mode             string     `json:"mode"`
	RestrictedReason string     `json:"restricted_reason"`
	RestrictedAt     *time.Time `json:"restricted_at"`
}

type dataScopeVersionReplay struct {
	activated        bool
	schema           string
	mode             string
	restrictedReason string
	restrictedAt     *time.Time
	grants           map[string]model.DataScopeGrant
	emergencies      []model.DataScopeEmergencyException

	// DS-31 RBAC/team governance replay facts. These are populated only by
	// data_scope.role_* / user_* / team_* audit events and are used to rebuild
	// the actor's effective role/team subjects at the requested policy version.
	governanceSeen bool
	roles          map[string]dataScopeRoleSnapshot
	userTenant     map[string]string
	userPrimary    map[string]string
	userRoles      map[string]map[string]bool
	userStatus     map[string]string
	teamTenant     map[string]string
	teamOwner      map[string]string
	teamMembers    map[string]map[string]bool
	teamProjects   map[string][]string
}

func (r *dataScopeVersionReplay) ensureGovernanceMaps() {
	if r.roles == nil {
		r.roles = map[string]dataScopeRoleSnapshot{}
	}
	if r.userTenant == nil {
		r.userTenant = map[string]string{}
	}
	if r.userPrimary == nil {
		r.userPrimary = map[string]string{}
	}
	if r.userRoles == nil {
		r.userRoles = map[string]map[string]bool{}
	}
	if r.userStatus == nil {
		r.userStatus = map[string]string{}
	}
	if r.teamTenant == nil {
		r.teamTenant = map[string]string{}
	}
	if r.teamOwner == nil {
		r.teamOwner = map[string]string{}
	}
	if r.teamMembers == nil {
		r.teamMembers = map[string]map[string]bool{}
	}
	if r.teamProjects == nil {
		r.teamProjects = map[string][]string{}
	}
}

func sortedReplayKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (r *dataScopeVersionReplay) roleChain(roleID string) []string {
	chain := make([]string, 0, 4)
	seen := map[string]bool{}
	cur := roleID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		chain = append(chain, cur)
		role, ok := r.roles[cur]
		if !ok {
			break
		}
		cur = role.ParentID
	}
	return chain
}

// replayActorSubjects rebuilds the actor's subjects from governance audit
// facts at this version. It returns ok=false when the audit chain has no
// governance fact naming the actor, in which case the caller's explicit
// subjects remain authoritative (compatibility for pre-governance audit chains).
func (r *dataScopeVersionReplay) replayActorSubjects(tenantID, actorID string) ([]DataScopeSubjectRef, map[string]any, bool) {
	tenant, known := r.userTenant[actorID]
	if !known {
		return nil, nil, false
	}
	subjects := []DataScopeSubjectRef{{Type: model.DataScopeSubjectTenant, ID: tenantID}}
	status := r.userStatus[actorID]
	info := map[string]any{
		"source": "audit_replay", "user_id": actorID, "status": status,
		"primary_role": r.userPrimary[actorID],
	}
	if tenant != tenantID {
		info["detail"] = "actor did not belong to this tenant at the requested version"
		return subjects, info, true
	}
	if status != "" && status != model.UserStatusActive {
		info["detail"] = "actor was not active at the requested version; user/role/team subjects omitted"
		return subjects, info, true
	}
	subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectUser, ID: actorID})
	roles := sortedReplayKeys(r.userRoles[actorID])
	chains := map[string][]string{}
	for _, roleID := range roles {
		subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectRole, ID: roleID})
		chains[roleID] = r.roleChain(roleID)
	}
	info["roles"] = roles
	info["role_chains"] = chains
	teams := make([]string, 0)
	for teamID, members := range r.teamMembers {
		if members[actorID] && r.teamTenant[teamID] == tenantID {
			teams = append(teams, teamID)
		}
	}
	sort.Strings(teams)
	for _, teamID := range teams {
		subjects = append(subjects, DataScopeSubjectRef{Type: model.DataScopeSubjectTeam, ID: teamID})
	}
	info["teams"] = teams
	return subjects, info, true
}

func dataScopeAuditEvidenceError(detail string) error {
	return httperr.New(403, httperr.CodeDataScopeEvidenceUnverifiable, detail)
}

func verifyDataScopeAuditEvent(ev *model.DataScopeAuditEvent, prevHash string, expectedSeq int64) error {
	if ev.Seq != expectedSeq {
		return dataScopeAuditEvidenceError("DataScope audit sequence is not contiguous; refusing to reconstruct policy state")
	}
	if ev.PrevHash != prevHash {
		return dataScopeAuditEvidenceError("DataScope audit hash chain is broken; refusing to reconstruct policy state")
	}
	canonical, err := json.Marshal([]any{
		ev.TenantID, ev.Seq, ev.EventType, ev.AggregateType, ev.AggregateID, ev.ActorID,
		ev.ApproverID, ev.Reason, ev.ApprovalID, ev.OldPolicyVersion, ev.NewPolicyVersion,
		ev.BeforeJSON, ev.AfterJSON, ev.PrevHash,
	})
	if err != nil {
		return dataScopeAuditEvidenceError("DataScope audit event cannot be canonicalized")
	}
	sum := sha256.Sum256(canonical)
	if hex.EncodeToString(sum[:]) != ev.EventHash {
		return dataScopeAuditEvidenceError("DataScope audit event hash mismatch; audit row was altered")
	}
	return nil
}

func decodeDataScopeAuditJSON[T any](raw string) (T, error) {
	var out T
	if strings.TrimSpace(raw) == "" {
		return out, fmt.Errorf("empty snapshot")
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return out, err
	}
	return out, nil
}

// ReconstructDataScopeDecisionAtVersion rebuilds the policy-fact explanation
// for a decision that was taken at targetPolicyVersion (DS-31). It replays the
// immutable, versioned audit events through the same grant/deny/emergency
// semantics used by live evaluation, evaluating expiry against asOf (the stored
// decision's CreatedAt). It never reads the mutable grant fact table, so a
// revoked or purged grant remains explainable.
//
// ACL projection digests and assistant relation verification are captured on
// the stored decision row/relation audit; this method replays grant, mode and
// emergency policy facts and states that boundary in ReconstructNote.
func (s *DataScopeService) ReconstructDataScopeDecisionAtVersion(ctx context.Context, tenantID string, targetPolicyVersion int64, req DataScopeEvaluateRequest, asOf time.Time) (*DataScopeDecisionResult, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, httperr.BadRequest(40000, "tenant is required")
	}
	if targetPolicyVersion <= 0 {
		return nil, httperr.BadRequest(40000, "policy version must be positive")
	}
	if req.ResourceType == "" || req.ResourceID == "" {
		return nil, httperr.BadRequest(40000, "resource type and resource id are required")
	}
	if !model.IsDataScopeResource(req.ResourceType) {
		return nil, httperr.BadRequest(40000, "unknown data-scope resource type")
	}
	req.TenantID = tenantID
	if len(req.Subjects) == 0 && req.ActorID != "" {
		req.Subjects = []DataScopeSubjectRef{{Type: model.DataScopeSubjectUser, ID: req.ActorID}}
	}
	if len(req.Subjects) == 0 {
		return nil, httperr.BadRequest(40000, "at least one subject is required")
	}
	if req.RequestID == "" {
		req.RequestID = id.New()
	}
	if asOf.IsZero() {
		asOf = s.now()
	} else {
		asOf = asOf.UTC()
	}
	state, err := s.Store.GetDataScopeState(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if state == nil {
		return nil, httperr.New(403, httperr.CodeDataScopeStateMissing, "tenant DataScope state is missing")
	}
	if targetPolicyVersion > state.PolicyVersion {
		return nil, httperr.New(409, httperr.CodeDataScopePolicyStale, "requested policy version is newer than current")
	}
	events, err := s.Store.ListDataScopeAuditEventsUpToVersion(ctx, tenantID, targetPolicyVersion)
	if err != nil {
		return nil, err
	}
	if int64(len(events)) != targetPolicyVersion {
		return nil, dataScopeAuditEvidenceError("audit events do not cover the requested policy version; cannot reconstruct")
	}
	replay := dataScopeVersionReplay{grants: map[string]model.DataScopeGrant{}}
	replay.ensureGovernanceMaps()
	prevHash := ""
	for i := range events {
		ev := &events[i]
		if ev.TenantID != tenantID {
			return nil, dataScopeAuditEvidenceError("audit event tenant mismatch")
		}
		if err := verifyDataScopeAuditEvent(ev, prevHash, int64(i+1)); err != nil {
			return nil, err
		}
		if ev.OldPolicyVersion != int64(i) || ev.NewPolicyVersion != int64(i+1) {
			return nil, dataScopeAuditEvidenceError("audit event policy version transition is not contiguous")
		}
		if ev.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			return nil, dataScopeAuditEvidenceError("audit event policy schema version is not authorization.v2")
		}
		if err := replay.applyDataScopeAuditEvent(tenantID, ev); err != nil {
			return nil, err
		}
		prevHash = ev.EventHash
	}
	if !replay.activated || replay.schema == "" {
		return nil, dataScopeAuditEvidenceError("policy activation audit event is missing")
	}

	var replayRoleRelations map[string]any
	if replay.governanceSeen && req.ActorID != "" {
		if subjects, info, ok := replay.replayActorSubjects(tenantID, req.ActorID); ok {
			req.Subjects = subjects
			replayRoleRelations = info
		}
	}
	decision := newDataScopeDecision(req)
	decision.PolicyVersion = targetPolicyVersion
	decision.PolicySchemaVersion = replay.schema
	decision.Reconstructed = true
	decision.ReconstructNote = "replayed from immutable versioned audit events; source ACL digests and assistant relation checks remain on the stored decision/relation audit"
	decision.Explanation["policy_version"] = targetPolicyVersion
	decision.Explanation["mode"] = replay.mode
	if replayRoleRelations != nil {
		decision.Explanation["role_relationships"] = replayRoleRelations
		decision.Explanation["subject_source"] = "audit_replay"
	}
	decision.Explanation["reconstructed"] = true
	decision.Explanation["reconstruction"] = map[string]any{
		"through_policy_version": targetPolicyVersion, "audit_events": len(events),
		"acl_reference": "not_recomputed_see_decision_snapshot", "relation_verification": "not_replayed",
	}
	if replay.schema != model.DataScopePolicySchemaVersion {
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonEvidenceUnverified
		decision.Explanation["detail"] = "reconstructed policy schema version is not authorization.v2"
		return decision, nil
	}
	if replay.mode == model.DataScopeModeRestricted {
		decision.Allowed = false
		decision.ReasonCode = model.DataScopeReasonRestrictedMode
		decision.Explanation["restricted"] = true
		if replay.restrictedAt != nil {
			decision.Explanation["restricted_at"] = replay.restrictedAt
		}
		decision.Explanation["detail"] = "tenant DataScope was in restricted mode at the requested policy version"
		return decision, nil
	}
	grants := make([]model.DataScopeGrant, 0, len(replay.grants))
	for _, g := range replay.grants {
		grants = append(grants, g)
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].ID < grants[j].ID })
	out := evaluateDataScopeGrantFacts(req, grants, asOf)
	decision.Explanation["candidates"] = out.candidates
	if len(out.denies) > 0 {
		applyDataScopeGrantOutcome(decision, out)
		return decision, nil
	}
	for i := range replay.emergencies {
		ex := replay.emergencies[i]
		if !ex.ExpiresAt.After(asOf) || ex.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			continue
		}
		if ex.RequestedBy == "" || ex.ApprovedBy == "" || ex.RequestedBy == ex.ApprovedBy {
			continue
		}
		if !emergencyScopeMatches(ex.ScopeType, ex.ScopeID, req) {
			continue
		}
		decision.Allowed = true
		decision.ReasonCode = model.DataScopeReasonEmergencyException
		decision.Explanation["mode"] = model.DataScopeModeEmergencyException
		decision.Explanation["emergency_exception_id"] = ex.ID
		decision.Explanation["emergency_scope_type"] = ex.ScopeType
		decision.Explanation["emergency_scope_id"] = ex.ScopeID
		decision.Explanation["emergency_expires_at"] = ex.ExpiresAt
		decision.Explanation["emergency_override"] = true
		decision.Explanation["detail"] = "approved scoped emergency exception applied after explicit denies at this policy version"
		return decision, nil
	}
	if req.AssistantID != "" {
		decision.Explanation["relation_verification_note"] = "assistant relation verification is not replayed from grant audit events"
	}
	applyDataScopeGrantOutcome(decision, out)
	return decision, nil
}

func (r *dataScopeVersionReplay) applyDataScopeAuditEvent(tenantID string, ev *model.DataScopeAuditEvent) error {
	switch ev.EventType {
	case "data_scope.activated":
		if r.activated {
			return dataScopeAuditEvidenceError("duplicate DataScope activation audit event")
		}
		snap, err := decodeDataScopeAuditJSON[dataScopeModeAuditSnapshot](ev.AfterJSON)
		if err != nil || snap.PolicySchema == "" {
			return dataScopeAuditEvidenceError("activation audit snapshot is incomplete")
		}
		r.activated = true
		r.schema = snap.PolicySchema
		r.mode = model.DataScopeModeEnforcing
	case "data_scope.granted":
		grant, err := decodeDataScopeAuditJSON[model.DataScopeGrant](ev.AfterJSON)
		if err != nil || grant.ID == "" || grant.ID != ev.AggregateID || grant.TenantID != tenantID ||
			!model.IsDataScopeSelector(grant.SelectorType) || !model.IsDataScopeResource(grant.ResourceType) ||
			!model.IsDataScopeSubject(grant.SubjectType) ||
			(grant.Effect != model.DataScopeEffectAllow && grant.Effect != model.DataScopeEffectDeny) {
			return dataScopeAuditEvidenceError("grant audit snapshot is incomplete or invalid")
		}
		if _, exists := r.grants[grant.ID]; exists {
			return dataScopeAuditEvidenceError("duplicate grant creation in audit replay")
		}
		r.grants[grant.ID] = grant
	case "data_scope.revoked", "data_scope.expired_purged":
		snap, err := decodeDataScopeAuditJSON[model.DataScopeGrant](ev.BeforeJSON)
		if err != nil || snap.ID == "" || snap.ID != ev.AggregateID || snap.TenantID != tenantID {
			return dataScopeAuditEvidenceError("grant removal audit snapshot is incomplete or invalid")
		}
		if _, exists := r.grants[ev.AggregateID]; !exists {
			return dataScopeAuditEvidenceError("grant removal refers to an unknown grant in audit replay")
		}
		delete(r.grants, ev.AggregateID)
	case "data_scope.restricted_mode_entered", "data_scope.restricted_mode_exited":
		snap, err := decodeDataScopeAuditJSON[dataScopeModeAuditSnapshot](ev.AfterJSON)
		if err != nil || !model.IsDataScopeMode(snap.Mode) || snap.Mode == model.DataScopeModeEmergencyException {
			return dataScopeAuditEvidenceError("restricted mode audit snapshot is incomplete or invalid")
		}
		if ev.EventType == "data_scope.restricted_mode_entered" && snap.Mode != model.DataScopeModeRestricted {
			return dataScopeAuditEvidenceError("restricted mode entered event has inconsistent mode")
		}
		if ev.EventType == "data_scope.restricted_mode_exited" && snap.Mode != model.DataScopeModeEnforcing {
			return dataScopeAuditEvidenceError("restricted mode exited event has inconsistent mode")
		}
		r.mode = snap.Mode
		r.restrictedReason = snap.RestrictedReason
		r.restrictedAt = snap.RestrictedAt
	case "data_scope.emergency_exception_created":
		ex, err := decodeDataScopeAuditJSON[model.DataScopeEmergencyException](ev.AfterJSON)
		if err != nil || ex.ID == "" || ex.ID != ev.AggregateID || ex.TenantID != tenantID ||
			!model.IsDataScopeSelector(ex.ScopeType) || ex.ScopeID == "" ||
			ex.PolicySchemaVersion != model.DataScopePolicySchemaVersion {
			return dataScopeAuditEvidenceError("emergency exception audit snapshot is incomplete or invalid")
		}
		r.emergencies = append(r.emergencies, ex)
	case "data_scope.policy_input_changed", "data_scope.capability_declared",
		"data_scope.passthrough_exception_created",
		"data_scope.assistant_relation_bound", "data_scope.assistant_relation_unverifiable",
		"data_scope.assistant_lifecycle_changed", "data_scope.dataset_deleted":
		// These bump the version and invalidate projections/turn evidence, but
		// do not modify grant/mode/emergency policy facts replayed here.
	case "data_scope.role_created", "data_scope.role_updated":
		snap, err := decodeDataScopeAuditJSON[dataScopeRoleSnapshot](ev.AfterJSON)
		if err != nil || snap.ID == "" || snap.ID != ev.AggregateID {
			return dataScopeAuditEvidenceError("role audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.roles[snap.ID] = snap
	case "data_scope.role_deleted":
		snap, err := decodeDataScopeAuditJSON[dataScopeRoleSnapshot](ev.BeforeJSON)
		if err != nil || snap.ID == "" || snap.ID != ev.AggregateID {
			return dataScopeAuditEvidenceError("role deletion audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		delete(r.roles, snap.ID)
		for userID, roles := range r.userRoles {
			delete(roles, snap.ID)
			if r.userPrimary[userID] == snap.ID {
				delete(r.userPrimary, userID)
			}
		}
	case "data_scope.role_permissions_replaced":
		snap, err := decodeDataScopeAuditJSON[dataScopeRolePermissionsSnapshot](ev.AfterJSON)
		if err != nil || snap.RoleID == "" || snap.RoleID != ev.AggregateID {
			return dataScopeAuditEvidenceError("role permissions audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		role := r.roles[snap.RoleID]
		role.ID = snap.RoleID
		role.Permissions = snap.Permissions
		r.roles[snap.RoleID] = role
	case "data_scope.user_created", "data_scope.user_roles_replaced":
		snap, err := decodeDataScopeAuditJSON[dataScopeUserSnapshot](ev.AfterJSON)
		if err != nil || snap.UserID == "" || snap.UserID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("user role audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.userTenant[snap.UserID] = snap.TenantID
		if snap.Status != "" {
			r.userStatus[snap.UserID] = snap.Status
		}
		if snap.PrimaryRole != "" {
			r.userPrimary[snap.UserID] = snap.PrimaryRole
		}
		roles := map[string]bool{}
		for _, roleID := range snap.Roles {
			if roleID != "" {
				roles[roleID] = true
			}
		}
		if snap.PrimaryRole != "" {
			roles[snap.PrimaryRole] = true
		}
		r.userRoles[snap.UserID] = roles
	case "data_scope.user_status_changed":
		snap, err := decodeDataScopeAuditJSON[dataScopeUserSnapshot](ev.AfterJSON)
		if err != nil || snap.UserID == "" || snap.UserID != ev.AggregateID || snap.TenantID == "" || (snap.Status != model.UserStatusActive && snap.Status != model.UserStatusDisabled) {
			return dataScopeAuditEvidenceError("user status audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.userTenant[snap.UserID] = snap.TenantID
		r.userStatus[snap.UserID] = snap.Status
		if r.userPrimary[snap.UserID] == "" && snap.PrimaryRole != "" {
			r.userPrimary[snap.UserID] = snap.PrimaryRole
		}
		if len(r.userRoles[snap.UserID]) == 0 {
			roles := map[string]bool{}
			for _, roleID := range snap.Roles {
				if roleID != "" {
					roles[roleID] = true
				}
			}
			if len(roles) > 0 {
				r.userRoles[snap.UserID] = roles
			}
		}
	case "data_scope.user_deleted":
		snap, err := decodeDataScopeAuditJSON[dataScopeUserSnapshot](ev.BeforeJSON)
		if err != nil || snap.UserID == "" || snap.UserID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("user deletion audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.userTenant[snap.UserID] = snap.TenantID
		r.userStatus[snap.UserID] = "deleted"
		delete(r.userPrimary, snap.UserID)
		delete(r.userRoles, snap.UserID)
	case "data_scope.team_created":
		snap, err := decodeDataScopeAuditJSON[dataScopeTeamSnapshot](ev.AfterJSON)
		if err != nil || snap.TeamID == "" || snap.TeamID != ev.AggregateID || snap.TenantID == "" || snap.OwnerID == "" {
			return dataScopeAuditEvidenceError("team creation audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.teamTenant[snap.TeamID] = snap.TenantID
		r.teamOwner[snap.TeamID] = snap.OwnerID
		for _, change := range snap.RoleChanges {
			if change.Action == "assign" && change.UserID != "" && change.RoleID != "" {
				if r.userRoles[change.UserID] == nil {
					r.userRoles[change.UserID] = map[string]bool{}
				}
				r.userRoles[change.UserID][change.RoleID] = true
			}
		}
	case "data_scope.team_member_added", "data_scope.team_member_removed":
		snap, err := decodeDataScopeAuditJSON[dataScopeTeamMemberSnapshot](ev.AfterJSON)
		if err != nil || snap.TeamID == "" || snap.TeamID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("team membership audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.teamTenant[snap.TeamID] = snap.TenantID
		members := map[string]bool{}
		for _, memberID := range snap.Members {
			if memberID != "" {
				members[memberID] = true
			}
		}
		if ev.EventType == "data_scope.team_member_removed" && snap.UserID != "" {
			delete(members, snap.UserID)
		}
		r.teamMembers[snap.TeamID] = members
	case "data_scope.team_project_binding_changed":
		snap, err := decodeDataScopeAuditJSON[dataScopeTeamProjectSnapshot](ev.AfterJSON)
		if err != nil || snap.TeamID == "" || snap.TeamID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("team project binding audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.teamTenant[snap.TeamID] = snap.TenantID
		r.teamProjects[snap.TeamID] = append([]string(nil), snap.ProjectIDs...)
	case "data_scope.team_updated":
		snap, err := decodeDataScopeAuditJSON[dataScopeTeamSnapshot](ev.AfterJSON)
		if err != nil || snap.TeamID == "" || snap.TeamID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("team update audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		r.teamTenant[snap.TeamID] = snap.TenantID
		r.teamOwner[snap.TeamID] = snap.OwnerID
		members := map[string]bool{}
		for _, memberID := range snap.Members {
			if memberID != "" {
				members[memberID] = true
			}
		}
		r.teamMembers[snap.TeamID] = members
		r.teamProjects[snap.TeamID] = append([]string(nil), snap.ProjectIDs...)
		for _, change := range snap.RoleChanges {
			if change.UserID == "" || change.RoleID == "" {
				continue
			}
			switch change.Action {
			case "assign":
				if r.userRoles[change.UserID] == nil {
					r.userRoles[change.UserID] = map[string]bool{}
				}
				r.userRoles[change.UserID][change.RoleID] = true
			case "revoke_if_unused":
				stillOwns := false
				for teamID, ownerID := range r.teamOwner {
					if teamID != snap.TeamID && ownerID == change.UserID {
						stillOwns = true
						break
					}
				}
				if !stillOwns {
					delete(r.userRoles[change.UserID], change.RoleID)
				}
			}
		}
	case "data_scope.project_deleted":
		snap, err := decodeDataScopeAuditJSON[dataScopeProjectSnapshot](ev.BeforeJSON)
		if err != nil || snap.ProjectID == "" || snap.ProjectID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("project deletion audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		for _, teamID := range snap.TeamIDs {
			kept := make([]string, 0, len(r.teamProjects[teamID]))
			for _, projectID := range r.teamProjects[teamID] {
				if projectID != snap.ProjectID {
					kept = append(kept, projectID)
				}
			}
			r.teamProjects[teamID] = kept
		}
	case "data_scope.team_deleted":
		snap, err := decodeDataScopeAuditJSON[dataScopeTeamSnapshot](ev.BeforeJSON)
		if err != nil || snap.TeamID == "" || snap.TeamID != ev.AggregateID || snap.TenantID == "" {
			return dataScopeAuditEvidenceError("team deletion audit snapshot is incomplete or invalid")
		}
		r.ensureGovernanceMaps()
		r.governanceSeen = true
		delete(r.teamTenant, snap.TeamID)
		delete(r.teamOwner, snap.TeamID)
		delete(r.teamMembers, snap.TeamID)
		delete(r.teamProjects, snap.TeamID)
	default:
		return dataScopeAuditEvidenceError("unknown DataScope audit event type; refusing to reconstruct policy state")
	}
	return nil
}

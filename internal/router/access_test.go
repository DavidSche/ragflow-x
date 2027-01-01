package router

import (
	"strings"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/middleware"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

// protectedRoutes mirrors the routes registered inside the authenticated group
// in router.go. The RBAC middleware denies any unregistered protected route, so
// this list must stay in sync: every entry here must exist in accessRules and
// every accessRule must reference an actual protected route.
//
// E159: this list is no longer the source of truth. It is a hand-written copy of
// the same fact accessRules holds, and when both are missing the same route they
// agree with each other and nothing goes red (usage/filter-options,
// chat/:id/references and search-apps/dataset-options were denied to every role,
// platform_admin included, until 2026-11-26). The behavioural guard is
// TestEveryAuthenticatedRouteHasAnAccessRule in access_routes_probe_test.go: it
// derives the protected set from a live *gin.Engine by sending anonymous
// requests (401/403 ⇒ behind Auth) and checks both directions.
func protectedRoutes() []string {
	return []string{
		"GET /api/v1/auth/me",
		"POST /api/v1/data-scope/activation-requests",
		"POST /api/v1/data-scope/grant-requests",
		"POST /api/v1/data-scope/grants/:id/revoke-requests",
		"POST /api/v1/data-scope/capability-requests",
		"POST /api/v1/data-scope/passthrough-exception-requests",
		"POST /api/v1/data-scope/emergency-exception-requests",
		"POST /api/v1/data-scope/policy-input-changes",
		"POST /api/v1/data-scope/purge-expired",
		"GET /api/v1/data-scope/decisions/:requestId/explanation",
		"PUT /api/v1/data-scope/mode",
		"GET /api/v1/data-scope/diagnostics",
		"GET /api/v1/data-scope/unresolved-assistants",
		"GET /api/v1/branding",
		"PUT /api/v1/branding",
		"POST /api/v1/branding/logo",
		"GET /api/v1/tenants",
		"GET /api/v1/tenants/export",
		"POST /api/v1/tenants",
		"PUT /api/v1/tenants/status",
		"PUT /api/v1/tenants/:id",
		"DELETE /api/v1/tenants/:id",
		"GET /api/v1/teams",
		"GET /api/v1/teams/:id",
		"POST /api/v1/teams",
		"PUT /api/v1/teams/:id",
		"DELETE /api/v1/teams/:id",
		"GET /api/v1/teams/:id/users",
		"POST /api/v1/teams/:id/users",
		"DELETE /api/v1/teams/:id/users/:userId",
		"GET /api/v1/projects",
		"GET /api/v1/teams/:id/projects",
		"PUT /api/v1/teams/:id/projects",
		"POST /api/v1/projects",
		"DELETE /api/v1/projects/:id",
		"GET /api/v1/projects/:id/users",
		"POST /api/v1/projects/:id/users",
		"DELETE /api/v1/projects/:id/users/:userId",
		"GET /api/v1/datasets",
		"GET /api/v1/datasets/:id",
		"DELETE /api/v1/datasets/:id",
		"PUT /api/v1/datasets/:id",
		"GET /api/v1/datasets/export",
		"DELETE /api/v1/datasets",
		"PUT /api/v1/datasets/:id/project",
		"GET /api/v1/datasets/:id/config",
		"PUT /api/v1/datasets/:id/config",
		"POST /api/v1/datasets",
		"GET /api/v1/datasets/:id/documents",
		"POST /api/v1/datasets/:id/documents",
		"POST /api/v1/datasets/:id/parse",
		"POST /api/v1/datasets/:id/documents/stop",
		"DELETE /api/v1/datasets/:id/documents",
		"POST /api/v1/datasets/:id/documents/status",
		"PUT /api/v1/datasets/:id/documents/:docId/metadata",
		"GET /api/v1/datasets/:id/documents/:docId/chunks",
		"GET /api/v1/datasets/:id/documents/:docId/preview",
		"DELETE /api/v1/datasets/:id/documents/:docId/chunks",
		"PATCH /api/v1/datasets/:id/documents/:docId/chunks",
		"POST /api/v1/datasets/:id/documents/:docId/chunks",
		"PUT /api/v1/datasets/:id/documents/:docId/chunks/:chunkId",
		"GET /api/v1/dashboard",
		"GET /api/v1/tasks",
		"DELETE /api/v1/tasks",
		"POST /api/v1/tasks/sync",
		"GET /api/v1/usage",
		"GET /api/v1/usage/details",
		"GET /api/v1/usage/attribution",
		"GET /api/v1/usage/export",
		"GET /api/v1/usage/metering",
		"GET /api/v1/usage/reconcile",
		"GET /api/v1/usage/reconcile/:runId/findings",
		"POST /api/v1/system/usage/reconcile",
		"GET /api/v1/audit",
		"GET /api/v1/audit/export",
		"GET /api/v1/audit/verify",
		"GET /api/v1/system/health",
		"GET /api/v1/users",
		"POST /api/v1/users",
		"PUT /api/v1/users/:id/status",
		"PUT /api/v1/users/:id",
		"PUT /api/v1/users/:id/role",
		"DELETE /api/v1/users/:id",
		"GET /api/v1/roles",
		"GET /api/v1/roles/permission-catalog",
		"POST /api/v1/roles",
		"PUT /api/v1/roles/:id",
		"DELETE /api/v1/roles/:id",
		"GET /api/v1/roles/:id/permissions",
		"PUT /api/v1/roles/:id/permissions",
		"GET /api/v1/chats",
		"POST /api/v1/chat/completions",
		"GET /api/v1/chat/reference",
		"POST /api/v1/chat/feedback",
		// QA-2's weekly chat citation sample (doc/301 T19).
		"POST /api/v1/knowledge-ops/citation-audit",
		"GET /api/v1/knowledge-ops/citation-audit/runs",
		"GET /api/v1/knowledge-ops/citation-audit/runs/:runId/findings",
		"POST /api/v1/knowledge-ops/trace-runs",
		"GET /api/v1/knowledge-ops/trace-runs",
		"GET /api/v1/knowledge-ops/trace-runs/:id",
		"GET /api/v1/knowledge-tasks",
		"POST /api/v1/knowledge-tasks",
		"GET /api/v1/knowledge-tasks/summary",
		"GET /api/v1/knowledge-tasks/:id",
		"PATCH /api/v1/knowledge-tasks/:id",
		"POST /api/v1/knowledge-tasks/:id/retrieval-test",
		"GET /api/v1/answer-snapshots/:snapshotId",
		"GET /api/v1/answer-snapshots/by-request/:requestId",
		"POST /api/v1/answer-snapshots/:snapshotId/export",
		"GET /api/v1/answer-snapshots/:snapshotId/audit-export",
		"GET /api/v1/answer-snapshots/export-jobs/:jobId",
		"POST /api/v1/answer-snapshots/export-jobs/:jobId/retry",
		"GET /api/v1/answer-snapshots/artifacts/:artifactId/download",
		"POST /api/v1/knowledge-impact-reports",
		"GET /api/v1/knowledge-impact-reports",
		"POST /api/v1/knowledge-duplicate-candidates",
		"GET /api/v1/knowledge-duplicate-candidates",
		"POST /api/v1/knowledge-duplicate-candidates/:id/decision",
		"POST /api/v1/chats",
		"POST /api/v1/chats/batch-status",
		"DELETE /api/v1/chats",
		"GET /api/v1/chats/:id",
		"GET /api/v1/chats/:id/usage",
		"PUT /api/v1/chats/:id",
		"DELETE /api/v1/chats/:id",
		"GET /api/v1/chats/:id/sessions",
		"POST /api/v1/chats/:id/sessions",
		"GET /api/v1/chats/:id/sessions/:sessionId",
		"PATCH /api/v1/chats/:id/sessions/:sessionId",
		"DELETE /api/v1/chats/:id/sessions/:sessionId",
		"DELETE /api/v1/chats/:id/sessions",
		"GET /api/v1/model-providers",
		"POST /api/v1/model-providers",
		"DELETE /api/v1/model-providers/:id",
		"GET /api/v1/model-providers/:id",
		"GET /api/v1/model-providers/catalog",
		"GET /api/v1/model-providers/:id/instances",
		"POST /api/v1/model-providers/:id/instances",
		"PUT /api/v1/model-providers/:id/instances/:instanceId",
		"DELETE /api/v1/model-providers/:id/instances",
		"POST /api/v1/model-providers/:id/verify",
		"GET /api/v1/model-providers/:id/instances/:instanceId/models",
		"POST /api/v1/model-providers/:id/instances/:instanceId/models",
		"PATCH /api/v1/model-providers/:id/instances/:instanceId/models/:modelId",
		"DELETE /api/v1/model-providers/:id/instances/:instanceId/models",
		"POST /api/v1/model-providers/:id/instances/:instanceId/models/:modelId/test",
		"GET /api/v1/model-routes",
		"POST /api/v1/model-routes",
		"PUT /api/v1/model-routes/:id",
		"DELETE /api/v1/model-routes/:id",
		"GET /api/v1/keys",
		"POST /api/v1/keys",
		"POST /api/v1/keys/:id/revoke",
		"POST /api/v1/keys/:id/rotate",
		// Template instance API family (doc/107 §3.1.5, doc/124 §2).
		"POST /api/v1/template-instances",
		"GET /api/v1/template-instances",
		"GET /api/v1/template-instances/:id",
		"POST /api/v1/template-instances/:id/dry-run",
		"POST /api/v1/template-instances/:id/evaluate",
		"POST /api/v1/template-instances/:id/release",
		"POST /api/v1/template-instances/:id/releases/:releaseId/activate",
		"POST /api/v1/template-instances/:id/rollback",
		"GET /api/v1/template-instances/:id/health",
		"GET /api/v1/template-instances/:id/releases",
		"POST /api/v1/template-instances/:id/releases/:releaseId/reconcile",
		// Rollout policy management (doc/124 §3).
		"GET /api/v1/assistants/:id/rollout-policies",
		"POST /api/v1/assistants/:id/rollout-policies",
		"PUT /api/v1/assistants/:id/rollout-policies/:policyId",
		// Parser policy and quality profile routes (doc/129 P0-A Slice 1).
		"GET /api/v1/parser-policies",
		"POST /api/v1/parser-policies",
		"GET /api/v1/parser-policies/:id",
		"PUT /api/v1/parser-policies/:id",
		"PATCH /api/v1/parser-policies/:id",
		"DELETE /api/v1/parser-policies/:id",
		"GET /api/v1/quality-profiles",
		"POST /api/v1/quality-profiles",
		"GET /api/v1/quality-profiles/:id",
		"PUT /api/v1/quality-profiles/:id",
		"PATCH /api/v1/quality-profiles/:id",
		"DELETE /api/v1/quality-profiles/:id",
		// Logical document lifecycle routes (doc/129 P0-B Slice 2).
		"GET /api/v1/logical-documents",
		"POST /api/v1/logical-documents",
		"GET /api/v1/logical-documents/:id",
		"PUT /api/v1/logical-documents/:id",
		"PATCH /api/v1/logical-documents/:id",
		"DELETE /api/v1/logical-documents/:id",
		"GET /api/v1/logical-documents/:id/versions",
		"GET /api/v1/logical-documents/:id/versions/:fromId/diff/:toId",
		"POST /api/v1/logical-documents/:id/supersede",
		"POST /api/v1/logical-documents/:id/restore",
		"POST /api/v1/logical-documents/:id/rollback",
		"GET /api/v1/logical-documents/:id/publish-attempts",
		// Freshness projection (doc/306 P0a).
		"GET /api/v1/logical-documents/:id/status",
		// Source identity and ACL projections (doc/306 P1a).
		"GET /api/v1/datasets/:id/source-identities",
		"GET /api/v1/datasets/:id/source-identities/lookup",
		"POST /api/v1/datasets/:id/source-identities",
		"POST /api/v1/datasets/:id/source-identities/:identityId/confirm",
		"POST /api/v1/datasets/:id/source-identities/:identityId/disable",
		"GET /api/v1/connectors/:id/acl-policy",
		"PUT /api/v1/connectors/:id/acl-policy",
		"GET /api/v1/datasets/:id/acl-projections",
		"PUT /api/v1/datasets/:id/acl-projections/:documentId",
		"POST /api/v1/datasets/:id/acl-projections/:documentId/refresh",
		// Publication gate and staging queue (doc/306 P1b).
		"GET /api/v1/datasets/:id/publish-queue",
		"POST /api/v1/logical-documents/:id/publish-intents/:intentId/decision",
		// Publish attempts: evidence and release (doc/366, D2).
		"GET /api/v1/datasets/:id/publish-attempts",
		"POST /api/v1/logical-documents/:id/publish-attempts/:attemptId/resolution",
		// Freshness projections (doc/306 P0a, second slice).
		"GET /api/v1/datasets/:id/freshness",
		"GET /api/v1/datasets/:id/freshness/sources",
		"GET /api/v1/knowledge-freshness/overview",
		// Deterministic tool routing routes (doc/129 P0-C Slice 4).
		"GET /api/v1/tool-registry",
		"POST /api/v1/tool-registry",
		"GET /api/v1/tool-registry/:id",
		"PUT /api/v1/tool-registry/:id",
		"PATCH /api/v1/tool-registry/:id",
		"DELETE /api/v1/tool-registry/:id",
		"POST /api/v1/tool-registry/:id/execute",
		"POST /api/v1/tool-routing/routed-sql-answer",
		"POST /api/v1/tool-routing/routed-sql-answers",
		"POST /api/v1/tool-routing/routed-mixed-tool-answers",
		"POST /api/v1/tool-routing/planned-mixed-tool-answers",
		"POST /api/v1/tool-routing/answer-runs",
		"POST /api/v1/tool-routing/answer-runs/:answerRunId/evidence-facts",
		"GET /api/v1/tool-routing/answer-runs/:answerRunId/evidence-facts",
		"GET /api/v1/tool-routing/answer-runs/:answerRunId/fact-guard",
		"GET /api/v1/source-routing-rules",
		"POST /api/v1/source-routing-rules",
		"GET /api/v1/source-routing-rules/:id",
		"PUT /api/v1/source-routing-rules/:id",
		"PATCH /api/v1/source-routing-rules/:id",
		"DELETE /api/v1/source-routing-rules/:id",
		// SQL query template governance routes (doc/129 P1-B Slice 3).
		"GET /api/v1/query-templates",
		"POST /api/v1/query-templates",
		"GET /api/v1/query-templates/:id",
		"PUT /api/v1/query-templates/:id",
		"PATCH /api/v1/query-templates/:id",
		"DELETE /api/v1/query-templates/:id",
		"GET /api/v1/db-connections",
		"POST /api/v1/db-connections",
		"GET /api/v1/db-connections/:id",
		"PUT /api/v1/db-connections/:id",
		"PATCH /api/v1/db-connections/:id",
		"DELETE /api/v1/db-connections/:id",
		"POST /api/v1/db-connections/:id/test",
		"GET /api/v1/knowledge-strategies",
		"POST /api/v1/knowledge-strategies",
		"GET /api/v1/knowledge-strategies/:id",
		"PUT /api/v1/knowledge-strategies/:id",
		"PATCH /api/v1/knowledge-strategies/:id",
		"DELETE /api/v1/knowledge-strategies/:id",
		"POST /api/v1/knowledge-strategies/:id/probe",
		"POST /api/v1/knowledge-strategies/:id/retrieve",
		"GET /api/v1/knowledge-strategies/:id/quality-gate",
		"GET /api/v1/knowledge-profiles",
		"POST /api/v1/knowledge-profiles",
		"GET /api/v1/knowledge-profiles/:profileId",
		"PUT /api/v1/knowledge-profiles/:profileId",
		"DELETE /api/v1/knowledge-profiles/:profileId",
		"POST /api/v1/datasets/:id/compilation/runs",
		"GET /api/v1/datasets/:id/compilation/runs",
		"POST /api/v1/datasets/:id/compilation/reconcile",
		"GET /api/v1/datasets/:id/artifacts",
		"GET /api/v1/memory-policies",
		"POST /api/v1/memory-policies",
		"GET /api/v1/memory-policies/:policyId",
		"GET /api/v1/memory-policies/:policyId/quality-gate",
		"PUT /api/v1/memory-policies/:policyId",
		"DELETE /api/v1/memory-policies/:policyId",
		"POST /api/v1/memory-policies/:policyId/opt-in",
		"POST /api/v1/memory-policies/:policyId/opt-out",
		"GET /api/v1/memory-policies/:policyId/consents",
		"GET /api/v1/memory-privacy/pii-exemptions",
		"PUT /api/v1/memory-privacy/pii-exemptions",
		"DELETE /api/v1/memory-privacy/pii-exemptions/:exemptionId",
		"POST /api/v1/memory-privacy/pii-preview",
		"GET /api/v1/memory-privacy/self-policy-template",
		"PUT /api/v1/memory-privacy/self-policy-template",
		"GET /api/v1/self/memory-policies",
		"POST /api/v1/self/memory-policies",
		"GET /api/v1/memory-operations",
		"GET /api/v1/memory-operations/:operationId",
		"POST /api/v1/memory-operations/:operationId/tombstone",
		"POST /api/v1/memories/:id/governed-search",
		"POST /api/v1/memories/:id/messages/:messageId/compliance-delete",
		"POST /api/v1/conversation-context/preview",
		"GET /api/v1/conversation-context/decisions/:decisionId",
		"GET /api/v1/conversation-context/decisions/by-request/:requestId",
		"GET /api/v1/conversation-context/decisions",
		"GET /api/v1/datasets/:id/documents/:docId/parse-attempts",
		"GET /api/v1/datasets/:id/documents/:docId/parse-quality-report",
		"GET /api/v1/datasets/:id/documents/:docId/parse-quality-reports",
		"GET /api/v1/datasets/:id/parse-quality-reports",
		"GET /api/v1/agents/:id/webhook/logs",
		"POST /api/v1/agents/:id/webhook/credentials",
		"DELETE /api/v1/agents/:id/webhook/credentials",
		"GET /api/v1/agents/:id/webhook/test",
		"POST /api/v1/agents/:id/webhook/test",
		"PUT /api/v1/agents/:id/webhook/test",
		"PATCH /api/v1/agents/:id/webhook/test",
		"DELETE /api/v1/agents/:id/webhook/test",
		"HEAD /api/v1/agents/:id/webhook/test",
	}
}

func TestProtectedRoutesAllRegistered(t *testing.T) {
	// accessRules requires a *service.Service only for the dataset scope
	// resolver factory, which it never invokes at construction time, so nil is
	// safe here.
	rules := accessRules(nil)
	byKey := map[string]bool{}
	for _, r := range rules {
		byKey[r.Method+" "+r.Path] = true
	}
	missing := []string{}
	for _, p := range protectedRoutes() {
		if !byKey[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("protected routes missing from accessRules (would be denied by default): %v", missing)
	}
}

// TestAnswerDeliveryRoutesCoveredByAccessRules pins the 11 answer delivery
// contract routes (doc/118 F-03): if any of them is removed from accessRules
// the RBAC middleware would silently 403 PDF/DOCX exports again.
func TestAnswerDeliveryRoutesCoveredByAccessRules(t *testing.T) {
	answerDeliveryRoutes := []string{
		"GET /api/v1/answer-snapshots/:snapshotId",
		"GET /api/v1/answer-snapshots/by-request/:requestId",
		"POST /api/v1/answer-snapshots/:snapshotId/export",
		"GET /api/v1/answer-snapshots/:snapshotId/audit-export",
		"GET /api/v1/answer-snapshots/export-jobs/:jobId",
		"POST /api/v1/answer-snapshots/export-jobs/:jobId/retry",
		"GET /api/v1/answer-snapshots/artifacts/:artifactId/download",
		"POST /api/v1/knowledge-impact-reports",
		"GET /api/v1/knowledge-impact-reports",
		"POST /api/v1/knowledge-duplicate-candidates",
		"GET /api/v1/knowledge-duplicate-candidates",
		"POST /api/v1/knowledge-duplicate-candidates/:id/decision",
	}
	rules := map[string]bool{}
	for _, r := range accessRules(nil) {
		rules[r.Method+" "+r.Path] = true
	}
	for _, route := range answerDeliveryRoutes {
		if !rules[route] {
			t.Errorf("answer delivery route %q is not covered by accessRules (default-deny would 403 it)", route)
		}
	}
}

// TestChangeEventVerdictsAreOneDoor pins doc/411 T28's decision that the two verdicts on a
// stuck change — "try again" and "stop for good" — are the same permission.
//
// The failure this guards is not a missing rule (TestProtectedRoutesAllRegistered catches
// that) but a *narrower* one: closing a dead letter is quiet, so it is tempting to gate it
// behind `manage/dataset` like a delete. That would split one queue across two permissions,
// leaving the operators who actually work the queue able to retry a doomed event forever and
// unable to end it. It is also `execute/document`, not `execute/dataset`: the event is a
// publish that stopped, so restarting and ending it are the same right.
func TestChangeEventVerdictsAreOneDoor(t *testing.T) {
	want := map[string]bool{
		"POST /api/v1/datasets/:id/change-events/:event_id/requeue": false,
		"POST /api/v1/datasets/:id/change-events/:event_id/dismiss": false,
	}
	for _, rule := range accessRules(nil) {
		key := rule.Method + " " + rule.Path
		if _, tracked := want[key]; !tracked {
			continue
		}
		if rule.Action != "execute" || rule.Resource != "document" {
			t.Fatalf("%s = %s/%s, want execute/document", key, rule.Action, rule.Resource)
		}
		if rule.Resolve == nil {
			t.Fatalf("%s has no dataset resolver: the rule would not be scoped to the dataset's members", key)
		}
		want[key] = true
	}
	for key, found := range want {
		if !found {
			t.Fatalf("%s is missing from accessRules (default-deny would 403 it)", key)
		}
	}
}

func TestAccessRulesReferenceKnownResources(t *testing.T) {
	resources := map[string]bool{}
	for _, g := range db.BuiltinPermissionMatrix() {
		resources[g.Resource] = true
	}
	for _, r := range accessRules(nil) {
		if !resources[r.Resource] {
			t.Errorf("accessRule %s %s references unknown resource %q with no builtin grant", r.Method, r.Path, r.Resource)
		}
	}
}

func TestLogicalDocumentPermissionsMatchMinimumContract(t *testing.T) {
	registry := ResourceTypeRegistry()["logical-document"]
	if registry.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("logical-document scope = %q, want workspace", registry.ResourceScope)
	}
	if len(registry.AllowedActions) != 3 || registry.AllowedActions[0] != "read" || registry.AllowedActions[1] != "manage" || registry.AllowedActions[2] != "execute" {
		t.Fatalf("logical-document allowed actions = %v, want [read manage execute]", registry.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "logical-document" {
			continue
		}
		grants[grant.Role] = map[string]bool{}
	}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource == "logical-document" {
			grants[grant.Role][grant.Action] = true
		}
	}
	expected := map[string][]string{
		model.RolePlatformAdmin: {"read", "manage", "execute"},
		model.RoleTenantAdmin:   {"read", "manage", "execute"},
		model.RoleOperator:      {"read"},
		model.RoleBusinessUser:  {"read"},
		model.RoleViewer:        {"read"},
		model.RoleTeamAdmin:     {"read", "manage", "execute"},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("role %s grants = %v, want %v", role, grants[role], actions)
		}
		for _, action := range actions {
			if !grants[role][action] {
				t.Fatalf("role %s is missing %s", role, action)
			}
		}
	}
	if len(grants[model.RoleBusinessUser]) != 1 || !grants[model.RoleBusinessUser]["read"] {
		t.Fatalf("business_user must only receive logical-document read, got %v", grants[model.RoleBusinessUser])
	}
}

func TestP0CRoutingPermissionsMatchMinimumContract(t *testing.T) {
	registry := ResourceTypeRegistry()
	expected := map[string]map[string][]string{
		"tool-registry": {
			model.RolePlatformAdmin: {"read", "manage", "execute"},
			model.RoleTenantAdmin:   {"read", "manage", "execute"},
		},
		"source-routing-rule": {
			model.RolePlatformAdmin: {"read", "manage"},
			model.RoleTenantAdmin:   {"read", "manage"},
			model.RoleOperator:      {"read"},
			// viewer lost routing-rule reads in doc/245: routing is workspace
			// configuration, not a business read surface.
		},
	}
	for resource, roles := range expected {
		definition := registry[resource]
		if definition.ResourceScope != ResourceScopeWorkspace {
			t.Fatalf("%s scope = %q, want workspace", resource, definition.ResourceScope)
		}
		if resource == "tool-registry" {
			if len(definition.AllowedActions) != 3 || definition.AllowedActions[0] != "read" || definition.AllowedActions[1] != "manage" || definition.AllowedActions[2] != "execute" {
				t.Fatalf("%s allowed actions = %v, want [read manage execute]", resource, definition.AllowedActions)
			}
		} else if len(definition.AllowedActions) != 2 || definition.AllowedActions[0] != "read" || definition.AllowedActions[1] != "manage" {
			t.Fatalf("%s allowed actions = %v, want [read manage]", resource, definition.AllowedActions)
		}
		grants := map[string]map[string]bool{}
		for _, grant := range db.BuiltinPermissionMatrix() {
			if grant.Resource == resource {
				if grants[grant.Role] == nil {
					grants[grant.Role] = map[string]bool{}
				}
				grants[grant.Role][grant.Action] = true
			}
		}
		for role, actions := range roles {
			if len(grants[role]) != len(actions) {
				t.Fatalf("%s role %s grants = %v, want %v", resource, role, grants[role], actions)
			}
			for _, action := range actions {
				if !grants[role][action] {
					t.Fatalf("%s role %s is missing %s", resource, role, action)
				}
			}
		}
		if resource == "source-routing-rule" && len(grants[model.RoleViewer]) != 0 {
			t.Fatalf("viewer must not hold source-routing-rule grants since doc/245, got %v", grants[model.RoleViewer])
		}
	}
}

func TestDBConnectionPermissionsMatchMinimumContract(t *testing.T) {
	definition := ResourceTypeRegistry()["db-connection"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("db-connection scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 3 || definition.AllowedActions[0] != "read" || definition.AllowedActions[1] != "manage" || definition.AllowedActions[2] != "test" {
		t.Fatalf("db-connection allowed actions = %v, want [read manage test]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "db-connection" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "manage": true, "test": true},
		model.RoleTenantAdmin:   {"read": true, "manage": true, "test": true},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s db-connection grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing db-connection %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleOperator, model.RoleBusinessUser, model.RoleViewer, model.RoleTeamAdmin} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive db-connection permissions, got %v", role, grants[role])
		}
	}
}

func TestQueryTemplatePermissionsMatchMinimumContract(t *testing.T) {
	definition := ResourceTypeRegistry()["query-template"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("query-template scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 2 || definition.AllowedActions[0] != "read" || definition.AllowedActions[1] != "manage" {
		t.Fatalf("query-template allowed actions = %v, want [read manage]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "query-template" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "manage": true},
		model.RoleTenantAdmin:   {"read": true, "manage": true},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s query-template grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing query-template %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleOperator, model.RoleBusinessUser, model.RoleViewer, model.RoleTeamAdmin} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive query-template permissions, got %v", role, grants[role])
		}
	}
}

func TestKnowledgeStrategyPermissionsMatchMinimumContract(t *testing.T) {
	definition := ResourceTypeRegistry()["knowledge-strategy"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("knowledge-strategy scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 3 || definition.AllowedActions[0] != "read" ||
		definition.AllowedActions[1] != "manage" || definition.AllowedActions[2] != "execute" {
		t.Fatalf("knowledge-strategy allowed actions = %v, want [read manage execute]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "knowledge-strategy" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "manage": true, "execute": true},
		model.RoleTenantAdmin:   {"read": true, "manage": true, "execute": true},
		model.RoleTeamAdmin:     {"read": true, "manage": true, "execute": true},
		model.RoleOperator:      {"read": true, "execute": true},
		// viewer lost parse/retrieval strategy configuration in doc/245: it is
		// "how the workspace is tuned", not "what the workspace produced".
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s knowledge-strategy grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing knowledge-strategy %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleBusinessUser, model.RoleViewer} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive knowledge-strategy permissions in this slice, got %v", role, grants[role])
		}
	}
}

func TestEvidenceSnapshotPermissionsMatchReadOnlyContract(t *testing.T) {
	definition := ResourceTypeRegistry()["evidence-snapshot"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("evidence-snapshot scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 1 || definition.AllowedActions[0] != "read" {
		t.Fatalf("evidence-snapshot allowed actions = %v, want [read]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "evidence-snapshot" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true},
		model.RoleTenantAdmin:   {"read": true},
		model.RoleOperator:      {"read": true},
		model.RoleTeamAdmin:     {"read": true},
	}
	// viewer no longer reads the release evidence chain (doc/245).
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s evidence-snapshot grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing evidence-snapshot %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleBusinessUser, model.RoleViewer} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive evidence-snapshot permissions, got %v", role, grants[role])
		}
	}
}

func TestOutboxEventPermissionsMatchOperationalContract(t *testing.T) {
	definition := ResourceTypeRegistry()["outbox-event"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("outbox-event scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 2 || definition.AllowedActions[0] != "read" ||
		definition.AllowedActions[1] != "execute" {
		t.Fatalf("outbox-event allowed actions = %v, want [read execute]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "outbox-event" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "execute": true},
		model.RoleTenantAdmin:   {"read": true, "execute": true},
		model.RoleOperator:      {"read": true},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s outbox-event grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing outbox-event %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleBusinessUser, model.RoleViewer, model.RoleTeamAdmin} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive outbox-event permissions, got %v", role, grants[role])
		}
	}
}

// TestTrialRunExecutePermissionsMatchPracticeRunContract pins doc/244: trial
// runs own their resource, so practising a template no longer requires
// eval-set:execute (whose other consumer, POST /eval-cases/:id/revalidate, is
// tenant-scoped governance). team_admin gains the practice run; business_user
// and viewer keep read-only visibility, exactly what scenario-template:read
// used to give them.
func TestTrialRunExecutePermissionsMatchPracticeRunContract(t *testing.T) {
	definition := ResourceTypeRegistry()["trial-run"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("trial-run scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 2 || definition.AllowedActions[0] != "read" ||
		definition.AllowedActions[1] != "execute" {
		t.Fatalf("trial-run allowed actions = %v, want [read execute]", definition.AllowedActions)
	}
	for _, rule := range accessRules(nil) {
		if !strings.HasPrefix(rule.Path, "/api/v1/trial-runs") {
			continue
		}
		if rule.Resource != "trial-run" {
			t.Errorf("%s %s still borrows %q; trial runs must use their own resource", rule.Method, rule.Path, rule.Resource)
		}
	}

	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "trial-run" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "execute": true},
		model.RoleTenantAdmin:   {"read": true, "execute": true},
		model.RoleOperator:      {"read": true, "execute": true},
		model.RoleTeamAdmin:     {"read": true, "execute": true},
		model.RoleBusinessUser:  {"read": true},
		model.RoleViewer:        {"read": true},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s trial-run grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing trial-run %s", role, action)
			}
		}
	}

	// Guard the coupling that doc/244 removed: a role that can practise must
	// not need eval-set execute, and a role that must not revalidate evidence
	// must not have gained it as a side effect.
	var evalExecute []string
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource == "eval-set" && grant.Action == "execute" {
			evalExecute = append(evalExecute, grant.Role)
		}
	}
	if len(evalExecute) != 3 {
		t.Fatalf("eval-set execute holders = %v, want exactly platform_admin/tenant_admin/operator", evalExecute)
	}
	for _, role := range evalExecute {
		if role == model.RoleTeamAdmin {
			t.Fatal("team_admin must not hold eval-set execute (doc/129 §1178)")
		}
	}
}

func TestMemoryForgetPermissionsMatchOwnerCancellationContract(t *testing.T) {
	definition := ResourceTypeRegistry()["memory-forget"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("memory-forget scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 2 || definition.AllowedActions[0] != "execute" ||
		definition.AllowedActions[1] != "manage" {
		t.Fatalf("memory-forget allowed actions = %v, want [execute manage]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "memory-forget" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"execute": true, "manage": true},
		model.RoleTenantAdmin:   {"execute": true, "manage": true},
		model.RoleBusinessUser:  {"execute": true},
		model.RoleTeamAdmin:     {"execute": true},
	}
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s memory-forget grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing memory-forget %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleOperator, model.RoleViewer} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive memory-forget permissions, got %v", role, grants[role])
		}
	}
}

func TestEvalSetExecutePermissionsMatchRevalidationContract(t *testing.T) {
	definition := ResourceTypeRegistry()["eval-set"]
	if definition.ResourceScope != ResourceScopeWorkspace {
		t.Fatalf("eval-set scope = %q, want workspace", definition.ResourceScope)
	}
	if len(definition.AllowedActions) != 3 || definition.AllowedActions[0] != "read" ||
		definition.AllowedActions[1] != "manage" || definition.AllowedActions[2] != "execute" {
		t.Fatalf("eval-set allowed actions = %v, want [read manage execute]", definition.AllowedActions)
	}
	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "eval-set" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	expected := map[string]map[string]bool{
		model.RolePlatformAdmin: {"read": true, "manage": true, "execute": true},
		model.RoleTenantAdmin:   {"read": true, "manage": true, "execute": true},
		model.RoleOperator:      {"read": true, "manage": true, "execute": true},
		// team_admin lost `manage` in the RBAC review: eval sets are tenant-owned
		// (no team or project column to scope), so "own" was never implementable
		// and the grant was tenant-wide write under a matrix cell that said own.
		model.RoleTeamAdmin: {"read": true},
	}
	// viewer no longer reads eval sets (doc/245: grading ledgers are a
	// governance surface, not a business read).
	for role, actions := range expected {
		if len(grants[role]) != len(actions) {
			t.Fatalf("%s eval-set grants = %v, want %v", role, grants[role], actions)
		}
		for action := range actions {
			if !grants[role][action] {
				t.Fatalf("%s is missing eval-set %s", role, action)
			}
		}
	}
	for _, role := range []string{model.RoleBusinessUser, model.RoleViewer} {
		if len(grants[role]) != 0 {
			t.Fatalf("%s must not receive eval-set permissions, got %v", role, grants[role])
		}
	}
}

// TestChatSessionCreateIsItsOwnActionNotManage guards doc/304 §4 E155. Before
// the split, opening a chat thread required `manage` on chat, so "a role that
// may only talk" was not expressible: it either could not open a thread, or it
// could also rename and delete everybody's assistants. The assertions below are
// the three shapes that failure can come back in: the route action, the
// service-layer guard (which used to repeat `manage` by hand), and the matrix.
func TestChatSessionCreateIsItsOwnActionNotManage(t *testing.T) {
	var rule *middleware.Rule
	for _, candidate := range accessRules(nil) {
		candidate := candidate
		if candidate.Method == "POST" && candidate.Path == "/api/v1/chats/:id/sessions" {
			rule = &candidate
		}
	}
	if rule == nil {
		t.Fatal("POST /api/v1/chats/:id/sessions has no access rule")
		return
	}
	if rule.Resource != "chat" || rule.Action != "session:create" {
		t.Fatalf("chat session create requires %s@%s, want session:create@chat", rule.Action, rule.Resource)
	}
	// The rest of the assistant lifecycle must stay on `manage`; otherwise
	// "may not edit assistants" is unenforced at the route layer.
	for _, path := range []string{"/api/v1/chats", "/api/v1/chats/:id"} {
		for _, candidate := range accessRules(nil) {
			if candidate.Path != path {
				continue
			}
			if candidate.Method == "GET" {
				continue
			}
			if candidate.Action != "manage" {
				t.Fatalf("%s %s requires %s, want manage (doc/304 E155)", candidate.Method, path, candidate.Action)
			}
		}
	}

	definition := ResourceTypeRegistry()["chat"]
	found := false
	for _, action := range definition.AllowedActions {
		if action == "session:create" {
			found = true
		}
	}
	if !found {
		t.Fatalf("chat AllowedActions = %v, want it to declare session:create", definition.AllowedActions)
	}

	grants := map[string]map[string]bool{}
	for _, grant := range db.BuiltinPermissionMatrix() {
		if grant.Resource != "chat" {
			continue
		}
		if grants[grant.Role] == nil {
			grants[grant.Role] = map[string]bool{}
		}
		grants[grant.Role][grant.Action] = true
	}
	holders := []string{}
	for role, actions := range grants {
		if actions["session:create"] {
			holders = append(holders, role)
		}
	}
	expected := map[string]bool{
		model.RolePlatformAdmin: true,
		model.RoleTenantAdmin:   true,
		model.RoleOperator:      true,
		model.RoleBusinessUser:  true,
		model.RoleTeamAdmin:     true,
	}
	if len(holders) != len(expected) {
		t.Fatalf("chat session:create holders = %v, want exactly %d roles", holders, len(expected))
	}
	for _, role := range holders {
		if !expected[role] {
			t.Fatalf("%s unexpectedly holds chat session:create", role)
		}
	}
	if grants[model.RoleViewer]["session:create"] {
		t.Fatal("viewer must never hold chat session:create (doc/245)")
	}
	// The two resources must spell the same action; a second spelling is how
	// this drift started (agent had session:create, chat borrowed manage).
	agentRule := []middleware.Rule{}
	for _, candidate := range accessRules(nil) {
		if candidate.Method == "POST" && candidate.Path == "/api/v1/agents/:id/sessions" {
			agentRule = append(agentRule, candidate)
		}
	}
	if len(agentRule) != 1 || agentRule[0].Action != "session:create" {
		t.Fatalf("agent session create rule = %v, want session:create", agentRule)
	}
}

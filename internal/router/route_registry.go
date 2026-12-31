package router

import (
	"github.com/ragflow-x/ragflow-x/internal/middleware"
)

const (
	RouteClassBusiness     = "BUSINESS"
	RouteClassGovernance   = middleware.RouteClassGovernance
	ResourceScopePlatform  = "PLATFORM"
	ResourceScopeWorkspace = "WORKSPACE"
	AllowedScopeCurrent    = "CURRENT"
	AllowedScopeSpecific   = "SPECIFIC"
	AllowedScopeAll        = "ALL_AUTHORIZED"
)

// ResourceTypeDefinition is the authoritative policy shape for every resource
// referenced by a route. Registry consistency is enforced by contract tests.
type ResourceTypeDefinition struct {
	ResourceScope            string
	AllowedActions           []string
	SupportsGovernanceRead   bool
	SupportsCrossTenantWrite bool
	RequiresApproval         bool
	RequiresActingContext    bool
}

func resourceActions(actions ...string) []string {
	return actions
}

// ResourceTypeRegistry is the centralized registry required by doc/77. It is
// intentionally code-resident so unknown or unregistered resources fail CI.
func ResourceTypeRegistry() map[string]ResourceTypeDefinition {
	return map[string]ResourceTypeDefinition{
		"agent": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute", "session:create"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		"alert": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// Sensitivity routing rules (doc/develop/419 row 11, G8). Same shape as
		// freshness-policy: a workspace-level promise that every request is read
		// through, configurable only by someone who speaks for the workspace.
		"sensitivity-routing": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// The user-level notification centre (doc/develop/419 row 6, G13). A
		// per-user inbox: no resolver because the caller is the scope. `read`
		// covers the inbox and badge, `manage` covers marking read and the
		// per-user switches.
		"notification":          {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"api-key":               {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"approval":              {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "execute", "manage"), SupportsGovernanceRead: true},
		"approval-policy":       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"assistant":             {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"audit":                 {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"audit-export":          {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"audit-anchor":          {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"branding":              {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"chat":                  {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute", "session:create"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		"dashboard":             {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"dataset":               {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		"data-scope":            {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true, RequiresApproval: true},
		"dataset-export":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"document":              {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "append", "delete:own", "execute"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		"enterprise-connection": {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "test", "manage"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		"connector":             {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true, RequiresApproval: true},
		"eval-set":              {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"eval-judge":            {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"ragflow-sync":          {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"knowledge-lifecycle":   {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "confirm:own"), SupportsGovernanceRead: true},
		"knowledge-ops":         {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "read-content"), SupportsGovernanceRead: true},
		// G3 tenant-level tag catalogue (doc/develop/520): visibility and assignment
		// reuse DataScope; the tag itself carries no second permission model.
		"knowledge-tag": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// G4 metadata-only conversation operations dashboard and CSV export. The
		// export surface is its own resource so workspaces can delegate it narrowly.
		"conversation-ops":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"conversation-ops-export": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"memory":                  {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"memory-content":          {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"memory-write":            {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("execute")},
		"memory-policy":           {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"memory-forget":           {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("execute", "manage")},
		"memory-operation":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"context-decision":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read")},
		"model-provider":          {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true, SupportsCrossTenantWrite: true, RequiresApproval: true, RequiresActingContext: true},
		// model-default is the platform-scoped default model setting (doc/269). The
		// value is shared across every tenant via the single RAGFlow connection, so
		// it is declared at platform scope with no governance-read or cross-tenant
		// write semantics; see permission-matrix.md §3.
		"model-default":       {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "manage")},
		"logical-document":    {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute")},
		"parser-policy":       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage")},
		"quality-profile":     {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage")},
		"tool-registry":       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute")},
		"source-routing-rule": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage")},
		"query-template":      {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage")},
		"knowledge-strategy":  {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute")},
		"knowledge-profile":   {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"compilation":         {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"evidence-snapshot":   {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read")},
		"outbox-event":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "execute")},
		"db-connection":       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "test")},
		"document-governance": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"user-clearance":      {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"model-route":         {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"project":             {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"prompt-policy":       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// One row per workspace (doc/306 §11.5 G4): the freshness promise every
		// dataset inherits. Reads are open to anyone who can read datasets; writes
		// are `manage` and held by platform_admin and tenant_admin only, because a
		// team admin's `dataset:manage` covers its own datasets, not the workspace
		// default. Per-dataset overrides are guarded by `dataset:manage` instead.
		"freshness-policy":   {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"release-governance": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		// A report is the caller's own deliverable (doc/288 §7.6): the routes are
		// gated by read/execute, deletion is `delete:own` (the row-level owner check
		// lives in the service, exactly like document), and `manage` is declared for
		// the admin-side surface the contract already reserves.
		"report":            {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute", "delete:own"), SupportsGovernanceRead: true},
		"report-template":   {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"role":              {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"scenario-template": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// The platform baseline is published by platform administrators only;
		// workspaces fork it into a scenario-template row (doc/276 §7.1).
		"scenario-template-baseline": {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "manage")},
		"search-app":                 {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"system":                     {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		"system-health":              {ResourceScope: ResourceScopePlatform, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"task":                       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage", "execute"), SupportsGovernanceRead: true},
		"team":                       {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
		// tenant is a platform-scoped resource whose fine-grained governance
		// actions are enforced in the service layer (Service.Authorize) rather
		// than by the route table, so they must be declared here too: a
		// resource whose AllowedActions is a strict subset of the granted matrix
		// makes the registry lie about the policy shape (doc/247).
		// tenant.audit.read / tenant.usage.read / tenant.resource.manage /
		// tenant.resource.delete are wired as fine-grained alternatives to the
		// broader governance.* permission (doc/248 / R-26): a delegated platform
		// auditor can read audit or usage across workspaces without holding the
		// whole governance surface, and deleting a workspace stays separate from
		// editing one.
		"tenant": {
			ResourceScope:          ResourceScopePlatform,
			AllowedActions:         resourceActions("read", "manage", "governance.read", "governance.read_sensitive", "governance.manage", "tenant.audit.read", "tenant.usage.read", "tenant.resource.manage", "tenant.resource.delete", "tenant.connection.bind", "tenant.connection.manage", "tenant.connection.unbind", "tenant.connection.rotate_secret"),
			SupportsGovernanceRead: true,
		},
		"trial-run":    {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "execute"), SupportsGovernanceRead: true},
		"usage":        {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"usage-export": {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read"), SupportsGovernanceRead: true},
		"user":         {ResourceScope: ResourceScopeWorkspace, AllowedActions: resourceActions("read", "manage"), SupportsGovernanceRead: true},
	}
}

func allowedScopesFor(rule middleware.Rule, definition ResourceTypeDefinition) []string {
	if rule.Method == "GET" && definition.SupportsGovernanceRead {
		return []string{AllowedScopeCurrent, AllowedScopeSpecific, AllowedScopeAll}
	}
	if rule.Method != "GET" && definition.SupportsCrossTenantWrite && definition.RequiresApproval &&
		definition.RequiresActingContext {
		return []string{AllowedScopeCurrent, AllowedScopeSpecific}
	}
	return []string{AllowedScopeCurrent}
}

func routeClassFor(rule middleware.Rule, definition ResourceTypeDefinition) string {
	if rule.Method == "GET" && definition.SupportsGovernanceRead {
		return RouteClassGovernance
	}
	return RouteClassBusiness
}

func withRouteContracts(rules []middleware.Rule) []middleware.Rule {
	registry := ResourceTypeRegistry()
	for index := range rules {
		definition, ok := registry[rules[index].Resource]
		if !ok {
			continue
		}
		rules[index].RouteClass = routeClassFor(rules[index], definition)
		rules[index].ResourceScope = definition.ResourceScope
		rules[index].AllowedScope = allowedScopesFor(rules[index], definition)
		rules[index].AuditRequired = rules[index].RouteClass == RouteClassGovernance
		rules[index].ActingContextRequired = definition.RequiresActingContext &&
			rules[index].Method != "GET"
		rules[index].SupportsCrossTenantWrite = definition.SupportsCrossTenantWrite
		rules[index].RequiresApproval = definition.RequiresApproval
	}
	return rules
}

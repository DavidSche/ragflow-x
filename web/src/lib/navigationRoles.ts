export type NavigationView =
  | "platform-admin-view"
  | "workspace-admin-view"
  | "operator-view"
  | "business-user-view"
  | "chat-user-view"
  | "read-only-view"
  | "audit-view";

export interface NavigationPermissionRule {
  resource: string;
  action: string;
  effect?: string;
}

export interface NavigationGroupProfile {
  key: string;
  labelKey: string;
  resources: string[];
}

export interface NavigationViewProfile {
  labelKey: string;
  groups: NavigationGroupProfile[];
}

export const NAVIGATION_VIEW_LABELS = {
  "platform-admin-view": "sidebar.view_platform_admin",
  "workspace-admin-view": "sidebar.view_workspace_admin",
  "operator-view": "sidebar.view_operator",
  "business-user-view": "sidebar.view_business_user",
  "chat-user-view": "sidebar.view_chat_user",
  "read-only-view": "sidebar.view_read_only",
  "audit-view": "sidebar.view_audit",
} as const satisfies Record<NavigationView, string>;

export const NAVIGATION_BUILTIN_ROLE_VIEWS: Readonly<Record<string, NavigationView>> = {
  platform_admin: "platform-admin-view",
  tenant_admin: "workspace-admin-view",
  operator: "operator-view",
  business_user: "business-user-view",
  viewer: "read-only-view",
  team_admin: "workspace-admin-view",
} as const satisfies Record<string, NavigationView>;

// NAVIGATION_VIEW_DEFAULT_EXPANDED defines the group keys expanded by default
// for each view so a fresh sidebar starts with the role's high-frequency work
// surfaced and secondary groups collapsed (doc/223 §3 T8 — five-role
// navigation walkthrough). A missing entry falls back to the legacy "all
// groups expanded" behavior, keeping existing deployments byte-compatible.
export const NAVIGATION_VIEW_DEFAULT_EXPANDED: Readonly<
  Record<NavigationView, readonly string[] | undefined>
> = {
  // Platform admin: workspace users/governance are the daily surface, plus the
  // knowledge group that now holds the data-source connector; assistant,
  // lifecycle and system stay tucked to reduce noise.
  // "knowledge" joins the expanded set because the data-source connector lives
  // there: leaving it collapsed would make the connector one click further away
  // than it was in the governance group it used to sit in.
  "platform-admin-view": ["workspace", "knowledge", "governance", "audit"],
  // Business admin (tenant/team): manage people + approvals, plus the source
  // and dataset journey they answer questions about.
  "workspace-admin-view": ["workspace", "knowledge", "governance"],
  // Data engineer: data + release lifecycle is the working set.
  "operator-view": ["knowledge", "lifecycle"],
  // Business user: the assistant/interaction surface first; datasets on demand.
  "business-user-view": ["assistant-apps", "interaction"],
  // Chat user (custom role granted only chat): the conversation surface *is*
  // the workspace, so its two groups open and nothing else is on screen.
  "chat-user-view": ["interaction", "assistant-apps"],
  // Read-only observer: all groups collapsed; open on demand.
  "read-only-view": [],
  // Auditor: audit + governance are the reading surface.
  "audit-view": ["audit", "governance"],
};

const group = (
  key: string,
  labelKey: string,
  resources: readonly string[],
): NavigationGroupProfile => ({
  key,
  labelKey,
  resources: [...resources],
});

const KNOWLEDGE_RESOURCES = ["datasets", "knowledge-tags", "tasks", "projects"] as const;
// Admin and operator views put the data-source connector in front of the
// dataset it feeds (a connector is how knowledge arrives; the wizard then
// materialises the dataset), so the entry reads as the first step of the same
// journey rather than as an approval/alert. Read-only and audit views keep
// KNOWLEDGE_RESOURCES without it: `viewer` holds no connector grant.
const ADMIN_KNOWLEDGE_RESOURCES: readonly string[] = [
  "connectors",
  "datasets",
  "knowledge-tags",
  "tasks",
  "projects",
];
const ASSISTANT_APP_RESOURCES = [
  "scenario-templates",
  "agents",
  "chats",
  "search-apps",
  "trial-runs",
] as const;
const INTERACTION_RESOURCES = [
  "conversation-center",
  "memories",
  // The caller's own inbox (doc/develop/419 row 6, G13): every role that has an
  // account has one.
  "notifications",
] as const;
const LIFECYCLE_RESOURCES = [
  "knowledge-ops",
  "knowledge-freshness",
  "asset-governance",
  "release-governance",
  "assistant-releases",
] as const;
// conversation-ops is readable by tenant admins and operators, never viewers,
// so it is not part of the shared LIFECYCLE_RESOURCES list used by read-only views.
const ADMIN_LIFECYCLE_RESOURCES: readonly string[] = [
  "knowledge-ops", "conversation-ops", "knowledge-freshness",
  "asset-governance", "release-governance", "assistant-releases",
];

// `enterprise-connections` is registered and served (doc/develop/77 §11.2,
// `GET /enterprise-connections`) but has no menu entry in any profile. The
// surface is the read-only governance list doc/77 §45 asked for, and nothing in
// the product creates a connection, a binding or a model-route pin, so the item
// only ever opened an empty table. Leaving it out of the profiles keeps the API
// and the list URL working while the menu stops offering a dead end; once the
// connection catalog gets a create/bind surface it belongs in "gateway", not in
// the workspace group, because it governs model credentials rather than people.
const PLATFORM_ADMIN_GROUPS: NavigationGroupProfile[] = [
  group("workspace", "sidebar.group_workspace", [
    "tenants", "users", "teams", "roles", "branding",
  ]),
  group("knowledge", "sidebar.group_knowledge", ADMIN_KNOWLEDGE_RESOURCES),
  group("assistant-apps", "sidebar.group_assistant_apps", ASSISTANT_APP_RESOURCES),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
  group("lifecycle", "sidebar.group_lifecycle", ADMIN_LIFECYCLE_RESOURCES),
  group("gateway", "sidebar.group_gateway", [
    "model-providers", "sensitivity-routing", "api-keys", "usage",
  ]),
  group("governance", "sidebar.group_governance", [
    "approvals", "approval-policies", "alerts", "alert-deliveries",
  ]),
  group("audit", "sidebar.group_audit", ["audit"]),
  group("system", "sidebar.group_system", ["system"]),
];

const WORKSPACE_ADMIN_GROUPS: NavigationGroupProfile[] = [
  group("workspace", "sidebar.group_workspace", [
    "users", "teams", "roles", "branding",
  ]),
  group("knowledge", "sidebar.group_knowledge", ADMIN_KNOWLEDGE_RESOURCES),
  group("assistant-apps", "sidebar.group_assistant_apps", ASSISTANT_APP_RESOURCES),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
  group("lifecycle", "sidebar.group_lifecycle", ADMIN_LIFECYCLE_RESOURCES),
  group("access-usage", "sidebar.group_access_usage", [
    "model-providers", "sensitivity-routing", "api-keys", "usage",
  ]),
  group("governance", "sidebar.group_governance", [
    "approvals", "approval-policies", "alerts", "alert-deliveries",
  ]),
  group("audit", "sidebar.group_audit", ["audit"]),
  group("system", "sidebar.group_system", ["system"]),
];

const OPERATOR_GROUPS: NavigationGroupProfile[] = [
  group("knowledge", "sidebar.group_knowledge", ADMIN_KNOWLEDGE_RESOURCES),
  group("assistant-apps", "sidebar.group_assistant_apps", ASSISTANT_APP_RESOURCES),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
  group("lifecycle", "sidebar.group_lifecycle", ADMIN_LIFECYCLE_RESOURCES),
  group("access-usage", "sidebar.group_access_usage", [
    "model-providers", "api-keys", "usage",
  ]),
  group("audit", "sidebar.group_audit", ["audit", "alerts", "alert-deliveries"]),
  group("system", "sidebar.group_system", ["system"]),
];

const BUSINESS_USER_GROUPS: NavigationGroupProfile[] = [
  group("knowledge", "sidebar.group_knowledge", ["datasets", "knowledge-tags"]),
  group("assistant-apps", "sidebar.group_assistant_apps", [
    "agents", "chats", "search-apps",
  ]),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
];

// CHAT_USER_GROUPS is the sidebar a "may only talk" role gets (doc/304 §4
// E155). It is deliberately not a slice of BUSINESS_USER_GROUPS: the point of
// the role is that the knowledge/report surfaces are absent, not collapsed.
const CHAT_USER_GROUPS: NavigationGroupProfile[] = [
  group("interaction", "sidebar.group_interaction", ["conversation-center"]),
  group("assistant-apps", "sidebar.group_assistant_apps", ["chats", "search-apps"]),
];

const READ_ONLY_GROUPS: NavigationGroupProfile[] = [
  group("assistant-apps", "sidebar.group_assistant_apps", ASSISTANT_APP_RESOURCES),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
  group("knowledge", "sidebar.group_knowledge", KNOWLEDGE_RESOURCES),
  group("lifecycle", "sidebar.group_lifecycle", LIFECYCLE_RESOURCES),
  group("governance", "sidebar.group_governance", ["approvals", "approval-policies"]),
  group("access-usage", "sidebar.group_access_usage", [
    "api-keys", "usage", "alerts", "alert-deliveries",
  ]),
  group("audit", "sidebar.group_audit", ["audit"]),
  group("system", "sidebar.group_system", ["system"]),
];

const AUDIT_VIEW_GROUPS: NavigationGroupProfile[] = [
  group("audit", "sidebar.group_audit", ["audit", "alerts", "alert-deliveries"]),
  group("governance", "sidebar.group_governance", ["approvals", "approval-policies"]),
  group("lifecycle", "sidebar.group_lifecycle", LIFECYCLE_RESOURCES),
  group("assistant-apps", "sidebar.group_assistant_apps", [
    "chats", "search-apps", "agents",
  ]),
  group("interaction", "sidebar.group_interaction", INTERACTION_RESOURCES),
  group("workspace", "sidebar.group_workspace", [
    "tenants", "users", "teams", "roles",
  ]),
  group("knowledge", "sidebar.group_knowledge", [
    "projects", "datasets", "tasks",
  ]),
  group("access-usage", "sidebar.group_access_usage", [
    "model-providers", "api-keys", "usage", "branding",
  ]),
  group("system", "sidebar.group_system", ["system"]),
];

export const NAVIGATION_VIEW_PROFILES: Record<
  NavigationView,
  NavigationViewProfile
> = {
  "platform-admin-view": {
    labelKey: NAVIGATION_VIEW_LABELS["platform-admin-view"],
    groups: PLATFORM_ADMIN_GROUPS,
  },
  "workspace-admin-view": {
    labelKey: NAVIGATION_VIEW_LABELS["workspace-admin-view"],
    groups: WORKSPACE_ADMIN_GROUPS,
  },
  "operator-view": {
    labelKey: NAVIGATION_VIEW_LABELS["operator-view"],
    groups: OPERATOR_GROUPS,
  },
  "business-user-view": {
    labelKey: NAVIGATION_VIEW_LABELS["business-user-view"],
    groups: BUSINESS_USER_GROUPS,
  },
  "chat-user-view": {
    labelKey: NAVIGATION_VIEW_LABELS["chat-user-view"],
    groups: CHAT_USER_GROUPS,
  },
  "read-only-view": {
    labelKey: NAVIGATION_VIEW_LABELS["read-only-view"],
    groups: READ_ONLY_GROUPS,
  },
  "audit-view": {
    labelKey: NAVIGATION_VIEW_LABELS["audit-view"],
    groups: AUDIT_VIEW_GROUPS,
  },
};

// matchesAllowedRule answers "does this permission list *effectively* allow
// resource:action", which is not the same as "does it contain an allow row".
// It used to be the latter, so a role with a broad allow and one targeted deny
// was classified by the allow while the server refused the call — the sidebar
// then offered a surface the backend rejects. Deny is checked first, the same
// order `service.evaluate` uses (doc/242).
const matchesAllowedRule = (
  permissions: readonly NavigationPermissionRule[],
  resource: string,
  action: string,
): boolean => {
  const covers = (permission: NavigationPermissionRule) =>
    (permission.resource === "*" || permission.resource === resource) &&
    (permission.action === "*" || permission.action === action);
  if (permissions.some((permission) => permission.effect === "deny" && covers(permission))) {
    return false;
  }
  return permissions.some((permission) => permission.effect !== "deny" && covers(permission));
};

export function resolveNavigationView(
  role: string | undefined | null,
  permissions: readonly NavigationPermissionRule[] = [],
): NavigationView {
  const normalizedRole = (role ?? "").toLowerCase();

  const builtInView = NAVIGATION_BUILTIN_ROLE_VIEWS[normalizedRole];
  if (builtInView) return builtInView;

  if (matchesAllowedRule(permissions, "audit", "read")) return "audit-view";
  if (
    matchesAllowedRule(permissions, "release-governance", "manage") &&
    matchesAllowedRule(permissions, "user", "read")
  ) {
    return "workspace-admin-view";
  }
  if (
    matchesAllowedRule(permissions, "dataset", "manage") ||
    matchesAllowedRule(permissions, "document", "execute") ||
    matchesAllowedRule(permissions, "enterprise-connection", "read")
  ) {
    return "operator-view";
  }
  // Last resort before read-only: a custom role whose only working grant is
  // "talk" resolves to the chat view instead of being labelled read-only and
  // landing on an empty dashboard (doc/304 §4 E155). Built-in roles never
  // reach here — they are mapped by id above.
  if (matchesAllowedRule(permissions, "chat", "execute")) return "chat-user-view";
  return "read-only-view";
}

// resolveHomePath answers "where does this view belong when it opens the app
// root?". Only the chat view has an answer today: handing it the dashboard
// means a first screen that is empty by construction (it holds no dashboard
// grant), so the role looks broken before the user has said a word.
export function resolveHomePath(view: NavigationView): string | null {
  if (view === "chat-user-view") return "/conversation-center";
  return null;
}

export function resolveNavigationGroups(
  view: NavigationView,
  availableResources: readonly string[],
): NavigationGroupProfile[] {
  const available = new Set(availableResources);
  return NAVIGATION_VIEW_PROFILES[view].groups
    .map((item) => ({
      ...item,
      resources: item.resources.filter((resource) => available.has(resource)),
    }))
    .filter((item) => item.resources.length > 0);
}

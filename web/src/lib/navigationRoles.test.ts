// ScenarioID: SC-FE-UX-001
import { describe, expect, it } from "vitest";
import {
  NAVIGATION_BUILTIN_ROLE_VIEWS,
  NAVIGATION_VIEW_DEFAULT_EXPANDED,
  NAVIGATION_VIEW_LABELS,
  NAVIGATION_VIEW_PROFILES,
  resolveNavigationGroups,
  resolveHomePath,
  resolveNavigationView,
} from "./navigationRoles";
import { NAVIGATION_PERMISSION_ALIASES } from "./navigationPermissions";

describe("navigation views", () => {
  it("defines permission-derived views without turning them into roles", () => {
    const views = Object.keys(NAVIGATION_VIEW_PROFILES);

    expect(views).toEqual([
      "platform-admin-view",
      "workspace-admin-view",
      "operator-view",
      "business-user-view",
      "chat-user-view",
      "read-only-view",
      "audit-view",
    ]);
    expect(NAVIGATION_VIEW_LABELS["audit-view"]).toBe("sidebar.view_audit");
  });

  it("maps built-in roles to views without granting navigation by role", () => {
    expect(Object.keys(NAVIGATION_BUILTIN_ROLE_VIEWS).sort()).toEqual([
      "business_user", "operator", "platform_admin", "team_admin", "tenant_admin", "viewer",
    ].sort());
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.platform_admin).toBe("platform-admin-view");
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.tenant_admin).toBe("workspace-admin-view");
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.team_admin).toBe("workspace-admin-view");
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.operator).toBe("operator-view");
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.business_user).toBe("business-user-view");
    expect(NAVIGATION_BUILTIN_ROLE_VIEWS.viewer).toBe("read-only-view");
  });

  it("resolves built-in roles without granting permissions", () => {
    expect(resolveNavigationView("platform_admin")).toBe("platform-admin-view");
    expect(resolveNavigationView("tenant_admin")).toBe("workspace-admin-view");
    expect(resolveNavigationView("team_admin")).toBe("workspace-admin-view");
    expect(resolveNavigationView("operator")).toBe("operator-view");
    expect(resolveNavigationView("business_user")).toBe("business-user-view");
    expect(resolveNavigationView("viewer")).toBe("read-only-view");
    expect(resolveNavigationView("user")).toBe("read-only-view");
  });

  it("derives the audit view only from explicit allow permissions", () => {
    expect(resolveNavigationView("custom", [
      { resource: "audit", action: "read", effect: "allow" },
    ])).toBe("audit-view");
    expect(resolveNavigationView("audit_manager")).toBe("read-only-view");
  });

  it("keeps the platform administrator view lossless", () => {
    const resources = NAVIGATION_VIEW_PROFILES["platform-admin-view"].groups
      .flatMap((group) => group.resources);

    expect(new Set(resources).size).toBe(resources.length);
    // `enterprise-connections` used to be listed here. It is deliberately not
    // part of the lossless set any more: the catalog has no write surface, so
    // its only menu entry opened an empty table (see "offers no menu entry for
    // the connection catalog that has no write surface").
    expect(resources).toContain("alert-deliveries");
    expect(resources).toContain("release-governance");
  });

  it("organizes the platform admin workflow and isolates system configuration", () => {
    const groups = NAVIGATION_VIEW_PROFILES["platform-admin-view"].groups;

    expect(groups.map((group) => group.key)).toEqual([
      "workspace", "knowledge", "assistant-apps", "interaction", "lifecycle",
      "gateway", "governance", "audit", "system",
    ]);
    expect(groups.find((group) => group.key === "knowledge")?.resources).toEqual([
      "connectors", "datasets", "knowledge-tags", "tasks", "projects",
    ]);
    expect(groups.find((group) => group.key === "assistant-apps")?.resources).toEqual([
      "scenario-templates", "agents", "chats", "search-apps", "trial-runs",
    ]);
    expect(groups.find((group) => group.key === "interaction")?.resources).toEqual([
      "conversation-center", "memories", "notifications",
    ]);
    expect(groups.find((group) => group.key === "gateway")?.resources).toEqual([
      "model-providers", "sensitivity-routing", "api-keys", "usage",
    ]);
    expect(groups.find((group) => group.key === "lifecycle")?.resources).toContain("conversation-ops");
    expect(groups.find((group) => group.key === "system")?.resources).toEqual(["system"]);
    expect(groups.every((group) => group.resources.length <= 6)).toBe(true);
  });

  it("infers a custom role only from explicit allow permissions", () => {
    expect(resolveNavigationView("custom", [
      { resource: "release-governance", action: "manage", effect: "allow" },
      { resource: "user", action: "read", effect: "allow" },
    ])).toBe("workspace-admin-view");
    expect(resolveNavigationView("custom", [
      { resource: "audit", action: "read", effect: "deny" },
      { resource: "dataset", action: "manage", effect: "allow" },
    ])).toBe("operator-view");
  });

  it("filters views by available resources while preserving order", () => {
    const groups = resolveNavigationGroups("read-only-view", [
      "conversation-center", "workbench", "chats", "search-apps", "memories",
      "agents", "datasets", "projects",
    ]);

    expect(groups.map((group) => group.key)).toEqual([
      "assistant-apps", "interaction", "knowledge",
    ]);
    expect(groups[0].resources).toEqual(["agents", "chats", "search-apps"]);
    expect(groups[1].resources).toEqual([
      "conversation-center", "memories",
    ]);
    expect(groups[2].resources).toEqual(["datasets", "projects"]);
  });

  it("keeps the business user view scoped to consumption and knowledge contribution", () => {
    const resources = NAVIGATION_VIEW_PROFILES["business-user-view"].groups
      .flatMap((group) => group.resources);

    expect(resources).toEqual([
      "datasets", "knowledge-tags", "agents", "chats", "search-apps",
      "conversation-center", "memories", "notifications",
    ]);
    expect(resources).not.toContain("model-providers");
    expect(resources).not.toContain("api-keys");
    expect(resources).not.toContain("roles");
  });

  it("separates business-user data, assistant apps, and conversation experience", () => {
    const groups = resolveNavigationGroups("business-user-view", [
      "datasets", "agents", "chats", "search-apps", "workbench",
      "conversation-center", "memories",
    ]);

    expect(groups.map((group) => group.key)).toEqual([
      "knowledge", "assistant-apps", "interaction",
    ]);
  });

  // doc/304 §4 E155: the role "may only talk" must be expressible, and the
  // sidebar must not call it read-only. A custom role granted only chat
  // resolves to its own view; a custom role that can only *read* chat stays
  // read-only, because opening a thread is an execute/session:create act.
  it("derives the chat view from the ability to talk, and only from that", () => {
    expect(resolveNavigationView("custom", [
      { resource: "user", action: "read", effect: "allow" },
      { resource: "chat", action: "read", effect: "allow" },
      { resource: "chat", action: "execute", effect: "allow" },
      { resource: "chat", action: "session:create", effect: "allow" },
    ])).toBe("chat-user-view");
    expect(resolveNavigationView("custom", [
      { resource: "chat", action: "read", effect: "allow" },
    ])).toBe("read-only-view");
    // A deny on execute outranks the allow, so the role is not a talker.
    expect(resolveNavigationView("custom", [
      { resource: "chat", action: "execute", effect: "allow" },
      { resource: "chat", action: "execute", effect: "deny" },
    ])).toBe("read-only-view");
  });

  it("scopes the chat view to the conversation surface", () => {
    const resources = NAVIGATION_VIEW_PROFILES["chat-user-view"].groups
      .flatMap((group) => group.resources);

    expect(resources).toEqual([
      "conversation-center", "chats", "search-apps",
    ]);
    expect(resources).not.toContain("datasets");
    expect(resources).not.toContain("agents");
    expect(resources).not.toContain("memories");
    expect(resources).not.toContain("dashboard");
  });

  it("lands the chat view on the conversation center instead of an empty dashboard", () => {
    expect(resolveHomePath("chat-user-view")).toBe("/conversation-center");
    expect(resolveHomePath("read-only-view")).toBeNull();
    expect(resolveHomePath("business-user-view")).toBeNull();
  });

  // The connector builds a dataset out of an external source, so it belongs in
  // front of the dataset it feeds rather than in "治理与通知", where it read as
  // one more approval subject. The two admin views and the operator view
  // (data engineer, doc/225 §3.1) carry the connector; read-only and audit
  // profiles do not, since `viewer` and `audit` hold no connector grant.
  it("opens the knowledge group with the connector that feeds it", () => {
    for (const view of [
      "platform-admin-view",
      "workspace-admin-view",
      "operator-view",
    ] as const) {
      const groups = NAVIGATION_VIEW_PROFILES[view].groups;

      expect(groups.find((group) => group.key === "knowledge")?.resources[0]).toBe(
        "connectors",
      );
      expect(
        groups.find((group) => group.key === "governance")?.resources ?? [],
      ).not.toContain("connectors");
    }
    // The read-only profiles keep the connector out entirely.
    for (const view of ["read-only-view", "audit-view"] as const) {
      const resources = NAVIGATION_VIEW_PROFILES[view].groups.flatMap(
        (group) => group.resources,
      );

      expect(resources).not.toContain("connectors");
    }
  });

  // Moving the connector into a collapsed group would cost a click, so the two
  // admin views open "知识与数据" by default (doc/223 §3 T8 seeds these).
  it("opens the knowledge group where the connector now lives", () => {
    expect(NAVIGATION_VIEW_DEFAULT_EXPANDED["platform-admin-view"]).toContain(
      "knowledge",
    );
    expect(NAVIGATION_VIEW_DEFAULT_EXPANDED["workspace-admin-view"]).toContain(
      "knowledge",
    );
    expect(NAVIGATION_VIEW_DEFAULT_EXPANDED["read-only-view"] ?? []).not.toContain(
      "knowledge",
    );
  });

  // doc/77 §45 shipped the connection catalog as a read-only governance list;
  // nothing in the product creates a connection, a binding or a model-route
  // pin, so a menu entry only opened an empty table. The resource and its API
  // stay reachable — only the menu stops pointing at it.
  it("offers no menu entry for the connection catalog that has no write surface", () => {
    const navigationResources = Object.values(NAVIGATION_VIEW_PROFILES)
      .flatMap((view) => view.groups)
      .flatMap((group) => group.resources);

    expect(navigationResources).not.toContain("enterprise-connections");
  });

  it("keeps navigation aliases mapped to backend permissions", () => {
    expect(NAVIGATION_PERMISSION_ALIASES.map((alias) => alias.resource)).toEqual([
      "workbench", "conversation-center", "asset-governance",
    ]);
  });

  it("keeps Workbench as a redirect-only compatibility alias", () => {
    const navigationResources = Object.values(NAVIGATION_VIEW_PROFILES)
      .flatMap((view) => view.groups)
      .flatMap((group) => group.resources);

    expect(navigationResources).not.toContain("workbench");
    expect(navigationResources).toContain("conversation-center");
  });
});

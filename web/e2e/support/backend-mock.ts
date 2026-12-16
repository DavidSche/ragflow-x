// Shared stubbed backend for the conversation centre screens.
//
// Two specs need the same conversation centre to boot: the journey spec and the
// phone-layout spec (doc/398). They stub the same eight routes, so the routes live
// here once — a phone-layout assertion that quietly stubs a different catalog
// than the journey it measures would be measuring nothing.
import type { Page } from "@playwright/test";

export interface Envelope {
  code: number;
  message: string;
  data: unknown;
}

export function json(data: unknown): string {
  const body: Envelope = { code: 0, message: "", data };
  return JSON.stringify(body);
}

export async function mockBackend(
  page: Page,
  options: {
    newSessionMessages?: unknown[];
    /** Rows for `/usage/details` (one per request) — see `UsageDetailTable`. */
    usageDetails?: unknown[];
    /** Rows for `/usage/attribution` (one per project+assistant+scenario). */
    usageAttribution?: unknown[];
    /** `/knowledge-ops/citation-audit/runs` — the `{ runs: [...] }` envelope, not the array. */
    citationAuditRuns?: unknown;
    /** `/knowledge-ops/answer-quality` — `{ weeks: [...], totals, bias }`. */
    answerQuality?: unknown;
    /** `/logical-documents/:id/status` — the document status page's own body. */
    logicalDocumentStatus?: unknown;
    /** `/logical-documents/:id/citation-impact` — the citation table's rows. */
    citationImpact?: unknown;
    /** `/reports` — the report list page (`{ items, total, page, page_size }`). */
    reports?: unknown;
    /** `/report-templates` — flat version rows; the panel groups them by key. */
    reportTemplates?: unknown[];
    /** `/trial-runs` — the trial run history (`{ items }`). */
    trialRuns?: unknown[];
    /** `/logical-documents/:id/versions` — the revision timeline (`{ items }`). */
    documentVersions?: unknown[];
    /** `/system/capabilities` — the capability report rendered on the sync tab. */
    capabilities?: unknown;
    /** `/teams/:id` — the team the member list belongs to. */
    team?: unknown;
    /** `/teams/:id/users` — the member rows (`data` is the array itself). */
    teamMembers?: unknown[];
  } = {},
): Promise<void> {
  await page.route("**/api/v1/**", async (route) => {
    const method = route.request().method();
    const path = new URL(route.request().url()).pathname;

    if (method === "POST" && path === "/api/v1/auth/login") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        headers: { "Set-Cookie": "rgx_access_token=test-token; Path=/" },
        body: json({ token: "test-token", refresh_token: "test-refresh" }),
      });
      return;
    }
    if (path === "/api/v1/auth/me") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          id: "user-1",
          username: "operator",
          tenant_id: "tenant-1",
          role: "member",
          platform: true,
          permissions: [{ resource: "*", action: "*", effect: "allow" }],
        }),
      });
      return;
    }
    if (path === "/api/v1/branding/public" || path === "/api/v1/branding") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ name: "RAGFlow-X", logo: "" }) });
      return;
    }
    if (path === "/api/v1/system/setup/status") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ initialized: true }) });
      return;
    }

    if (path === "/api/v1/conversation/assistants" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          items: [
            { id: "chat-1", kind: "chat", name: "Contract Assistant", status: "active", updated_at: new Date().toISOString() },
            { id: "agent-1", kind: "agent", name: "Operations Agent", status: "active", updated_at: new Date().toISOString() },
          ],
          total: 2,
        }),
      });
      return;
    }

    if (path === "/api/v1/chats" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "chat-1", name: "Contract Assistant" }], total: 1 }) });
      return;
    }
    if (path === "/api/v1/chats/chat-1" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ id: "chat-1", name: "Contract Assistant" }) });
      return;
    }
    if (path === "/api/v1/chats/chat-1/config" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ id: "chat-1", name: "Contract Assistant", kb_names: ["Contracts"], llm_id: "deepseek-v4-flash" }) });
      return;
    }
    if (path === "/api/v1/chats/chat-1/sessions" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "session-1", name: "Existing session" }], total: 1 }) });
      return;
    }
    if (path === "/api/v1/chats/chat-1/sessions/session-1/messages" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "m-restored", role: "assistant", content: "restored answer" }], next_cursor: undefined }) });
      return;
    }
    if (path === "/api/v1/chats/chat-1/sessions/session-new/messages" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          items: options.newSessionMessages ?? [
            { id: "m-restored", role: "assistant", content: "restored answer" },
          ],
          next_cursor: undefined,
        }),
      });
      return;
    }
    if (path === "/api/v1/chat/completions" && method === "POST") {
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: [
          'data: {"code":0,"data":{"answer":"Hel"}}\n\n',
          'data: {"code":0,"data":{"answer":"lo","session_id":"session-new"}}\n\n',
          "data: [DONE]\n\n",
        ].join(""),
      });
      return;
    }

    if (path === "/api/v1/search-apps" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "search-1", name: "Legal Search" }], total: 1 }) });
      return;
    }
    if (path === "/api/v1/search-apps/search-1" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ id: "search-1", name: "Legal Search" }) });
      return;
    }
    if (path === "/api/v1/search-apps/search-1/completion/stream" && method === "POST") {
      await route.fulfill({ status: 200, contentType: "text/event-stream", body: 'data: {"code":0,"data":{"answer":"search answer"}}\n\ndata: [DONE]\n\n' });
      return;
    }

    if (path === "/api/v1/agents" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "agent-1", title: "Operations Agent", canvas_category: "agent_canvas" }, { id: "dataflow-agent", title: "Background Pipeline", canvas_category: "dataflow_canvas" }], total: 2 }) });
      return;
    }
    if (path === "/api/v1/agents/agent-1/detail" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ id: "agent-1", title: "Operations Agent", canvas_category: "agent_canvas" }) });
      return;
    }
    if (path === "/api/v1/agents/agent-1/sessions" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [{ id: "agent-session-1", name: "Agent session" }], total: 1 }) });
      return;
    }
    if (path === "/api/v1/agents/agent-1/sessions/agent-session-1/messages" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [] }) });
      return;
    }
    if (path === "/api/v1/agents/agent-1/chat/completions/stream" && method === "POST") {
      await route.fulfill({ status: 200, contentType: "text/event-stream", body: 'data: {"choices":[{"delta":{"content":"agent answer"}}]}\n\ndata: [DONE]\n\n' });
      return;
    }

    // Usage (doc/399 §8.1, doc/400): the two dense tables live on `/usage`
    // below a chart nobody measures. They are requested by the two panels, not
    // by the list itself, so a spec that only stubbed `/usage` would measure two
    // empty cards and call the phone layout fine.
    if (path === "/api/v1/usage/details" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: options.usageDetails ?? [], total: (options.usageDetails ?? []).length }),
      });
      return;
    }
    if (path === "/api/v1/usage/attribution" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.usageAttribution ?? []),
      });
      return;
    }
    if (path === "/api/v1/usage/filter-options" && method === "GET") {
      // Every dropdown empty: the panels still render, and a missing option list
      // must never be the reason a layout assertion fails.
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ models: [], scenarios: [], users: [], keys: [], chats: [], tenants: [], projects: [], assistants: [], releases: [] }),
      });
      return;
    }

    // Knowledge-ops (doc/419 row 10/23): the audit and quality cards are requested
    // by the cards themselves, so a spec that stubbed only the board would measure
    // two empty tables — and an empty table never overflows.
    if (path === "/api/v1/knowledge-ops/citation-audit/runs" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.citationAuditRuns ?? { runs: [] }),
      });
      return;
    }
    if (/^\/api\/v1\/knowledge-ops\/citation-audit\/runs\/[^/]+\/findings$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ findings: [], total: 0 }),
      });
      return;
    }
    if (path === "/api/v1/knowledge-ops/answer-quality" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.answerQuality ?? null),
      });
      return;
    }
    if (/^\/api\/v1\/logical-documents\/[^/]+\/status$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.logicalDocumentStatus ?? null),
      });
      return;
    }
    if (/^\/api\/v1\/logical-documents\/[^/]+\/citation-impact$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.citationImpact ?? null),
      });
      return;
    }

    // Report centre and trial runs (doc/419 row 10/23, second slice). All three
    // tables ask for their own rows; a page that renders an empty table would
    // measure as a perfectly non-overlapping one.
    if (path === "/api/v1/reports" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(
          options.reports ?? { items: [], total: 0, page: 1, page_size: 20 },
        ),
      });
      return;
    }
    if (path === "/api/v1/report-templates" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.reportTemplates ?? []),
      });
      return;
    }
    if (path === "/api/v1/report-metrics/trend" && method === "GET") {
      // A trend the server declines to compute must not fail the list, so the
      // minimum here is the empty-but-valid bucket list rather than a 500.
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          view: "own",
          bucket: "day",
          from: "2026-03-01T00:00:00Z",
          to: "2026-03-08T00:00:00Z",
          days: 7,
          truncated: false,
          buckets: [],
          totals: { revisions: 3, published: 2 },
        }),
      });
      return;
    }
    if (path === "/api/v1/trial-runs" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: options.trialRuns ?? [] }),
      });
      return;
    }

    // Revision timeline, capability report and team members (doc/419 row 10/23, third
    // slice). The capability table sits under a tab that also renders the RAGFlow sync
    // panel, so its four reads are answered with empty shapes: a panel that crashed on
    // a `null` body would take the table under test down with it.
    if (/^\/api\/v1\/logical-documents\/[^/]+\/versions$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: options.documentVersions ?? [] }),
      });
      return;
    }
    if (path === "/api/v1/system/capabilities" && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.capabilities ?? null),
      });
      return;
    }
    if (path.startsWith("/api/v1/system/ragflow/sync/") && method === "GET") {
      const empty = path.includes("/mappings")
        ? []
        : path.includes("/runs") || path.includes("/resources")
          ? { items: [] }
          : {};
      await route.fulfill({ status: 200, contentType: "application/json", body: json(empty) });
      return;
    }
    if (options.teamMembers && /^\/api\/v1\/teams\/[^/]+\/users$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.teamMembers ?? []),
      });
      return;
    }
    if (options.team && /^\/api\/v1\/teams\/[^/]+$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.team ?? null),
      });
      return;
    }
    // Only when this spec is about a team: `/users` is asked for by other pages too,
    // and an empty list is not the same answer as "no stub".
    if (options.teamMembers && path === "/api/v1/users" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [] }) });
      return;
    }

    await route.fulfill({ status: 200, contentType: "application/json", body: json(null) });
  });
}

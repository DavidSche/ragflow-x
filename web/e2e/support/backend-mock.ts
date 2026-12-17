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
    /** `/datasets/:id` — the dataset detail page's own record. */
    dataset?: unknown;
    /** `/datasets/:id/documents` — the document list (`data` is the array itself). */
    documents?: unknown[];
    /** `/connectors/:id` — the connector the run history belongs to. */
    connector?: unknown;
    /** `/connectors/:id/runs` — the run history (`{ items, total, page, page_size }`). */
    connectorRuns?: unknown[];
    /** `/connectors/:id/runs/:runId` — one run plus its `detail` block. */
    connectorRunDetails?: Record<string, unknown>;
    /** `/teams/:id` — the team the member list belongs to. */
    team?: unknown;
    /** `/teams/:id/users` — the member rows (`data` is the array itself). */
    teamMembers?: unknown[];
    /** `/datasets/:id/source-identities` — the identity rows (`{ items }` or an array). */
    sourceIdentities?: unknown[];
    /** `/datasets/:id/acl-projections` — the projection rows (`{ items }` or an array). */
    aclProjections?: unknown[];
    /** `/system/ragflow/sync/settings` — the one record the whole sync tab hangs off. */
    syncSetting?: unknown;
    /** `/system/ragflow/sync/runs` — the run list the items table is opened from. */
    syncRuns?: unknown[];
    /** `/system/ragflow/sync/runs/:id/items` — the planned/executed items of that run. */
    syncRunItems?: unknown[];
    /** `/system/ragflow/sync/resources` — the binding rows, each with its own actions. */
    syncResources?: unknown[];
    /** `/system/ragflow/sync/resources/:type/:tenant/:id/versions` — the version rows. */
    syncVersions?: unknown[];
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
      // With real rows injected the empty envelope above is the wrong answer: each of
      // these five reads has its own shape and one table hangs off each of them.
      if (options.syncSetting && path === "/api/v1/system/ragflow/sync/settings") {
        await route.fulfill({ status: 200, contentType: "application/json", body: json(options.syncSetting) });
        return;
      }
      if (options.syncRuns && path === "/api/v1/system/ragflow/sync/runs") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: json({ items: options.syncRuns, total: options.syncRuns.length }),
        });
        return;
      }
      if (options.syncRunItems && /^\/api\/v1\/system\/ragflow\/sync\/runs\/[^/]+\/items$/.test(path)) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: json({ items: options.syncRunItems, total: options.syncRunItems.length }),
        });
        return;
      }
      if (options.syncResources && path === "/api/v1/system/ragflow/sync/resources") {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: json({ items: options.syncResources, total: options.syncResources.length }),
        });
        return;
      }
      if (options.syncVersions && /^\/api\/v1\/system\/ragflow\/sync\/resources\/[^/]+\/[^/]+\/[^/]+\/versions$/.test(path)) {
        await route.fulfill({
          status: 200,
          contentType: "application/json",
          body: json({ items: options.syncVersions }),
        });
        return;
      }
      await route.fulfill({ status: 200, contentType: "application/json", body: json(empty) });
      return;
    }
    // Source governance (doc/419 row 10/23, seventh slice): both tables are asked for
    // by the panel itself, and `/connectors` is asked for in the same `Promise.all` —
    // a `null` there does not fail a table, it fails the whole panel into its error
    // card, which would measure a page with no table at all.
    if (options.sourceIdentities && /^\/api\/v1\/datasets\/[^/]+\/source-identities$/.test(path) && method === "GET") {
      const items = options.sourceIdentities;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items, total: items.length, page: 1, page_size: 50 }),
      });
      return;
    }
    if (options.aclProjections && /^\/api\/v1\/datasets\/[^/]+\/acl-projections$/.test(path) && method === "GET") {
      const items = options.aclProjections;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items, total: items.length }),
      });
      return;
    }
    if (options.sourceIdentities && path === "/api/v1/connectors" && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [], total: 0 }) });
      return;
    }
    // The two detail pages below (dataset, connector) mount a dozen sibling panels
    // each, and every one of them asks for something. Only the tables' own routes are
    // stubbed with rows; the rest fall through to the empty envelope at the bottom,
    // which is the state a panel with no data is supposed to survive anyway.
    if (options.documents && /^\/api\/v1\/datasets\/[^/]+\/documents$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.documents ?? []),
      });
      return;
    }
    if (
      options.documents &&
      /^\/api\/v1\/datasets\/[^/]+\/parse-quality-reports$/.test(path) &&
      method === "GET"
    ) {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: [], total: 0 }),
      });
      return;
    }
    if (options.dataset && /^\/api\/v1\/datasets\/[^/]+$/.test(path) && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json(options.dataset) });
      return;
    }
    // The dataset page mounts ten sibling panels next to the document list, and they
    // do not all survive a `null` payload — `PublishQueuePanel` reads `next.items`
    // inside a state updater that React runs during the *next* render, so a `null`
    // there throws past its own `try` and takes the whole page's tree down with it,
    // including the table this spec measures. They get the emptiest payload that
    // keeps them rendering; none of them is what is being measured.
    if (
      options.documents &&
      method === "GET" &&
      (path === "/api/v1/knowledge-profiles" ||
        /^\/api\/v1\/datasets\/[^/]+\/(publish-queue|publish-attempts|change-events|freshness|freshness\/sources|graph|acl-projections|incremental\/removed|compilation\/runs|artifacts)$/.test(
          path,
        ))
    ) {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: [], total: 0, page: 1, page_size: 20, nodes: [], edges: [] }),
      });
      return;
    }
    if (
      options.connectorRuns &&
      /^\/api\/v1\/connectors\/[^/]+\/runs$/.test(path) &&
      method === "GET"
    ) {
      const items = options.connectorRuns ?? [];
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items, total: items.length, page: 1, page_size: 10 }),
      });
      return;
    }
    if (options.connectorRuns && /^\/api\/v1\/connectors\/[^/]+\/runs\/[^/]+$/.test(path) && method === "GET") {
      const runID = path.split("/").pop() ?? "";
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json(options.connectorRunDetails?.[runID] ?? {}),
      });
      return;
    }
    if (options.connectorRuns && /^\/api\/v1\/connectors\/[^/]+\/tables$/.test(path) && method === "GET") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: [], missing: [], pending_new: [] }),
      });
      return;
    }
    if (options.connector && /^\/api\/v1\/connectors\/[^/]+$/.test(path) && method === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json(options.connector) });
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

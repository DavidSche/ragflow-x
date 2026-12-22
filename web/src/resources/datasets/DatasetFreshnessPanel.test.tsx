import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DatasetFreshnessPanel } from "./DatasetFreshnessPanel";
import { announceDatasetMutation, resetDatasetFacts } from "@/lib/dataset-refresh";
import type { DatasetFreshness, DatasetFreshnessPage, FreshnessSourceItem } from "./freshness-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  notify: vi.fn(),
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useGetIdentity: () => ({ data: { tenant_id: "tenant-1" }, isLoading: false }),
  useNotify: () => mocks.notify,
  useRecordContext: () => ({ id: "dataset-1" }),
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

// The panel renders real `<Link>`s for serveable actions, so every case needs a router.
const renderPanel = () => render(
  <MemoryRouter>
    <DatasetFreshnessPanel />
  </MemoryRouter>,
);

const counters = (states: Record<string, number>) => {
  const unknown = states.unknown ?? 0;
  const total = Object.values(states).reduce((sum, value) => sum + value, 0);
  return {
    ...states,
    unknown,
    total,
    observed: total - unknown,
    coverage_pct: total === 0 ? 0 : Math.round(((total - unknown) * 100) / total),
  };
};

const source = (overrides: Partial<FreshnessSourceItem> = {}): FreshnessSourceItem => ({
  source_key: "upload:u1:a.md",
  name: "a.md",
  // No table: the default fixture is an upload, which is what most of the cases below are
  // about. The grouping cases set it explicitly.
  table: "",
  logical_document_id: "",
  binding_id: "",
  provider: "",
  ledger_state: "failed",
  ledger_failure_reason: "engine document no longer exists",
  timeline: {
    source_updated_at: "2026-11-20T00:00:00Z",
    observed_at: "2026-11-23T04:41:19Z",
    staged_at: "2026-11-23T04:41:20Z",
    indexed_at: "2026-11-23T04:45:00Z",
    verified_at: "2026-11-24T04:43:11Z",
    published_at: "2026-11-24T05:00:00Z",
    detect_lag_seconds: 100,
    stage_lag_seconds: 1,
    index_lag_seconds: 300,
    verify_lag_seconds: 86515,
    publish_lag_seconds: 1000,
    end_to_end_lag_seconds: 90000,
    content_age_days: 6,
  },
  // Every dimension carries its promise reading, even with no policy saved: the server answers
  // `unmeasured` there, and the panel must print that rather than omitting the badge (an absent
  // badge and "no promise applies" look identical on screen but mean different things).
  sync_health: {
    state: "unknown",
    reason: "no enabled connector feeds this dataset",
    sla: { state: "unmeasured" },
  },
  publication_freshness: {
    state: "failed",
    reason: "the last publish of this document failed",
    sla: { state: "unmeasured" },
  },
  content_validity: {
    state: "unknown",
    reason: "no validity window is recorded",
    sla: { state: "unmeasured" },
  },
  active_revision: null,
  latest_observed_fingerprint: "f1",
  active_fingerprint: "",
  sync_sla_due_at: null,
  publish_sla_due_at: null,
  last_run_id: "",
  acl_status: "",
  actions: ["view_status"],
  ...overrides,
});

const detail = (overrides: Partial<DatasetFreshness> = {}): DatasetFreshness => ({
  dataset_id: "dataset-1",
  name: "pilot",
  policy: {
    configured: false,
    source: "unconfigured",
    sync_sla_minutes: null,
    publish_sla_minutes: null,
    check_interval_minutes: null,
    content_review_days: null,
    basis: "no freshness policy storage exists in P0a",
  },
  summary: {
    total_sources: 3,
    scanned: 3,
    truncated: false,
    sync_health: counters({ healthy: 0, delayed: 0, failed: 0, unknown: 3 }),
    publication: counters({ up_to_date: 0, pending: 2, blocked: 0, failed: 1, unknown: 0 }),
    validity: counters({ valid: 0, review_due: 0, expired: 0, unknown: 3 }),
  },
  worst_sources: { sync_health: "unknown", publication: "failed", validity: "unknown" },
  last_checked_at: "2026-11-23T04:41:19Z",
  needs_attention: [],
  unavailable_stages: [
    "source_updated_at: the source timestamp is not captured until P0b",
    "indexed_at: the ledger records verification, not parse completion",
  ],
  ...overrides,
});

const page = (items: FreshnessSourceItem[], total = items.length): DatasetFreshnessPage => ({
  items,
  total,
  page: 1,
  page_size: 50,
});

const mockLoad = (head: DatasetFreshness, rows: FreshnessSourceItem[], total?: number) => {
  mocks.apiGet.mockImplementation((url: string) => {
    if (url.includes("/freshness/sources")) {
      return Promise.resolve({ data: { data: page(rows, total) } });
    }
    return Promise.resolve({ data: { data: head } });
  });
};

describe("DatasetFreshnessPanel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetDatasetFacts();
  });

  it("re-reads when a restore on this page moves the ledger it counts", async () => {
    // The defect this guards (doc/375): a restore two cards above puts a source back to `active`,
    // and this panel kept printing the coverage it computed before the restore — both numbers true
    // of their own moment, jointly contradictory on one screen. One load is two requests, so the
    // second load is the fourth request, not the third.
    mockLoad(detail(), [source()]);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId("freshness-source-row")).toBeInTheDocument());
    expect(mocks.apiGet).toHaveBeenCalledTimes(2);

    act(() => {
      announceDatasetMutation("restore");
    });

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(4));
  });

  it("prints the backend's three states and never derives one from timestamps", async () => {
    // The row below has every timestamp filled in (observed, indexed, verified, published)
    // and the backend still says sync_health=unknown, publication=failed. A UI that reasons
    // from the timeline would call this healthy; the panel must repeat the backend.
    mockLoad(detail(), [source()]);
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-source-row")).toBeInTheDocument());
    const badges = screen.getAllByTestId("freshness-state-badge");
    expect(badges.map((badge) => badge.getAttribute("data-state"))).toEqual([
      "unknown",
      "failed",
      "unknown",
    ]);
    expect(screen.queryByText("datasets.freshness_state_healthy")).not.toBeInTheDocument();
  });

  it("renders unknown as 'not measured' with the backend's reason, not as healthy", async () => {
    mockLoad(detail(), [source()]);
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-source-row")).toBeInTheDocument());
    const unknownBadges = screen
      .getAllByTestId("freshness-state-badge")
      .filter((badge) => badge.getAttribute("data-state") === "unknown");
    expect(unknownBadges).toHaveLength(2);
    // Muted tone: a success tone here is how "we did not measure" becomes "all good".
    for (const badge of unknownBadges) {
      expect(badge.getAttribute("data-slot")).toBe("badge");
      expect(badge.className).not.toContain("bg-primary");
    }
    // "unknown" appears both as a counter in the dimension card and as the row's state.
    expect(screen.getAllByText("datasets.freshness_state_unknown").length).toBeGreaterThan(0);
    expect(screen.getByText(/no enabled connector feeds this dataset/)).toBeInTheDocument();
  });

  it("shows the three dimensions as three cards with their own coverage and no total", async () => {
    mockLoad(detail(), [source()]);
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-dimension-sync_health")).toBeInTheDocument());
    expect(screen.getByTestId("freshness-dimension-publication")).toBeInTheDocument();
    expect(screen.getByTestId("freshness-dimension-validity")).toBeInTheDocument();

    // Coverage is per dimension: sync 0 % next to publication 100 % in the same dataset.
    expect(screen.getByTestId("freshness-coverage-sync_health").textContent).toContain("0%（0/3）");
    expect(screen.getByTestId("freshness-coverage-publication").textContent).toContain("100%（3/3）");
    expect(screen.getByTestId("freshness-coverage-validity").textContent).toContain("0%（0/3）");

    // No merged verdict anywhere on the panel: no aggregate badge, no score, no "overall".
    expect(screen.queryByTestId("freshness-overall")).not.toBeInTheDocument();
    expect(screen.queryByText(/score|总分|总体新鲜度/i)).not.toBeInTheDocument();
  });

  it("advertises only backend actions and never a button it cannot serve", async () => {
    // A synthetic action the backend does not send today: the guard has to survive the next
    // backend addition, not just the two names it happens to know.
    mockLoad(detail(), [source({ actions: ["resync_source"] })]);
    const { container } = renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-actions")).toBeInTheDocument());
    const chips = screen.getByTestId("freshness-actions").querySelectorAll("[data-action]");
    expect(Array.from(chips).map((chip) => chip.getAttribute("data-action"))).toEqual([
      "resync_source",
    ]);
    // No route serves it in this build: a chip with a reason, not a button.
    expect(chips[0].getAttribute("data-serveable")).toBe("false");
    expect(container.querySelectorAll("button[data-action]")).toHaveLength(0);
    expect(container.querySelectorAll("a[data-action]")).toHaveLength(0);
  });

  it("links view_status at the page that exists instead of only naming it", async () => {
    mockLoad(detail(), [source({ actions: ["view_status"], logical_document_id: "doc-42" })]);
    const { container } = render(
      <MemoryRouter>
        <DatasetFreshnessPanel />
      </MemoryRouter>,
    );

    await waitFor(() => expect(screen.getByTestId("freshness-actions")).toBeInTheDocument());
    const link = container.querySelector('a[data-action="view_status"]');
    // N-04 in the other direction: an entry point the backend serves and the UI only labels
    // is the same dead end. The href must be the registered resource path.
    expect(link).not.toBeNull();
    expect(link?.getAttribute("href")).toBe("/logical-documents/doc-42/show");
    expect(link?.getAttribute("data-serveable")).toBe("true");
  });

  it("shows no actions at all when the backend advertised none", async () => {
    mockLoad(detail(), [source({ actions: [] })]);
    renderPanel();
    await waitFor(() => expect(screen.getByTestId("freshness-source-row")).toBeInTheDocument());
    expect(screen.queryByTestId("freshness-actions")).not.toBeInTheDocument();
  });

  it("renders the declared gaps and the unconfigured policy instead of zeros", async () => {
    mockLoad(detail(), [source()]);
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-unavailable-stages")).toBeInTheDocument());
    expect(screen.getByTestId("freshness-unavailable-stages").textContent).toContain("indexed_at");
    expect(screen.getByTestId("freshness-policy-unconfigured").textContent).toContain(
      "no freshness policy storage exists in P0a",
    );
    // A 0-minute SLA would read as a threshold; there is none, so no due time is printed.
    expect(screen.queryByText(/SLA/)).not.toBeInTheDocument();
  });

  it("prints the promise beside each state and says whose promise it is", async () => {
    // The row is `failed` on publication and `overdue` beside it: two different readings of the
    // same dimension. Collapsing them (a single "bad" badge, or hiding the SLA because the state
    // already looks bad) would lose exactly the question an operator asks next — "is it broken,
    // or are we late?".
    mockLoad(
      detail({
        policy: {
          configured: true,
          source: "dataset",
          sync_sla_minutes: null,
          publish_sla_minutes: 60,
          check_interval_minutes: 120,
          content_review_days: 30,
          basis: "",
          updated_by: "admin",
        },
        summary: {
          ...detail().summary,
          sla: {
            sync_health: { measured: 0, within: 0, overdue: 0, unmeasured: 3 },
            publication: { measured: 3, within: 2, overdue: 1, unmeasured: 0 },
            validity: { measured: 3, within: 3, overdue: 0, unmeasured: 0 },
          },
        },
      }),
      [
        source({
          publication_freshness: {
            state: "failed",
            reason: "the last publish of this document failed",
            sla: { state: "overdue", overdue_minutes: 90 },
          },
          content_validity: {
            state: "valid",
            reason: "",
            sla: { state: "within" },
          },
        }),
      ],
    );
    renderPanel();

    await waitFor(() => expect(screen.getByTestId("freshness-source-row")).toBeInTheDocument());
    const slaBadges = screen.getAllByTestId("freshness-sla-badge");
    expect(slaBadges.map((badge) => badge.getAttribute("data-sla"))).toEqual([
      "unmeasured",
      "overdue",
      "within",
    ]);
    // `within` must not borrow the success tone: a kept promise is not a healthy state.
    const within = slaBadges.find((badge) => badge.getAttribute("data-sla") === "within");
    expect(within?.className).not.toContain("bg-primary");
    expect(within?.textContent).toContain("datasets.freshness_sla_within");
    // The overdue badge carries the size of the lateness, not just the word.
    const overdue = slaBadges.find((badge) => badge.getAttribute("data-sla") === "overdue");
    expect(overdue?.textContent).toContain("+90m");

    // The block names the scope that answered and the denominator of its count.
    const policy = screen.getByTestId("freshness-policy");
    expect(policy.getAttribute("data-source")).toBe("dataset");
    expect(policy.getAttribute("data-configured")).toBe("true");
    expect(screen.getByTestId("freshness-policy-source").textContent).toBe(
      "datasets.freshness_policy_source_dataset",
    );
    expect(screen.getByTestId("freshness-policy-overdue").textContent).toBe(
      "datasets.freshness_sla_overdue_count",
    );
    // Four thresholds, and the one that is empty says so instead of printing 0.
    const thresholds = screen.getByTestId("freshness-policy-thresholds").textContent ?? "";
    expect(thresholds).toContain("datasets.freshness_policy_not_compared");
    expect(thresholds).toContain("60 min");
    // The tenant's translate mock drops interpolation, so the assertion is that the line exists
    // at all — its absence is the regression (a promise with no author is an unattributable one).
    expect(screen.getByTestId("freshness-policy-updated-by").textContent).toBe(
      "datasets.freshness_policy_updated_by",
    );
  });

  it("folds the sources by table, with the untabled rows last", async () => {
    // doc/410 §9.4 opens in three columns; round 1 of the interview settled that the
    // untabled rows (v1 keys, REST, uploads) get a group of their own, so no row is left
    // outside a group and the counts still add up to the list.
    mockLoad(detail({ summary: { ...detail().summary, total_sources: 4 } }), [
      source({ source_key: "upload:u1:a.md", name: "a.md" }),
      source({ source_key: "k1", name: "kb_sop_articles__id=1.md", table: "kb_sop_articles" }),
      source({ source_key: "k2", name: "kb_sop_articles__id=2.md", table: "kb_sop_articles" }),
      source({ source_key: "k3", name: "kb_articles__id=7.md", table: "kb_articles" }),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getAllByTestId("freshness-source-group")).toHaveLength(3),
    );
    const groups = screen.getAllByTestId("freshness-source-group");
    expect(groups.map((group) => group.getAttribute("data-table"))).toEqual([
      "kb_articles",
      "kb_sop_articles",
      "",
    ]);
    // Counts are per group, and the untabled one says what it is.
    const counts = groups.map((group) => group.querySelector("[data-testid='freshness-group-count']")?.textContent);
    expect(counts).toEqual(["datasets.freshness_group_count", "datasets.freshness_group_count", "datasets.freshness_group_count"]);
    expect(groups[2].getAttribute("data-untabled")).toBe("true");
    expect(groups[2].querySelector("[data-testid='freshness-group-untabled-hint']")).not.toBeNull();
    // Every row is inside a group, exactly once.
    expect(screen.getAllByTestId("freshness-source-row")).toHaveLength(4);
    expect(groups.reduce((sum, group) => sum + group.querySelectorAll("[data-testid='freshness-source-row']").length, 0)).toBe(4);
    // Open by default: grouping must not hide a reading behind a click.
    for (const group of groups) expect(group.hasAttribute("open")).toBe(true);
  });

  it("prints no headings when there is nothing to fold", async () => {
    // One table, or only untabled rows: the list must read exactly as it did before the
    // grouping existed, or a single-binding dataset gains a level of nesting for free.
    mockLoad(detail(), [
      source({ source_key: "k1", table: "orders" }),
      source({ source_key: "k2", table: "orders" }),
    ]);
    renderPanel();
    await waitFor(() => expect(screen.getAllByTestId("freshness-source-row")).toHaveLength(2));
    expect(screen.queryAllByTestId("freshness-source-group")).toHaveLength(0);
    expect(screen.queryByTestId("freshness-group-hint")).not.toBeInTheDocument();
    expect(screen.getByTestId("freshness-source-list").getAttribute("data-grouped")).toBe("false");

    // And the same for a dataset fed only by uploads / REST.
    mocks.apiGet.mockReset();
    mockLoad(detail(), [source({ source_key: "u1" }), source({ source_key: "u2" })]);
    const again = renderPanel();
    await waitFor(() => expect(screen.getAllByTestId("freshness-source-row")).toHaveLength(2));
    expect(screen.queryAllByTestId("freshness-source-group")).toHaveLength(0);
    again.unmount();
  });

  it("says the counts are per page when the page is not the whole dataset", async () => {
    // page.total is the dataset; items is one page. A heading that prints "2 篇" for a
    // table with 300 documents is the kind of number that gets quoted in a report.
    mockLoad(
      detail({ summary: { ...detail().summary, total_sources: 300 } }),
      [
        source({ source_key: "k1", table: "kb_articles" }),
        source({ source_key: "k2", table: "kb_sop_articles" }),
      ],
      300,
    );
    renderPanel();
    await waitFor(() => expect(screen.getAllByTestId("freshness-source-group")).toHaveLength(2));
    // The heading sits above the list, next to the total it is a scope of.
    expect(screen.getByTestId("freshness-sources-head").textContent).toContain(
      "datasets.freshness_group_page_hint",
    );
  });

  it("has three distinct first-load states: loading, failure, empty", async () => {
    mocks.apiGet.mockImplementation(() => new Promise(() => {}));
    const { unmount } = renderPanel();
    expect(screen.getByTestId("freshness-loading")).toBeInTheDocument();
    unmount();

    mocks.apiGet.mockRejectedValue(new Error("network down"));
    const failed = renderPanel();
    expect(await screen.findByTestId("freshness-error")).toBeInTheDocument();
    expect(mocks.notify).toHaveBeenCalled();
    failed.unmount();

    // total_sources === 0 is "nothing to judge", which is neither healthy nor unknown.
    mockLoad(
      detail({
        summary: {
          total_sources: 0,
          scanned: 0,
          truncated: false,
          sync_health: counters({ healthy: 0, delayed: 0, failed: 0, unknown: 0 }),
          publication: counters({ up_to_date: 0, pending: 0, blocked: 0, failed: 0, unknown: 0 }),
          validity: counters({ valid: 0, review_due: 0, expired: 0, unknown: 0 }),
        },
      }),
      [],
    );
    renderPanel();
    expect(await screen.findByTestId("freshness-empty")).toBeInTheDocument();
  });
});

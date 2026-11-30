import { render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { KnowledgeFreshnessBoard } from "./KnowledgeFreshnessBoard";
import type { KnowledgeFreshnessOverview, OverviewDatasetRow } from "../datasets/freshness-types";

const mocks = vi.hoisted(() => ({ apiGet: vi.fn(), notify: vi.fn() }));
const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
  useCreatePath: () => ({ resource, type, id }: { resource: string; type: string; id: string }) =>
    `/${resource}/${id}/${type}`,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) => promise.then((response) => response.data.data),
}));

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

const row = (overrides: Partial<OverviewDatasetRow> = {}): OverviewDatasetRow => ({
  dataset_id: "d1",
  name: "pilot",
  total_sources: 4,
  scanned: 4,
  truncated: false,
  sync_health_coverage_pct: 0,
  publication_coverage_pct: 100,
  validity_coverage_pct: 0,
  // Dimension-less convenience scalars: the page must not render these.
  failed: 99,
  pending: 0,
  review_due: 0,
  expired: 0,
  oldest_content_days: 12,
  summary: {
    total_sources: 4,
    scanned: 4,
    truncated: false,
    sync_health: counters({ healthy: 0, delayed: 0, failed: 0, unknown: 4 }),
    publication: counters({ up_to_date: 0, pending: 3, blocked: 0, failed: 1, unknown: 0 }),
    validity: counters({ valid: 0, review_due: 0, expired: 0, unknown: 4 }),
  },
  ...overrides,
});

const overview = (datasets: OverviewDatasetRow[]): KnowledgeFreshnessOverview => ({
  datasets,
  totals: {
    datasets: datasets.length,
    total_sources: 4,
    scanned: 4,
    truncated: false,
    sync_health: counters({ healthy: 0, delayed: 0, failed: 0, unknown: 4 }),
    publication: counters({ up_to_date: 0, pending: 3, blocked: 0, failed: 1, unknown: 0 }),
    validity: counters({ valid: 0, review_due: 0, expired: 0, unknown: 4 }),
  },
});

const renderBoard = () =>
  render(
    <MemoryRouter>
      <KnowledgeFreshnessBoard />
    </MemoryRouter>,
  );

describe("KnowledgeFreshnessBoard", () => {
  beforeEach(() => vi.clearAllMocks());

  it("shows three dimension cards with their own coverage and no total", async () => {
    mocks.apiGet.mockResolvedValue({ data: { data: overview([row()]) } });
    renderBoard();

    await waitFor(() =>
      expect(screen.getByTestId("freshness-center-dimension-sync_health")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("freshness-center-coverage-sync_health").textContent).toContain("0%（0/4）");
    expect(screen.getByTestId("freshness-center-coverage-publication").textContent).toContain("100%（4/4）");
    expect(screen.getByTestId("freshness-center-coverage-validity").textContent).toContain("0%（0/4）");
    expect(screen.queryByTestId("freshness-overall")).not.toBeInTheDocument();
    expect(screen.queryByText(/score|总分|总体新鲜度/i)).not.toBeInTheDocument();
  });

  it("ignores the dimension-less scalars the payload also carries", async () => {
    // `failed: 99` in the row is real payload, and it is meaningless on its own: it mixes
    // a failed publish with a failed sync. The page renders row.summary instead, so the
    // only failure number on screen is publication's 1.
    mocks.apiGet.mockResolvedValue({ data: { data: overview([row()]) } });
    renderBoard();

    await waitFor(() => expect(screen.getByTestId("freshness-center-row")).toBeInTheDocument());
    expect(screen.queryByText(/99/)).not.toBeInTheDocument();
    expect(screen.getByText(/datasets\.freshness_state_failed 1/)).toBeInTheDocument();
  });

  it("marks the unmeasured dimensions instead of painting them healthy", async () => {
    mocks.apiGet.mockResolvedValue({ data: { data: overview([row()]) } });
    renderBoard();

    await waitFor(() =>
      expect(screen.getByTestId("freshness-center-unmeasured-sync_health")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("freshness-center-unmeasured-validity")).toBeInTheDocument();
    expect(screen.queryByTestId("freshness-center-unmeasured-publication")).not.toBeInTheDocument();
    expect(screen.queryByText("datasets.freshness_state_healthy")).not.toBeInTheDocument();
  });

  it("has loading, failure and empty as three different screens", async () => {
    mocks.apiGet.mockImplementation(() => new Promise(() => {}));
    const first = renderBoard();
    expect(screen.getByTestId("freshness-center-loading")).toBeInTheDocument();
    first.unmount();

    mocks.apiGet.mockRejectedValue(new Error("down"));
    const second = renderBoard();
    expect(await screen.findByTestId("freshness-center-error")).toBeInTheDocument();
    second.unmount();

    mocks.apiGet.mockResolvedValue({ data: { data: overview([]) } });
    renderBoard();
    expect(await screen.findByTestId("freshness-center-empty")).toBeInTheDocument();
    expect(screen.queryByTestId("freshness-center-dimension-sync_health")).not.toBeInTheDocument();
  });
});

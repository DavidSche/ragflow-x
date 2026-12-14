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

/**
 * The workspace totals are summed here the way the backend sums them: per dimension, never
 * merged. `overdue` and `measured` are the two numbers the header prints, and a missing `sla`
 * block on a row contributes zeros rather than being skipped (a dataset with no promise is
 * part of "how much of the workspace is measured").
 */
const sumSLA = (datasets: OverviewDatasetRow[]) => {
  const total = {
    sync_health: { measured: 0, within: 0, overdue: 0, unmeasured: 0 },
    publication: { measured: 0, within: 0, overdue: 0, unmeasured: 0 },
    validity: { measured: 0, within: 0, overdue: 0, unmeasured: 0 },
  };
  for (const dataset of datasets) {
    for (const dimension of ["sync_health", "publication", "validity"] as const) {
      const counts = dataset.sla?.[dimension];
      if (!counts) continue;
      total[dimension].measured += counts.measured;
      total[dimension].within += counts.within;
      total[dimension].overdue += counts.overdue;
      total[dimension].unmeasured += counts.unmeasured;
    }
  }
  return total;
};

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
    sla: sumSLA(datasets),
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

  it("prints the promise per dimension with the measured rows as the denominator", async () => {
    // 3 overdue of 4 measured on publication, 0 of 0 on sync (nothing configured for it). The
    // second case is the whole point of the shape: "0 overdue" alone would read as "all good",
    // so the denominator travels with the count and the card names the scope that answered.
    mocks.apiGet.mockResolvedValue({
      data: {
        data: overview([
          row({
            policy: {
              configured: true,
              source: "dataset",
              sync_sla_minutes: null,
              publish_sla_minutes: 60,
              check_interval_minutes: null,
              content_review_days: 30,
              basis: "",
            },
            sla: {
              sync_health: { measured: 0, within: 0, overdue: 0, unmeasured: 4 },
              publication: { measured: 4, within: 1, overdue: 3, unmeasured: 0 },
              validity: { measured: 0, within: 0, overdue: 0, unmeasured: 4 },
            },
          }),
        ]),
      },
    });
    renderBoard();

    await waitFor(() => expect(screen.getByTestId("freshness-center-row")).toBeInTheDocument());
    expect(screen.getByTestId("freshness-center-row-sla-publication").textContent).toContain(
      "datasets.freshness_sla_dimension",
    );
    // The scope badge is data, not a guess: the row says this dataset overrides the default.
    expect(screen.getByTestId("freshness-center-policy").getAttribute("data-source")).toBe("dataset");
    expect(screen.getByTestId("freshness-center-sla").getAttribute("data-measured")).toBe("4");
    expect(screen.getByTestId("freshness-center-sla").getAttribute("data-overdue")).toBe("3");
  });

  it("keeps the promise reading out of the three states", async () => {
    // A row can be `failed` and `within` at once. The board must still print publication's own
    // counters (the failure) and only add the promise beside them — never a fourth card, never a
    // merged verdict.
    mocks.apiGet.mockResolvedValue({
      data: {
        data: overview([
          row({
            sla: {
              sync_health: { measured: 0, within: 0, overdue: 0, unmeasured: 4 },
              publication: { measured: 4, within: 4, overdue: 0, unmeasured: 0 },
              validity: { measured: 0, within: 0, overdue: 0, unmeasured: 4 },
            },
          }),
        ]),
      },
    });
    renderBoard();

    await waitFor(() => expect(screen.getByTestId("freshness-center-row")).toBeInTheDocument());
    expect(screen.getByText(/datasets\.freshness_state_failed 1/)).toBeInTheDocument();
    expect(screen.queryByTestId("freshness-center-sla-score")).not.toBeInTheDocument();
    // The reading is printed through the same key as the tested one above; what matters is that
    // it exists for publication only (sync and validity have no promise to compare).
    expect(screen.getByTestId("freshness-center-sla-publication")).toBeInTheDocument();
    // Every dimension keeps its own reading, including the one with nothing measured: that card
    // says "0 of 0", which is "we compare nothing here", and the three cards are still three.
    expect(screen.getByTestId("freshness-center-sla-sync_health")).toBeInTheDocument();
    expect(screen.getByTestId("freshness-center-coverage-sync_health").textContent).toContain(
      "datasets.freshness_coverage",
    );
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

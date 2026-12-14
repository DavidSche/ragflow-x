/**
 * doc/344's component guards for the workspace queue read.
 *
 * Each test pins one of the file header's five rules. The two that are easiest to get wrong in
 * a way that still looks right: printing `items.length` as if it were the backlog (rule a), and
 * drawing an age from the browser's clock (rule d).
 */
import { render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { ChangeEventBacklogPanel } from "./ChangeEventBacklogPanel";
import type {
  ChangeEventDatasetQueue,
  TenantChangeEventFeed,
  TenantChangeEventItem,
} from "../datasets/change-event-types";

const mocks = vi.hoisted(() => ({ apiGet: vi.fn(), notify: vi.fn() }));

/** `key(interpolated values)` — so an assertion can see the number a sentence was built from. */
const translate = (key: string, options?: Record<string, unknown>) =>
  options ? `${key}(${Object.values(options).join(",")})` : key;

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

const datasetRow = (overrides: Partial<ChangeEventDatasetQueue> = {}): ChangeEventDatasetQueue => ({
  dataset_id: "ds-1",
  dataset_name: "handbook",
  dataset_deleted: false,
  pending: 0,
  staged: 0,
  failed: 3,
  oldest_observed_at: "2026-12-01T10:00:00Z",
  oldest_waiting_seconds: 7200,
  ...overrides,
});

const feedItem = (overrides: Partial<TenantChangeEventItem> = {}): TenantChangeEventItem => ({
  id: "evt-1",
  source_key: "connector:c1:docs/a.txt",
  op: "upsert",
  status: "failed",
  source_event_seq: 4,
  attempts: 5,
  observation_count: 1,
  ledger_revision: null,
  ignored_reason: null,
  last_error: "engine: the parse was rejected",
  observed_at: "2026-12-01T10:00:00Z",
  last_seen_at: "2026-12-01T10:00:00Z",
  next_retry_at: null,
  can_requeue: true,
  can_dismiss: true,
  dataset_id: "ds-1",
  dataset_name: "handbook",
  ...overrides,
});

const feed = (overrides: Partial<TenantChangeEventFeed> = {}): TenantChangeEventFeed => ({
  status: "",
  totals: { pending: 1, staged: 1, failed: 3, datasets: 1 },
  datasets: [datasetRow()],
  items: [feedItem()],
  truncated: false,
  datasets_truncated: false,
  ...overrides,
});

const renderPanel = () =>
  render(
    <MemoryRouter>
      <ChangeEventBacklogPanel />
    </MemoryRouter>,
  );

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.notify.mockReset();
  mocks.apiGet.mockResolvedValue({ data: { data: feed() } });
});

describe("ChangeEventBacklogPanel", () => {
  it("prints the counts the server sent, not the size of the page", async () => {
    renderPanel();
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalled());
    // One row on screen, three dead letters in the tenant: the badge must say three.
    const badge = await screen.findByTestId("change-event-backlog-waiting-person");
    expect(badge).toHaveAttribute("data-count", "3");
    expect(badge).toHaveTextContent("change_events_backlog_waiting_person(3)");
    // pending + staged is the Worker's own work, reported separately so the two never merge.
    expect(screen.getByTestId("change-event-backlog-waiting-worker")).toHaveTextContent(
      "change_events_backlog_waiting_worker(2)",
    );
    expect(screen.getByTestId("change-event-backlog-datasets")).toHaveTextContent(
      "change_events_backlog_datasets(1)",
    );
  });

  it("says 'nothing is waiting' only when the queue itself is empty", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: feed({
          totals: { pending: 0, staged: 0, failed: 0, datasets: 0 },
          datasets: [],
          items: [],
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-backlog-empty")).toHaveTextContent(
      "change_events_backlog_empty",
    );
    expect(screen.queryByTestId("change-event-backlog-waiting-person")).not.toBeInTheDocument();
  });

  it("reports truncation instead of presenting the page as the backlog", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: feed({
          totals: { pending: 0, staged: 0, failed: 7, datasets: 2 },
          items: [feedItem()],
          truncated: true,
          datasets_truncated: true,
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-backlog-truncated")).toHaveTextContent(
      "change_events_backlog_items_truncated(1)",
    );
    expect(screen.getByTestId("change-event-backlog-datasets-truncated")).toBeInTheDocument();
    // The headline still carries the exact number that the cut page could not.
    expect(screen.getByTestId("change-event-backlog-waiting-person")).toHaveAttribute("data-count", "7");
  });

  it("names a deleted dataset instead of linking to nothing", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: feed({
          datasets: [datasetRow({ dataset_name: "", dataset_deleted: true })],
          items: [feedItem({ dataset_name: "" })],
        }),
      },
    });
    renderPanel();
    const row = await screen.findByTestId("change-event-backlog-row");
    expect(within(row).getByTestId("change-event-backlog-row-deleted")).toHaveTextContent(
      "change_events_backlog_dataset_deleted",
    );
    expect(within(row).queryByTestId("change-event-backlog-row-link")).not.toBeInTheDocument();
    expect(within(row).queryByTestId("change-event-backlog-row-open")).not.toBeInTheDocument();
  });

  it("prints the age the server computed, not one derived from this browser's clock", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: feed({ datasets: [datasetRow({ oldest_waiting_seconds: 2 * 86400 + 3600 })] }),
      },
    });
    renderPanel();
    const oldest = await screen.findByTestId("change-event-backlog-oldest");
    // 2 days 1 hour → whole days, and never "49 小时".
    expect(oldest).toHaveTextContent("change_events_backlog_age_days(2)");
  });

  it("offers no requeue control: the write stays on the dataset page", async () => {
    renderPanel();
    await screen.findByTestId("change-event-backlog-item");
    expect(screen.queryByTestId("change-events-requeue-submit")).not.toBeInTheDocument();
    expect(screen.queryByText(/change_events_requeue_submit/)).not.toBeInTheDocument();
    // …and says where it lives instead of leaving the operator to guess.
    expect(screen.getByTestId("change-event-backlog-hint")).toHaveTextContent(
      "change_events_backlog_hint",
    );
  });

  it("surfaces a failed read as a sentence, not as an empty queue", async () => {
    mocks.apiGet.mockRejectedValue(new Error("network"));
    renderPanel();
    expect(await screen.findByTestId("change-event-backlog-error")).toHaveTextContent(
      "change_events_load_failed",
    );
    expect(screen.queryByTestId("change-event-backlog-empty")).not.toBeInTheDocument();
    expect(mocks.notify).toHaveBeenCalled();
  });
});

/**
 * doc/345's component guards for the reconcile read.
 *
 * Each test pins one of the file header's seven rules. The two that are easiest to get wrong in
 * a way that still looks right: turning two kinds into one count (rule a), and letting an empty
 * sweep borrow the reassuring "nothing disagrees" sentence (rule b) — the second one is the
 * reason `checked` exists in the payload at all.
 */
import { render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { ChangeEventOrphansPanel } from "./ChangeEventOrphansPanel";
import type {
  TenantChangeEventOrphan,
  TenantChangeEventOrphanListing,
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

const orphan = (overrides: Partial<TenantChangeEventOrphan> = {}): TenantChangeEventOrphan => ({
  kind: "open_without_head",
  event_id: "evt-1",
  tenant_id: "tenant-1",
  dataset_id: "ds-1",
  source_key: "connector:c1:docs/a.txt",
  op: "upsert",
  status: "pending",
  observed_at: "2026-11-29T09:00:00Z",
  reason: "slot_vacant",
  detail: "the content slot is not held by any event",
  dataset_name: "handbook",
  dataset_deleted: false,
  age_seconds: 3 * 86400,
  ...overrides,
});

const listing = (overrides: Partial<TenantChangeEventOrphanListing> = {}): TenantChangeEventOrphanListing => ({
  kind: "",
  totals: { published_without_active_revision: 1, open_without_head: 1 },
  checked: { scanned_published: 4, scanned_open: 9, dead_letters: 0 },
  items: [
    orphan({
      kind: "published_without_active_revision",
      event_id: "evt-pub",
      status: "published",
      reason: "newest_not_active",
      reason_state: "failed",
      detail: "no active revision; the newest one is failed",
    }),
    orphan(),
  ],
  published_truncated: false,
  open_truncated: false,
  ...overrides,
});

const renderPanel = () =>
  render(
    <MemoryRouter>
      <ChangeEventOrphansPanel />
    </MemoryRouter>,
  );

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.notify.mockReset();
  mocks.apiGet.mockResolvedValue({ data: { data: listing() } });
});

describe("ChangeEventOrphansPanel", () => {
  it("keeps the two kinds as two counts and two sentences", async () => {
    renderPanel();
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalled());
    const published = await screen.findByTestId(
      "change-event-orphans-count-published_without_active_revision",
    );
    const open = screen.getByTestId("change-event-orphans-count-open_without_head");
    expect(published).toHaveAttribute("data-count", "1");
    expect(open).toHaveAttribute("data-count", "1");
    // One row each, in their own section: a merged "2 findings" badge would have to be split
    // again by the reader, and the split is the actionable part.
    const publishedSection = screen.getByTestId(
      "change-event-orphans-section-published_without_active_revision",
    );
    const openSection = screen.getByTestId("change-event-orphans-section-open_without_head");
    expect(within(publishedSection).getAllByTestId("change-event-orphans-row")).toHaveLength(1);
    expect(within(openSection).getAllByTestId("change-event-orphans-row")).toHaveLength(1);
    expect(within(openSection).getByTestId("change-event-orphans-row-key")).toHaveTextContent(
      "connector:c1:docs/a.txt",
    );
  });

  it("prints the denominator, so zero findings do not read as health by accident", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 0 },
          items: [],
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-orphans-checked")).toHaveTextContent(
      "change_event_orphans_checked(4,9)",
    );
    expect(screen.getByTestId("change-event-orphans-empty")).toHaveTextContent(
      "change_event_orphans_empty(13)",
    );
    expect(screen.queryByTestId("change-event-orphans-nothing-scanned")).not.toBeInTheDocument();
  });

  it("never says 'nothing disagrees' when the sweep read nothing", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 0 },
          checked: { scanned_published: 0, scanned_open: 0, dead_letters: 0 },
          items: [],
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-orphans-nothing-scanned")).toHaveTextContent(
      "change_event_orphans_nothing_scanned",
    );
    expect(screen.queryByTestId("change-event-orphans-empty")).not.toBeInTheDocument();
    // …and it does not print two confident zeros about a scan that examined nothing.
    expect(
      screen.queryByTestId("change-event-orphans-count-published_without_active_revision"),
    ).not.toBeInTheDocument();
  });

  it("reports truncation per class and calls the count a floor", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 20 },
          items: [orphan()],
          published_truncated: false,
          open_truncated: true,
        }),
      },
    });
    renderPanel();
    const openCount = await screen.findByTestId("change-event-orphans-count-open_without_head");
    expect(openCount).toHaveAttribute("data-count", "20");
    expect(openCount).toHaveAttribute("data-truncated", "true");
    expect(openCount).toHaveTextContent("change_event_orphans_count_at_least(20)");
    expect(screen.getByTestId("change-event-orphans-truncated-open_without_head")).toHaveTextContent(
      "change_event_orphans_truncated_open(1)",
    );
    // The class that did not run out must not carry a floor it does not have.
    const publishedCount = screen.getByTestId(
      "change-event-orphans-count-published_without_active_revision",
    );
    expect(publishedCount).toHaveTextContent("change_event_orphans_count(0)");
    expect(screen.queryByTestId("change-event-orphans-truncated-published_without_active_revision"))
      .not.toBeInTheDocument();
  });

  it("turns the closed-set reason into a sentence and names the holder", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 1 },
          items: [
            orphan({
              reason: "slot_held_by_other",
              holder_event_id: "evt-holder",
              detail: "the content slot is held by event evt-holder",
            }),
          ],
        }),
      },
    });
    renderPanel();
    const reason = await screen.findByTestId("change-event-orphans-row-reason");
    expect(reason).toHaveTextContent("change_event_orphans_reason_slot_held_by_other(evt-holder)");
    // `detail` is the log's English sentence; it must not leak into the localized line.
    expect(reason).not.toHaveTextContent("the content slot is held by");
  });

  it("falls back to the server's own sentence for a reason this bundle does not know", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 1 },
          items: [orphan({ reason: "a_reason_from_a_newer_server" as never, detail: "the ledger says X" })],
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-orphans-row-reason")).toHaveTextContent(
      "the ledger says X",
    );
  });

  it("prints the age the server computed, not one derived from this browser's clock", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 1 },
          items: [orphan({ age_seconds: 2 * 86400 + 3600 })],
        }),
      },
    });
    renderPanel();
    expect(await screen.findByTestId("change-event-orphans-row-age")).toHaveTextContent(
      "change_event_orphans_age_days(2)",
    );
  });

  it("names a deleted dataset instead of linking to nothing", async () => {
    mocks.apiGet.mockResolvedValue({
      data: {
        data: listing({
          totals: { published_without_active_revision: 0, open_without_head: 1 },
          items: [orphan({ dataset_name: "", dataset_deleted: true })],
        }),
      },
    });
    renderPanel();
    const row = await screen.findByTestId("change-event-orphans-row");
    expect(within(row).getByTestId("change-event-orphans-row-deleted")).toHaveTextContent(
      "change_event_orphans_dataset_deleted",
    );
    expect(within(row).queryByTestId("change-event-orphans-row-dataset")).not.toBeInTheDocument();
  });

  it("offers no repair control and says who owns the repair instead", async () => {
    renderPanel();
    // Two findings in the fixture: `findAll` here is the point of rule a, not a workaround.
    expect(await screen.findAllByTestId("change-event-orphans-row")).toHaveLength(2);
    expect(screen.queryByTestId("change-events-requeue-submit")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /requeue/i })).not.toBeInTheDocument();
    expect(screen.getByTestId("change-event-orphans-hint")).toHaveTextContent(
      "change_event_orphans_hint",
    );
  });

  it("surfaces a failed read as a sentence, not as a consistent queue", async () => {
    mocks.apiGet.mockRejectedValue(new Error("network"));
    renderPanel();
    expect(await screen.findByTestId("change-event-orphans-error")).toHaveTextContent(
      "change_events_load_failed",
    );
    expect(screen.queryByTestId("change-event-orphans-empty")).not.toBeInTheDocument();
    expect(screen.queryByTestId("change-event-orphans-nothing-scanned")).not.toBeInTheDocument();
    expect(mocks.notify).toHaveBeenCalled();
  });
});

/**
 * The workspace page composition (doc/344, doc/345, G4).
 *
 * Four subjects on one screen and four reads behind them: the freshness board's numbers all
 * come from `row.summary[dimension]` (doc/331), the policy card's from
 * `GET /knowledge-freshness/policy`, the queue panel's from `GET /change-events`, and the
 * findings panel's from `GET /change-events/orphans`. This test guards the composition — that
 * all four are mounted and that none is answered by another's endpoint — which is the only way
 * the split can silently regress (one panel reading another's payload would still render, with
 * `undefined`s in place of numbers).
 *
 * The three URLs are also deliberately *not* prefixes of each other in a way that makes a typo
 * harmless: `/change-events` and `/change-events/orphans` are two different questions about the
 * same table (who is waiting vs. what disagrees), and a panel that read the wrong one would show
 * an empty findings list rather than an error.
 */
import { render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { KnowledgeFreshnessPage } from "./KnowledgeFreshnessPage";

const mocks = vi.hoisted(() => ({ apiGet: vi.fn(), notify: vi.fn() }));
const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
  // The policy card is the only writer on this page and gates both its read and its buttons on
  // these answers; the composition test is about endpoints, so it runs as a workspace admin.
  useCanAccess: () => ({ canAccess: true, isPending: false }),
  useCreatePath: () => ({ resource, id, type }: { resource: string; id: string; type: string }) =>
    `/${resource}/${id}/${type}`,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) => promise.then((response) => response.data.data),
}));

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.notify.mockReset();
  mocks.apiGet.mockImplementation((url: string) => {
    if (url === "/knowledge-freshness/overview") {
      return Promise.resolve({ data: { data: { datasets: [], totals: undefined } } });
    }
    if (url === "/knowledge-freshness/policy") {
      return Promise.resolve({
        data: {
          data: {
            tenant: {
              configured: false,
              source: "unconfigured",
              sync_sla_minutes: null,
              publish_sla_minutes: null,
              check_interval_minutes: null,
              content_review_days: null,
              basis: "no freshness policy saved for this workspace",
            },
            overrides: [],
          },
        },
      });
    }
    if (url === "/change-events") {
      return Promise.resolve({
        data: {
          data: {
            status: "",
            totals: { pending: 0, staged: 0, failed: 0, datasets: 0 },
            datasets: [],
            items: [],
            truncated: false,
            datasets_truncated: false,
          },
        },
      });
    }
    if (url === "/change-events/orphans") {
      return Promise.resolve({
        data: {
          data: {
            kind: "",
            totals: { published_without_active_revision: 0, open_without_head: 0 },
            checked: { scanned_published: 3, scanned_open: 2, dead_letters: 0 },
            items: [],
            published_truncated: false,
            open_truncated: false,
          },
        },
      });
    }
    return Promise.reject(new Error(`unexpected read: ${url}`));
  });
});

describe("KnowledgeFreshnessPage", () => {
  it("mounts all four surfaces and gives each its own endpoint", async () => {
    render(
      <MemoryRouter>
        <KnowledgeFreshnessPage />
      </MemoryRouter>,
    );
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(4));
    expect(mocks.apiGet.mock.calls.map((call) => call[0]).sort()).toEqual([
      "/change-events",
      "/change-events/orphans",
      "/knowledge-freshness/overview",
      "/knowledge-freshness/policy",
    ]);
    expect(await screen.findByTestId("knowledge-freshness-board")).toBeInTheDocument();
    expect(await screen.findByTestId("change-event-backlog")).toBeInTheDocument();
    expect(await screen.findByTestId("change-event-backlog-empty")).toBeInTheDocument();
    expect(await screen.findByTestId("change-event-orphans")).toBeInTheDocument();
    expect(await screen.findByTestId("freshness-policy-card")).toBeInTheDocument();
    // The findings panel read *its* endpoint: an empty list plus a non-empty denominator is the
    // one shape that proves it was answered by the reconcile read and not by the queue read.
    expect(await screen.findByTestId("change-event-orphans-empty")).toHaveTextContent(
      "change_event_orphans_empty",
    );
  });
});

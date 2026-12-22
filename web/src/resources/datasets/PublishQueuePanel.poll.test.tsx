/**
 * doc/383 — the queue that re-reads itself, and the rows it keeps.
 *
 * Two halves, and both fail silently if written the obvious way:
 *
 *  1. the timer. A queue that never re-reads shows rows that are correct until the moment a worker
 *     moves them, and nothing on screen says the number is old; a queue that always re-reads sends a
 *     request every five seconds against a page nobody is acting on. So the assertions here are
 *     *counts of GETs* against a clock, including the case where the timer must not exist at all.
 *  2. the rows that leave. The easy implementation is `setQueue(next)`, which deletes a row under the
 *     pointer — and the row that just left the queue is exactly the one whose decision form may be
 *     open. The cases below pin "kept and marked", plus the three situations where a missing row is
 *     *not* a departure (a different page, a settle this panel performed, a row that came back).
 */
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PublishQueuePanel } from "./PublishQueuePanel";
import { announceDatasetMutation, resetDatasetFacts } from "@/lib/dataset-refresh";
import { POLL_IDLE_LIMIT_TICKS, POLL_INTERVAL_MS } from "@/lib/page-freshness";
import type { PublishQueue, PublishQueueItem } from "./publish-queue-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
  canAccess: true,
  isPending: false,
}));

const translate = (key: string, options?: Record<string, unknown>) => {
  if (!options) return key;
  return Object.entries(options).reduce(
    (text, [name, value]) => (name === "_" ? text : text.replace(`%{${name}}`, String(value))),
    key,
  );
};

vi.mock("ra-core", () => ({
  useGetIdentity: () => ({ data: { tenant_id: "tenant-1" }, isLoading: false }),
  useNotify: () => mocks.notify,
  useRecordContext: () => ({ id: "dataset-1" }),
  useTranslate: () => translate,
  useCanAccess: () => ({ canAccess: mocks.canAccess, isPending: mocks.isPending }),
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, post: mocks.apiPost },
  ApiError: class ApiError extends Error {
    readonly status: number;
    readonly code: number;
    readonly displayMessage: string;
    constructor(status: number, code: number, message: string, displayMessage?: string) {
      super(message);
      this.status = status;
      this.code = code;
      this.displayMessage = displayMessage ?? message;
    }
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const row = (overrides: Partial<PublishQueueItem> = {}): PublishQueueItem => ({
  id: "ver-1",
  logical_document_id: "doc-1",
  ragflow_document_id: "engine-1",
  document_name: "policy.md",
  version: 3,
  status: "draft",
  processing_stage: "needs_review",
  product_status: "review",
  // The default row is settled by a person, which is what makes it *not* worth polling.
  stage_moving: false,
  blocked: true,
  blocked_reason: "needs_review",
  blocked_detail: "the review window has not been signed off",
  publish_intent_id: "intent-1",
  publish_intent_requested_by: "alice",
  can_publish: false,
  can_decide: true,
  verified_at: "2026-12-01T10:00:00Z",
  ...overrides,
});

const parseRow = (overrides: Partial<PublishQueueItem> = {}): PublishQueueItem =>
  row({
    id: "ver-parsing",
    document_name: "big.pdf",
    processing_stage: "parsing",
    product_status: "staging",
    stage_moving: true,
    blocked: true,
    blocked_reason: "stage_not_ready",
    blocked_detail: "the engine is still parsing this revision",
    publish_intent_id: undefined,
    publish_intent_requested_by: undefined,
    can_publish: false,
    can_decide: false,
    ...overrides,
  });

const queue = (items: PublishQueueItem[]): PublishQueue => ({
  items,
  totals: {
    total: items.length,
    ready: items.filter((item) => !item.blocked).length,
    blocked: items.filter((item) => item.blocked).length,
    decisions: items.filter((item) => item.blocked && item.can_decide).length,
  },
});

const respondGet = (payload: unknown) => mocks.apiGet.mockResolvedValue({ data: { data: payload } });

/** The mounted read: `load` runs in an effect, so one empty `act` turn is what resolves it. */
const flushMount = async () => {
  await act(async () => {});
};

const pollLine = () => screen.queryByTestId("publish-queue-poll");

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  mocks.canAccess = true;
  mocks.isPending = false;
  resetDatasetFacts();
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
});

afterEach(() => {
  vi.useRealTimers();
});

describe("the queue's timer", () => {
  it("does not tick when every row waits for a person", async () => {
    vi.useFakeTimers();
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    render(<PublishQueuePanel />);
    await flushMount();
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    for (let index = 0; index < 6; index += 1) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
      });
    }

    // A `needs_review` row is settled by a decision, and a decision comes from this page — polling it
    // would be a request loop whose every answer is already on screen.
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
    // And nothing is said about a timer that is not running: silence is the correct line here.
    expect(pollLine()).toBeNull();
  });

  it("re-reads while a worker is advancing a row, and says so", async () => {
    vi.useFakeTimers();
    respondGet(queue([parseRow()]));
    render(<PublishQueuePanel />);
    await flushMount();
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });

    expect(mocks.apiGet).toHaveBeenCalledTimes(3);
    const line = pollLine();
    expect(line).not.toBeNull();
    expect(line?.dataset.mode).toBe("watching");
  });

  it("stops after a queue that answers the same thing, and offers to start again", async () => {
    vi.useFakeTimers();
    respondGet(queue([parseRow()]));
    render(<PublishQueuePanel />);
    await flushMount();

    for (let index = 0; index < POLL_IDLE_LIMIT_TICKS + 2; index += 1) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
      });
    }

    // The bound is `POLL_IDLE_LIMIT_TICKS` reads, not "as long as the tab is open": a stage that
    // stalled (a worker that died, an engine that never answered) would otherwise be asked forever.
    expect(mocks.apiGet).toHaveBeenCalledTimes(1 + POLL_IDLE_LIMIT_TICKS);
    const line = pollLine();
    expect(line?.dataset.mode).toBe("stopped");
    expect(within(line as HTMLElement).getByTestId("publish-queue-poll-reload")).toBeInTheDocument();

    fireEvent.click(within(line as HTMLElement).getByTestId("publish-queue-poll-reload"));
    await act(async () => {});
    expect(mocks.apiGet).toHaveBeenCalledTimes(2 + POLL_IDLE_LIMIT_TICKS);
  });

  it("stops ticking while the tab is hidden", async () => {
    vi.useFakeTimers();
    respondGet(queue([parseRow()]));
    render(<PublishQueuePanel />);
    await flushMount();

    await act(async () => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS * 4);
    });

    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
    expect(pollLine()?.dataset.mode).toBe("hidden");
  });
});

describe("the rows that leave the queue", () => {
  it("keeps a row that vanished under the operator, and marks it", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" }), row({ id: "v2", document_name: "other.md" })]));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(2));

    respondGet(queue([row({ id: "v2", document_name: "other.md" })]));
    act(() => {
      announceDatasetMutation("publish_settled");
    });

    await waitFor(() => expect(screen.getByTestId("publish-queue-departed")).toBeInTheDocument());
    // Still two rows: the list did not shrink under the pointer.
    expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(2);
    const gone = screen.getByTestId("publish-queue-departed").closest('[data-testid="publish-queue-row"]');
    expect(within(gone as HTMLElement).getByTestId("publish-queue-document")).toHaveTextContent("review.md");
    // Opening a *new* decision on it is not offered: the intent is closed, so the request would fail.
    expect(within(gone as HTMLElement).queryByTestId("publish-queue-decide")).toBeNull();
  });

  it("does not throw away the sentence typed into a form whose row just left", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());

    fireEvent.click(screen.getByTestId("publish-queue-decide"));
    fireEvent.change(screen.getByTestId("publish-queue-reason"), {
      target: { value: "checked against the 2026 policy reissue" },
    });

    respondGet(queue([]));
    act(() => {
      announceDatasetMutation("publish_settled");
    });

    await waitFor(() => expect(screen.getByTestId("publish-queue-departed")).toBeInTheDocument());
    // The whole reason the row is kept: the form and the reason typed into it survive the read. A
    // `setQueue(next)` implementation loses both, and the operator cannot tell what happened.
    expect(screen.getByTestId("publish-queue-reason")).toHaveValue("checked against the 2026 policy reissue");
  });

  it("does not call a row departed when the operator turned the page", async () => {
    // Page 2 answers with a different row because it is a different window, not because page 1's row
    // left the queue. Comparing across the page boundary would put a "no longer in the queue" badge on
    // every row the operator has ever scrolled past.
    // A full page is the only evidence the panel has that a next page exists (the server reports a
    // window, not a count), so the fixture has to fill it: 50 rows is the default page size.
    const pageOne = Array.from({ length: 50 }, (_, index) =>
      row({ id: `p${index}`, document_name: `page1-${index}.md` }),
    );
    respondGet(queue(pageOne));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));

    respondGet(queue([row({ id: "q1", document_name: "page2.md" })]));
    fireEvent.click(screen.getByTestId("publish-queue-next"));

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    expect(screen.queryByTestId("publish-queue-departed")).toBeNull();
  });

  it("does not call a settled row departed, because this panel asked for it", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    mocks.apiPost.mockResolvedValue({ data: { data: { id: "intent-1", status: "approved" } } });
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());

    fireEvent.click(screen.getByTestId("publish-queue-decide"));
    fireEvent.change(screen.getByTestId("publish-queue-reason"), { target: { value: "approved by ops" } });
    respondGet(queue([]));
    fireEvent.click(screen.getByTestId("publish-queue-approve-submit"));

    await waitFor(() => expect(screen.queryAllByTestId("publish-queue-row")).toHaveLength(0));
    // The queue working is not an anomaly: a row this panel just settled is gone because it was
    // published, so dressing it up as "left the queue" would teach the operator to ignore the badge.
    expect(screen.queryByTestId("publish-queue-departed")).toBeNull();
    expect(screen.getByTestId("publish-queue-empty")).toBeInTheDocument();
  });

  it("drops the badge when the row comes back", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());

    respondGet(queue([]));
    act(() => {
      announceDatasetMutation("publish_settled");
    });
    await waitFor(() => expect(screen.getByTestId("publish-queue-departed")).toBeInTheDocument());

    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    act(() => {
      announceDatasetMutation("publish_settled");
    });

    // A filter change can hide a row and bring it back; a badge that stayed would be a claim about the
    // past that is no longer true.
    await waitFor(() => expect(screen.queryByTestId("publish-queue-departed")).toBeNull());
    expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1);
  });
});

describe("the readings the timer is built on", () => {
  it("counts only rows that said a worker will advance them", async () => {
    const { queueRowsMovingByThemselves } = await import("./publish-queue-types");
    expect(
      queueRowsMovingByThemselves([parseRow({ id: "a" }), parseRow({ id: "b" }), row({ id: "c" })]),
    ).toBe(2);
  });

  it("does not read a missing `stage_moving` as movement", async () => {
    const { queueRowsMovingByThemselves } = await import("./publish-queue-types");
    // An older backend does not send the field. `undefined` must not become "something is moving":
    // that would make every deployment that predates doc/383 poll a queue whose next read is identical.
    expect(queueRowsMovingByThemselves([row({ stage_moving: undefined })])).toBe(0);
  });

  it("changes the fingerprint when a stage advances but not when nothing moved", async () => {
    const { queueStageFingerprint } = await import("./publish-queue-types");
    const before = queueStageFingerprint([parseRow({ processing_stage: "parsing" })]);
    const after = queueStageFingerprint([parseRow({ processing_stage: "verifying" })]);
    const same = queueStageFingerprint([parseRow({ processing_stage: "parsing" })]);
    expect(after).not.toBe(before);
    // Same rows, same stages: an identical fingerprint is what spends the idle budget.
    expect(same).toBe(before);
    // The row id is part of it, or two rows swapping stages would hash alike.
    expect(queueStageFingerprint([parseRow({ id: "other", processing_stage: "parsing" })])).not.toBe(before);
  });

  it("bounds the departed rows and forgets them when the window moves", async () => {
    const { departedAfter, DEPARTED_LIMIT } = await import("./PublishQueuePanel");
    const previous = Array.from({ length: 9 }, (_, index) => row({ id: `v${index}` }));

    const gone = departedAfter(previous, [], [], { sameWindow: true });
    expect(gone).toHaveLength(DEPARTED_LIMIT);

    // Same window, and a row that came back: it is not departed any more.
    const back = departedAfter(previous, [previous[0]], gone, { sameWindow: true });
    expect(back.map((item) => item.id)).not.toContain("v0");

    // A different page/filter is a different window: a row missing there was never "left".
    expect(departedAfter(previous, [], gone, { sameWindow: false })).toHaveLength(0);
  });
});

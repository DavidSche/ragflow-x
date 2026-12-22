/**
 * Guards for DatasetChangeEventsPanel (doc/343).
 *
 * Each test below exists because the panel could be written the other way and still look
 * right on screen:
 *
 *  * `can_requeue` / `can_dismiss` vs `status === "failed"` — only a counterfactual pair (a
 *    `failed` row that is NOT requeueable, and a non-failed row that IS) can tell the two
 *    implementations apart; a fixture where the field and the status always agree passes both.
 *    The dismiss field gets its own pair, disagreeing with `can_requeue` in both rows
 *    (doc/411 T28), so a panel that read one boolean for both buttons is red.
 *  * "replace from the response" vs "refetch" — the panel is asserted to issue exactly one GET,
 *    so a refetch (the tempting, simpler implementation) turns the test red.
 *  * "46002 means re-read" — the refusal path is the only place a second GET is correct.
 *  * "the route's gate is the button's gate" — with `document:execute` denied the row keeps its
 *    `can_requeue: true` and still shows no button.
 */
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DatasetChangeEventsPanel } from "./DatasetChangeEventsPanel";
import type { ChangeEventListing, ChangeEventSummary } from "./change-event-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
  canAccess: true,
  isPending: false,
}));

const translate = (key: string, options?: Record<string, unknown>) => {
  const template = key;
  if (!options) return template;
  return Object.entries(options).reduce(
    (text, [name, value]) => (name === "_" ? text : text.replace(`%{${name}}`, String(value))),
    template,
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

// Imported after the mock so `instanceof` in the panel sees the mocked class.
const { ApiError } = await import("@/lib/api");

const row = (overrides: Partial<ChangeEventSummary> = {}): ChangeEventSummary => ({
  id: "event-1",
  source_key: "connector:1:docs/a.md",
  op: "upsert",
  status: "failed",
  source_event_seq: 4,
  attempts: 5,
  observation_count: 1,
  ledger_revision: 7,
  ignored_reason: null,
  last_error: "engine document no longer exists",
  observed_at: "2026-12-01T10:00:00Z",
  last_seen_at: "2026-12-01T10:00:00Z",
  next_retry_at: null,
  can_requeue: true,
  can_dismiss: true,
  ...overrides,
});

const listing = (items: ChangeEventSummary[], overrides: Partial<ChangeEventListing> = {}) => ({
  items,
  status: "open",
  truncated: false,
  ...overrides,
});

const respondGet = (payload: unknown) => mocks.apiGet.mockResolvedValue({ data: { data: payload } });
const respondPost = (payload: unknown) => mocks.apiPost.mockResolvedValue({ data: { data: payload } });

/** Rows are scoped by their source key: the same screen holds three rows with three answers. */
const rowOf = (sourceKey: string) => {
  const key = screen
    .getAllByTestId("change-events-source-key")
    .find((node) => node.textContent === sourceKey);
  if (!key) throw new Error(`no row for ${sourceKey}`);
  return key.closest('[data-testid="change-events-row"]') as HTMLElement;
};

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  mocks.canAccess = true;
  mocks.isPending = false;
});

describe("DatasetChangeEventsPanel", () => {
  it("prints the status and the failure sentence the backend sent", async () => {
    respondGet(
      listing([
        row({ id: "e1", source_key: "a.md", status: "pending", can_requeue: false, last_error: "" }),
        row({ id: "e2", source_key: "b.md", status: "failed", last_error: "engine 413: file too large" }),
      ]),
    );

    render(<DatasetChangeEventsPanel />);

    await waitFor(() => expect(screen.getAllByTestId("change-events-row")).toHaveLength(2));
    expect(within(rowOf("a.md")).getByText("datasets.change_events_status_pending")).toBeTruthy();
    expect(within(rowOf("b.md")).getByText("datasets.change_events_status_failed")).toBeTruthy();
    // The operator's decision needs the Worker's own sentence, not a paraphrase.
    expect(within(rowOf("b.md")).getByTestId("change-events-last-error").textContent).toBe(
      "engine 413: file too large",
    );
    expect(within(rowOf("a.md")).queryByTestId("change-events-last-error")).toBeNull();
  });

  it("offers requeue from can_requeue, not from the status string", async () => {
    respondGet(
      listing([
        // The pair that separates the two implementations: the field disagrees with the status.
        row({ id: "e1", source_key: "failed-but-not-requeueable.md", status: "failed", can_requeue: false }),
        row({ id: "e2", source_key: "open-but-requeueable.md", status: "staged", can_requeue: true }),
      ]),
    );

    render(<DatasetChangeEventsPanel />);

    await waitFor(() => expect(screen.getAllByTestId("change-events-row")).toHaveLength(2));
    expect(within(rowOf("failed-but-not-requeueable.md")).queryByTestId("change-events-requeue")).toBeNull();
    expect(within(rowOf("open-but-requeueable.md")).getByTestId("change-events-requeue")).toBeTruthy();
  });

  it("keeps the submit disabled until the reason has something in it", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-requeue")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-requeue"));
    const submit = screen.getByTestId("change-events-requeue-submit") as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    // Whitespace is not a reason: the trimmed value is what the server would audit.
    await user.type(screen.getByTestId("change-events-requeue-reason"), "   ");
    expect(submit.disabled).toBe(true);

    await user.type(screen.getByTestId("change-events-requeue-reason"), "engine 已恢复");
    expect(submit.disabled).toBe(false);
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("replaces the row from the response and does not re-read the queue", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));
    respondPost(
      row({ status: "pending", attempts: 0, can_requeue: false, next_retry_at: "2026-12-01T10:05:00Z" }),
    );

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-requeue")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-requeue"));
    await user.type(screen.getByTestId("change-events-requeue-reason"), " 引擎已恢复 ");
    await user.click(screen.getByTestId("change-events-requeue-submit"));

    await waitFor(() =>
      expect(within(rowOf("connector:1:docs/a.md")).getByText("datasets.change_events_status_pending")).toBeTruthy(),
    );
    expect(mocks.apiPost).toHaveBeenCalledWith(
      "/datasets/dataset-1/change-events/event-1/requeue",
      { reason: "引擎已恢复" },
    );
    // One read, ever: the POST response is the new row (doc/342 chose 200-over-204 for this).
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
    // The budget was reset, so the row can no longer be handed back — from the response, not guessed.
    expect(within(rowOf("connector:1:docs/a.md")).queryByTestId("change-events-requeue")).toBeNull();
    // `next_retry_at` is the one field that tells the operator "it is queued again": a row that
    // says `pending` but hides when the next attempt is due invites a second requeue.
    expect(within(rowOf("connector:1:docs/a.md")).getByTestId("change-events-next-retry").textContent).toContain(
      "datasets.change_events_next_retry",
    );
    expect(mocks.notify).toHaveBeenCalledWith("datasets.change_events_requeued", { type: "success" });
  });

  it("re-reads the queue when the requeue is refused with 46002", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));
    mocks.apiPost.mockRejectedValue(
      new ApiError(409, 46002, "not failed", "该变更事件不是失败态，不能重投，请刷新后查看当前状态"),
    );

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-requeue")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-requeue"));
    await user.type(screen.getByTestId("change-events-requeue-reason"), "重投一次");
    await user.click(screen.getByTestId("change-events-requeue-submit"));

    // The row we held is stale by definition — that is what 46002 says.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(mocks.notify).toHaveBeenCalledWith(
      "该变更事件不是失败态，不能重投，请刷新后查看当前状态",
      { type: "error" },
    );
  });

  // doc/411 T28's rule a, for the second verdict. The pair is the only fixture that separates
  // the two implementations: `can_dismiss` disagrees with both `status` and `can_requeue` in
  // each row, so a panel reading either of those instead shows the wrong button on both.
  it("offers dismiss from can_dismiss, not from can_requeue or the status string", async () => {
    respondGet(
      listing([
        row({ id: "e1", source_key: "requeueable-not-dismissable.md", can_requeue: true, can_dismiss: false }),
        row({ id: "e2", source_key: "dismissable-not-requeueable.md", can_requeue: false, can_dismiss: true }),
      ]),
    );

    render(<DatasetChangeEventsPanel />);

    await waitFor(() => expect(screen.getAllByTestId("change-events-row")).toHaveLength(2));
    expect(within(rowOf("requeueable-not-dismissable.md")).queryByTestId("change-events-dismiss")).toBeNull();
    expect(within(rowOf("dismissable-not-requeueable.md")).getByTestId("change-events-dismiss")).toBeTruthy();
  });

  it("replaces the row from the dismiss response and does not re-read the queue", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));
    respondPost(
      row({
        status: "ignored",
        ignored_reason: "dismissed",
        last_error: "",
        can_requeue: false,
        can_dismiss: false,
      }),
    );

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-dismiss")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-dismiss"));
    await user.type(screen.getByTestId("change-events-dismiss-reason"), " 源已删除 ");
    await user.click(screen.getByTestId("change-events-dismiss-submit"));

    await waitFor(() =>
      expect(within(rowOf("connector:1:docs/a.md")).getByText("datasets.change_events_status_ignored")).toBeTruthy(),
    );
    expect(mocks.apiPost).toHaveBeenCalledWith(
      "/datasets/dataset-1/change-events/event-1/dismiss",
      { reason: "源已删除" },
    );
    // One read, ever — same reason as the requeue: the POST response is the new row.
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
    // Both presses are gone from the row now, and the verdict it carries is printed.
    expect(within(rowOf("connector:1:docs/a.md")).queryByTestId("change-events-requeue")).toBeNull();
    expect(within(rowOf("connector:1:docs/a.md")).queryByTestId("change-events-dismiss")).toBeNull();
    // The verdict is printed as a sentence, through the closed-set label map: the token
    // `dismissed` in a Chinese screen right after the operator pressed 终止 reads like a failure.
    expect(within(rowOf("connector:1:docs/a.md")).getByTestId("change-events-ignored-reason").textContent).toBe(
      "datasets.change_events_ignored_reason_dismissed",
    );
    expect(mocks.notify).toHaveBeenCalledWith("datasets.change_events_dismissed", { type: "success" });
  });

  // Rule d, second verdict: 46003 is a re-read too, and it must arrive with its own sentence —
  // a panel that treated it like 46002 would say "cannot requeue" after a dismiss press.
  it("re-reads the queue when the dismiss is refused with 46003", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));
    mocks.apiPost.mockRejectedValue(
      new ApiError(409, 46003, "not failed", "该变更事件不是失败态，不能终止，请刷新后查看当前状态"),
    );

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-dismiss")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-dismiss"));
    await user.type(screen.getByTestId("change-events-dismiss-reason"), "算了");
    await user.click(screen.getByTestId("change-events-dismiss-submit"));

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(mocks.notify).toHaveBeenCalledWith("该变更事件不是失败态，不能终止，请刷新后查看当前状态", {
      type: "error",
    });
  });

  // Two opposite answers to one question: opening the second box must close the first, or the
  // operator can submit the same sentence to both walls.
  it("keeps one verdict box open at a time", async () => {
    const user = userEvent.setup();
    respondGet(listing([row()]));

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(screen.getByTestId("change-events-requeue")).toBeTruthy());

    await user.click(screen.getByTestId("change-events-requeue"));
    expect(screen.getByTestId("change-events-requeue-form")).toBeTruthy();

    await user.click(screen.getByTestId("change-events-dismiss"));
    expect(screen.queryByTestId("change-events-requeue-form")).toBeNull();
    expect(screen.getByTestId("change-events-dismiss-form")).toBeTruthy();

    // Cancelling closes it without a request — a box is not a verdict.
    await user.click(screen.getByTestId("change-events-dismiss-cancel"));
    expect(screen.queryByTestId("change-events-dismiss-form")).toBeNull();
    expect(mocks.apiPost).not.toHaveBeenCalled();
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
  });

  it("does not offer the action at all when the caller cannot execute documents", async () => {
    mocks.canAccess = false;
    respondGet(listing([row({ can_requeue: true })]));

    render(<DatasetChangeEventsPanel />);

    await waitFor(() => expect(screen.getAllByTestId("change-events-row")).toHaveLength(1));
    // Read stays: the queue is a read (read/dataset). Only the write button is gated.
    expect(screen.getByTestId("change-events-source-key").textContent).toBe("connector:1:docs/a.md");
    expect(screen.queryByTestId("change-events-requeue")).toBeNull();
    expect(screen.queryByTestId("change-events-dismiss")).toBeNull();
  });

  it("says 'nothing is waiting' in words, and reports truncation", async () => {
    respondGet(listing([], { truncated: true }));

    render(<DatasetChangeEventsPanel />);

    await waitFor(() =>
      expect(screen.getByTestId("change-events-empty").textContent).toBe(
        "datasets.change_events_empty_open",
      ),
    );
    expect(screen.getByTestId("change-events-truncated").textContent).toContain(
      "datasets.change_events_truncated",
    );
  });

  it("re-reads with the status the filter names, never with a value it invented", async () => {
    const user = userEvent.setup();
    respondGet(listing([]));

    render(<DatasetChangeEventsPanel />);
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(1));
    // The default is the backend's own unfinished-queue alias — not "all", not "failed".
    expect(mocks.apiGet).toHaveBeenLastCalledWith("/datasets/dataset-1/change-events", {
      params: { status: "open", limit: 50 },
    });

    await user.selectOptions(screen.getByTestId("change-events-filter"), "failed");

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(mocks.apiGet).toHaveBeenLastCalledWith("/datasets/dataset-1/change-events", {
      params: { status: "failed", limit: 50 },
    });
  });

  it("never draws an unassociated event as revision zero", async () => {
    respondGet(
      listing([
        row({ id: "e1", source_key: "deleted-never-uploaded.md", ledger_revision: null, op: "delete" }),
        row({ id: "e2", source_key: "rev-7.md", ledger_revision: 7 }),
      ]),
    );

    render(<DatasetChangeEventsPanel />);

    await waitFor(() => expect(screen.getAllByTestId("change-events-row")).toHaveLength(2));
    expect(within(rowOf("deleted-never-uploaded.md")).getByTestId("change-events-revision").textContent).toBe(
      "datasets.change_events_revision_unassociated",
    );
    // The cell repeats the payload number verbatim — the live probe copies it into an
    // engine request by hand and fails a decorated cell ("rev 7"). Null stays a sentence.
    expect(within(rowOf("rev-7.md")).getByTestId("change-events-revision").textContent).toBe("7");
  });
});

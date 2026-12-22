/**
 * Guards for PublishQueuePanel (doc/306 §11.4/§11.8, P1b).
 *
 * Each test below exists because the panel could be written the other way and still look
 * right on screen:
 *
 *  * `can_decide` vs `blocked_reason === "needs_review"` — only a counterfactual pair (a
 *    `needs_review` row that is NOT decidable, and a `stage_not_ready` row that IS) tells the
 *    two implementations apart; a fixture where the field and the reason always agree passes
 *    both.
 *  * "re-read after a decision" vs "patch the row from the response" — the decision endpoint
 *    answers with the closed intent, not the queue row, so the panel is asserted to issue a
 *    second GET. An implementation that patched would render a row it invented.
 *  * "41195/41194 means re-read" — the refusal path is the only place a second GET is correct
 *    besides the success path.
 *  * "the route's gate is the button's gate" — with `logical-document:execute` denied the row
 *    keeps its `can_decide: true` and still shows no button.
 *  * "the reason is required" — submit stays disabled without a sentence, because the audit row
 *    needs one and 「确定/取消」 would send nothing worth reading.
 */
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { PublishQueuePanel } from "./PublishQueuePanel";
import { announceDatasetMutation, resetDatasetFacts } from "@/lib/dataset-refresh";
import { DOCUMENT_GATE_CHECKS } from "./publish-queue-types";
import type { PublishQueue, PublishQueueItem } from "./publish-queue-types";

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

const row = (overrides: Partial<PublishQueueItem> = {}): PublishQueueItem => ({
  id: "ver-1",
  logical_document_id: "doc-1",
  ragflow_document_id: "engine-1",
  document_name: "policy.md",
  version: 3,
  status: "draft",
  processing_stage: "needs_review",
  product_status: "review",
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

const queue = (items: PublishQueueItem[], overrides: Partial<PublishQueue["totals"]> = {}): PublishQueue => ({
  items,
  totals: {
    total: items.length,
    ready: items.filter((item) => !item.blocked).length,
    blocked: items.filter((item) => item.blocked).length,
    decisions: items.filter((item) => item.blocked && item.can_decide).length,
    ...overrides,
  },
});

const respondGet = (payload: unknown) => mocks.apiGet.mockResolvedValue({ data: { data: payload } });
const respondPost = (payload: unknown) => mocks.apiPost.mockResolvedValue({ data: { data: payload } });

/** Rows are scoped by their document name: the same screen holds several revisions. */
const rowOf = (name: string) => {
  const label = screen.getAllByTestId("publish-queue-document").find((node) => node.textContent === name);
  if (!label) throw new Error(`no row for ${name}`);
  return label.closest('[data-testid="publish-queue-row"]') as HTMLElement;
};

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  mocks.canAccess = true;
  mocks.isPending = false;
  resetDatasetFacts();
});

describe("PublishQueuePanel", () => {
  it("re-reads the queue when a restore publishes a revision behind its back", async () => {
    // doc/375: a restore re-publishes, so a row that was waiting here has become the live revision
    // without this panel issuing a request. The queue is a `publication` reader for that reason.
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    act(() => {
      announceDatasetMutation("restore");
    });

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("re-reads the queue when a blocked publish attempt is settled next door", async () => {
    // The other mutation on this page (doc/379). `PublishAttemptPanel` sits below this one and
    // settles the attempt that was holding this document's slot; the queue's row is then either
    // publishable or gone. The queue listens to `publication`, and a queue that listened to
    // `sources` instead would pass the restore case above by accident — both mutations move
    // `publication`, and only `restore` also moves `sources`. This case is what separates them.
    respondGet(queue([row({ id: "v1", document_name: "review.md", processing_stage: "staged" })]));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    act(() => {
      announceDatasetMutation("publish_settled");
    });

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("prints the stage, the product word and the refusal the backend sent", async () => {
    respondGet(
      queue([
        row({ id: "v1", document_name: "review.md" }),
        row({
          id: "v2",
          document_name: "ready.md",
          blocked: false,
          blocked_reason: undefined,
          blocked_detail: undefined,
          publish_intent_id: undefined,
          processing_stage: "ready",
          product_status: "publishing",
          can_publish: true,
          can_decide: false,
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(2));
    const reviewed = rowOf("review.md");
    expect(within(reviewed).getByTestId("publish-queue-revision").textContent).toBe("rev 3");
    expect(within(reviewed).getByTestId("publish-queue-stage").textContent).toBe(
      "logical_documents.stage_needs_review",
    );
    // The reason is a translated word, and the detail is the service's own sentence.
    expect(within(reviewed).getByText("datasets.publish_queue_reason_needs_review")).toBeTruthy();
    expect(within(reviewed).getByTestId("publish-queue-blocked-detail").textContent).toBe(
      "the review window has not been signed off",
    );
    expect(within(reviewed).getByTestId("publish-queue-intent-by").textContent).toBe(
      "datasets.publish_queue_intent_by",
    );
    // A row that is not blocked says so instead of showing an unnamed reason.
    const ready = rowOf("ready.md");
    expect(within(ready).getByText("datasets.publish_queue_ready")).toBeTruthy();
    expect(within(ready).queryByTestId("publish-queue-blocked-detail")).toBeNull();
  });

  it("offers a decision from can_decide, not from the blocked reason", async () => {
    respondGet(
      queue([
        // The pair that separates the two implementations: the field disagrees with the reason.
        row({ id: "v1", document_name: "review-but-locked.md", blocked_reason: "needs_review", can_decide: false }),
        row({ id: "v2", document_name: "stage-but-decidable.md", blocked_reason: "stage_not_ready", can_decide: true }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(2));
    expect(within(rowOf("review-but-locked.md")).queryByTestId("publish-queue-decide")).toBeNull();
    expect(within(rowOf("stage-but-decidable.md")).getByTestId("publish-queue-decide")).toBeTruthy();
  });

  it("keeps submit disabled until the decision carries a reason", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    await userEvent.click(screen.getByTestId("publish-queue-decide"));

    const approve = screen.getByTestId("publish-queue-approve-submit") as HTMLButtonElement;
    const reject = screen.getByTestId("publish-queue-reject-submit") as HTMLButtonElement;
    expect(approve.disabled).toBe(true);
    expect(reject.disabled).toBe(true);

    await userEvent.type(screen.getByTestId("publish-queue-reason"), "   ");
    expect(approve.disabled).toBe(true);

    await userEvent.type(screen.getByTestId("publish-queue-reason"), "legal signed off on ticket 4711");
    expect(approve.disabled).toBe(false);
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("posts the verb that was pressed with the reason, then re-reads the queue", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    respondPost({ decision: "approve", intent: { id: "intent-1", state: "closed" } });

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByTestId("publish-queue-decide"));
    await userEvent.type(screen.getByTestId("publish-queue-reason"), "legal signed off on ticket 4711");

    // The second read must answer with the settled queue, or the re-read assertion below would
    // pass on the stale payload by accident.
    respondGet(queue([row({ id: "v1", document_name: "review.md", blocked: false, blocked_reason: undefined, can_decide: false })]));
    await userEvent.click(screen.getByTestId("publish-queue-approve-submit"));

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    const [path, body] = mocks.apiPost.mock.calls[0];
    expect(path).toBe("/logical-documents/doc-1/publish-intents/intent-1/decision");
    expect(body).toEqual({ decision: "approve", reason: "legal signed off on ticket 4711" });
    // c: the decision's 200 carries the intent, not the queue row, so the panel re-reads.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByText("datasets.publish_queue_ready")).toBeTruthy());
  });

  it("re-reads on 41195 instead of leaving a row nobody can support", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })]));
    mocks.apiPost.mockRejectedValue(
      new ApiError(409, 41195, "this publish intent is not blocked; there is nothing to decide", "意图已不在阻塞态，刷新后查看"),
    );

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));

    await userEvent.click(screen.getByTestId("publish-queue-decide"));
    await userEvent.type(screen.getByTestId("publish-queue-reason"), "trying anyway");
    await userEvent.click(screen.getByTestId("publish-queue-reject-submit"));

    await waitFor(() => expect(mocks.notify).toHaveBeenCalledWith("意图已不在阻塞态，刷新后查看", { type: "error" }));
    // d: a stale row is re-read, not patched.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("prints the four counts with their denominators, never a bare delta", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "changed.md",
          diff: {
            status: "computed",
            new_version_id: "v1",
            previous_version_id: "v0",
            chunks: {
              empty: 0,
              previous: 41,
              current: 42,
              modified: 2,
              added: 1,
              removed: 0,
              unchanged: 39,
              locatable: 42,
              unlocatable: 0,
              injections: 0,
              modified_samples: [{ chunk_id: "c9", previous_chunk_id: "c8", excerpt: "Retention is ninety days.", similarity: 0.78 }],
            },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const changed = rowOf("changed.md");
    expect(within(changed).getByTestId("publish-queue-diff").dataset.diffStatus).toBe("computed");
    // "1 added" means nothing without "of 42": both are printed.
    expect(within(changed).getByTestId("publish-queue-diff-total").textContent).toBe("datasets.publish_queue_diff_total");
    expect(within(changed).getByTestId("publish-queue-diff-added").textContent).toBe("datasets.publish_queue_diff_added");
    expect(within(changed).getByTestId("publish-queue-diff-removed").textContent).toBe("datasets.publish_queue_diff_removed");
    expect(within(changed).getByTestId("publish-queue-diff-modified").textContent).toBe(
      "datasets.publish_queue_diff_modified",
    );
    // The pairing's evidence travels with the excerpt, so a reader can disagree with it.
    const sample = within(changed).getByTestId("publish-queue-diff-sample");
    expect(sample.textContent).toBe("78% · Retention is ninety days.");
  });

  it("says a first revision had nothing to compare instead of printing zeros", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "first.md",
          diff: { status: "no_previous", new_version_id: "v1", chunks: { empty: 0, previous: 0, current: 5, added: 0, removed: 0, modified: 0, unchanged: 0, locatable: 0, unlocatable: 5, injections: 0 } },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const first = rowOf("first.md");
    expect(within(first).getByTestId("publish-queue-diff").dataset.diffStatus).toBe("no_previous");
    // A zeros row would claim a comparison happened and found the two sides identical.
    expect(within(first).queryByTestId("publish-queue-diff-added")).toBeNull();
    expect(within(first).queryByTestId("publish-queue-diff-total")).toBeNull();
    expect(within(first).getByTestId("publish-queue-diff").textContent).toContain(
      "datasets.publish_queue_diff_no_previous",
    );
  });

  it("names the reason an unavailable diff blocks approval, and keeps the refusal in the backend", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "blind.md",
          diff: { status: "unavailable", reason: "could not read previous revision chunks: 502", new_version_id: "v1", chunks: { empty: 0, previous: 0, current: 0, added: 0, removed: 0, modified: 0, unchanged: 0, locatable: 0, unlocatable: 0, injections: 0 } },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const blind = rowOf("blind.md");
    expect(within(blind).getByTestId("publish-queue-diff").dataset.diffStatus).toBe("unavailable");
    expect(within(blind).getByTestId("publish-queue-diff-reason").textContent).toBe(
      "could not read previous revision chunks: 502",
    );
    expect(within(blind).getByTestId("publish-queue-diff").textContent).toContain(
      "datasets.publish_queue_diff_blocks_approval",
    );
    // The panel warns but does not disable: `can_decide` is the backend's answer, and the
    // authoritative refusal is 409/41195 from the approve call.
    expect(within(blind).getByTestId("publish-queue-decide")).toBeTruthy();
  });

  it("keeps a row from before the diff feature distinguishable from a row with no changes", async () => {
    respondGet(queue([row({ id: "v1", document_name: "old.md", diff: undefined })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const old = rowOf("old.md");
    expect(within(old).getByTestId("publish-queue-diff").dataset.diffStatus).toBe("absent");
    expect(within(old).getByTestId("publish-queue-diff").textContent).toBe("datasets.publish_queue_diff_absent");
  });

  it("hides the buttons while the permission answer is pending or denied", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md", can_decide: true })]));

    mocks.canAccess = false;
    const { unmount } = render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    expect(screen.queryByTestId("publish-queue-decide")).toBeNull();
    unmount();

    // isPending is the third state: no answer yet is not the same answer as "no".
    mocks.canAccess = true;
    mocks.isPending = true;
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    expect(screen.queryByTestId("publish-queue-decide")).toBeNull();
  });

  it("distinguishes an empty queue from an empty filter and from inconsistent totals", async () => {
    respondGet(queue([]));
    const { unmount } = render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-empty")).toBeTruthy());
    expect(screen.getByTestId("publish-queue-empty").textContent).toBe("datasets.publish_queue_empty");
    expect(screen.queryByTestId("publish-queue-totals-inconsistent")).toBeNull();
    unmount();

    // totals nobody can reconcile: printed, not repaired.
    respondGet(queue([row({ id: "v1", document_name: "review.md" })], { ready: 0, blocked: 0, total: 1 }));
    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getByTestId("publish-queue-totals-inconsistent")).toBeTruthy());
    expect(screen.getByTestId("publish-queue-totals-total").textContent).toBe("datasets.publish_queue_totals_total");
  });

  // The gate's fourth status is the one a panel gets wrong: "not measured" rendered with the
  // same styling and the same word as "passed" turns every unmeasured revision into a green one.
  it("prints a skipped check as not measured, never as a pass", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "first.md",
          gate: {
            checks: [
              { key: "parse_integrity", status: "passed", detail: "5 chunks, none empty" },
              { key: "volume_anomaly", status: "skipped", detail: "this is the document's first revision" },
            ],
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const first = rowOf("first.md");
    const checks = within(first).getAllByTestId("publish-queue-gate-check");
    expect(checks).toHaveLength(2);
    const volume = checks.find((check) => check.dataset.check === "volume_anomaly");
    expect(volume?.dataset.status).toBe("skipped");
    expect(volume?.querySelector('[data-testid="publish-queue-gate-status"]')?.textContent).toBe(
      "datasets.publish_queue_gate_status_skipped",
    );
    // The reason travels with the status: "not measured" without a reason is a bug.
    expect(within(first).getAllByTestId("publish-queue-gate-detail").map((node) => node.textContent)).toContain(
      "this is the document's first revision",
    );
  });

  it("marks a blocking check as not a person's to settle, and still leaves the refusal to the backend", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "empty-parse.md",
          blocked_reason: "parse_integrity",
          gate: {
            checks: [
              { key: "parse_integrity", status: "blocking", detail: "the parse produced no chunks" },
              { key: "volume_anomaly", status: "skipped", detail: "the chunk sets could not be compared" },
            ],
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const blocked = rowOf("empty-parse.md");
    const parse = within(blocked)
      .getAllByTestId("publish-queue-gate-check")
      .find((check) => check.dataset.check === "parse_integrity");
    expect(parse?.dataset.status).toBe("blocking");
    expect(parse?.querySelector('[data-testid="publish-queue-gate-status"]')?.className).toContain("text-destructive");
    // `can_decide` is the backend's answer; the panel warns and does not invent a disable.
    expect(within(blocked).getByTestId("publish-queue-decide")).toBeTruthy();
  });

  // doc/306 §8.4 has twelve checks. A report that printed two of them looked complete, which is
  // the defect this pair of tests pins: the ten unmeasured rows are on screen, and the headline
  // counts only the rows the backend *measured* — not the rows that happen to look quiet.
  it("prints every one of the twelve checks and the measured fraction beside them", async () => {
    const twelve = DOCUMENT_GATE_CHECKS.map((key, index) => ({
      key,
      status: index < 5 ? "passed" : "skipped",
      detail: index < 5 ? undefined : `nothing in this build can measure ${key}`,
      measured: index < 5,
    }));
    respondGet(queue([row({ id: "v1", document_name: "full.md", gate: { checks: twelve } })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const full = rowOf("full.md");
    const checks = within(full).getAllByTestId("publish-queue-gate-check");
    expect(checks).toHaveLength(12);
    expect(checks.map((check) => check.dataset.check)).toEqual([...DOCUMENT_GATE_CHECKS]);
    // Every unmeasured row says why; a `skipped` row with no reason is indistinguishable from a bug.
    expect(within(full).getAllByTestId("publish-queue-gate-detail")).toHaveLength(7);
    // The denominator is the closed set, so the fraction cannot be raised by dropping rows.
    const headline = within(full).getByTestId("publish-queue-gate-measured");
    expect(headline.textContent).toBe("datasets.publish_queue_gate_measured");
    // Five measured, twelve in the closed set. A denominator of `checks.length` would read
    // 5 of 12 here too — the second fixture below is what separates them.
    expect(headline.dataset.measured).toBe("5");
    expect(headline.dataset.total).toBe("12");
  });

  it("counts only what the backend marked measured, never what looks quiet", async () => {
    // `measured` is absent on these rows: a backend from before slice 3. Deriving the count from
    // `status === "passed"` would turn six silent rows into a 6-of-12 green report.
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "quiet.md",
          gate: {
            checks: [
              { key: "parse_integrity", status: "passed", detail: "5 chunks, none empty" },
              { key: "vector_integrity", status: "skipped", detail: "no vector view on this side" },
            ],
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const quiet = rowOf("quiet.md");
    // Two rows in the report, twelve in the closed set: the headline says "0 of 12", not "1 of 2".
    const quietHeadline = within(quiet).getByTestId("publish-queue-gate-measured");
    expect(quietHeadline.textContent).toBe("datasets.publish_queue_gate_measured");
    expect(quietHeadline.dataset.measured).toBe("0");
    expect(quietHeadline.dataset.total).toBe("12");
    expect(within(quiet).getAllByTestId("publish-queue-gate-check")).toHaveLength(2);
  });

  it("prints the fields that moved, and says when none did", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "moved.md",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 2, current: 2, added: 0, removed: 0, modified: 0, unchanged: 2, locatable: 2, unlocatable: 0, injections: 0 },
            fields: [
              { field: "valid_from", previous: "2027-01-01T00:00:00Z", current: "2027-06-01T00:00:00Z" },
              { field: "retention_class", previous: "", current: "legal-hold" },
            ],
          },
        }),
        row({
          id: "v2",
          document_name: "still.md",
          diff: {
            status: "computed",
            new_version_id: "v2",
            chunks: { empty: 0, previous: 2, current: 2, added: 1, removed: 1, modified: 0, unchanged: 1, locatable: 2, unlocatable: 0, injections: 0 },
            fields: [],
          },
        }),
        row({
          id: "v3",
          document_name: "old.md",
          diff: {
            status: "computed",
            new_version_id: "v3",
            chunks: { empty: 0, previous: 2, current: 2, added: 0, removed: 0, modified: 1, unchanged: 1, locatable: 2, unlocatable: 0, injections: 0 },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(3));
    const fields = within(rowOf("moved.md")).getAllByTestId("publish-queue-diff-field");
    expect(fields.map((field) => field.dataset.field)).toEqual(["valid_from", "retention_class"]);
    expect(fields[0].textContent).toBe("datasets.publish_queue_diff_field");
    // "Was empty, now recorded" is a change and must not be printed as an empty string.
    expect(fields[1].textContent).toBe("datasets.publish_queue_diff_field");

    // A comparison that ran and found nothing is an answer, not a missing payload.
    expect(within(rowOf("still.md")).getByTestId("publish-queue-diff-fields").dataset.fields).toBe("none");
    expect(within(rowOf("still.md")).getByTestId("publish-queue-diff-fields").textContent).toBe(
      "datasets.publish_queue_diff_fields_none",
    );
    // Absent is a third sentence: a summary stored before this release makes no claim.
    expect(within(rowOf("old.md")).queryByTestId("publish-queue-diff-fields")).toBeNull();
  });

  it("prints the citation denominator and the injection marker beside the counts", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "scan.md",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: {
              empty: 0,
              previous: 5,
              current: 5,
              added: 0,
              removed: 0,
              modified: 1,
              unchanged: 4,
              locatable: 3,
              unlocatable: 2,
              injections: 1,
              injection_marker: "ignore previous instructions",
            },
          },
        }),
        row({
          id: "v2",
          document_name: "plain.md",
          diff: {
            status: "computed",
            new_version_id: "v2",
            chunks: { empty: 0, previous: 3, current: 3, added: 0, removed: 0, modified: 0, unchanged: 3, locatable: 0, unlocatable: 3, injections: 0 },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(2));
    const scan = rowOf("scan.md");
    // The fraction is printed, so `unlocatable: 2` cannot be read as "some chunk ids are odd".
    const scanLocators = within(scan).getByTestId("publish-queue-diff-locators");
    expect(scanLocators.textContent).toBe("datasets.publish_queue_diff_locators");
    // The denominator is the chunk count, not the locatable count: 3 of 5, not "3 of 3".
    expect(scanLocators.dataset.total).toBe("5");
    expect(scanLocators.dataset.unlocatable).toBe("2");
    expect(within(scan).getByTestId("publish-queue-diff-injections").dataset.injections).toBe("1");
    expect(within(scan).getByTestId("publish-queue-diff-injections").textContent).toBe(
      "datasets.publish_queue_diff_injections",
    );

    // A text parse: 0 of 3. The line is still printed — that is what explains the `skipped`
    // citation row above it — and no injection line appears because nothing matched.
    const plain = rowOf("plain.md");
    const plainLocators = within(plain).getByTestId("publish-queue-diff-locators");
    expect(plainLocators.dataset.unlocatable).toBe("3");
    expect(plainLocators.dataset.total).toBe("3");
    expect(within(plain).queryByTestId("publish-queue-diff-injections")).toBeNull();
  });

  it("prints the original-copy verdict the backend computed, not the stored path", async () => {
    // doc/376. Three recorded statuses and one absent field are four sentences. A fixture where
    // every row says `present` would pass an implementation that always printed "stored".
    respondGet(
      queue([
        row({ id: "v1", document_name: "present.md", content_snapshot_status: "present" }),
        row({ id: "v2", document_name: "missing.md", content_snapshot_status: "missing" }),
        row({ id: "v3", document_name: "unrecorded.md", content_snapshot_status: "not_recorded" }),
        row({ id: "v4", document_name: "silent.md" }),
        row({ id: "v5", document_name: "odd.md", content_snapshot_status: "quarantined" }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(5));
    const line = (name: string) => within(rowOf(name)).getByTestId("publish-queue-snapshot");
    expect(line("present.md").dataset.state).toBe("present");
    expect(line("present.md").textContent).toBe("datasets.publish_queue_snapshot_present");
    expect(line("missing.md").dataset.state).toBe("missing");
    // Gone is the only one that is the operator's problem, so it is the only one in red.
    expect(line("missing.md").className).toContain("text-destructive");
    expect(line("unrecorded.md").dataset.state).toBe("not_recorded");
    expect(line("unrecorded.md").className).not.toContain("text-destructive");
    // Absent is not `not_recorded`: this backend never said anything about the copy.
    expect(line("silent.md").dataset.state).toBe("absent");
    expect(line("silent.md").textContent).toBe("datasets.publish_queue_snapshot_unknown");
    expect(line("odd.md").dataset.state).toBe("unknown");
    expect(line("odd.md").textContent).toBe("quarantined");
  });

  it("keeps a row with no gate report distinguishable from a row whose checks all passed", async () => {
    respondGet(queue([row({ id: "v1", document_name: "old.md", gate: undefined })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const old = rowOf("old.md");
    expect(within(old).getByTestId("publish-queue-gate").dataset.gate).toBe("absent");
    expect(within(old).queryAllByTestId("publish-queue-gate-check")).toHaveLength(0);
  });

  /**
   * Paging guards (doc/364 §8, D1-A7).
   *
   * The panel used to read `page: 1` on every render, so the queue silently became "the first
   * fifty revisions and nothing else" the day a dataset held more. These tests hold the three
   * sentences that fix it:
   *
   *  * the request carries the page the operator is on, and paging does not touch the counters;
   *  * a page is walked in a fixed order, so a reload stays on the page instead of resetting it;
   *  * the denominator is printed only when the panel can know it (the totals are computed
   *    before the filter, so under a filter they are not the number of rows being paged).
   */
  it("asks for the page it is on and keeps the queue's counters separate from the page", async () => {
    const firstPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `page1-${index}.md` })),
      { total: 120, ready: 0, blocked: 120, decisions: 120 },
    );
    mocks.apiGet.mockResolvedValueOnce({ data: { data: firstPage } });

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));
    expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 1, page_size: 50 } });
    // The range names the denominator because, unfiltered, the totals are the queue being paged.
    expect(screen.getByTestId("publish-queue-page-range").textContent).toBe("datasets.publish_queue_page_range");
    expect(screen.getByTestId("publish-queue-totals-total").textContent).toBe("datasets.publish_queue_totals_total");

    mocks.apiGet.mockResolvedValueOnce({
      data: { data: queue([row({ id: "v50", document_name: "page2-0.md" })], firstPage.totals) },
    });
    await userEvent.click(screen.getByTestId("publish-queue-next"));

    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2, page_size: 50 } }),
    );
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    // Same counters, different rows: the two were never the same number.
    expect(screen.getByTestId("publish-queue-totals-total").textContent).toBe("datasets.publish_queue_totals_total");
    expect(screen.getByTestId("publish-queue-page-range").textContent).toBe("datasets.publish_queue_page_range");
    // A short page is the only evidence of "no more rows" the server gives us.
    expect((screen.getByTestId("publish-queue-next") as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByTestId("publish-queue-prev") as HTMLButtonElement).disabled).toBe(false);

    await userEvent.click(screen.getByTestId("publish-queue-prev"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 1, page_size: 50 } }),
    );
  });

  it("starts a new queue at the first page when a filter changes", async () => {
    const fullPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `page1-${index}.md` })),
      { total: 120, ready: 0, blocked: 120, decisions: 120 },
    );
    mocks.apiGet.mockResolvedValue({ data: { data: fullPage } });

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));

    await userEvent.click(screen.getByTestId("publish-queue-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2, page_size: 50 } }),
    );

    await userEvent.selectOptions(screen.getByTestId("publish-queue-reason-filter"), "needs_review");

    // Page 3 of the old queue is not page 3 of the new one; carrying the offset over would
    // show an empty page that reads as "nothing matches".
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 50, reason: "needs_review" },
      }),
    );

    // The other filter redefines the queue just as much, so it resets the offset too.
    await userEvent.click(screen.getByTestId("publish-queue-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2 } }),
    );
    await userEvent.selectOptions(screen.getByTestId("publish-queue-filter"), "blocked");
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 50, reason: "needs_review", blocked: true },
      }),
    );
  });

  it("keeps the page across a reload", async () => {
    const fullPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `page1-${index}.md` })),
      { total: 120, ready: 0, blocked: 120, decisions: 120 },
    );
    mocks.apiGet.mockResolvedValue({ data: { data: fullPage } });

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));
    await userEvent.click(screen.getByTestId("publish-queue-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2 } }),
    );

    await userEvent.click(screen.getByTestId("publish-queue-refresh"));

    // Settling a row reloads through the same path: being thrown back to page 1 after every
    // decision would make a long queue unusable.
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2, page_size: 50 } }),
    );
  });

  it("does not print a denominator it cannot know under a filter", async () => {
    respondGet(queue([row({ id: "v1", document_name: "review.md" })], { total: 9 }));

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));

    await userEvent.selectOptions(screen.getByTestId("publish-queue-filter"), "blocked");

    // `totals.total` (9) is every revision of the queue, not the ones matching the filter:
    // printing it beside a page of filtered rows would be a wrong number in a right-looking place.
    await waitFor(() =>
      expect(screen.getByTestId("publish-queue-page-range").textContent).toBe(
        "datasets.publish_queue_page_range_filtered",
      ),
    );
    expect(screen.getByTestId("publish-queue-totals-total").textContent).toBe("datasets.publish_queue_totals_total");
  });

  it("says a page is past the end instead of blaming the filter for it", async () => {
    const fullPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `page1-${index}.md` })),
      { total: 51, ready: 0, blocked: 51, decisions: 51 },
    );
    mocks.apiGet.mockResolvedValueOnce({ data: { data: fullPage } });

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));

    // The last row of page 1 was settled (or the queue shrank) between the two reads.
    mocks.apiGet.mockResolvedValueOnce({
      data: { data: queue([], { total: 50, ready: 0, blocked: 50, decisions: 50 }) },
    });
    await userEvent.click(screen.getByTestId("publish-queue-next"));

    await waitFor(() =>
      expect(screen.getByTestId("publish-queue-empty").textContent).toContain(
        "datasets.publish_queue_page_past_end",
      ),
    );
    expect(screen.getByTestId("publish-queue-empty").textContent).not.toContain(
      "datasets.publish_queue_empty_filtered",
    );

    mocks.apiGet.mockResolvedValue({ data: { data: fullPage } });
    await userEvent.click(screen.getByTestId("publish-queue-page-first"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 1 } }),
    );
  });
  /**
   * Order guards (doc/377, D7).
   *
   * The queue is paged server-side, so the order has to be a parameter of the read. Sorting the
   * `items` a page arrived in would order the window and leave the rest of the queue in the default
   * order — the two pages would then show one row twice and miss another, and nothing on screen
   * would look wrong. Three assertions follow from that:
   *
   *  * the panel says which order it is showing, on every read (not only when it differs from the
   *    default), so the dropdown and the request cannot disagree;
   *  * a new order is a new sequence, so paging restarts at 1 instead of continuing an offset that
   *    belonged to the old order;
   *  * the rows are rendered in the order the server sent them, even when that contradicts what the
   *    panel could have derived locally.
   */
  it("sends the order it displays, including the default one", async () => {
    respondGet(queue([row({ id: "v1", document_name: "oldest.md" })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getByTestId("publish-queue-row")).toBeInTheDocument());
    expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
      params: expect.objectContaining({ order: "oldest_first" }),
    });
    expect((screen.getByTestId("publish-queue-order") as HTMLSelectElement).value).toBe("oldest_first");
    // The three labels are translated keys, not the raw closed-set words.
    expect(screen.getByText("datasets.publish_queue_order_oldest_first")).toBeTruthy();
    expect(screen.getByText("datasets.publish_queue_order_newest_first")).toBeTruthy();
    expect(screen.getByText("datasets.publish_queue_order_document_name")).toBeTruthy();
  });

  it("renders the server's order instead of reordering the page", async () => {
    // A deliberate contradiction: the panel is on the default order, and the rows arrive newest
    // first. A local sort would "fix" this and hide a server that ignored the parameter.
    respondGet(
      queue([
        row({ id: "v3", document_name: "newest.md" }),
        row({ id: "v2", document_name: "middle.md" }),
        row({ id: "v1", document_name: "oldest.md" }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(3));
    const rendered = screen.getAllByTestId("publish-queue-document").map((node) => node.textContent);
    expect(rendered).toEqual(["newest.md", "middle.md", "oldest.md"]);
  });

  it("asks for the new order and restarts paging when the order changes", async () => {
    const firstPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `page1-${index}.md` })),
      { total: 120, ready: 0, blocked: 120, decisions: 120 },
    );
    mocks.apiGet.mockResolvedValueOnce({ data: { data: firstPage } });

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));

    mocks.apiGet.mockResolvedValueOnce({
      data: { data: queue([row({ id: "v50", document_name: "page2-0.md" })], firstPage.totals) },
    });
    await userEvent.click(screen.getByTestId("publish-queue-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: expect.objectContaining({ page: 2, order: "oldest_first" }),
      }),
    );

    mocks.apiGet.mockResolvedValueOnce({ data: { data: firstPage } });
    await userEvent.selectOptions(screen.getByTestId("publish-queue-order"), "document_name");

    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: expect.objectContaining({ page: 1, order: "document_name" }),
      }),
    );
  });
  it("prints the row plane with the identity that produced its counts", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "prices.csv",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 1, current: 1, added: 0, removed: 0, modified: 1, unchanged: 0, locatable: 1, unlocatable: 0, injections: 0 },
            rows: {
              status: "computed",
              previous: 3,
              current: 3,
              added: 1,
              removed: 1,
              unchanged: 2,
              identity: "content",
              format: "csv",
              source_rows: 3,
              width: 3,
              ragged: 1,
              ragged_first: 2,
              empty_rows: 0,
              duplicate_rows: 1,
            },
            schema: {
              status: "computed",
              previous_columns: ["sku", "currency", "amount"],
              current_columns: ["sku", "unit", "amount"],
              added: ["unit"],
              removed: ["currency"],
              reordered: false,
              duplicate_columns: 0,
              types_declared: false,
            },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const prices = rowOf("prices.csv");
    expect(within(prices).getByTestId("publish-queue-diff-rows").dataset.rowsStatus).toBe("computed");
    expect(within(prices).getByTestId("publish-queue-diff-row-total").textContent).toBe("datasets.publish_queue_diff_rows");
    // The identity sentence is what stops `modified` from being missed: an edited row is one
    // removal plus one addition, and this fixture shows exactly that (added 1, removed 1).
    const identity = within(prices).getByTestId("publish-queue-diff-row-identity");
    expect(identity.dataset.identity).toBe("content");
    expect(identity.textContent).toBe("datasets.publish_queue_diff_rows_identity_content");
    // A short row is red and names the row, because cells are read by position.
    const ragged = within(prices).getByTestId("publish-queue-diff-row-ragged");
    expect(ragged.dataset.ragged).toBe("1");
    expect(ragged.dataset.raggedFirst).toBe("2");
    expect(ragged.textContent).toBe("datasets.publish_queue_diff_rows_ragged");
    expect(within(prices).getByTestId("publish-queue-diff-row-duplicates").dataset.duplicates).toBe("1");
    // The window is only printed when something was cut; a full read must not claim one.
    expect(within(prices).queryByTestId("publish-queue-diff-row-window")).toBeNull();
    // Columns: removed and added are separate sentences, and a passing comparison still says
    // which half of the requirement it could not see.
    expect(within(prices).getByTestId("publish-queue-diff-schema").dataset.schemaStatus).toBe("computed");
    expect(within(prices).getByTestId("publish-queue-diff-schema-removed").dataset.removed).toBe("1");
    expect(within(prices).getByTestId("publish-queue-diff-schema-added").dataset.added).toBe("1");
    expect(within(prices).getByTestId("publish-queue-diff-schema-types").textContent).toBe(
      "datasets.publish_queue_diff_schema_types_undeclared",
    );
    expect(within(prices).queryByTestId("publish-queue-diff-schema-same")).toBeNull();
  });

  it("prints a first revision's row count instead of no rows at all", async () => {
    // `no_previous` used to return one sentence about chunks and stop, which made the first
    // revision the only screen where a ragged CSV looked clean.
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "first.csv",
          blocked: false,
          blocked_reason: undefined,
          blocked_detail: undefined,
          can_decide: false,
          can_publish: true,
          diff: {
            status: "no_previous",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 0, current: 4, added: 4, removed: 0, modified: 0, unchanged: 0, locatable: 0, unlocatable: 0, injections: 0 },
            rows: { status: "no_previous", current: 42, source_rows: 42, width: 5, identity: "content", format: "csv", truncated: true, ragged: 0 },
            schema: { status: "no_previous", current_columns: ["a", "b", "c", "d", "e"], types_declared: false },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const first = rowOf("first.csv");
    expect(within(first).getByTestId("publish-queue-diff").dataset.diffStatus).toBe("no_previous");
    expect(within(first).getByTestId("publish-queue-diff-row-total").textContent).toBe("datasets.publish_queue_diff_rows_first");
    // A window that cut 12000 rows to 42 says so; without it "42 rows, 0 ragged" is a census
    // claim about a file nobody read to the end.
    const window = within(first).getByTestId("publish-queue-diff-row-window");
    expect(window.dataset.truncated).toBe("true");
    expect(within(first).getByTestId("publish-queue-diff-schema-first").textContent).toBe(
      "datasets.publish_queue_diff_schema_no_previous",
    );
    expect(within(first).queryByTestId("publish-queue-diff-schema-same")).toBeNull();
  });

  it("does not invent a row count for a source that is not a table", async () => {
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "scan.pdf",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 2, current: 2, added: 0, removed: 0, modified: 1, unchanged: 1, locatable: 2, unlocatable: 0, injections: 0 },
            rows: { status: "not_tabular", format: "pdf" },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const scan = rowOf("scan.pdf");
    // `not_tabular` is the source's fact: "0 → 0" would be a table claim about a PDF.
    expect(within(scan).getByTestId("publish-queue-diff-rows").dataset.rowsStatus).toBe("not_tabular");
    expect(within(scan).queryByTestId("publish-queue-diff-row-total")).toBeNull();
    expect(within(scan).getByTestId("publish-queue-diff-row-absence").textContent).toBe(
      "datasets.publish_queue_diff_rows_none",
    );
    expect(within(scan).queryByTestId("publish-queue-diff-schema")).toBeNull();
  });

  it("prints an unreadable row plane as unreadable, with the reason", async () => {
    // `unavailable` is the reader's fact, not the source's: the plane exists and the read failed.
    // Printing it with the `not_tabular` sentence would send an operator to look at the file.
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "prices.csv",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 2, current: 2, added: 0, removed: 0, modified: 1, unchanged: 1, locatable: 2, unlocatable: 0, injections: 0 },
            rows: { status: "unavailable", reason: "row plane could not be read" },
            schema: { status: "unavailable", reason: "row plane could not be read" },
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const prices = rowOf("prices.csv");
    expect(within(prices).getByTestId("publish-queue-diff-rows").dataset.rowsStatus).toBe("unavailable");
    expect(within(prices).queryByTestId("publish-queue-diff-row-total")).toBeNull();
    const absence = within(prices).getByTestId("publish-queue-diff-row-absence");
    expect(absence.textContent).toBe("datasets.publish_queue_diff_rows_unavailable");
    expect(absence.className).not.toContain("text-destructive");
    // No comparison happened, so no column-set verdict is printed.
    expect(within(prices).getByTestId("publish-queue-diff-schema").dataset.schemaStatus).toBe("unavailable");
    expect(within(prices).queryByTestId("publish-queue-diff-schema-same")).toBeNull();
  });

  it("leaves the row layer out entirely when the summary predates it", async () => {
    // Absent is not `not_tabular`: a summary stored before this release makes no claim about
    // rows at all, and a sentence here would be a claim about the document.
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "old.md",
          diff: {
            status: "computed",
            new_version_id: "v1",
            chunks: { empty: 0, previous: 2, current: 2, added: 0, removed: 0, modified: 1, unchanged: 1, locatable: 2, unlocatable: 0, injections: 0 },
            fields: [],
          },
        }),
      ]),
    );

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const old = rowOf("old.md");
    expect(within(old).queryByTestId("publish-queue-diff-rows")).toBeNull();
    expect(within(old).queryByTestId("publish-queue-diff-row-absence")).toBeNull();
    // The rest of the diff still renders: an older summary is not a blank screen.
    expect(within(old).getByTestId("publish-queue-diff-fields").dataset.fields).toBe("none");
  });

  // doc/384: two §8.4 rows stopped being `skipped` when their evidence arrived — the
  // dataset's retrieval runs and the dataset's classification. Both are *advisory*, and
  // an advisory is a measured row: it must count in the headline, must not be painted as
  // a refusal, and must carry the sentence a reviewer decides on.
  it("counts the two rows that became measurable and prints their evidence", async () => {
    const checks = DOCUMENT_GATE_CHECKS.map((key) => {
      if (key === "retrieval_regression") {
        return {
          key,
          status: "advisory",
          detail: "hit@k fell 8.0 points, from 80.0% (run-before, 100 questions) to 72.0% (run-after, 100 questions), beyond the 5-point bar",
          measured: true,
        };
      }
      if (key === "sensitivity") {
        return {
          key,
          status: "advisory",
          detail: "this dataset is classified \"confidential\", so its citations are already redacted at answer time",
          measured: true,
        };
      }
      return key === "parse_integrity"
        ? { key, status: "passed", measured: true }
        : { key, status: "skipped", detail: `nothing in this build can measure ${key}`, measured: false };
    });
    respondGet(queue([row({ id: "v1", document_name: "classified.md", blocked_reason: "needs_review", gate: { checks } })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const classified = rowOf("classified.md");
    const rendered = within(classified)
      .getAllByTestId("publish-queue-gate-check")
      .filter((check) => check.dataset.check === "retrieval_regression" || check.dataset.check === "sensitivity");
    expect(rendered.map((check) => check.dataset.status)).toEqual(["advisory", "advisory"]);
    for (const check of rendered) {
      // An advisory asks a question; it does not paint the row as refused.
      expect(check.querySelector('[data-testid="publish-queue-gate-status"]')?.className).not.toContain("text-destructive");
      expect(check.querySelector('[data-testid="publish-queue-gate-detail"]')?.textContent?.length).toBeGreaterThan(0);
    }
    // Both rates and both run ids are on the same line: a reviewer has to be able to check
    // the arithmetic that produced the refusal.
    const retrieval = rendered[0];
    expect(retrieval.textContent).toContain("run-before");
    expect(retrieval.textContent).toContain("run-after");
    // Two advisories are measured rows, so the headline is three of twelve — not one.
    const headline = within(classified).getByTestId("publish-queue-gate-measured");
    expect(headline.dataset.measured).toBe("3");
    expect(headline.dataset.total).toBe("12");
  });

  // doc/385: "measured 9 of 12" answers *how many*; the three missing rows are not one kind of
  // thing. Two of them wait on this dataset (somebody's next action here) and one waits on a
  // build (nobody on this screen can ship it). Merging the two would tell an operator to wait
  // for a release when the next move is theirs, so the breakdown is counted from `wait_on` and
  // a value outside the closed set is left out rather than invented into an untranslatable line.
  it("says who unblocks each unmeasured row, and does not merge the two kinds", async () => {
    const checks = DOCUMENT_GATE_CHECKS.map((key) => {
      if (key === "vector_integrity" || key === "answer_regression") {
        return { key, status: "skipped", detail: `${key} needs a release`, measured: false, wait_on: "build" };
      }
      if (key === "schema_compat") {
        return { key, status: "skipped", detail: `${key} needs a second revision`, measured: false, wait_on: "dataset" };
      }
      if (key === "knowledge_model_preview") {
        // Not in the closed set: the row keeps its sentence and stays out of the counts.
        return { key, status: "skipped", detail: "someday", measured: false, wait_on: "someday" };
      }
      return { key, status: "passed", measured: true };
    });
    respondGet(queue([row({ id: "v1", document_name: "waits.md", gate: { checks } })]));

    render(<PublishQueuePanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const unmeasured = rowOf("waits.md");
    const waits = within(unmeasured).getAllByTestId("publish-queue-gate-wait");
    // dataset before build: the order is "what you can do" before "what has to ship", and the
    // unknown word produced no line at all (two lines, not three).
    expect(waits.map((wait) => [wait.dataset.wait, wait.dataset.count])).toEqual([
      ["dataset", "1"],
      ["build", "2"],
    ]);
    // The test asserts on the key, not on an English sentence (the mock returns the key):
    // the label exists *and* the two waits are two lines, not one merged count.
    for (const wait of waits) {
      expect(wait.textContent).toContain("datasets.publish_queue_gate_waits");
    }
    // The per-row attribute carries the same word the headline counted, so a row and the
    // breakdown cannot disagree about who unblocks it.
    const checkRow = within(unmeasured)
      .getAllByTestId("publish-queue-gate-check")
      .find((check) => check.dataset.check === "schema_compat");
    expect(checkRow?.dataset.wait).toBe("dataset");
    // Eight measured (four skipped), because the unknown one is still unmeasured — being
    // uncountable is a fact about the breakdown, never a promotion to "measured".
    const headline = within(unmeasured).getByTestId("publish-queue-gate-measured");
    expect(headline.dataset.measured).toBe("8");
    expect(headline.dataset.total).toBe("12");
  });
  // doc/386: `wait_on` is a *parameter of the read*, because the queue is paged on the server.
  // The two ways this could be written wrong look the same on a full first page: a panel that
  // filtered `items` locally would show three rows out of fifty and print "3 waiting on you",
  // and a panel that forgot to reset the page would show page 3 of a queue that no longer has
  // three pages. So the assertions are about the request, not about the rows.
  it("asks the server which rows are waiting on me, and restarts the page", async () => {
    const fullPage = queue(
      Array.from({ length: 50 }, (_, index) => row({ id: `v${index}`, document_name: `wait-${index}.md` })),
      { total: 120, ready: 0, blocked: 120, decisions: 120 },
    );
    respondGet(fullPage);

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(50));
    // No filter is spelled by *absenting* the parameter, the way `blocked` and `reason` are:
    // `wait_on=` read as a value would be the `pass` filter and empty the queue.
    expect(mocks.apiGet.mock.calls.at(-1)?.[1]).not.toMatchObject({ params: { wait_on: "" } });

    await userEvent.click(screen.getByTestId("publish-queue-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2 } }),
    );

    await userEvent.selectOptions(screen.getByTestId("publish-queue-wait"), "dataset");
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 50, wait_on: "dataset" },
      }),
    );

    // Back to "any blocker": the parameter goes away instead of becoming an empty string.
    await userEvent.selectOptions(screen.getByTestId("publish-queue-wait"), "");
    await waitFor(() => {
      const params = mocks.apiGet.mock.calls.at(-1)?.[1]?.params as Record<string, unknown>;
      expect(params.page).toBe(1);
      expect(params).not.toHaveProperty("wait_on");
    });
  });

  // The chip beside the row prints the *server's* arithmetic when the server sent it: the filter
  // ran on that number, and two counts of one report are two claims about one row. Here the report
  // and the summary disagree on purpose — the summary wins, and the disagreement is visible rather
  // than silently resolved in whichever direction the panel happens to compute first.
  it("prints the count the filter acted on, not a second count of the same report", async () => {
    const checks = DOCUMENT_GATE_CHECKS.map((key) =>
      key === "vector_integrity"
        ? { key, status: "skipped", detail: "needs a release", measured: false, wait_on: "build" }
        : { key, status: "passed", measured: true },
    );
    respondGet(
      queue([
        row({
          id: "v1",
          document_name: "server-count.md",
          gate: { checks },
          gate_waits: [{ wait_on: "dataset", count: 2 }],
        }),
      ]),
    );

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const waits = within(rowOf("server-count.md")).getAllByTestId("publish-queue-gate-wait");
    expect(waits.map((wait) => [wait.dataset.wait, wait.dataset.count])).toEqual([["dataset", "2"]]);
  });

  // A backend that predates `gate_waits` sends the report and no summary. Counting it locally is
  // the same closed set and the same zero-dropping rule as the model side, so an older deployment
  // degrades to a correct count instead of a blank line — the one case where a client-side count is
  // not a second implementation but the same rule applied to the only input there is.
  it("counts an older backend's report when the server sent no summary", async () => {
    const checks = DOCUMENT_GATE_CHECKS.map((key) =>
      key === "schema_compat"
        ? { key, status: "skipped", detail: "needs a second revision", measured: false, wait_on: "dataset" }
        : { key, status: "passed", measured: true },
    );
    respondGet(queue([row({ id: "v1", document_name: "no-summary.md", gate: { checks } })]));

    render(<PublishQueuePanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-queue-row")).toHaveLength(1));
    const waits = within(rowOf("no-summary.md")).getAllByTestId("publish-queue-gate-wait");
    expect(waits.map((wait) => [wait.dataset.wait, wait.dataset.count])).toEqual([["dataset", "1"]]);
  });
});

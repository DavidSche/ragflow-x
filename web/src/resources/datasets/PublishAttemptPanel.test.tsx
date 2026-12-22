/**
 * Guards for PublishAttemptPanel (doc/366 — the read side of D2).
 *
 * Each test below exists because the panel could be written the other way and still look right
 * on screen:
 *
 *  * `provable_phase` vs `engine_phase` — only a row where the two disagree tells the two
 *    implementations apart. A fixture where they always match passes both, and the day a
 *    `preparing` attempt crashes the badge starts claiming the engine already has the revision.
 *  * `can_resolve` vs `state === "manual_review"` — needs a counterfactual pair (a
 *    `manual_review` row that is NOT releasable, and a `preparing` row that IS), otherwise the
 *    field and the state always agree and both implementations pass.
 *  * "totals are the dataset's" vs "totals are this page's" — under a filter the two readings
 *    differ, so the assertion has to be made *with a filter on*; a fixture with one page shows
 *    the same numbers either way.
 *  * "the three buckets are checked" vs "the sum is invented" — needs a payload whose buckets do
 *    not add up, which the service never sends; the panel must print the wrong numbers and say
 *    so instead of reconciling them.
 *  * `rev 0` vs "revision not recorded" — a deleted revision is the only case where the two
 *    render differently.
 */
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import { datasetFactVersion, resetDatasetFacts, subscribeDatasetFacts } from "@/lib/dataset-refresh";
import { PublishAttemptPanel } from "./PublishAttemptPanel";
import type { PublishAttemptItem, PublishAttemptList, PublishAttemptTotals } from "./publish-attempt-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
  /** What `useCanAccess` answers for `execute` on `logical-document`; tests move it deliberately. */
  canAccess: { canAccess: true, isPending: false, error: undefined } as {
    canAccess?: boolean;
    isPending: boolean;
    error?: Error;
  },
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
  useCanAccess: () => mocks.canAccess,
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

const attempt = (overrides: Partial<PublishAttemptItem> = {}): PublishAttemptItem => ({
  id: "att-1",
  logical_document_id: "doc-1",
  new_version_id: "ver-2",
  state: "manual_review",
  engine_phase: "new_enabled",
  provable_phase: "unknown",
  attempts: 3,
  document_name: "policy.md",
  version: 2,
  previous_version: 1,
  can_resolve: true,
  updated_at: "2026-12-01T10:00:00Z",
  ...overrides,
});

/** Buckets derived from the rows, so the sum holds unless a test overrides it on purpose. */
const bucketsOf = (items: PublishAttemptItem[]): PublishAttemptTotals => ({
  open: items.length,
  resolvable: items.filter((row) => row.can_resolve === true).length,
  blocked: items.filter((row) => row.state === "blocked").length,
  reconciling: items.filter((row) => row.state !== "blocked" && row.can_resolve !== true).length,
});

const payload = (
  items: PublishAttemptItem[],
  overrides: Partial<PublishAttemptTotals> = {},
  page = 1,
  pageSize = 50,
): PublishAttemptList => ({
  items,
  page,
  page_size: pageSize,
  totals: { ...bucketsOf(items), ...overrides },
});

const respondGet = (body: unknown) => mocks.apiGet.mockResolvedValue({ data: { data: body } });

/** Rows are scoped by their document name: the list holds several documents. */
const rowOf = (name: string) => {
  const label = screen.getAllByTestId("publish-attempt-document").find((node) => node.textContent === name);
  if (!label) throw new Error(`no row for ${name}`);
  return label.closest('[data-testid="publish-attempt-row"]') as HTMLElement;
};

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  mocks.canAccess = { canAccess: true, isPending: false };
  // A leaked listener is invisible until the next case mounts a panel and calls the previous
  // case's callback, so the subscriptions below are cleared here rather than trusted to unwind.
  resetDatasetFacts();
});

describe("PublishAttemptPanel", () => {
  it("prints what the row can prove, and carries the writer's claim as a claim", async () => {
    respondGet(
      payload([
        // The pair that separates the two implementations: the row cannot prove what it claims.
        attempt({ id: "a1", document_name: "crashed.md", state: "preparing", provable_phase: "unknown", engine_phase: "new_enabled" }),
        // Here the claim and the reading agree, so nothing extra is printed.
        attempt({ id: "a2", document_name: "written.md", state: "ragflow_updated", provable_phase: "applied", engine_phase: "applied" }),
        // A blocked intent never called the engine: `not_applied` is a proof, not a guess.
        attempt({ id: "a3", document_name: "refused.md", state: "blocked", provable_phase: "not_applied", engine_phase: "" }),
        // Here the writer's record names a phase the row cannot prove, and the badge must still
        // be the reading: swapping the two fields is the bug this row exists to catch.
        attempt({ id: "a4", document_name: "flag-off.md", state: "manual_review", provable_phase: "not_applied", engine_phase: "applied" }),
        // A phase word this build does not know is *not* proof: an unrecognised answer must fall
        // back to `unknown`, never to the optimistic word.
        attempt({ id: "a5", document_name: "future-phase.md", state: "preparing", provable_phase: "old_cleanup_pending", engine_phase: "" }),
      ]),
    );

    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(5));

    const crashed = rowOf("crashed.md");
    const crashedBadge = within(crashed).getByTestId("publish-attempt-provable");
    // The badge is the reading, never `engine_phase`.
    expect(crashedBadge.dataset.phase).toBe("unknown");
    expect(crashedBadge.textContent).toBe("datasets.publish_attempt_phase_unknown");
    // …and the disagreement is shown, labelled as the writer's sentence.
    expect(within(crashed).getByTestId("publish-attempt-recorded-phase").textContent).toBe(
      "datasets.publish_attempt_engine_phase_recorded",
    );
    expect(within(crashed).getByTestId("publish-attempt-state").dataset.state).toBe("preparing");
    expect(within(crashed).getByTestId("publish-attempt-attempts").textContent).toBe(
      "datasets.publish_attempt_attempts",
    );

    const written = rowOf("written.md");
    expect(within(written).getByTestId("publish-attempt-provable").dataset.phase).toBe("applied");
    expect(within(written).queryByTestId("publish-attempt-recorded-phase")).toBeNull();

    const refused = rowOf("refused.md");
    expect(within(refused).getByTestId("publish-attempt-provable").dataset.phase).toBe("not_applied");
    // An empty writer record is not a disagreement: there is nothing to print.
    expect(within(refused).queryByTestId("publish-attempt-recorded-phase")).toBeNull();
    const flaggedOff = rowOf("flag-off.md");
    expect(flaggedOff.querySelector('[data-testid="publish-attempt-provable"]')?.getAttribute("data-phase")).toBe(
      "not_applied",
    );
    // The disagreement travels as the writer's claim, not as the badge.
    expect(within(flaggedOff).getByTestId("publish-attempt-recorded-phase").textContent).toBe(
      "datasets.publish_attempt_engine_phase_recorded",
    );
    const future = rowOf("future-phase.md");
    expect(within(future).getByTestId("publish-attempt-provable").dataset.phase).toBe("unknown");

    // The three words are three different sentences.
    expect(new Set(["applied", "not_applied", "unknown"].map((phase) => `datasets.publish_attempt_phase_${phase}`)).size).toBe(3);
  });

  it("says which action a blocked intent waits for, and carries its citation reading", async () => {
    // N-02: approving an intent approves *that* action. A queue that printed only "blocked" would
    // let a rollback — one that retires a revision saved answers still quote — be approved as if
    // it were an ordinary publish, so the kind and the reading the requester confirmed are shown.
    respondGet(
      payload([
        attempt({ id: "a1", document_name: "rolled-back.md", state: "blocked", kind: "rollback", citations: 4, citations_acknowledged: true }),
        attempt({ id: "a2", document_name: "ordinary.md", state: "blocked", kind: "publish" }),
        // A payload from before migration 213: the column did not exist, and those rows could
        // only have been publishes, so no kind badge appears rather than an invented one.
        attempt({ id: "a3", document_name: "old-row.md", state: "blocked", kind: undefined }),
      ]),
    );
    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(3));

    const rollbackRow = rowOf("rolled-back.md");
    expect(within(rollbackRow).getByTestId("publish-attempt-kind").dataset.kind).toBe("rollback");
    const reading = within(rollbackRow).getByTestId("publish-attempt-rollback-citations");
    expect(reading.dataset.acknowledged).toBe("true");
    expect(reading.textContent).toBe(
      "datasets.publish_attempt_rollback_citationsdatasets.publish_attempt_rollback_acknowledged",
    );

    // An ordinary publish is the common case: it gets no badge and no citation line.
    const publishRow = rowOf("ordinary.md");
    expect(within(publishRow).queryByTestId("publish-attempt-kind")).not.toBeInTheDocument();
    expect(within(publishRow).queryByTestId("publish-attempt-rollback-citations")).not.toBeInTheDocument();

    const oldRow = rowOf("old-row.md");
    expect(within(oldRow).queryByTestId("publish-attempt-kind")).not.toBeInTheDocument();
  });

  it("prints an unacknowledged rollback reading as unacknowledged", async () => {
    // Zero citations needs no confirmation (N-02), and `citations_acknowledged=false` beside a
    // zero is "nobody counted / nothing cited" — a different fact from "a human confirmed zero".
    respondGet(
      payload([
        attempt({ id: "a1", document_name: "quiet.md", state: "blocked", kind: "rollback", citations: 0, citations_acknowledged: false }),
        attempt({ id: "a2", document_name: "declined.md", state: "blocked", kind: "rollback", citations: 7, citations_acknowledged: false }),
      ]),
    );
    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(2));
    expect(
      within(rowOf("quiet.md")).getByTestId("publish-attempt-rollback-citations").textContent,
    ).toBe("datasets.publish_attempt_rollback_no_citations");
    const declined = within(rowOf("declined.md")).getByTestId("publish-attempt-rollback-citations");
    expect(declined.dataset.acknowledged).toBe("false");
    expect(declined.textContent).toContain("datasets.publish_attempt_rollback_unacknowledged");
  });

  it("takes the waiting badge and the refusal sentence from the server, not from the state", async () => {
    respondGet(
      payload([
        // Counterfactual 1: the state that "looks releasable" but the server says is closed.
        attempt({
          id: "a1",
          document_name: "closed-but-manual.md",
          state: "manual_review",
          can_resolve: false,
          resolve_refusal: "the publish attempt is already closed",
        }),
        // Counterfactual 2: a state that looks in-flight but the server has handed to a human.
        attempt({
          id: "a2",
          document_name: "in-flight-but-waiting.md",
          state: "preparing",
          provable_phase: "unknown",
          can_resolve: true,
          resolve_refusal: undefined,
        }),
      ]),
    );

    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(2));

    const closed = rowOf("closed-but-manual.md");
    expect(within(closed).getByTestId("publish-attempt-resolvable").dataset.canResolve).toBe("false");
    // The refusal is the service's sentence, printed verbatim; it names the exit to use instead.
    expect(within(closed).getByTestId("publish-attempt-refusal").textContent).toBe(
      "the publish attempt is already closed",
    );
    expect(within(closed).queryByTestId("publish-attempt-waiting-hint")).toBeNull();

    const waiting = rowOf("in-flight-but-waiting.md");
    expect(within(waiting).getByTestId("publish-attempt-resolvable").dataset.canResolve).toBe("true");
    expect(within(waiting).getByTestId("publish-attempt-waiting-hint").textContent).toBe(
      "datasets.publish_attempt_waiting_hint",
    );
    expect(within(waiting).queryByTestId("publish-attempt-refusal")).toBeNull();

    // Reading is not writing: the release control exists (D5), but nothing here opened it.
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("prints the dataset's three buckets even when a filter narrows the page", async () => {
    // One row on screen, seven open in the dataset: the two numbers are not the same number.
    respondGet(
      payload([attempt({ id: "a1", document_name: "waiting.md" })], {
        open: 7,
        resolvable: 2,
        blocked: 3,
        reconciling: 2,
      }),
    );

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));

    // Unfiltered, the range may name the denominator.
    expect(screen.getByTestId("publish-attempt-page-range").textContent).toBe(
      "datasets.publish_attempt_page_range",
    );
    expect(screen.getByTestId("publish-attempt-totals-open").textContent).toBe(
      "datasets.publish_attempt_totals_open",
    );

    respondGet(
      payload([attempt({ id: "a1", document_name: "waiting.md" })], {
        open: 7,
        resolvable: 2,
        blocked: 3,
        reconciling: 2,
      }),
    );
    await userEvent.selectOptions(screen.getByTestId("publish-attempt-resolvable-filter"), "true");

    // The parameter travels as the word the service accepts, and only that word.
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 50, resolvable: "true" },
      }),
    );
    // c: the counters stay the dataset's and the range stops pretending to know a denominator.
    expect(screen.getByTestId("publish-attempt-totals-open").textContent).toBe(
      "datasets.publish_attempt_totals_open",
    );
    expect(screen.getByTestId("publish-attempt-totals-reconciling").textContent).toBe(
      "datasets.publish_attempt_totals_reconciling",
    );
    await waitFor(() =>
      expect(screen.getByTestId("publish-attempt-page-range").textContent).toBe(
        "datasets.publish_attempt_page_range_filtered",
      ),
    );
  });

  it("reports buckets that do not add up instead of repairing them", async () => {
    respondGet(
      payload([attempt({ id: "a1", document_name: "waiting.md" })], {
        open: 5,
        resolvable: 1,
        blocked: 1,
        reconciling: 1,
      }),
    );

    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getByTestId("publish-attempt-totals-inconsistent")).toBeTruthy());
    // The numbers are printed as they arrived: "repairing" them would hide which read is stale.
    expect(screen.getByTestId("publish-attempt-totals-open").textContent).toBe(
      "datasets.publish_attempt_totals_open",
    );

    mocks.apiGet.mockReset();
    respondGet(payload([attempt({ id: "a1", document_name: "waiting.md" })]));
    await userEvent.click(screen.getByTestId("publish-attempt-refresh"));
    await waitFor(() => expect(screen.queryByTestId("publish-attempt-totals-inconsistent")).toBeNull());
  });

  it("says a revision is unrecorded instead of printing rev 0", async () => {
    respondGet(
      payload([
        attempt({
          id: "a1",
          document_name: "orphan.md",
          version: 0,
          previous_version: 0,
          new_version_id: "gone",
        }),
      ]),
    );

    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));
    const orphan = rowOf("orphan.md");
    // `rev 0` would name a revision that never existed; the row says what happened instead.
    expect(within(orphan).getByTestId("publish-attempt-revision").textContent).toBe(
      "datasets.publish_attempt_revision_missing",
    );
    expect(within(orphan).queryByTestId("publish-attempt-previous")).toBeNull();

    // A deleted logical document is its own sentence, not an empty name.
    respondGet(payload([attempt({ id: "a2", document_name: "" })]));
    await userEvent.click(screen.getByTestId("publish-attempt-refresh"));
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));
    expect(screen.getByTestId("publish-attempt-document").textContent).toBe(
      "datasets.publish_attempt_document_missing",
    );
  });

  it("distinguishes nothing stuck, nothing matching a filter, and a page past the end", async () => {
    respondGet(payload([]));
    const { unmount } = render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getByTestId("publish-attempt-empty")).toBeTruthy());
    expect(screen.getByTestId("publish-attempt-empty").textContent).toBe("datasets.publish_attempt_empty_open");
    unmount();

    // Under a filter the same empty page means something else.
    respondGet(payload([]));
    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getByTestId("publish-attempt-empty")).toBeTruthy());
    await userEvent.selectOptions(screen.getByTestId("publish-attempt-state-filter"), "blocked");
    await waitFor(() =>
      expect(screen.getByTestId("publish-attempt-empty").textContent).toBe(
        "datasets.publish_attempt_empty_filtered",
      ),
    );
  });

  it("pages server-side, and a full page is the only proof of a next page", async () => {
    const fullPage = payload(
      Array.from({ length: 50 }, (_, index) => attempt({ id: `a${index}`, document_name: `page1-${index}.md` })),
      { open: 51, resolvable: 41, blocked: 5, reconciling: 5 },
    );
    mocks.apiGet.mockResolvedValueOnce({ data: { data: fullPage } });

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(50));
    expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 1, page_size: 50 } });
    expect((screen.getByTestId("publish-attempt-prev") as HTMLButtonElement).disabled).toBe(true);

    mocks.apiGet.mockResolvedValueOnce({ data: { data: payload([attempt({ id: "a50", document_name: "page2-0.md" })], { open: 51 }) } });
    await userEvent.click(screen.getByTestId("publish-attempt-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2, page_size: 50 } }),
    );
    // A short page is the only evidence that the list ended.
    await waitFor(() =>
      expect((screen.getByTestId("publish-attempt-next") as HTMLButtonElement).disabled).toBe(true),
    );
    expect((screen.getByTestId("publish-attempt-prev") as HTMLButtonElement).disabled).toBe(false);

    // A refresh keeps the operator where they were.
    await userEvent.click(screen.getByTestId("publish-attempt-refresh"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2, page_size: 50 } }),
    );
  });

  it("starts over at page one only when an action redefines the list", async () => {
    const fullPage = payload(
      Array.from({ length: 50 }, (_, index) => attempt({ id: `a${index}`, document_name: `page1-${index}.md` })),
      { open: 120, resolvable: 120, blocked: 0, reconciling: 0 },
    );
    mocks.apiGet.mockResolvedValue({ data: { data: fullPage } });

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(50));

    // The first read asks for everything: an empty filter is a spelling the request must not use.
    const firstParams = mocks.apiGet.mock.calls[0]?.[1] as { params: Record<string, unknown> };
    expect(firstParams.params).not.toHaveProperty("state");
    expect(firstParams.params).not.toHaveProperty("resolvable");

    await userEvent.click(screen.getByTestId("publish-attempt-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2 } }),
    );

    await userEvent.selectOptions(screen.getByTestId("publish-attempt-state-filter"), "blocked");
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 50, state: "blocked" },
      }),
    );

    await userEvent.click(screen.getByTestId("publish-attempt-next"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 2 } }),
    );
    await userEvent.selectOptions(screen.getByTestId("publish-attempt-page-size"), "20");
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({
        params: { page: 1, page_size: 20, state: "blocked" },
      }),
    );
  });

  it("says the read failed instead of rendering an empty dataset", async () => {
    mocks.apiGet.mockRejectedValue({ status: 502, code: 50200, displayMessage: "upstream down" });

    render(<PublishAttemptPanel />);

    await waitFor(() => expect(screen.getByTestId("publish-attempt-error")).toBeTruthy());
    // "Could not read" is not "there is nothing stuck": no counters, no empty sentence.
    expect(screen.queryByTestId("publish-attempt-totals")).toBeNull();
    expect(screen.queryByTestId("publish-attempt-empty")).toBeNull();
    expect(mocks.notify).toHaveBeenCalledWith("datasets.publish_attempt_load_failed", { type: "error" });
  });

  it("marks a page that is past the end and offers the way back", async () => {
    const fullPage = payload(
      Array.from({ length: 50 }, (_, index) => attempt({ id: `a${index}`, document_name: `page1-${index}.md` })),
      { open: 51, resolvable: 51 },
    );
    mocks.apiGet.mockResolvedValueOnce({ data: { data: fullPage } });

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(50));

    // The rows on page 2 were released (or the dataset changed) between the two reads.
    mocks.apiGet.mockResolvedValueOnce({ data: { data: payload([], { open: 50, resolvable: 50 }) } });
    await userEvent.click(screen.getByTestId("publish-attempt-next"));

    await waitFor(() =>
      expect(screen.getByTestId("publish-attempt-empty").textContent).toContain(
        "datasets.publish_attempt_page_past_end",
      ),
    );
    expect(screen.getByTestId("publish-attempt-empty").textContent).not.toContain(
      "datasets.publish_attempt_empty_filtered",
    );

    mocks.apiGet.mockResolvedValue({ data: { data: fullPage } });
    await userEvent.click(screen.getByTestId("publish-attempt-page-first"));
    await waitFor(() =>
      expect(mocks.apiGet.mock.calls.at(-1)?.[1]).toMatchObject({ params: { page: 1 } }),
    );
  });
  it("needs both the row's answer and the operator's permission before offering the release", async () => {
    // Counterfactual rows: one waiting row the operator may act on, one waiting row they may not,
    // and one blocked row (never released by declaration) even though the permission is granted.
    respondGet(
      payload([
        attempt({ id: "a1", document_name: "mine.md", can_resolve: true }),
        attempt({ id: "a2", document_name: "refused.md", state: "blocked", provable_phase: "not_applied", can_resolve: false }),
      ]),
    );

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(2));
    // Two waiting rows require a person, and this operator may act: one control per waiting row.
    expect(within(rowOf("mine.md")).getByTestId("publish-attempt-release-open")).toBeTruthy();
    expect(within(rowOf("refused.md")).queryByTestId("publish-attempt-release-open")).toBeNull();
    expect(screen.queryByTestId("publish-attempt-release-permission")).toBeNull();

    // Now the same dataset, an operator without the permission: the rows stay visible (they are
    // evidence) and the missing control is explained in one sentence instead of being silent.
    mocks.canAccess = { canAccess: false, isPending: false };
    mocks.apiGet.mockReset();
    respondGet(
      payload([
        attempt({ id: "a1", document_name: "mine.md", can_resolve: true }),
        attempt({ id: "a2", document_name: "refused.md", state: "blocked", provable_phase: "not_applied", can_resolve: false }),
      ]),
    );
    await userEvent.click(screen.getByTestId("publish-attempt-refresh"));

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-permission")).toBeTruthy());
    expect(screen.getByTestId("publish-attempt-release-permission").dataset.permission).toBe("denied");
    expect(screen.getByTestId("publish-attempt-release-permission").textContent).toBe(
      "datasets.publish_attempt_release_needs_permission",
    );
    expect(within(rowOf("mine.md")).queryByTestId("publish-attempt-release-open")).toBeNull();
    // The row's own answer is still printed: "you cannot" is not the same sentence as "nobody can".
    expect(within(rowOf("refused.md")).getByTestId("publish-attempt-resolvable").dataset.canResolve).toBe("false");
  });

  it("does not call a permission it could not check a denial", async () => {
    mocks.canAccess = { canAccess: undefined, isPending: false, error: new Error("auth provider down") };
    respondGet(payload([attempt({ id: "a1", document_name: "mine.md" })]));

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-permission")).toBeTruthy());

    // Unknown is its own answer: telling the operator they lack a permission they may have is a
    // lie, and it is the lie that stops them asking someone who does have it.
    expect(screen.getByTestId("publish-attempt-release-permission").dataset.permission).toBe("unknown");
    expect(screen.getByTestId("publish-attempt-release-permission").textContent).toBe(
      "datasets.publish_attempt_release_permission_unknown",
    );
    expect(screen.queryByTestId("publish-attempt-release-open")).toBeNull();
  });

  it("re-reads the list and keeps the server's receipt after a release", async () => {
    respondGet(payload([attempt({ id: "a1", document_name: "mine.md", can_resolve: true })]));
    mocks.apiPost.mockResolvedValue({
      data: {
        data: {
          resolution: "applied",
          observed_engine_phase: "applied",
          released_by: "audit-actor",
          resolved_at: "2026-12-04T10:00:00Z",
          attempt: { ...attempt({ id: "a1" }), state: "committed" },
        },
      },
    });

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));

    await userEvent.click(screen.getByTestId("publish-attempt-release-open"));
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "metadata is the new snapshot");
    // The released row leaves the open index, so the second read comes back with nothing.
    respondGet(payload([], { open: 0, resolvable: 0 }));
    await userEvent.click(screen.getByTestId("publish-attempt-release-submit"));

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-receipt")).toBeTruthy());
    // g: one re-read — the panel never patches the row it just released.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(screen.getByTestId("publish-attempt-release-receipt").dataset.resolution).toBe("applied");
    // The receipt outlives the row it came from: the revision sentence is still readable.
    expect(screen.getByTestId("publish-attempt-release-receipt-revision").textContent).toBe(
      "datasets.publish_attempt_release_receipt_revision_published",
    );
    expect(mocks.notify).toHaveBeenCalledWith("datasets.publish_attempt_release_success", { type: "success" });

    mocks.apiGet.mockClear();
    await userEvent.click(screen.getByTestId("publish-attempt-release-receipt-dismiss"));
    expect(screen.queryByTestId("publish-attempt-release-receipt")).toBeNull();
    // Dismissing is not a write and not a re-read.
    expect(mocks.apiGet).not.toHaveBeenCalled();
  });

  it("announces a settled publish to the panels reading publication, and to no one else", async () => {
    // doc/375: the queue above this panel holds a `blocked` row for exactly this document. Settling
    // the attempt is what takes that row out of the picture, so the announcement has to reach
    // `publication` readers. Announcing `restore` instead would also wake every `sources` reader,
    // whose rows did not move — five extra GETs on a page where nothing about the sources changed.
    respondGet(payload([attempt({ id: "a1", document_name: "mine.md", can_resolve: true })]));
    mocks.apiPost.mockResolvedValue({
      data: {
        data: {
          resolution: "applied",
          observed_engine_phase: "applied",
          released_by: "audit-actor",
          resolved_at: "2026-12-04T10:00:00Z",
          attempt: { ...attempt({ id: "a1" }), state: "committed" },
        },
      },
    });

    const publication = vi.fn();
    const sources = vi.fn();
    subscribeDatasetFacts(["publication"], publication);
    subscribeDatasetFacts(["sources"], sources);

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));

    await userEvent.click(screen.getByTestId("publish-attempt-release-open"));
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "metadata is the new snapshot");
    respondGet(payload([]));
    await userEvent.click(screen.getByTestId("publish-attempt-release-submit"));

    await waitFor(() => expect(publication).toHaveBeenCalledTimes(1));
    // Once, not once per fact: one announcement is one fact about the page having moved.
    expect(sources).not.toHaveBeenCalled();
    expect(datasetFactVersion("publication")).toBe(1);
    expect(datasetFactVersion("sources")).toBe(0);
  });

  it("does not announce a refusal: 41197 changed nothing on the server", async () => {
    // The counterpart of the case above. A panel that announced in its `catch` would look identical
    // on screen and would make every other panel re-read a page that did not move — and, worse,
    // would teach whoever reads the logs that a refusal is a change.
    respondGet(payload([attempt({ id: "a1", document_name: "mine.md", can_resolve: true })]));
    mocks.apiPost.mockRejectedValue(new ApiError(409, 41197, "conflict", "the engine disagrees"));

    const publication = vi.fn();
    subscribeDatasetFacts(["publication"], publication);

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));

    await userEvent.click(screen.getByTestId("publish-attempt-release-open"));
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "metadata is the new snapshot");
    await userEvent.click(screen.getByTestId("publish-attempt-release-submit"));

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-form")).toBeTruthy());
    expect(mocks.apiPost).toHaveBeenCalledTimes(1);
    expect(publication).not.toHaveBeenCalled();
    expect(datasetFactVersion("publication")).toBe(0);
  });

  it("re-reads a stale list (41196) without announcing a mutation", async () => {
    // 41196 says the row left the waiting set *before* this click: the panel's list is stale, the
    // page's facts are not new. Re-reading is right; telling the queue that a publish settled is
    // not, because this call settled nothing.
    respondGet(payload([attempt({ id: "a1", document_name: "mine.md", can_resolve: true })]));
    mocks.apiPost.mockRejectedValue(new ApiError(409, 41196, "conflict", "the row is no longer waiting"));

    const publication = vi.fn();
    subscribeDatasetFacts(["publication"], publication);

    render(<PublishAttemptPanel />);
    await waitFor(() => expect(screen.getAllByTestId("publish-attempt-row")).toHaveLength(1));
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    await userEvent.click(screen.getByTestId("publish-attempt-release-open"));
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "metadata is the new snapshot");
    await userEvent.click(screen.getByTestId("publish-attempt-release-submit"));

    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(publication).not.toHaveBeenCalled();
    expect(datasetFactVersion("publication")).toBe(0);
  });
});

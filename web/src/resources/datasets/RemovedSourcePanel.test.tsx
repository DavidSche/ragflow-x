/**
 * Guards for RemovedSourcePanel (doc/371 §2 — the read side of B-2).
 *
 * Each test below exists because the panel could be written the other way and still look right:
 *
 *  * `can_restore` vs `state === "tombstone"` — needs a counterfactual pair (a tombstone that CAN
 *    be restored and a tombstone that cannot), otherwise both implementations agree on every
 *    fixture and the day a row loses its revision the panel starts offering a button whose only
 *    output is a 409.
 *  * "totals are the dataset's" vs "totals are this list's" — needs a payload whose totals do not
 *    equal the rows on screen; the service can send that (a removed row stops being listed the
 *    moment it is restored) and the panel must print the server's numbers rather than count.
 *  * "two repairs, two promises" vs one label — needs both an `republish` and a `reenable` row, and
 *    the assertion has to be about the sentence the operator reads, not about the button text.
 *  * "an unknown refusal is not a word this build knows" — needs a refusal string the closed set
 *    does not contain; the fallback prints the server's `restore_detail`, never a guessed label.
 *  * "the reason is the server's rule" — a blank reason, a whitespace-only reason and an over-long
 *    one all have to be refused *before* the request, and an accepted one has to travel trimmed
 *    and unaltered.
 *  * "the receipt is the server's" — a payload that says `published_version: 0` is the only case
 *    that separates "only the engine switch was repaired" from "a revision was re-published".
 */
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { useState } from "react";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { RemovedSourcePanel } from "./RemovedSourcePanel";
import { resetDatasetFacts, useDatasetFacts } from "@/lib/dataset-refresh";
import type { RemovedSourceItem, RemovedSourceList, RemovedSourceTotals } from "./removed-source-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
  /** What `useCanAccess` answers for `execute` on `document`; tests move it deliberately. */
  canAccess: { canAccess: true, isPending: false, error: undefined } as {
    canAccess?: boolean;
    isPending: boolean;
    error?: Error;
  },
}));

/**
 * The panel's sentences arrive from `t(key, values)`, and these tests assert on the *values* (the
 * count, the revision, the limit). So the stub prints the key followed by every value it was
 * handed: an assertion that a number reached the screen is then an assertion about the payload,
 * not about a translation table this repository does not ship into the test build.
 */
const translate = (key: string, options?: Record<string, unknown>) => {
  const values = Object.entries(options ?? {})
    .filter(([name]) => name !== "_")
    .map(([, value]) => String(value));
  return values.length === 0 ? key : `${key} ${values.join(" ")}`;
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

const source = (overrides: Partial<RemovedSourceItem> = {}): RemovedSourceItem => ({
  source_key: "policies/handbook.md",
  name: "handbook.md",
  state: "tombstone",
  revision: 7,
  ragflow_document_id: "rf-1",
  tombstoned_at: "2026-12-01T10:00:00Z",
  purge_after_at: "2026-12-08T10:00:00Z",
  can_restore: true,
  restore_refusal: "",
  restore_detail: "",
  restore_action: "republish",
  restorable_version: 7,
  ...overrides,
});

const totalsOf = (items: RemovedSourceItem[]): RemovedSourceTotals => ({
  removed: items.length,
  restorable: items.filter((row) => row.can_restore === true).length,
  expired: items.filter((row) => row.can_restore !== true).length,
});

const listOf = (items: RemovedSourceItem[], overrides: Partial<RemovedSourceTotals> = {}): RemovedSourceList => ({
  items,
  totals: { ...totalsOf(items), ...overrides },
});

const respondGet = (body: RemovedSourceList) => mocks.apiGet.mockResolvedValue({ data: { data: body } });

/** Rows are scoped by the source's display name: the list holds several of them. */
const rowOf = (name: string) => {
  const label = screen.getAllByTestId("removed-source-name").find((node) => node.textContent === name);
  if (!label) throw new Error(`no row for ${name}`);
  return label.closest('[data-testid="removed-source-row"]') as HTMLElement;
};

beforeEach(() => {
  mocks.apiGet.mockReset();
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  mocks.canAccess = { canAccess: true, isPending: false };
  resetDatasetFacts();
});

/**
 * A stand-in for the two panels that sit below this one on the dataset page. It subscribes the way
 * they do (`sources`) and counts the reads it is asked to perform, which is the only observable
 * difference between "the page moved" and "the page looks like it moved".
 */
const SourcesProbe = () => {
  const [reads, setReads] = useState(0);
  useDatasetFacts(["sources"], () => setReads((count) => count + 1));
  return <span data-testid="sources-probe">{reads}</span>;
};

describe("RemovedSourcePanel", () => {
  it("asks the row whether it can be restored instead of reading its state", async () => {
    respondGet(
      listOf([
        // Both rows are `tombstone`; only one of them can come back. A panel that branches on the
        // state string draws a button on both and the second one answers 41176 forever.
        source({ source_key: "k/yes", name: "restorable.md", can_restore: true, restore_action: "republish" }),
        source({
          source_key: "k/no",
          name: "stuck.md",
          can_restore: false,
          restore_action: "",
          restorable_version: 0,
          restore_refusal: "revision_not_restorable",
          restore_detail: "revision 7 is archived: only a superseded revision (re-publish) or an active one",
        }),
      ]),
    );
    render(<RemovedSourcePanel />);

    const restorable = await waitFor(() => rowOf("restorable.md"));
    expect(within(restorable).getByTestId("removed-source-restore-open")).toBeTruthy();
    expect(within(restorable).queryByTestId("removed-source-refusal")).toBeNull();

    const stuck = rowOf("stuck.md");
    // The verdict is the server's: no control, and the words the server sent.
    expect(within(stuck).queryByTestId("removed-source-restore-open")).toBeNull();
    expect(within(stuck).getByTestId("removed-source-refusal-word").textContent).toContain(
      "datasets.removed_source_refusal_revision_not_restorable",
    );
    // The sentence is the server's, verbatim — the panel does not paraphrase a refusal.
    expect(within(stuck).getByTestId("removed-source-refusal-detail").textContent).toContain(
      "revision 7 is archived",
    );
  });

  it("prints the dataset's totals even when they exceed the rows on screen", async () => {
    // One row, five removed: the server counts what it knows, and a restored row leaves this list
    // between the two reads that produced the numbers.
    respondGet(listOf([source()], { removed: 5, restorable: 2, expired: 3 }));
    render(<RemovedSourcePanel />);

    await waitFor(() => expect(screen.getByTestId("removed-source-totals-removed")).toBeTruthy());
    expect(screen.getByTestId("removed-source-totals-removed").textContent).toContain("5");
    expect(screen.getByTestId("removed-source-totals-restorable").textContent).toContain("2");
    // `expired` is the number that answers "why is there no button on any of these".
    expect(screen.getByTestId("removed-source-totals-expired").textContent).toContain("3");
    expect(screen.getAllByTestId("removed-source-row")).toHaveLength(1);
  });

  it("names which of the two repairs a button would perform", async () => {
    respondGet(
      listOf([
        source({ source_key: "k/republish", name: "republish.md", restore_action: "republish", restorable_version: 7 }),
        source({
          source_key: "k/reenable",
          name: "reenable.md",
          restore_action: "reenable",
          restorable_version: 7,
        }),
      ]),
    );
    render(<RemovedSourcePanel />);

    const republish = await waitFor(() => rowOf("republish.md"));
    const reenable = rowOf("reenable.md");
    const republishText = within(republish).getByTestId("removed-source-action").textContent ?? "";
    const reenableText = within(reenable).getByTestId("removed-source-action").textContent ?? "";
    // Two different promises, so two different sentences: a `reenable` restore publishes nothing.
    expect(republishText).toContain("datasets.removed_source_action_republish");
    expect(republishText).toContain("rev 7");
    expect(reenableText).toContain("datasets.removed_source_action_reenable");
    expect(republishText).not.toBe(reenableText);
  });

  it("does not invent a word for a refusal this build does not know", async () => {
    respondGet(
      listOf([
        source({
          source_key: "k/future",
          name: "future.md",
          can_restore: false,
          restore_action: "",
          restorable_version: 0,
          restore_refusal: "a_refusal_word_from_a_newer_server",
          restore_detail: "the server explains it in its own words",
        }),
      ]),
    );
    render(<RemovedSourcePanel />);

    const row = await waitFor(() => rowOf("future.md"));
    // No closed-set label, because the word is not in the set...
    expect(within(row).queryByTestId("removed-source-refusal-word")).toBeNull();
    // ...but the row is still refused, with the sentence that came with it.
    expect(within(row).queryByTestId("removed-source-restore-open")).toBeNull();
    expect(within(row).getByTestId("removed-source-refusal-detail").textContent).toContain(
      "the server explains it in its own words",
    );
  });

  it("refuses a blank or over-long reason before sending it, and sends the rest untouched", async () => {
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    mocks.apiPost.mockResolvedValue({
      data: { data: { revision_restored: true, published_version: 7, ledger: { state: "active" } } },
    });
    render(<RemovedSourcePanel />);

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    const submit = screen.getByTestId("removed-source-restore-submit") as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    const reason = screen.getByTestId("removed-source-restore-reason");
    // Whitespace is not a reason: the rule is trimmed-then-checked, like the server's.
    await user.type(reason, "   ");
    expect(submit.disabled).toBe(true);

    // Typed all at once: 513 keystrokes cost seconds and this test is about the rule, not typing.
    fireEvent.change(reason, { target: { value: "x".repeat(513) } });
    expect(submit.disabled).toBe(true);
    expect(screen.getByTestId("removed-source-restore-reason-problem").textContent).toContain("512");

    // Exactly 512 is the last length the server accepts, so the form must not refuse it one
    // character early: a form stricter than the API makes an operator trim a sentence that
    // would have been taken.
    fireEvent.change(reason, { target: { value: "y".repeat(512) } });
    expect(submit.disabled).toBe(false);

    // Padded on purpose: the panel must trim the *transport* copy and never rewrite the words.
    fireEvent.change(reason, { target: { value: "   the handbook vanished during the mirror job   " } });
    expect(submit.disabled).toBe(false);
    await user.click(submit);

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    const [path, body] = mocks.apiPost.mock.calls[0];
    expect(path).toBe("/datasets/dataset-1/incremental/restore");
    expect(body).toEqual({ source_key: "policies/handbook.md", reason: "the handbook vanished during the mirror job" });
  });

  it("signs once per click", async () => {
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    let release: (value: unknown) => void = () => {};
    mocks.apiPost.mockReturnValue(
      new Promise((resolve) => {
        release = resolve as (value: unknown) => void;
      }),
    );
    render(<RemovedSourcePanel />);

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    await user.type(screen.getByTestId("removed-source-restore-reason"), "mirror job dropped it");
    const submit = screen.getByTestId("removed-source-restore-submit") as HTMLButtonElement;
    await user.click(submit);
    // While the request is in flight the control is locked: a second click would be a second audit
    // row claiming the same fact.
    expect((screen.getByTestId("removed-source-restore-submit") as HTMLButtonElement).disabled).toBe(true);
    await user.click(screen.getByTestId("removed-source-restore-submit"));
    expect(mocks.apiPost).toHaveBeenCalledTimes(1);
    release({ data: { data: { revision_restored: true, published_version: 7, ledger: { state: "active" } } } });
    await waitFor(() => expect(screen.getByTestId("removed-source-restore-receipt")).toBeTruthy());
  });

  it("mounts on the dataset page, because a read side that nobody renders is a curl with a test", () => {
    // This panel was written, reviewed and tested in doc/371 and then never rendered: `DatasetShow`
    // imported it and left it out of the tree, so the console's only path to a restore was the CLI.
    // A unit test on the panel cannot see that, which is why the guard reads the page instead — and
    // why it strips comments first: a commented-out element satisfies `toContain` and would let the
    // exact defect this guards ("the tag is in the file, not in the tree") back in.
    const page = readFileSync(resolve(import.meta.dirname, "DatasetShow.tsx"), "utf8");
    const rendered = page.replace(/\/\*[\s\S]*?\*\//g, "").replace(/\/\/.*$/gm, "");
    expect(rendered).toContain("<RemovedSourcePanel />");
  });

  it("tells the rest of the page once, and re-reads itself once", async () => {
    // The cross-panel claim (doc/375): after a restore the freshness and governance panels below are
    // describing the previous state of the same ledger rows. The probe is what they are.
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    mocks.apiPost.mockResolvedValue({
      data: { data: { revision_restored: true, published_version: 7, ledger: { state: "active" } } },
    });
    render(
      <>
        <RemovedSourcePanel />
        <SourcesProbe />
      </>,
    );

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    await user.type(screen.getByTestId("removed-source-restore-reason"), "mirror job dropped it");
    await user.click(screen.getByTestId("removed-source-restore-submit"));

    await waitFor(() => expect(screen.getByTestId("sources-probe").textContent).toBe("1"));
    // Two reads of its own list (mount + the reload tick it owns) and no third from its own
    // announcement: a panel that also subscribed to the bus would send the same request twice.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("says nothing about the ledger when the request was refused", async () => {
    // A refusal writes nothing, so it must not move anyone else's reading. This is the counterfactual
    // for the announcement above: without it, announcing on every submit would also pass the test.
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    const { ApiError } = (await import("@/lib/api")) as unknown as { ApiError: new (...args: unknown[]) => Error };
    mocks.apiPost.mockRejectedValueOnce(new ApiError(409, 41174, "window closed", "观察期已过"));
    render(
      <>
        <RemovedSourcePanel />
        <SourcesProbe />
      </>,
    );

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    await user.type(screen.getByTestId("removed-source-restore-reason"), "bring it back");
    await user.click(screen.getByTestId("removed-source-restore-submit"));

    await waitFor(() => expect(screen.getByTestId("removed-source-restore-refusal")).toBeTruthy());
    expect(screen.getByTestId("sources-probe").textContent).toBe("0");
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
  });

  it("tells the four refusals apart, because three of them are not retries", async () => {
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    const { ApiError } = (await import("@/lib/api")) as unknown as { ApiError: new (...args: unknown[]) => Error };
    mocks.apiPost.mockRejectedValueOnce(new ApiError(409, 41174, "window closed", "观察期已过"));
    render(<RemovedSourcePanel />);

    const open = await waitFor(() => screen.getByTestId("removed-source-restore-open"));
    await user.click(open);
    await user.type(screen.getByTestId("removed-source-restore-reason"), "bring it back");
    await user.click(screen.getByTestId("removed-source-restore-submit"));

    await waitFor(() => expect(screen.getByTestId("removed-source-restore-refusal")).toBeTruthy());
    expect(screen.getByTestId("removed-source-restore-refusal").getAttribute("data-branch")).toBe("expired");
    expect(screen.getByTestId("removed-source-restore-refusal-sentence").textContent).toBe("观察期已过");
    // A refusal is not a receipt: nothing was written, so the list is not re-read.
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);
  });

  it("prints what the server wrote, and re-reads the list instead of patching the row", async () => {
    const user = userEvent.setup();
    respondGet(listOf([source()]));
    mocks.apiPost.mockResolvedValue({
      data: {
        data: {
          revision_restored: true,
          published_version: 7,
          ledger: { state: "active", revision: 8, last_seen_at: "2026-12-02T10:00:00Z" },
        },
      },
    });
    render(<RemovedSourcePanel />);

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    await user.type(screen.getByTestId("removed-source-restore-reason"), "mirror job dropped it");
    // The next read is the empty list: a restored source is no longer removed.
    respondGet(listOf([]));
    await user.click(screen.getByTestId("removed-source-restore-submit"));

    const receipt = await waitFor(() => screen.getByTestId("removed-source-restore-receipt"));
    expect(receipt.getAttribute("data-republished")).toBe("true");
    expect(screen.getByTestId("removed-source-restore-receipt-outcome").textContent).toContain("7");
    // The ledger sentence comes from the payload, not from "the restore makes it active".
    expect(screen.getByTestId("removed-source-restore-receipt-state").textContent).toContain(
      "datasets.removed_source_state_active",
    );
    // The list was re-read (not patched) and the receipt outlived the row it came from.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
    expect(screen.getByTestId("removed-source-empty")).toBeTruthy();
    expect(screen.getByTestId("removed-source-restore-receipt")).toBeTruthy();
  });

  it("prints 'only the switch was repaired' when the payload says nothing was published", async () => {
    const user = userEvent.setup();
    respondGet(listOf([source({ restore_action: "reenable" })]));
    mocks.apiPost.mockResolvedValue({
      data: { data: { revision_restored: false, published_version: 0, ledger: { state: "active" } } },
    });
    render(<RemovedSourcePanel />);

    await user.click(await waitFor(() => screen.getByTestId("removed-source-restore-open")));
    await user.type(screen.getByTestId("removed-source-restore-reason"), "engine flag was off");
    await user.click(screen.getByTestId("removed-source-restore-submit"));

    const receipt = await waitFor(() => screen.getByTestId("removed-source-restore-receipt"));
    expect(receipt.getAttribute("data-republished")).toBe("false");
    expect(screen.getByTestId("removed-source-restore-receipt-outcome").textContent).toBe(
      "datasets.removed_source_restore_receipt_reenabled",
    );
  });

  it("does not offer a control the operator may not use, and never calls a failed lookup a denial", async () => {
    respondGet(listOf([source()], { removed: 1, restorable: 1, expired: 0 }));
    mocks.canAccess = { canAccess: false, isPending: false };
    const { unmount } = render(<RemovedSourcePanel />);

    await waitFor(() => expect(screen.getByTestId("removed-source-restore-permission")).toBeTruthy());
    expect(screen.getByTestId("removed-source-restore-permission").getAttribute("data-permission")).toBe("denied");
    // The row is still shown, with the verdict — only the control is missing.
    expect(screen.queryByTestId("removed-source-restore-open")).toBeNull();
    unmount();

    // "Unknown" is not "denied": a lookup that failed says so, and still offers nothing.
    mocks.canAccess = { canAccess: undefined, isPending: false, error: new Error("authz unreachable") };
    const second = render(<RemovedSourcePanel />);
    await waitFor(() => expect(screen.getByTestId("removed-source-restore-permission")).toBeTruthy());
    expect(screen.getByTestId("removed-source-restore-permission").getAttribute("data-permission")).toBe("unknown");
    expect(screen.queryByTestId("removed-source-restore-open")).toBeNull();
    second.unmount();

    // Still asking: neither a control nor a banner. A banner here would be a sentence about an
    // answer the console has not received.
    mocks.canAccess = { canAccess: undefined, isPending: true };
    render(<RemovedSourcePanel />);
    await waitFor(() => expect(screen.getByTestId("removed-source-row")).toBeTruthy());
    expect(screen.queryByTestId("removed-source-restore-permission")).toBeNull();
    expect(screen.queryByTestId("removed-source-restore-open")).toBeNull();
  });

  it("says nothing was removed rather than showing an empty frame", async () => {
    respondGet(listOf([]));
    render(<RemovedSourcePanel />);
    await waitFor(() => expect(screen.getByTestId("removed-source-empty")).toBeTruthy());
    expect(screen.getByTestId("removed-source-empty").textContent).toBe("datasets.removed_source_empty");
  });
});

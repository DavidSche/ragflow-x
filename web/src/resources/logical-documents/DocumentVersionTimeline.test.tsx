import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DocumentVersionTimeline } from "./DocumentVersionTimeline";
import type { DocumentVersionRow } from "./document-version-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  notify: vi.fn(),
  announce: vi.fn(),
}));

vi.mock("@/lib/dataset-refresh", () => ({
  announceDatasetMutation: mocks.announce,
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useParams: () => ({ id: "doc-1" }),
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, post: mocks.apiPost },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const row = (overrides: Partial<DocumentVersionRow> = {}): DocumentVersionRow => ({
  id: "ver-1",
  logical_document_id: "doc-1",
  ragflow_document_id: "rf-1",
  version: 2,
  status: "draft",
  effective_from: "2026-12-01T00:00:00Z",
  content_hash: "h2",
  change_summary: "updated",
  created_by: "admin",
  created_at: "2026-12-01T00:00:00Z",
  updated_at: "2026-12-01T00:00:00Z",
  ...overrides,
});

const mockRows = (rows: DocumentVersionRow[]) => {
  mocks.apiGet.mockImplementation(() =>
    Promise.resolve({ data: { code: 0, message: "ok", data: { items: rows, total: rows.length } } }),
  );
};

const COMPUTED_DIFF = {
  status: "computed",
  previous_version_id: "ver-2",
  new_version_id: "ver-3",
  chunks: {
    previous: 12,
    current: 13,
    added: 1,
    removed: 0,
    modified: 0,
    unchanged: 12,
    locatable: 13,
    unlocatable: 0,
    injections: 0,
  },
};

const UNAVAILABLE_DIFF = {
  status: "unavailable",
  reason: "engine returned 404: document not found",
  chunks: { previous: 0, current: 0, added: 0, removed: 0, modified: 0, unchanged: 0, locatable: 0, unlocatable: 0, injections: 0 },
};

/**
 * Routes the two reads of this card: the revision list and the on-demand comparison. The
 * comparison is matched by path, so a test can assert exactly which pair was asked for.
 */
const mockVersionsAndDiff = (rows: DocumentVersionRow[], diff: unknown) => {
  mocks.apiGet.mockImplementation((url: string) => {
    if (String(url).includes("/diff/")) {
      return Promise.resolve({ data: { code: 0, message: "ok", data: diff } });
    }
    return Promise.resolve({ data: { code: 0, message: "ok", data: { items: rows, total: rows.length } } });
  });
};

const diffUrls = () =>
  mocks.apiGet.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("/diff/"));

/** The shape a rollback can act on: a superseded revision beside the live one. */
const withSuperseded = () => [
  row({ id: "ver-1", version: 1, status: "superseded", product_status: "superseded" }),
  row({ id: "ver-2", version: 2, status: "active", product_status: "published" }),
  row({ id: "ver-3", version: 3, status: "draft", product_status: "unpublished" }),
];

const threeRevisions = () => [
  row({ id: "ver-2", version: 2 }),
  row({ id: "ver-3", version: 3, status: "active", product_status: "published" }),
  row({ id: "ver-1", version: 1 }),
];

const renderPanel = () =>
  render(
    <MemoryRouter>
      <DocumentVersionTimeline logicalDocumentID="doc-1" />
    </MemoryRouter>,
  );

describe("DocumentVersionTimeline", () => {
  beforeEach(() => {
    mocks.apiGet.mockReset();
    mocks.apiPost.mockReset();
    mocks.notify.mockReset();
    mocks.announce.mockReset();
  });

  it("prints the product status the backend projected instead of deriving one", async () => {
    // `status=draft` with `processing_stage=needs_review` would tempt a UI to write
    // "review"; the backend said `published`, and that is what must be shown.
    mockRows([
      row({ status: "active", processing_stage: "needs_review", product_status: "published" }),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-product-status")).toBeInTheDocument(),
    );
    const badge = screen.getByTestId("logical-document-version-product-status");
    expect(badge.getAttribute("data-state")).toBe("published");
    expect(badge.textContent).toBe("logical_documents.product_status_published");
  });

  it("keeps a missing timestamp missing and does not substitute another one", async () => {
    mockRows([row({ product_status: "staging", processing_stage: "staged", staged_at: "2026-12-02T00:00:00Z" })]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-indexed_at")).toBeInTheDocument(),
    );
    const indexed = screen.getByTestId("logical-document-version-indexed_at");
    expect(indexed.getAttribute("data-produced")).toBe("false");
    expect(indexed.textContent).toBe("logical_documents.not_produced");
    const staged = screen.getByTestId("logical-document-version-staged_at");
    expect(staged.getAttribute("data-produced")).toBe("true");
    expect(staged.textContent).toBe("2026-12-02T00:00:00Z");
  });

  it("says a stage was never recorded rather than guessing unpublished", async () => {
    mockRows([row({ product_status: "unpublished" })]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-stage")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("logical-document-version-stage").textContent).toBe(
      "logical_documents.version_stage_not_recorded",
    );
  });

  it("prints the recorded original-copy status instead of reading the path", async () => {
    // doc/376: the row carries both a path and a status. The path is where a copy was
    // meant to be; the status is whether it is there. A panel that printed "stored"
    // because the string was non-empty would claim bytes nobody verified.
    mockRows([
      row({
        product_status: "staging",
        content_snapshot_path: "document-snapshots/t1/ab/abcdef",
        content_snapshot_status: "missing",
      }),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-snapshot-word")).toBeInTheDocument(),
    );
    const cell = screen.getByTestId("logical-document-version-snapshot-word");
    expect(cell.getAttribute("data-state")).toBe("missing");
    expect(cell.textContent).toBe("logical_documents.version_snapshot_missing");
    // `missing` is the only status that asks the operator to do something, so it is the only
    // one that is red; `not_recorded` is a deployment fact, not a failure.
    expect(cell.className).toContain("text-destructive");
    expect(screen.getByTestId("logical-document-version-snapshot").getAttribute("data-state")).toBe("missing");
  });

  it("keeps an unreported snapshot status its own sentence", async () => {
    // Three statuses plus "the backend said nothing" are four different sentences: a
    // payload from before this release must not be dressed up as `not_recorded`, which
    // is a claim about the copy rather than about the response.
    mockRows([row({ product_status: "staging" })]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-snapshot-absent")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("logical-document-version-snapshot-absent").textContent).toBe(
      "logical_documents.version_snapshot_unknown",
    );
    expect(screen.queryByTestId("logical-document-version-snapshot-word")).not.toBeInTheDocument();
  });

  it("prints an unknown snapshot status verbatim rather than as missing", async () => {
    mockRows([
      row({ product_status: "staging", content_snapshot_status: "quarantined" }),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-snapshot-word")).toBeInTheDocument(),
    );
    const cell = screen.getByTestId("logical-document-version-snapshot-word");
    expect(cell.getAttribute("data-state")).toBe("unknown");
    expect(cell.textContent).toBe("quarantined");
  });

  // doc/383: a revision list changes without this page doing anything (a publish, a re-parse), so
  // returning to the tab re-reads once. One read per return, none while hidden.
  it("re-reads when the operator comes back to the tab", async () => {
    mockRows([row()]);
    renderPanel();
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(1));

    // The two transitions are separated by a flush on purpose: the hook records "was hidden" in an
    // effect, so a hidden/visible pair fired in one batch is a tab that was never hidden.
    await act(async () => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(mocks.apiGet).toHaveBeenCalledTimes(1);

    await act(async () => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("shows an unknown product status verbatim and no empty state over real rows", async () => {
    mockRows([row({ product_status: "quarantined" })]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-version-product-status")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("logical-document-version-product-status").textContent).toBe("quarantined");
    expect(screen.queryByTestId("logical-document-versions-empty")).not.toBeInTheDocument();
  });
  // M1 / N-01: the comparison is computed for the pair the reader picked, from the endpoint that
  // computes and stores nothing. Which pair is picked is the backend's `version`, not the row
  // order — a reversed list would otherwise compare the bottom two rows and still look plausible.
  it("compares the two most recent revisions and asks for that pair by id", async () => {
    mockVersionsAndDiff(threeRevisions(), COMPUTED_DIFF);
    renderPanel();

    await waitFor(() => expect(diffUrls()).toHaveLength(1));
    expect(diffUrls()[0]).toBe("/logical-documents/doc-1/versions/ver-2/diff/ver-3");
    const pair = await screen.findByTestId("logical-document-compare-pair");
    expect(pair.getAttribute("data-from")).toBe("2");
    expect(pair.getAttribute("data-to")).toBe("3");

    const card = screen.getByTestId("logical-document-compare-diff");
    expect(card.getAttribute("data-diff-status")).toBe("computed");
    // The counts come from the shared view, so this also proves the queue and this page cannot
    // describe "+1" differently.
    expect(screen.getByTestId("logical-document-compare-diff-added").textContent).toBe(
      "datasets.publish_queue_diff_added",
    );
  });

  it("offers no comparison at all when the document has a single revision", async () => {
    mockVersionsAndDiff([row({ id: "ver-1", version: 1 })], COMPUTED_DIFF);
    renderPanel();

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-compare-single")).toBeInTheDocument(),
    );
    // Two sentences would be one too many here, and the read is not worth a request: there is no
    // second revision to compare against.
    expect(screen.queryByTestId("logical-document-compare")).not.toBeInTheDocument();
    expect(diffUrls()).toHaveLength(0);
  });

  it("keeps an unreadable comparison unavailable instead of printing 0/0/0", async () => {
    mockVersionsAndDiff(threeRevisions(), UNAVAILABLE_DIFF);
    renderPanel();

    const card = await screen.findByTestId("logical-document-compare-diff");
    expect(card.getAttribute("data-diff-status")).toBe("unavailable");
    expect(screen.getByTestId("logical-document-compare-diff-reason").textContent).toBe(
      "engine returned 404: document not found",
    );
    // The substitution this whole branch exists to prevent: zeros read as "nothing changed".
    expect(screen.queryByTestId("logical-document-compare-diff-added")).not.toBeInTheDocument();
  });

  it("re-reads the pair when the operator picks a different revision", async () => {
    mockVersionsAndDiff(threeRevisions(), COMPUTED_DIFF);
    renderPanel();
    await waitFor(() => expect(diffUrls()).toHaveLength(1));

    const fromOnV1 = screen
      .getAllByTestId("logical-document-compare-from")
      .find((input) => input.getAttribute("data-version") === "1");
    expect(fromOnV1).toBeDefined();
    fireEvent.click(fromOnV1!);

    await waitFor(() => expect(diffUrls()).toHaveLength(2));
    expect(diffUrls()[1]).toBe("/logical-documents/doc-1/versions/ver-1/diff/ver-3");
  });

  it("offers the way back only on a superseded revision", async () => {
    // The service can only reactivate a superseded revision (40995 refuses the rest, and an
    // archived one cannot come back at all), so the entry is on that row and nowhere else.
    mockRows([
      row({ id: "ver-1", version: 1, status: "superseded", product_status: "superseded" }),
      row({ id: "ver-2", version: 2, status: "active", product_status: "published" }),
    ]);
    renderPanel();

    await waitFor(() =>
      expect(screen.getAllByTestId("logical-document-version-rollback-cell")).toHaveLength(2),
    );
    const offers = screen.queryAllByTestId("logical-document-rollback-open");
    expect(offers).toHaveLength(1);
    expect(offers[0].getAttribute("data-version")).toBe("1");

    // Opening it does not publish anything: the form is the button, and its tick is the only
    // thing that can become a request.
    fireEvent.click(offers[0]);
    expect(screen.getByTestId("logical-document-rollback-form")).toBeInTheDocument();
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("re-reads the list and announces the fact a published rollback moved", async () => {
    // A rollback changes "which revision is online" — `publication` — and nothing about the
    // source ledger, so it announces exactly that (doc/379's rule: the announcement names the
    // facts that moved, not "something changed").
    mockVersionsAndDiff(withSuperseded(), COMPUTED_DIFF);
    mocks.apiGet.mockImplementation((url: string) => {
      if (String(url).includes("/citation-impact")) {
        return Promise.resolve({
          data: { code: 0, message: "ok", data: { status: "computed", revisions: [] } },
        });
      }
      if (String(url).includes("/diff/")) {
        return Promise.resolve({ data: { code: 0, message: "ok", data: COMPUTED_DIFF } });
      }
      return Promise.resolve({
        data: { code: 0, message: "ok", data: { items: withSuperseded(), total: 3 } },
      });
    });
    mocks.apiPost.mockResolvedValue({
      data: { code: 0, message: "ok", data: { published_version: 1, previous_version: 2 } },
    });
    renderPanel();

    const open = await screen.findByTestId("logical-document-rollback-open");
    fireEvent.click(open);
    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    fireEvent.change(screen.getByTestId("logical-document-rollback-reason"), {
      target: { value: "退回上一版" },
    });
    const readsBefore = mocks.apiGet.mock.calls.length;
    fireEvent.click(screen.getByTestId("logical-document-rollback-submit"));

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-receipt").getAttribute("data-outcome")).toBe(
        "published",
      ),
    );
    expect(mocks.apiPost.mock.calls[0][0]).toBe("/logical-documents/doc-1/rollback");
    expect(mocks.apiPost.mock.calls[0][1]).toEqual({
      version_id: "ver-1",
      reason: "退回上一版",
      acknowledge_citations: false,
    });
    // The table re-reads itself, and the receipt names the revision the server said is online.
    await waitFor(() => expect(mocks.apiGet.mock.calls.length).toBeGreaterThan(readsBefore));
    expect(screen.getByTestId("logical-document-rollback-receipt-published").textContent).toBe(
      "logical_documents.rollback_published".replace("%{version}", "1"),
    );
    expect(mocks.announce).toHaveBeenCalledWith("version_rollback");
    // The form is gone: the receipt is the outcome, not a second invitation to click.
    expect(screen.queryByTestId("logical-document-rollback-form")).not.toBeInTheDocument();
  });

  it("keeps a held rollback a receipt and announces nothing", async () => {
    // 202 published nothing: no revision moved, so there is no fact to announce. The intent id is
    // what the approval screen needs.
    mockVersionsAndDiff(withSuperseded(), COMPUTED_DIFF);
    mocks.apiGet.mockImplementation((url: string) => {
      if (String(url).includes("/citation-impact")) {
        return Promise.resolve({
          data: { code: 0, message: "ok", data: { status: "computed", revisions: [] } },
        });
      }
      if (String(url).includes("/diff/")) {
        return Promise.resolve({ data: { code: 0, message: "ok", data: COMPUTED_DIFF } });
      }
      return Promise.resolve({
        data: { code: 0, message: "ok", data: { items: withSuperseded(), total: 3 } },
      });
    });
    mocks.apiPost.mockResolvedValue({
      data: { code: 0, message: "ok", data: { id: "att-9", state: "blocked", kind: "rollback" } },
    });
    renderPanel();

    fireEvent.click(await screen.findByTestId("logical-document-rollback-open"));
    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-citations").getAttribute("data-state")).toBe(
        "none",
      ),
    );
    fireEvent.change(screen.getByTestId("logical-document-rollback-reason"), {
      target: { value: "退回上一版" },
    });
    fireEvent.click(screen.getByTestId("logical-document-rollback-submit"));

    await waitFor(() =>
      expect(screen.getByTestId("logical-document-rollback-receipt").getAttribute("data-outcome")).toBe(
        "held",
      ),
    );
    expect(screen.getByTestId("logical-document-rollback-receipt-held").textContent).toContain("att-9");
    expect(mocks.announce).not.toHaveBeenCalled();
  });

  it("disables the revision the other picker already holds", async () => {
    // Two groups can be made to name the same revision by hand; the endpoint answers 400/40350 and
    // the card would then show an error the user cannot act on. Disabling the row the other group
    // holds makes that state unreachable from the UI.
    mockVersionsAndDiff(threeRevisions(), COMPUTED_DIFF);
    renderPanel();
    await waitFor(() => expect(diffUrls()).toHaveLength(1));

    const toOnV2 = screen
      .getAllByTestId("logical-document-compare-to")
      .find((input) => input.getAttribute("data-version") === "2");
    expect(toOnV2).toHaveProperty("disabled", true);
    const fromOnV3 = screen
      .getAllByTestId("logical-document-compare-from")
      .find((input) => input.getAttribute("data-version") === "3");
    expect(fromOnV3).toHaveProperty("disabled", true);
  });
});

import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DocumentVersionTimeline } from "./DocumentVersionTimeline";
import type { DocumentVersionRow } from "./document-version-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  notify: vi.fn(),
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useParams: () => ({ id: "doc-1" }),
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet },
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

const renderPanel = () =>
  render(
    <MemoryRouter>
      <DocumentVersionTimeline logicalDocumentID="doc-1" />
    </MemoryRouter>,
  );

describe("DocumentVersionTimeline", () => {
  beforeEach(() => {
    mocks.apiGet.mockReset();
    mocks.notify.mockReset();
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
});

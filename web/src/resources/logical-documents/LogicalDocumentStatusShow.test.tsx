import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { LogicalDocumentStatusShow } from "./LogicalDocumentStatusShow";
import type { DocumentStatus } from "./logical-document-status";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  notify: vi.fn(),
  params: { id: "doc-1" },
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useParams: () => mocks.params,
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

const status = (overrides: Partial<DocumentStatus> = {}): DocumentStatus => ({
  logical_document_id: "doc-1",
  dataset_id: "dataset-1",
  name: "handbook.md",
  timeline: {
    source_updated_at: "2026-11-20T00:00:00Z",
    observed_at: "2026-11-23T04:41:19Z",
    staged_at: null,
    indexed_at: null,
    verified_at: null,
    published_at: null,
    detect_lag_seconds: 100,
    stage_lag_seconds: null,
    index_lag_seconds: null,
    verify_lag_seconds: null,
    publish_lag_seconds: null,
    end_to_end_lag_seconds: null,
    content_age_days: null,
  },
  sync_health: { state: "unknown", reason: "no enabled connector feeds this dataset" },
  publication_freshness: { state: "pending", reason: "a newer revision is not published yet" },
  content_validity: { state: "unknown", reason: "no validity window is recorded" },
  runs: {
    bindings: [],
    last_run_id: "",
    last_run_status: "",
    last_run_at: null,
    last_run_finished_at: null,
  },
  publication: {
    product_status: "",
    active_revision: null,
    active_ragflow_document_id: "",
    active_fingerprint: "",
    latest_observed_fingerprint: "f2",
    newest_revision: null,
    newest_revision_status: "",
    open_publish_attempt_id: "",
    open_publish_attempt_state: "",
    open_publish_attempt_engine_phase: "",
    last_publish_attempt_state: "",
    last_publish_attempt_error: "",
  },
  ledger_state: "failed",
  ledger_failure_reason: "engine document no longer exists",
  unavailable_stages: ["indexed_at: the engine does not report indexing time"],
  ...overrides,
});

const mockLoad = (data: DocumentStatus) => {
  mocks.apiGet.mockImplementation(() =>
    Promise.resolve({ data: { code: 0, message: "ok", data } }),
  );
};

const renderPage = () =>
  render(
    <MemoryRouter>
      <LogicalDocumentStatusShow />
    </MemoryRouter>,
  );

describe("LogicalDocumentStatusShow", () => {
  beforeEach(() => {
    mocks.apiGet.mockReset();
    mocks.notify.mockReset();
  });

  it("prints the three backend states with their reasons and no total", async () => {
    mockLoad(status());
    const { container } = renderPage();

    await waitFor(() => expect(screen.getByTestId("logical-document-status")).toBeInTheDocument());

    const blocks = ["sync_health", "publication", "validity"] as const;
    expect(container.querySelectorAll('[data-testid^="logical-document-dimension-"]')).toHaveLength(3);
    for (const dimension of blocks) {
      expect(screen.getByTestId(`logical-document-dimension-${dimension}`)).toBeInTheDocument();
    }
    // The state is the backend's, verbatim — including `pending`, which is not `healthy`.
    expect(screen.getByTestId("logical-document-dimension-publication").getAttribute("data-state")).toBe(
      "pending",
    );
    // Each dimension carries its own reason; a bare badge would make `unknown` a shrug.
    expect(screen.getByTestId("logical-document-reason-sync_health").textContent).toContain(
      "no enabled connector feeds this dataset",
    );
    // No merged verdict, no score, no worst-of worst-case badge.
    expect(screen.queryByTestId("logical-document-overall")).not.toBeInTheDocument();
    expect(screen.queryByTestId("logical-document-score")).not.toBeInTheDocument();
    expect(container.textContent).not.toMatch(/总分|总评分|overall\s*(?:state|freshness)/i);
  });

  it("draws unknown as muted and never as a healthy badge", async () => {
    mockLoad(status());
    const { container } = renderPage();

    await waitFor(() => expect(screen.getByTestId("logical-document-status")).toBeInTheDocument());
    const unknownBadge = screen
      .getByTestId("logical-document-dimension-sync_health")
      .querySelector('[data-testid="logical-document-state-badge"]');
    expect(unknownBadge?.textContent).toBe("datasets.freshness_state_unknown");
    expect(unknownBadge?.className ?? "").not.toContain("bg-primary");
    // The muted tone is the only place `unknown` may land.
    expect(container.querySelectorAll('[data-testid="logical-document-state-badge"]').length).toBe(3);
  });

  it("shows a missing timestamp as 'not produced' and never as zero", async () => {
    mockLoad(status());
    renderPage();

    await waitFor(() => expect(screen.getByTestId("logical-document-timeline")).toBeInTheDocument());
    // observed_at exists, indexed_at does not: the two rows must not look alike.
    const observed = screen.getByTestId("logical-document-timeline-observed_at");
    const indexed = screen.getByTestId("logical-document-timeline-indexed_at");
    expect(observed.getAttribute("data-produced")).toBe("true");
    expect(indexed.getAttribute("data-produced")).toBe("false");
    expect(indexed.textContent).toContain("logical_documents.not_produced");
    // A null lag is not "0s": it says why it cannot be computed.
    expect(indexed.textContent).toContain("logical_documents.lag_unknown");
    expect(indexed.textContent).not.toContain("0s");
  });

  it("surfaces the ledger failure and the declared unmeasurable stages verbatim", async () => {
    mockLoad(status());
    renderPage();

    await waitFor(() => expect(screen.getByTestId("logical-document-ledger")).toBeInTheDocument());
    expect(screen.getByTestId("logical-document-ledger-failure").textContent).toBe(
      "engine document no longer exists",
    );
    const stages = screen.getAllByTestId("logical-document-unavailable-stage");
    expect(stages).toHaveLength(1);
    // `name: reason` is split for display, never rewritten.
    expect(stages[0].textContent).toContain("indexed_at");
    expect(stages[0].textContent).toContain("the engine does not report indexing time");
  });

  it("renders the three first-load states: loading, failure, and no bindings", async () => {
    // loading: the request never settles
    mocks.apiGet.mockImplementation(() => new Promise(() => {}));
    const { unmount } = renderPage();
    expect(screen.getByTestId("logical-document-loading")).toBeInTheDocument();
    unmount();

    // failure: a rejected request offers a retry instead of an empty page
    mocks.apiGet.mockRejectedValue(new Error("boom"));
    renderPage();
    await waitFor(() => expect(screen.getByTestId("logical-document-error")).toBeInTheDocument());
    expect(screen.getByTestId("logical-document-retry")).toBeInTheDocument();
    expect(mocks.notify).toHaveBeenCalled();

    // empty: a document with no binding says so, instead of showing an empty table
    mockLoad(status({ unavailable_stages: [] }));
    renderPage();
    await waitFor(() => expect(screen.getByTestId("logical-document-bindings-empty")).toBeInTheDocument());
    expect(screen.queryByTestId("logical-document-unavailable")).not.toBeInTheDocument();
  });
});

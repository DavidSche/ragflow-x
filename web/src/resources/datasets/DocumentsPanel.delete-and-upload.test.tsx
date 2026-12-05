/**
 * The two things the 2026-12-01 field log proved the panel got wrong (doc/350):
 *
 *  1. a delete that lands in approval answered 202, and the panel reported it as
 *     "deleted" — the operator then looked for a document that was still there;
 *  2. an upload over the server limit was only rejected after the whole file had
 *     been sent, and the rejection surfaced as HTTP 400 "file is required" (or,
 *     when the read timeout cut the connection, "network failed").
 *
 * Each test pins the reading the operator gets, not just the request.
 */
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { DocumentsPanel } from "./DocumentsPanel";
import {
  announceDatasetMutation,
  resetDatasetFacts,
  subscribeDatasetFacts,
} from "../../lib/dataset-refresh";

const mocks = vi.hoisted(() => ({
  useCanAccess: vi.fn(),
  apiGet: vi.fn(),
  apiPost: vi.fn(),
  apiDelete: vi.fn(),
  notify: vi.fn(),
}));

vi.mock("ra-core", () => ({
  useCanAccess: mocks.useCanAccess,
  useGetIdentity: () => ({ data: { tenant_id: "t1" } }),
  useNotify: () => mocks.notify,
  useRecordContext: () => ({ id: "dataset-1", tenant_id: "t1" }),
  useTranslate: () => (key: string, vars?: Record<string, unknown>) =>
    vars ? `${key}:${JSON.stringify(vars)}` : key,
}));

vi.mock("../../lib/api", () => ({
  // `errText` narrows with `instanceof ApiError`, so the error path is only reachable when the
  // mocked module exports the class (doc/382: the refused-upload case is the first test here that
  // lands in a catch block).
  ApiError: class ApiError extends Error {
    status = 500;
    displayMessage = "boom";
  },
  api: {
    get: mocks.apiGet,
    post: mocks.apiPost,
    put: vi.fn(),
    patch: vi.fn(),
    delete: mocks.apiDelete,
  },
}));

vi.mock("../../components/documents/original-document-viewer", () => ({
  OriginalDocumentViewer: () => <div data-testid="preview-stub" />,
}));

const doc = {
  id: "doc-1",
  name: "policy.md",
  status: "3",
  enabled: true,
  size: 12,
  owned_by_me: true,
};

function apiGetDispatch(url: string) {
  if (url.includes("/documents")) return Promise.resolve({ data: { data: [doc] } });
  return Promise.resolve({ data: { data: [] } });
}

/** The notify calls whose level is "success" — the claim we are auditing. */
function successMessages(): string[] {
  return mocks.notify.mock.calls
    .filter(([, opts]) => (opts as { type?: string } | undefined)?.type === "success")
    .map(([message]) => String(message));
}

function renderPanel() {
  render(<DocumentsPanel />);
  return screen.findByText("policy.md");
}

/**
 * Count how many times the page was told each fact moved. The panel is not a subscriber, so the
 * counts here are exactly "what the rest of the page would have reloaded" (doc/382).
 */
function watchFacts() {
  const sources = vi.fn();
  const publication = vi.fn();
  subscribeDatasetFacts(["sources"], sources);
  subscribeDatasetFacts(["publication"], publication);
  return { sources, publication };
}

function fileOfSize(size: number): File {
  return new File([new Uint8Array(size)], "big.pdf", { type: "application/pdf" });
}

describe("DocumentsPanel delete outcome", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.useCanAccess.mockReturnValue({ canAccess: true });
    mocks.apiGet.mockImplementation(apiGetDispatch);
  });

  it("reports an approval-bound delete as waiting, not as deleted", async () => {
    mocks.apiDelete.mockResolvedValue({
      data: {
        data: {
          deleted: 0,
          pending_approval_document_ids: ["doc-1"],
          approval_request_nos: ["APR-7"],
        },
      },
    });
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("checkbox", { name: "" }));
    await user.click(screen.getByRole("button", { name: /datasets.delete_selected/ }));

    await waitFor(() => expect(mocks.apiDelete).toHaveBeenCalledTimes(1));
    expect(successMessages()).toEqual([]);
    const info = mocks.notify.mock.calls.find(
      ([, opts]) => (opts as { type?: string } | undefined)?.type === "info",
    );
    expect(info).toBeDefined();
    expect(String(info?.[0])).toContain("APR-7");
    expect(String(info?.[0])).toContain('"count":1');
  });

  it("still reports a real deletion as deleted", async () => {
    mocks.apiDelete.mockResolvedValue({ data: { data: { deleted: 1 } } });
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("checkbox", { name: "" }));
    await user.click(screen.getByRole("button", { name: /datasets.delete_selected/ }));

    await waitFor(() => expect(successMessages()).toEqual(["datasets.doc_deleted_selected"]));
  });
});

describe("DocumentsPanel upload guard", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.useCanAccess.mockReturnValue({ canAccess: true });
    mocks.apiGet.mockImplementation(apiGetDispatch);
    mocks.apiPost.mockResolvedValue({ data: { data: { id: "doc-2" } } });
  });

  it("refuses an over-limit file locally and sends nothing", async () => {
    const user = userEvent.setup();
    await renderPanel();

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, fileOfSize(100 * 1024 * 1024 + 1));

    await waitFor(() => expect(mocks.notify).toHaveBeenCalled());
    expect(mocks.apiPost).not.toHaveBeenCalled();
    const message = String(mocks.notify.mock.calls[0][0]);
    expect(message).toContain("datasets.doc_upload_too_large");
  });

  it("uploads a file inside the limit and reports success", async () => {
    const user = userEvent.setup();
    await renderPanel();

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, fileOfSize(1024));

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    const [url, form] = mocks.apiPost.mock.calls[0];
    expect(url).toBe("/datasets/dataset-1/documents");
    expect((form as FormData).get("file")).toBeInstanceOf(File);
    expect(successMessages()[0]).toContain("datasets.doc_upload_ok");
  });
});

describe("DocumentsPanel tombstone purge", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.useCanAccess.mockImplementation(({ action }: { action: string }) => ({
      canAccess: action === "manage",
    }));
    mocks.apiGet.mockImplementation(apiGetDispatch);
  });

  it("requires a reason before it calls the endpoint", async () => {
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("button", { name: /datasets.tombstone_purge_open/ }));
    await user.click(screen.getByRole("button", { name: /datasets.tombstone_purge_submit/ }));

    await waitFor(() =>
      expect(String(mocks.notify.mock.calls[0][0])).toBe(
        "datasets.tombstone_purge_reason_required",
      ),
    );
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("shows the three outcome columns separately", async () => {
    mocks.apiPost.mockResolvedValue({
      data: {
        data: {
          purged: ["doc-1"],
          upstream_deleted: ["doc-1"],
          failed: [{ document_id: "doc-2", reason: "still inside the observation window" }],
        },
      },
    });
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("button", { name: /datasets.tombstone_purge_open/ }));
    await user.type(screen.getByLabelText("datasets.tombstone_purge_reason"), "incident 42");
    await user.click(screen.getByRole("button", { name: /datasets.tombstone_purge_submit/ }));

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    const [url, body] = mocks.apiPost.mock.calls[0];
    expect(url).toBe("/datasets/dataset-1/tombstones/purge");
    expect(body).toEqual({
      document_ids: [],
      delete_documents: true,
      reason: "incident 42",
    });
    // The refusal is visible with its reason: a count alone would hide which
    // document is still protected and why.
    expect(await screen.findByText(/still inside the observation window/)).toBeTruthy();
    expect(
      String(
        mocks.notify.mock.calls.find(
          ([, opts]) => (opts as { type?: string } | undefined)?.type === "warning",
        )?.[0],
      ),
    ).toContain('"failed":1');
  });
});

/**
 * doc/382: every panel on the dataset page that writes rows another panel prints has to say so.
 * These cases pin *which* facts each write moves — a wrong fact is a reload that shows the same
 * numbers (invisible in a panel test), a missing one is the defect doc/375 found.
 */
describe("DocumentsPanel announcements", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetDatasetFacts();
    mocks.useCanAccess.mockReturnValue({ canAccess: true });
    mocks.apiGet.mockImplementation(apiGetDispatch);
  });

  it("tells the source readers about an upload, and leaves the queue alone", async () => {
    mocks.apiPost.mockResolvedValue({ data: { data: { id: "doc-2" } } });
    const { sources, publication } = watchFacts();
    const user = userEvent.setup();
    await renderPanel();

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, fileOfSize(1024));

    await waitFor(() => expect(sources).toHaveBeenCalledTimes(1));
    // No revision exists yet: the queue's rows are written by the reconciler after the engine
    // parses, so a `publication` announcement here would reload rows that did not change.
    expect(publication).not.toHaveBeenCalled();
  });

  it("says nothing when the upload was refused locally", async () => {
    const { sources, publication } = watchFacts();
    const user = userEvent.setup();
    await renderPanel();

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, fileOfSize(100 * 1024 * 1024 + 1));

    await waitFor(() => expect(mocks.notify).toHaveBeenCalled());
    expect(sources).not.toHaveBeenCalled();
    expect(publication).not.toHaveBeenCalled();
  });

  it("says nothing when the server refused the upload", async () => {
    mocks.apiPost.mockRejectedValue(new Error("network"));
    const { sources, publication } = watchFacts();
    const user = userEvent.setup();
    await renderPanel();

    const input = document.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, fileOfSize(1024));

    await waitFor(() =>
      expect(
        mocks.notify.mock.calls.some(
          ([, opts]) => (opts as { type?: string } | undefined)?.type === "error",
        ),
      ).toBe(true),
    );
    // An announcement is a claim about the server's state. A request that failed did not move a
    // row, so saying it did makes every reader print a state nobody wrote.
    expect(sources).not.toHaveBeenCalled();
    expect(publication).not.toHaveBeenCalled();
  });

  it("tells both readers about a real deletion", async () => {
    mocks.apiDelete.mockResolvedValue({ data: { data: { deleted: 1 } } });
    const { sources, publication } = watchFacts();
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("checkbox", { name: "" }));
    await user.click(screen.getByRole("button", { name: /datasets.delete_selected/ }));

    await waitFor(() => expect(publication).toHaveBeenCalledTimes(1));
    // The ledger row retires and the drafts behind the removed engine documents stay in storage,
    // so the queue keeps printing them with a verdict that was true a moment ago.
    expect(sources).toHaveBeenCalledTimes(1);
  });

  it("says nothing about a delete that only filed an approval", async () => {
    mocks.apiDelete.mockResolvedValue({
      data: { data: { deleted: 0, pending_approval_document_ids: ["doc-1"], approval_request_nos: ["APR-7"] } },
    });
    const { sources, publication } = watchFacts();
    const user = userEvent.setup();
    await renderPanel();

    await user.click(screen.getByRole("checkbox", { name: "" }));
    await user.click(screen.getByRole("button", { name: /datasets.delete_selected/ }));

    await waitFor(() =>
      expect(
        mocks.notify.mock.calls.some(
          ([, opts]) => (opts as { type?: string } | undefined)?.type === "info",
        ),
      ).toBe(true),
    );
    // Nothing left the dataset: a request was filed. Announcing here would make "waiting on an
    // approval" look like "a row moved".
    expect(sources).not.toHaveBeenCalled();
    expect(publication).not.toHaveBeenCalled();
  });
});

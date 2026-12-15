import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api, ApiError } from "@/lib/api";
import { ConnectorPreviewPanel } from "./ConnectorPreviewPanel";

const t = (key: string, opts?: Record<string, unknown>) =>
  opts ? `${key}:${JSON.stringify(opts)}` : key;

vi.mock("ra-core", async (importOriginal) => ({
  ...(await importOriginal<typeof import("ra-core")>()),
  useTranslate: () => t,
  useNotify: () => vi.fn(),
}));

vi.mock("@/lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/api")>()),
  api: { get: vi.fn(), post: vi.fn() },
}));

const post = vi.mocked(api.post);

const envelope = <T,>(data: T) => ({ data: { code: 0, data } });

const previewBody = {
  added: 12,
  changed: 3,
  deleted: 1,
  skipped: 2,
  entries: [
    { key: "policies/leave.md", kind: "object", size: 2048, revision: "etag-1", change: "added" },
    { key: "policies/travel.md", kind: "object", size: 512, revision: "etag-2", change: "changed" },
    { key: "policies/old.md", kind: "object", size: 0, revision: "etag-3", change: "deleted" },
  ],
  tables: [
    { table: "public.orders", status: "ok", added: 10, changed: 0, deleted: 0 },
    { table: "public.invoices", status: "failed", error: "permission denied for table invoices" },
  ],
};

const sampleBody = {
  read: 2,
  failed: 1,
  items: [
    { key: "policies/leave.md", size: 2048, revision: "etag-1", text: "# 休假制度\n\n每年 10 天。" },
    { key: "policies/logo.png", size: 40960, omitted: "binary" },
    { key: "policies/broken.md", size: 10, error: "read timeout" },
  ],
};

describe("ConnectorPreviewPanel", () => {
  beforeEach(() => {
    post.mockReset();
  });

  it("draws the four numbers, the entries and each table's reading", async () => {
    post.mockResolvedValueOnce(envelope(previewBody));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    // Before anything is read, the panel says so instead of drawing a zero table.
    expect(screen.getByTestId("connector-preview-idle")).toBeInTheDocument();

    await userEvent.click(screen.getByTestId("connector-preview-run"));

    await waitFor(() => expect(screen.getByTestId("connector-preview-tally")).toBeInTheDocument());
    const tally = screen.getByTestId("connector-preview-tally").textContent ?? "";
    for (const value of ["12", "3", "1", "2"]) expect(tally).toContain(value);
    expect(tally).toContain("connectors.preview_panel.added");

    // doc/225 §7.2: the entries are the answer to "what would change", not decoration.
    expect(screen.getAllByTestId("connector-preview-entry")).toHaveLength(3);
    expect(screen.getByText("policies/leave.md")).toBeInTheDocument();
    expect(screen.getByText("2.0 KB")).toBeInTheDocument();
    expect(screen.getByText("connectors.preview_panel.change_changed")).toBeInTheDocument();

    // doc/410 §4.7: one table can fail while another is read; the failing one carries
    // its reason, and the read one carries its own counts.
    const tables = screen.getAllByTestId("connector-preview-table");
    expect(tables).toHaveLength(2);
    expect(tables[1].textContent).toContain("permission denied for table invoices");
    expect(tables[0].textContent).toContain("public.orders");
  });

  it("names an entry the parser cannot take instead of counting it as added", async () => {
    // A folder holds four files and three documents. The PNG is listed — the operator
    // has to be able to see that the file was noticed and why it will not be published
    // — but it is not "新增", because the run does not add it.
    post.mockResolvedValueOnce(
      envelope({
        added: 3,
        changed: 0,
        deleted: 0,
        skipped: 0,
        entries: [
          { key: "lab-local/01-restricted-space.md", size: 429, revision: "r1", change: "added" },
          { key: "lab-local/logo.png", size: 74, revision: "r2", change: "unsupported" },
        ],
      }),
    );

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));

    await waitFor(() => expect(screen.getAllByTestId("connector-preview-entry")).toHaveLength(2));
    const tally = screen.getByTestId("connector-preview-tally").textContent ?? "";
    expect(tally).toContain("connectors.preview_panel.added");
    expect(tally).toContain("3");
    expect(screen.getByText("connectors.preview_panel.change_unsupported")).toBeInTheDocument();
    expect(screen.queryByText(/change_undefined/)).toBeNull();
  });

  it("says the source is empty rather than drawing an empty table", async () => {
    post.mockResolvedValueOnce(envelope({ added: 0, changed: 0, deleted: 0, skipped: 0, entries: [] }));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));

    expect(await screen.findByTestId("connector-preview-empty")).toHaveTextContent("connectors.preview_panel.empty");
    expect(screen.queryAllByTestId("connector-preview-entry")).toHaveLength(0);
  });

  it("states a failed preview in the panel, not as a toast", async () => {
    post.mockRejectedValueOnce(new ApiError(502, 40332, "connector source unreachable"));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));

    const error = await screen.findByTestId("connector-preview-error");
    expect(error.textContent).toBeTruthy();
    // No numbers were read, so none may be drawn — a 0/0/0 panel would be a claim.
    expect(screen.queryByTestId("connector-preview-tally")).toBeNull();
  });

  it("samples three entries: text, an omitted reason and a per-entry error", async () => {
    post.mockResolvedValueOnce(envelope(previewBody)).mockResolvedValueOnce(envelope(sampleBody));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));
    await waitFor(() => expect(screen.getByTestId("connector-sample-panel")).toBeInTheDocument());

    await userEvent.click(screen.getByTestId("connector-sample-run"));

    await waitFor(() => expect(screen.getAllByTestId("connector-sample-item")).toHaveLength(3));
    expect(screen.getByTestId("connector-sample-counts").textContent).toContain('"read":2');
    expect(screen.getByTestId("connector-sample-text").textContent).toContain("每年 10 天");

    // The three reasons an excerpt can be missing stay three sentences: an empty block
    // would read as "this document is empty", which is a different, wrong claim.
    const reasons = screen.getAllByTestId("connector-sample-reason").map((el) => el.textContent ?? "");
    expect(reasons).toHaveLength(2);
    expect(reasons[0]).toBe("connectors.sample.omitted_binary");
    expect(reasons[1]).toContain("read timeout");

    // Sampling asks for the plan's default, not for the preview's page size.
    expect(post).toHaveBeenLastCalledWith("/connectors/conn-1/sample", { limit: 3 });
  });

  it("asks for the full walk only when the switch is on, and says when it fell short", async () => {
    // doc/411 T10: a shallow preview cannot count a deletion. The switch is how the
    // operator asks for the count that can, and `truncated` is how the answer admits
    // it still did not reach the end.
    post.mockResolvedValue(envelope({ added: 0, changed: 0, deleted: 4, skipped: 0, entries: [], truncated: true }));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    const toggle = screen.getByTestId("connector-preview-full") as HTMLInputElement;
    expect(toggle.checked).toBe(false);

    await userEvent.click(screen.getByTestId("connector-preview-run"));
    expect(post).toHaveBeenLastCalledWith("/connectors/conn-1/preview", { full: false });

    await userEvent.click(toggle);
    await userEvent.click(screen.getByTestId("connector-preview-run"));
    expect(post).toHaveBeenLastCalledWith("/connectors/conn-1/preview", { full: true });

    expect(await screen.findByTestId("connector-preview-truncated")).toHaveTextContent(
      "connectors.preview_panel.truncated",
    );
  });

  it("marks the table whose walk stopped before the end", async () => {
    post.mockResolvedValueOnce(
      envelope({
        added: 1,
        changed: 0,
        deleted: 0,
        skipped: 0,
        entries: [{ key: "public.orders", kind: "record", change: "added" }],
        tables: [{ table: "public.orders", status: "ok", added: 1, partial: true }],
      }),
    );

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));

    const table = await screen.findByTestId("connector-preview-table");
    expect(table.textContent).toContain("connectors.preview_panel.table_partial");
  });

  it("says a sampled source is empty when there is nothing to read", async () => {
    post.mockResolvedValueOnce(envelope(previewBody)).mockResolvedValueOnce(envelope({ items: [], read: 0, failed: 0 }));

    render(<ConnectorPreviewPanel connectorId="conn-1" />);
    await userEvent.click(screen.getByTestId("connector-preview-run"));
    await waitFor(() => expect(screen.getByTestId("connector-sample-run")).toBeInTheDocument());
    await userEvent.click(screen.getByTestId("connector-sample-run"));

    expect(await screen.findByTestId("connector-sample-empty")).toHaveTextContent("connectors.sample.empty");
  });
});

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api, ApiError } from "@/lib/api";
import { ConnectorTablesPanel } from "./ConnectorTablesPanel";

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

const get = vi.mocked(api.get);
const post = vi.mocked(api.post);

const envelope = <T,>(data: T) => ({ data: { code: 0, data } });

describe("ConnectorTablesPanel", () => {
  beforeEach(() => {
    get.mockReset();
    post.mockReset();
  });

  it("draws the three columns from one read", async () => {
    get.mockResolvedValueOnce(
      envelope({
        items: [
          {
            name: "public.orders",
            kind: "table",
            estimated_rows: 1200,
            primary_key: ["id"],
            columns: [{ name: "id", data_type: "text" }],
            configured: true,
            drift: "none",
            docs: 3,
            last_run: { table: "public.orders", status: "ok", added: 2 },
          },
          {
            name: "public.customers",
            kind: "table",
            configured: false,
            drift: "none",
            docs: 0,
          },
        ],
        missing: [{ table: "public.invoices", docs: 1 }],
        pending_new: ["public.customers"],
      }),
    );

    render(<ConnectorTablesPanel connectorId="conn-1" />);

    // doc/410 §8.4: three questions, three columns — what is published, what could be,
    // and what the binding still points at after the source dropped it.
    expect(await screen.findByText("public.orders")).toBeInTheDocument();
    expect(document.querySelector('[data-configured-table="public.orders"]')).not.toBeNull();
    expect(document.querySelector('[data-configured-table="public.customers"]')).toBeNull();
    expect(document.querySelector('[data-pending-table="public.customers"]')).not.toBeNull();
    expect(document.querySelector('[data-missing-table="public.invoices"]')).not.toBeNull();
    // The document count is the number that makes each row worth a decision.
    expect(document.querySelector('[data-table-docs="public.orders"]')?.textContent).toBe("3");
    expect(screen.getByText('connectors.tables.missing_docs:{"count":1}')).toBeInTheDocument();
    // Per-table run verdict rides along, so "gone" and "failed last time" stay apart.
    expect(screen.getByText("connectors.tables.status_ok")).toBeInTheDocument();
  });

  it("says a column is empty rather than rendering a blank box", async () => {
    get.mockResolvedValueOnce(
      envelope({
        items: [
          {
            name: "public.orders",
            kind: "table",
            configured: true,
            drift: "none",
            docs: 0,
          },
        ],
        missing: [],
        pending_new: [],
      }),
    );

    render(<ConnectorTablesPanel connectorId="conn-1" />);

    expect(await screen.findByText("connectors.tables.pending_empty")).toBeInTheDocument();
    expect(screen.getByText("connectors.tables.missing_empty")).toBeInTheDocument();
    expect(screen.queryByText("connectors.tables.configured_empty")).toBeNull();
  });

  it("stays out of the page when the provider has no tables to list", async () => {
    // 40333 is the server saying "this source has no tables" (doc/409 T06), not a
    // failure of this page: a REST connector's detail page simply has no such section.
    get.mockRejectedValueOnce(new ApiError(400, 40333, "provider has no discovery"));
    const { container } = render(<ConnectorTablesPanel connectorId="conn-1" />);

    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it("surfaces any other failure with a retry", async () => {
    get.mockRejectedValueOnce(new ApiError(502, 40332, "source unreachable"));

    render(<ConnectorTablesPanel connectorId="conn-1" />);

    expect(await screen.findByRole("alert")).toHaveTextContent("source unreachable");
    expect(screen.getByRole("button", { name: "connectors.tables.refresh" })).toBeEnabled();
  });

  it("opens the adoption dialog from the pending column", async () => {
    get.mockResolvedValueOnce(
      envelope({
        items: [{ name: "customers", kind: "table", configured: false, drift: "none", docs: 0 }],
        missing: [],
        pending_new: ["customers"],
      }),
    );
    // The dialog reads one table's suggestion from the binding itself (doc/410 §8.2).
    get.mockResolvedValueOnce(envelope({ tables: [] }));

    render(<ConnectorTablesPanel connectorId="conn-1" />);
    await userEvent.click((await screen.findByText("connectors.tables.adopt")) as HTMLElement);

    await waitFor(() => expect(document.querySelector('[data-adopt-dialog="customers"]')).not.toBeNull());
    expect(get).toHaveBeenLastCalledWith("/connectors/conn-1/tables/suggest", { params: { table: "customers" } });
  });

  it("opens the retire dialog from the gone column with the table it names", async () => {
    get.mockResolvedValueOnce(
      envelope({ items: [], missing: [{ table: "invoices", docs: 2 }], pending_new: [] }),
    );
    get.mockResolvedValueOnce(
      envelope({
        tables: [{ table: "invoices", documents: 2, missing: true }],
        live_documents: 40,
        documents: 2,
        mass_removal_required: false,
      }),
    );

    render(<ConnectorTablesPanel connectorId="conn-1" />);
    await userEvent.click((await screen.findByText("connectors.tables.retire")) as HTMLElement);

    await waitFor(() => expect(document.querySelector('[data-retire-dialog="invoices"]')).not.toBeNull());
    expect(get).toHaveBeenLastCalledWith("/connectors/conn-1/tables/retire", { params: { table: "invoices" } });
    // The panel is the reader's view; it re-reads after a write rather than patching
    // its own copy, so the columns cannot disagree with the server.
    expect(post).not.toHaveBeenCalled();
  });
});

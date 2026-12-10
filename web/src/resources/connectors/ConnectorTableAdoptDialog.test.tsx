import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api, ApiError } from "@/lib/api";
import { ConnectorTableAdoptDialog } from "./ConnectorTableAdoptDialog";

const t = (key: string, opts?: Record<string, unknown>) =>
  opts ? `${key}:${JSON.stringify(opts)}` : key;
const notify = vi.fn();

vi.mock("ra-core", async (importOriginal) => ({
  ...(await importOriginal<typeof import("ra-core")>()),
  useTranslate: () => t,
  useNotify: () => notify,
}));

vi.mock("@/lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/api")>()),
  api: { get: vi.fn(), post: vi.fn() },
}));

const get = vi.mocked(api.get);
const post = vi.mocked(api.post);

const envelope = <T,>(data: T) => ({ data: { code: 0, data } });

const suggestedMapping = {
  primary_key: ["id"],
  content_columns: ["title"],
  content_all: false,
  timestamp_column: "",
  metadata_columns: [],
  soft_delete_column: "",
  soft_delete_values: [],
  exclude_columns: [],
};

const suggestion = {
  tables: [
    {
      table: "customers",
      kind: "table",
      estimated_rows: 12,
      columns: [
        { name: "id", type: "integer" },
        { name: "title", type: "text" },
      ],
      mapping: suggestedMapping,
      reasons: [],
      status: "ready",
    },
  ],
};

function draw(overrides: Partial<Parameters<typeof ConnectorTableAdoptDialog>[0]> = {}) {
  const onAdopted = vi.fn();
  const onClose = vi.fn();
  render(
    <ConnectorTableAdoptDialog
      connectorId="conn-1"
      table="customers"
      open
      onClose={onClose}
      onAdopted={onAdopted}
      {...overrides}
    />,
  );
  return { onAdopted, onClose };
}

describe("ConnectorTableAdoptDialog", () => {
  beforeEach(() => {
    get.mockReset();
    post.mockReset();
    notify.mockReset();
  });

  it("shows the server's mapping and adopts it with the probe on", async () => {
    // The dialog reads the suggestion from the binding's own spec and credential, so
    // the URL carries the table and nothing else (doc/410 §8.2).
    get.mockResolvedValueOnce(envelope(suggestion));
    post.mockResolvedValueOnce(envelope({ table: "customers", estimated_rows: 12 }));
    const { onAdopted } = draw();

    expect(await screen.findByText("connectors.tables.adopt_title:{\"table\":\"customers\"}")).toBeInTheDocument();
    expect(get).toHaveBeenCalledWith("/connectors/conn-1/tables/suggest", { params: { table: "customers" } });

    await userEvent.click(document.querySelector("[data-adopt-submit]") as HTMLElement);

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post.mock.calls[0][0]).toBe("/connectors/conn-1/tables");
    expect(post.mock.calls[0][1]).toEqual({ table: "customers", mapping: suggestedMapping, probe: true });
    await waitFor(() => expect(onAdopted).toHaveBeenCalledWith({ table: "customers", estimated_rows: 12 }));
    expect(notify).toHaveBeenCalledWith("connectors.tables.adopt_done:{\"table\":\"customers\"}", {
      type: "success",
    });
  });

  it("lets the operator skip the probe, and then says so in the request", async () => {
    // `probe:false` is the caller's word rather than a default: the backend refuses to
    // guess it (handler defaults to true only when the field is absent).
    get.mockResolvedValueOnce(envelope(suggestion));
    post.mockResolvedValueOnce(envelope({ table: "customers" }));
    draw();

    await screen.findByText("connectors.tables.adopt_hint");
    await userEvent.click(document.querySelector("[data-adopt-probe]") as HTMLElement);
    await userEvent.click(document.querySelector("[data-adopt-submit]") as HTMLElement);

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post.mock.calls[0][1]).toMatchObject({ table: "customers", probe: false });
  });

  it("reports a refused adoption and keeps the dialog open", async () => {
    get.mockResolvedValueOnce(envelope(suggestion));
    post.mockRejectedValueOnce(new ApiError(400, 40341, "table customers has no provable identity"));
    const { onAdopted } = draw();

    await screen.findByText("connectors.tables.adopt_hint");
    await userEvent.click(document.querySelector("[data-adopt-submit]") as HTMLElement);

    expect(await screen.findByRole("alert")).toHaveTextContent("table customers has no provable identity");
    expect(onAdopted).not.toHaveBeenCalled();
  });

  it("says the table has no suggestion instead of drawing an empty editor", async () => {
    get.mockResolvedValueOnce(envelope({ tables: [] }));
    draw();

    expect(await screen.findByRole("alert")).toHaveTextContent("connectors.tables.adopt_no_suggestion");
    expect(document.querySelector("[data-adopt-submit]")).toBeDisabled();
  });
});

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api, ApiError } from "@/lib/api";
import { ConnectorTableRetireDialog } from "./ConnectorTableRetireDialog";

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

const smallPreview = {
  tables: [{ table: "invoices", documents: 2, missing: true }],
  live_documents: 40,
  documents: 2,
  mass_removal_required: false,
};

const largePreview = {
  tables: [{ table: "invoices", documents: 30 }],
  live_documents: 40,
  documents: 30,
  mass_removal_required: true,
  refusal: "removing 30 of 40 live documents needs explicit approval",
};

function draw(overrides: Partial<Parameters<typeof ConnectorTableRetireDialog>[0]> = {}) {
  const onRetired = vi.fn();
  const onClose = vi.fn();
  render(
    <ConnectorTableRetireDialog
      connectorId="conn-1"
      table="invoices"
      open
      onClose={onClose}
      onRetired={onRetired}
      {...overrides}
    />,
  );
  return { onRetired, onClose };
}

describe("ConnectorTableRetireDialog", () => {
  beforeEach(() => {
    get.mockReset();
    post.mockReset();
    notify.mockReset();
  });

  it("sizes the removal first and writes without an approval when it is small", async () => {
    get.mockResolvedValueOnce(envelope(smallPreview));
    post.mockResolvedValueOnce(envelope({ tables: ["invoices"], tombstoned: 2, mass_removal_approved: false }));
    const { onRetired } = draw();

    expect(await screen.findByText("connectors.tables.retire_title:{\"table\":\"invoices\"}")).toBeInTheDocument();
    expect(get).toHaveBeenCalledWith("/connectors/conn-1/tables/retire", { params: { table: "invoices" } });
    expect(document.querySelector("[data-retire-documents]")?.textContent).toBe("2");
    expect(document.querySelector("[data-retire-live]")?.textContent).toBe("40");
    // A removal under the threshold asks one question, not two.
    expect(document.querySelector("[data-retire-approve]")).toBeNull();

    await userEvent.click(document.querySelector("[data-retire-submit]") as HTMLElement);

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post.mock.calls[0][0]).toBe("/connectors/conn-1/tables/retire");
    expect(post.mock.calls[0][1]).toEqual({ tables: ["invoices"], mass_removal_approved: false });
    await waitFor(() => expect(onRetired).toHaveBeenCalledWith({ tables: ["invoices"], tombstoned: 2, mass_removal_approved: false }));
    expect(notify).toHaveBeenCalledWith("connectors.tables.retire_done:{\"table\":\"invoices\",\"count\":2}", {
      type: "success",
    });
  });

  it("demands the second word for a mass removal, and only then sends it", async () => {
    // The checkbox appears because the preview says the server would refuse the write
    // without it — the same rule runs on both sides (doc/410 §3.4).
    get.mockResolvedValueOnce(envelope(largePreview));
    post.mockResolvedValueOnce(envelope({ tables: ["invoices"], tombstoned: 30, mass_removal_approved: true }));
    draw();

    await screen.findByText("connectors.tables.retire_hint");
    expect(document.querySelector("[data-retire-refusal]")?.textContent).toBe(
      "removing 30 of 40 live documents needs explicit approval",
    );
    const submit = document.querySelector("[data-retire-submit]") as HTMLButtonElement;
    expect(submit).toBeDisabled();

    await userEvent.click(document.querySelector("[data-retire-approve]") as HTMLElement);
    await waitFor(() => expect(submit).toBeEnabled());
    await userEvent.click(submit);

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post.mock.calls[0][1]).toEqual({ tables: ["invoices"], mass_removal_approved: true });
  });

  it("shows a refusal from the write itself and re-reads the preview", async () => {
    // The dataset can grow between the preview and the click, so the write re-runs the
    // rule: a 409 here is an answer about the current numbers, not a bug in the dialog.
    get.mockResolvedValueOnce(envelope(smallPreview)).mockResolvedValueOnce(envelope(largePreview));
    post.mockRejectedValueOnce(new ApiError(409, 41173, "mass removal needs approval"));
    const { onRetired } = draw();

    await screen.findByText("connectors.tables.retire_hint");
    await userEvent.click(document.querySelector("[data-retire-submit]") as HTMLElement);

    // The mapped sentence, not the server's raw English: 41173 already has a human
    // reading on this side, and the dialog shows the one the operator can act on.
    expect(await screen.findByRole("alert")).toHaveTextContent("已拒绝执行");
    expect(onRetired).not.toHaveBeenCalled();
    await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    // The re-read is what tells the operator the numbers changed under them.
    await waitFor(() => expect(document.querySelector("[data-retire-approve]")).not.toBeNull());
  });
});

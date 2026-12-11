import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "@/lib/api";
import { ConnectorDeleteDialog } from "./ConnectorDeleteDialog";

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
  api: { delete: vi.fn() },
}));

vi.mock("@/lib/approval-hold", () => ({
  approvalHoldFromResponse: () => false,
}));

const del = vi.mocked(api.delete);

function draw(overrides: Partial<Parameters<typeof ConnectorDeleteDialog>[0]> = {}) {
  const onClose = vi.fn();
  const onDeleted = vi.fn();
  const view = render(
    <ConnectorDeleteDialog
      open
      connectorId="conn-1"
      connectorName="erp-nightly"
      onClose={onClose}
      onDeleted={onDeleted}
      {...overrides}
    />,
  );
  return { onClose, onDeleted, view };
}

const withdrawBox = () => document.querySelector("[data-delete-withdraw]") as HTMLElement | null;

describe("ConnectorDeleteDialog", () => {
  beforeEach(() => {
    del.mockReset();
    notify.mockReset();
    del.mockResolvedValue({ data: { code: 0, data: { ok: true } } } as never);
  });

  // The default is the whole point of the dialog: a delete that silently unpublishes
  // verified material is the surprising one, so the unticked path must keep the
  // documents and say so in the message the operator reads.
  it("keeps the documents when the box is left alone", async () => {
    const { onDeleted, onClose } = draw();

    expect(
      screen.getByText('connectors.delete_message:{"name":"erp-nightly"}'),
    ).toBeInTheDocument();
    expect(withdrawBox()?.getAttribute("data-state")).toBe("unchecked");
    expect(screen.getByText("connectors.delete_withdraw")).toBeInTheDocument();

    await userEvent.click(screen.getByText("connectors.delete"));

    await waitFor(() => expect(del).toHaveBeenCalledTimes(1));
    expect(del.mock.calls[0][0]).toBe("/connectors/conn-1");
    expect(del.mock.calls[0][1]).toEqual({ params: {} });
    await waitFor(() => expect(onDeleted).toHaveBeenCalledTimes(1));
    expect(onClose).toHaveBeenCalled();
    expect(notify).toHaveBeenCalledWith("connectors.deleted", { type: "success" });
  });

  it("asks the server to take them down when the box is ticked", async () => {
    const { onDeleted } = draw();

    await userEvent.click(withdrawBox() as HTMLElement);
    await waitFor(() => expect(withdrawBox()?.getAttribute("data-state")).toBe("checked"));
    await userEvent.click(screen.getByText("connectors.delete"));

    await waitFor(() => expect(del).toHaveBeenCalledTimes(1));
    expect(del.mock.calls[0][1]).toEqual({ params: { withdraw_documents: true } });
    expect(onDeleted).toHaveBeenCalledTimes(1);
  });

  // A tick is a decision about one delete. Remembering it would turn the next delete
  // into the one nobody agreed to.
  it("forgets the tick when it is reopened", async () => {
    const { view } = draw();
    await userEvent.click(withdrawBox() as HTMLElement);
    view.rerender(
      <ConnectorDeleteDialog
        open={false}
        connectorId="conn-1"
        connectorName="erp-nightly"
        onClose={() => undefined}
        onDeleted={() => undefined}
      />,
    );
    view.rerender(
      <ConnectorDeleteDialog
        open
        connectorId="conn-1"
        connectorName="erp-nightly"
        onClose={() => undefined}
        onDeleted={() => undefined}
      />,
    );
    await waitFor(() => expect(withdrawBox()?.getAttribute("data-state")).toBe("unchecked"));
  });
});

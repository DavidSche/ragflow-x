import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "@/lib/api";
import { ConnectorRekeyBanner, type ConnectorRekeyPreview } from "./ConnectorRekeyBanner";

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

const preview: ConnectorRekeyPreview = {
  needs_rekey: true,
  required: true,
  from_prefix: "postgresql:rgx_src:",
  to_prefix: "postgresql:rgx_src:public.kb_sop_articles:",
  tables: ["kb_sop_articles"],
  will_tombstone: 10,
  will_publish: 10,
  estimated_unsearchable_seconds: 42,
  sample: [{ from: "postgresql:rgx_src:id=SOP-0001.md", to: "postgresql:rgx_src:public.kb_sop_articles:kb_sop_articles__id=SOP-0001.md" }],
};

describe("ConnectorRekeyBanner", () => {
  beforeEach(() => {
    get.mockReset();
    post.mockReset();
    notify.mockReset();
  });

  it("renders nothing when no document still lives under the old identity", async () => {
    get.mockResolvedValueOnce(envelope({ ...preview, needs_rekey: false, will_tombstone: 0 }));
    const { container } = render(<ConnectorRekeyBanner connectorId="conn-1" canManage />);

    await waitFor(() => expect(get).toHaveBeenCalledWith("/connectors/conn-1/rekey"));
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });

  it("counts the documents before asking, and confirms from inside the preview", async () => {
    get.mockResolvedValueOnce(envelope(preview));
    post.mockResolvedValueOnce(envelope({ ...preview, required: false, approved_at: "2026-12-10T00:00:00Z" }));

    render(<ConnectorRekeyBanner connectorId="conn-1" canManage />);

    // doc/410 §4.3: `required` is the block, `needs_rekey` the fact. A v2 binding that
    // was never approved cannot run, and the banner has to say so on its own.
    const banner = await screen.findByLabelText("connectors.rekey.title");
    expect(banner.getAttribute("data-rekey-banner")).toBe("required");
    expect(screen.getByText("connectors.rekey.blocking")).toBeInTheDocument();
    expect(screen.getByText('connectors.rekey.summary:{"count":10}')).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "connectors.rekey.preview" }));

    expect(await screen.findByText("connectors.rekey.dialog_title")).toBeInTheDocument();
    expect(document.querySelector('[data-rekey-field="will_tombstone"]')?.textContent).toBe("10");
    expect(document.querySelector('[data-rekey-field="will_publish"]')?.textContent).toBe("10");
    expect(document.querySelector('[data-rekey-field="unsearchable"]')?.textContent).toBe("42");
    // The sample is the part that makes the change concrete: same row, different name.
    // A sample renders as one old key and one new key side by side; the arrow is a text
    // node of its own, so the pair is asserted through its own attribute.
    const sample = document.querySelector('[data-rekey-sample="postgresql:rgx_src:id=SOP-0001.md"]');
    expect(sample?.textContent).toContain("kb_sop_articles__id=SOP-0001.md");

    await userEvent.click(screen.getByRole("button", { name: "connectors.rekey.confirm" }));

    // The body is mandatory (doc/410 §4.3): a confirmation a client can omit is one it
    // can send by accident, and this one retires documents.
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/connectors/conn-1/rekey", { confirm: true }),
    );
    expect(notify).toHaveBeenCalledWith("connectors.rekey.confirmed", { type: "success" });
    // Approval is permission, not accomplishment: the banner stays until a run retires
    // the old keys, so it says "approved, waiting for a run" instead of disappearing.
    expect(await screen.findByText("connectors.rekey.approved")).toBeInTheDocument();
    expect(screen.getByText("connectors.rekey.pending_run")).toBeInTheDocument();
  });

  it("offers the upgrade without blocking a v1 binding", async () => {
    get.mockResolvedValueOnce(envelope({ ...preview, required: false }));

    render(<ConnectorRekeyBanner connectorId="conn-1" canManage />);

    const banner = await screen.findByLabelText("connectors.rekey.title");
    expect(banner.getAttribute("data-rekey-banner")).toBe("optional");
    expect(screen.getByText("connectors.rekey.optional")).toBeInTheDocument();
  });

  it("shows the numbers to a reader who cannot approve them", async () => {
    get.mockResolvedValueOnce(envelope(preview));

    render(<ConnectorRekeyBanner connectorId="conn-1" canManage={false} />);

    expect(await screen.findByText('connectors.rekey.summary:{"count":10}')).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "connectors.rekey.preview" })).toBeNull();
  });
});

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { translateFor } from "../../test/translate";
import { EgressClassPanel } from "./EgressClassPanel";
import { SensitivityRoutingPolicyList } from "./SensitivityRoutingPolicyList";

const access = vi.hoisted(() => ({
  routingRead: true,
  routingManage: true,
  providerRead: true,
  providerManage: true,
}));
const notify = vi.hoisted(() => vi.fn());
const tZh = translateFor("zh");

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => notify,
  useCanAccess: ({ resource, action }: { resource: string; action?: string }) => ({
    canAccess:
      resource === "sensitivity-routing" && action === "read"
        ? access.routingRead
        : resource === "sensitivity-routing" && action === "manage"
          ? access.routingManage
          : resource === "model-provider" && action === "read"
            ? access.providerRead
            : resource === "model-provider" && action === "manage"
              ? access.providerManage
              : false,
  }),
}));

const apiGet = vi.fn();
const apiPost = vi.fn();
const apiPut = vi.fn();
const apiDelete = vi.fn();

vi.mock("../../lib/api", () => ({
  api: {
    get: (...args: unknown[]) => apiGet(...args),
    post: (...args: unknown[]) => apiPost(...args),
    put: (...args: unknown[]) => apiPut(...args),
    delete: (...args: unknown[]) => apiDelete(...args),
  },
  unwrap: async (promise: Promise<{ data: { data: unknown } }>) => (await promise).data.data,
  ApiError: class ApiError extends Error {
    displayMessage: string;
    constructor(message: string) {
      super(message);
      this.displayMessage = message;
    }
  },
}));

vi.mock("@/components/ConfirmDialog", () => ({
  ConfirmDialog: ({ open, onConfirm, confirmLabel }: any) =>
    open ? (
      <button type="button" data-testid="confirm-delete" onClick={onConfirm}>
        {confirmLabel}
      </button>
    ) : null,
}));

vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: any) => (open ? <div>{children}</div> : null),
  DialogContent: ({ children }: any) => <div>{children}</div>,
  DialogHeader: ({ children }: any) => <div>{children}</div>,
  DialogTitle: ({ children }: any) => <div>{children}</div>,
}));

const envelope = <T,>(data: T) => Promise.resolve({ data: { code: 0, data } });

const policy = (overrides: Record<string, unknown> = {}) => ({
  id: "pol-1",
  tenant_id: "t-1",
  sensitivity: "restricted",
  model_alias: "local-chat",
  max_top_k: 4,
  max_top_n: 2,
  min_similarity_threshold: 0.6,
  enabled: true,
  created_by: "u-1",
  created_at: "2027-01-03T00:00:00Z",
  updated_at: "2027-01-03T00:00:00Z",
  ...overrides,
});

describe("<SensitivityRoutingPolicyList />", () => {
  beforeEach(() => {
    apiGet.mockReset();
    apiPost.mockReset();
    apiPut.mockReset();
    apiDelete.mockReset();
    notify.mockReset();
    access.routingRead = true;
    access.routingManage = true;
    access.providerRead = true;
    access.providerManage = true;
  });

  it("issues no request and shows forbidden without sensitivity-routing:read", () => {
    access.routingRead = false;
    render(<SensitivityRoutingPolicyList />);
    expect(screen.getByTestId("sensitivity-routing-policies-forbidden")).toBeTruthy();
    expect(apiGet).not.toHaveBeenCalled();
  });

  it("renders the policy readout with level, alias and caps", async () => {
    apiGet.mockImplementation(() => envelope([policy()]));
    render(<SensitivityRoutingPolicyList />);
    await waitFor(() =>
      expect(screen.getByTestId("sensitivity-routing-policy-restricted")).toBeTruthy(),
    );
    const row = screen.getByTestId("sensitivity-routing-policy-restricted");
    expect(row.textContent).toContain("限制");
    expect(row.textContent).toContain("local-chat");
    expect(row.textContent).toContain("4");
    expect(apiGet).toHaveBeenCalledWith("/sensitivity-routing/policies");
  });

  it("hides write controls without manage", async () => {
    access.routingManage = false;
    apiGet.mockImplementation(() => envelope([policy()]));
    render(<SensitivityRoutingPolicyList />);
    await waitFor(() =>
      expect(screen.getByTestId("sensitivity-routing-policy-restricted")).toBeTruthy(),
    );
    expect(screen.queryByTestId("sensitivity-routing-create-trigger")).toBeNull();
    expect(screen.queryByTestId("sensitivity-routing-toggle-restricted")).toBeNull();
    expect(screen.queryByTestId("sensitivity-routing-edit-restricted")).toBeNull();
  });

  it("validates similarity threshold before posting", async () => {
    apiGet.mockImplementation(() => envelope([]));
    render(<SensitivityRoutingPolicyList />);
    await waitFor(() => expect(screen.getByTestId("sensitivity-routing-empty")).toBeTruthy());
    fireEvent.click(screen.getByTestId("sensitivity-routing-create-trigger"));
    fireEvent.change(screen.getByTestId("sensitivity-routing-similarity"), {
      target: { value: "1.5" },
    });
    fireEvent.click(screen.getByTestId("sensitivity-routing-submit"));
    expect(screen.getByTestId("sensitivity-routing-form-error").textContent).toContain(
      "相似度阈值",
    );
    expect(apiPost).not.toHaveBeenCalled();
  });

  it("upserts with the documented payload, toggles and revokes by sensitivity", async () => {
    apiGet.mockImplementation(() => envelope([policy()]));
    apiPost.mockImplementation(() => envelope(policy({ sensitivity: "internal", id: "pol-2" })));
    apiDelete.mockImplementation(() => envelope({ deleted: true }));
    render(<SensitivityRoutingPolicyList />);
    await waitFor(() =>
      expect(screen.getByTestId("sensitivity-routing-policy-restricted")).toBeTruthy(),
    );

    fireEvent.click(screen.getByTestId("sensitivity-routing-create-trigger"));
    fireEvent.change(screen.getByTestId("sensitivity-routing-level"), {
      target: { value: "internal" },
    });
    fireEvent.change(screen.getByTestId("sensitivity-routing-alias"), {
      target: { value: " internal-chat " },
    });
    fireEvent.change(screen.getByTestId("sensitivity-routing-top-k"), { target: { value: "6" } });
    fireEvent.change(screen.getByTestId("sensitivity-routing-top-n"), { target: { value: "3" } });
    fireEvent.change(screen.getByTestId("sensitivity-routing-similarity"), {
      target: { value: "0.5" },
    });
    fireEvent.click(screen.getByTestId("sensitivity-routing-submit"));
    await waitFor(() => expect(apiPost).toHaveBeenCalledTimes(1));
    expect(apiPost).toHaveBeenLastCalledWith("/sensitivity-routing/policies", {
      sensitivity: "internal",
      model_alias: "internal-chat",
      max_top_k: 6,
      max_top_n: 3,
      min_similarity_threshold: 0.5,
      enabled: true,
    });

    fireEvent.click(screen.getByTestId("sensitivity-routing-toggle-restricted"));
    await waitFor(() => expect(apiPost).toHaveBeenCalledTimes(2));
    expect(apiPost).toHaveBeenLastCalledWith("/sensitivity-routing/policies", {
      sensitivity: "restricted",
      model_alias: "local-chat",
      max_top_k: 4,
      max_top_n: 2,
      min_similarity_threshold: 0.6,
      enabled: false,
    });

    fireEvent.click(screen.getByTestId("sensitivity-routing-delete-restricted"));
    fireEvent.click(screen.getByTestId("confirm-delete"));
    await waitFor(() =>
      expect(apiDelete).toHaveBeenCalledWith("/sensitivity-routing/policies/restricted"),
    );
  });
});

describe("<EgressClassPanel />", () => {
  beforeEach(() => {
    apiGet.mockReset();
    apiPut.mockReset();
    notify.mockReset();
    access.providerRead = true;
    access.providerManage = true;
  });

  it("skips requests without model-provider:read", () => {
    access.providerRead = false;
    const view = render(<EgressClassPanel />);
    expect(view.container.innerHTML).toBe("");
    expect(apiGet).not.toHaveBeenCalled();
  });

  it("hides saves without model-provider:manage", async () => {
    access.providerManage = false;
    apiGet.mockImplementation(() => envelope([{ id: "prov-1", name: "外部模型" }]));
    render(<EgressClassPanel />);
    await waitFor(() => expect(screen.getByTestId("sensitivity-routing-egress-prov-1")).toBeTruthy());
    expect(screen.queryByTestId("sensitivity-routing-egress-save-prov-1")).toBeNull();
    expect(apiGet).toHaveBeenCalledWith("/model-providers");
  });

  it("saves the selected egress class with PUT and shows the returned value", async () => {
    apiGet.mockImplementation(() => envelope([{ id: "prov-1", name: "外部模型" }]));
    apiPut.mockImplementation(() =>
      envelope({ id: "prov-1", name: "外部模型", egress_class: "local" }),
    );
    render(<EgressClassPanel />);
    await waitFor(() => expect(screen.getByTestId("sensitivity-routing-egress-prov-1")).toBeTruthy());
    fireEvent.change(screen.getByTestId("sensitivity-routing-egress-select-prov-1"), {
      target: { value: "local" },
    });
    fireEvent.click(screen.getByTestId("sensitivity-routing-egress-save-prov-1"));
    await waitFor(() =>
      expect(apiPut).toHaveBeenCalledWith("/model-providers/prov-1/egress-class", {
        egress_class: "local",
      }),
    );
    await waitFor(() =>
      expect(screen.getByTestId("sensitivity-routing-egress-prov-1").textContent).toContain(
        "本地（不出域）",
      ),
    );
  });
});

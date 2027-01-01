import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { tZh } from "../../test/translate";
import { KnowledgeChangeWorkbench } from "./KnowledgeChangeWorkbench";

const mocks = vi.hoisted(() => ({
  notify: vi.fn(),
  get: vi.fn(),
  post: vi.fn(),
}));

const access = vi.hoisted(() => ({
  lifecycleManage: true,
  logicalDocumentExecute: true,
  role: "tenant_admin",
}));

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => mocks.notify,
  useGetIdentity: () => ({ data: { role: access.role } }),
  useCanAccess: ({ resource, action }: { resource?: string; action?: string }) => ({
    canAccess:
      resource === "knowledge-lifecycle" && action === "manage" ? access.lifecycleManage
        : resource === "logical-document" && action === "execute" ? access.logicalDocumentExecute
          : false,
  }),
}));

vi.mock("../../lib/api", () => ({
  api: {
    get: mocks.get,
    post: mocks.post,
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

const changeCase = {
  id: "case-1",
  asset_type: "dataset",
  asset_id: "ds-1",
  change_type: "update",
  state: "validation_pending",
  close_reason: null,
  impact_level: "high",
  impact_index_status: "complete",
  impact_index_reasons_json: "[]",
  validation_decision: "",
  validation_coverage: "no_eval_coverage",
  validation_run_id: "",
  approval_id: "",
  publish_attempt_id: "",
  last_error: "",
  attempt_count: 0,
  row_version: 1,
  updated_at: "2027-01-01T00:00:00Z",
  risk_accepted_by: null,
  risk_accepted_at: null,
  risk_acceptance_reason: null,
};

function mockCases(state = "validation_pending") {
  const item = { ...changeCase, state };
  mocks.get.mockImplementation((path: string) => {
    if (path.startsWith("/knowledge-ops/change-cases?")) {
      return Promise.resolve({ data: { data: { items: [item], total: 1, page: 1, page_size: 50 } } });
    }
    return Promise.resolve({ data: { data: { case: item, impact_items: [] } } });
  });
}

describe("KnowledgeChangeWorkbench risk acceptance", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    access.lifecycleManage = true;
    access.logicalDocumentExecute = true;
    access.role = "tenant_admin";
    mockCases();
    mocks.post.mockResolvedValue({ data: { data: {} } });
  });

  it("submits a required risk acceptance reason from the expert view", async () => {
    const user = userEvent.setup();
    render(<KnowledgeChangeWorkbench />);

    const expert = await screen.findByRole("button", { name: tZh("assetGovernance.change_expert_view") });
    await user.click(expert);
    await screen.findByTestId("knowledge-change-expert");

    await user.type(screen.getByLabelText(tZh("assetGovernance.change_reason")), "缺少评估集，接受本次风险");
    await user.click(screen.getByRole("button", { name: tZh("assetGovernance.change_action_accept_risk") }));

    await waitFor(() => {
      expect(mocks.post).toHaveBeenCalledWith(
        "/knowledge-ops/change-cases/case-1/risk-acceptance",
        { expected_row_version: 1, reason: "缺少评估集，接受本次风险" },
      );
    });
  });

  it("hides primary and expert write actions without knowledge-lifecycle manage", async () => {
    access.lifecycleManage = false;
    const user = userEvent.setup();
    render(<KnowledgeChangeWorkbench />);

    const expert = await screen.findByRole("button", { name: tZh("assetGovernance.change_expert_view") });
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_retry_validation") })).not.toBeInTheDocument();

    await user.click(expert);
    await screen.findByTestId("knowledge-change-expert");
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_accept_risk") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_cancel") })).not.toBeInTheDocument();
  });

  it("gates publish on logical-document execute", async () => {
    mockCases("publish_pending");
    access.logicalDocumentExecute = false;
    const { rerender } = render(<KnowledgeChangeWorkbench />);
    await screen.findByRole("button", { name: tZh("assetGovernance.change_expert_view") });

    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_publish") })).not.toBeInTheDocument();

    access.logicalDocumentExecute = true;
    rerender(<KnowledgeChangeWorkbench />);
    expect(await screen.findByRole("button", { name: tZh("assetGovernance.change_action_publish") })).toBeInTheDocument();
  });

  it("hides risk acceptance for platform admin even with lifecycle manage", async () => {
    access.role = "platform_admin";
    const user = userEvent.setup();
    render(<KnowledgeChangeWorkbench />);

    const expert = await screen.findByRole("button", { name: tZh("assetGovernance.change_expert_view") });
    await user.click(expert);
    await screen.findByTestId("knowledge-change-expert");

    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_accept_risk") })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.change_action_cancel") })).toBeInTheDocument();
  });

  it("hides cleanup retry without knowledge-lifecycle manage", async () => {
    mockCases("retirement_pending");
    access.lifecycleManage = false;
    const user = userEvent.setup();
    const { rerender } = render(<KnowledgeChangeWorkbench />);

    const expert = await screen.findByRole("button", { name: tZh("assetGovernance.change_expert_view") });
    await user.click(expert);
    await screen.findByTestId("knowledge-change-expert");
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.change_action_retry_cleanup") })).not.toBeInTheDocument();

    access.lifecycleManage = true;
    rerender(<KnowledgeChangeWorkbench />);
    expect(await screen.findByRole("button", { name: tZh("assetGovernance.change_action_retry_cleanup") })).toBeInTheDocument();
  });
});

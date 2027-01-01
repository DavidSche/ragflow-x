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

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => mocks.notify,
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

describe("KnowledgeChangeWorkbench risk acceptance", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.get.mockImplementation((path: string) => {
      if (path.startsWith("/knowledge-ops/change-cases?")) {
        return Promise.resolve({ data: { data: { items: [changeCase], total: 1, page: 1, page_size: 50 } } });
      }
      return Promise.resolve({ data: { data: { case: changeCase, impact_items: [] } } });
    });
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
});

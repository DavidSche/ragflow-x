import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { tZh } from "../../test/translate";
import { AssetGovernanceBoard } from "./index";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  notify: vi.fn(),
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  del: vi.fn(),
  getList: vi.fn(),
}));

const access = vi.hoisted(() => ({
  templateManage: true,
  evalManage: true,
  promptManage: true,
  lifecycleManage: true,
  releaseManage: true,
  copyAcrossWorkspaces: true,
  chatManage: true,
}));

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => mocks.notify,
  useNavigate: () => mocks.navigate,
  useGetIdentity: () => ({ data: { role: "admin" } }),
  useGetList: (resource: string, params: unknown) => {
    const result = mocks.getList(resource, params);
    return result ?? { data: [] };
  },
  useCanAccess: ({ resource, action }: { resource?: string; action?: string }) => {
    const canAccess =
      resource === "scenario-template" && action === "manage" ? access.templateManage
        : resource === "eval-set" && action === "manage" ? access.evalManage
          : resource === "prompt-policy" && action === "manage" ? access.promptManage
            : resource === "knowledge-lifecycle" && action === "manage" ? access.lifecycleManage
              : resource === "release-governance" && action === "manage" ? access.releaseManage
                : resource === "tenant" && action === "governance.manage" ? access.copyAcrossWorkspaces
                  : resource === "chat" && action === "manage" ? access.chatManage
                    : false;
    return { canAccess };
  },
}));

vi.mock("../../lib/api", () => ({
  api: {
    get: mocks.get,
    post: mocks.post,
    put: mocks.put,
    delete: mocks.del,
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

vi.mock("./KnowledgeHealthCards", () => ({ KnowledgeHealthCards: () => null }));
vi.mock("./KnowledgeChangeWorkbench", () => ({ KnowledgeChangeWorkbench: () => null }));
vi.mock("./KnowledgeQualityPanel", () => ({ KnowledgeQualityPanel: () => null }));

vi.mock("@/components/ui/card", () => ({
  Card: ({ children }: any) => <div>{children}</div>,
  CardContent: ({ children }: any) => <div>{children}</div>,
  CardHeader: ({ children }: any) => <div>{children}</div>,
  CardTitle: ({ children }: any) => <div>{children}</div>,
}));
vi.mock("@/components/ui/button", () => ({
  Button: ({ children, onClick, disabled, ...props }: any) => (
    <button type="button" onClick={onClick} disabled={disabled} {...props}>
      {children}
    </button>
  ),
}));
vi.mock("@/components/ui/input", () => ({
  Input: (props: any) => <input {...props} />,
}));
vi.mock("@/components/ui/label", () => ({
  Label: ({ children }: any) => <label>{children}</label>,
}));
vi.mock("@/components/ui/checkbox", () => ({
  Checkbox: ({ checked, onCheckedChange, ...props }: any) => (
    <button
      type="button"
      role="checkbox"
      aria-checked={checked ? "true" : "false"}
      onClick={() => onCheckedChange?.(!checked)}
      {...props}
    />
  ),
}));
vi.mock("@/components/ui/skeleton", () => ({
  Skeleton: () => <div />,
}));
vi.mock("@/components/ui/textarea", () => ({
  Textarea: (props: any) => <textarea {...props} />,
}));
vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: any) => (open ? <div data-testid="dialog">{children}</div> : null),
  DialogContent: ({ children }: any) => <div>{children}</div>,
  DialogHeader: ({ children }: any) => <div>{children}</div>,
  DialogTitle: ({ children }: any) => <h2>{children}</h2>,
}));
vi.mock("@/components/ui/tabs", () => ({
  Tabs: ({ children }: any) => <div>{children}</div>,
  TabsList: ({ children }: any) => <div>{children}</div>,
  TabsTrigger: ({ children }: any) => <button type="button">{children}</button>,
  TabsContent: ({ children }: any) => <div>{children}</div>,
}));

const templateAsset = {
  id: "asset-1",
  key: "enterprise-qa",
  name: "企业知识问答",
  app_types: "chat,search",
  description: "企业知识问答模板",
  latest_version: 2,
  source: "builtin",
  status: "published",
  payload_json: "{}",
};

const lifecycleDataset = {
  id: "ds-1",
  name: "制度文件",
  owner_id: "",
  owner_team_id: "",
  source_type: "manual",
  business_domain: "",
  sensitivity: "internal",
  review_status: "none",
  quality_score: 80,
  lifecycle_status: "current",
};

const promptPolicy = {
  id: "policy-1",
  scope: "tenant",
  object_id: "",
  version: 1,
  active: false,
  preset_id: "",
  profile_id: "",
  payload: "{}",
  created_at: "2027-01-01T00:00:00Z",
};

const evalSet = {
  id: "eval-1",
  name: "冒烟评测集",
  app_type: "chat",
  item_count: 1,
  status: "active",
};

const draftEvalCase = {
  id: "case-eval-1",
  question: "报销流程是什么",
  expected_answer: "",
  expected_keywords: "",
  expected_citation_doc_ids: "",
  source: "manual",
  status: "draft",
  binding_status: "unbound",
};

function apiResponses() {
  return {
    "/scenario-template-assets?page=1&page_size=100": { items: [templateAsset], total: 1 },
    "/prompt-policies?page=1&page_size=100": { items: [], total: 0 },
    "/knowledge-lifecycle": [],
    "/eval-sets?page=1&page_size=100": { items: [], total: 0 },
    "/knowledge-lifecycle/health": {
      as_of: "2026-12-21T00:00:00Z",
      total_datasets: 0,
      tiles: [],
    },
    "/knowledge-lifecycle/asset-map": [],
  };
}

function mockApi(overrides: Record<string, unknown> = {}) {
  const responses: Record<string, unknown> = { ...apiResponses(), ...overrides };
  mocks.get.mockImplementation((url: string) =>
    Promise.resolve({ data: { code: 0, data: responses[url] ?? [] } }),
  );
}

describe("AssetGovernanceBoard", () => {
  beforeEach(() => {
    mocks.navigate.mockReset();
    mocks.notify.mockReset();
    mocks.post.mockReset();
    mocks.put.mockReset();
    mocks.del.mockReset();
    mocks.get.mockReset();
    mocks.getList.mockReset();
    mocks.getList.mockReturnValue({ data: [] });
    access.templateManage = true;
    access.evalManage = true;
    access.promptManage = true;
    access.lifecycleManage = true;
    access.releaseManage = true;
    access.copyAcrossWorkspaces = true;
    access.chatManage = true;
    mockApi();
  });

  it("sends the list action to the scenario wizard with the template preselected", async () => {
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);

    const button = await screen.findByRole("button", {
      name: tZh("release_governance.create_chat_from_template"),
    });
    await user.click(button);

    expect(mocks.navigate).toHaveBeenCalledWith("/scenario-templates?template_id=asset-1");
    expect(mocks.post).not.toHaveBeenCalled();
  });

  it("renders labelled fields when editing a new template version", async () => {
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);

    await user.click(
      await screen.findByRole("button", { name: tZh("assetGovernance.new_version") }),
    );

    const dialog = screen.getByTestId("dialog");
    expect(within(dialog).getByText(tZh("assetGovernance.save_template_version"))).toBeInTheDocument();
    expect(within(dialog).getByText(tZh("assetGovernance.template_name_label"))).toBeInTheDocument();
    expect(within(dialog).getByText(tZh("assetGovernance.template_payload_label"))).toBeInTheDocument();
    expect(within(dialog).getByRole("checkbox", { name: tZh("assetGovernance.app_type_chat") })).toHaveAttribute("aria-checked", "true");
    expect(within(dialog).getByRole("checkbox", { name: tZh("assetGovernance.app_type_search") })).toHaveAttribute("aria-checked", "true");
    expect(within(dialog).getByRole("checkbox", { name: tZh("assetGovernance.app_type_agent") })).toHaveAttribute("aria-checked", "false");
    await waitFor(() => {
      expect(mocks.get).toHaveBeenCalled();
    });
  });

  it("uses friendly defaults, multi-select app types and validates template JSON before save", async () => {
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");

    await user.click(await screen.findByRole("button", { name: tZh("assetGovernance.create_template") }));
    const dialog = screen.getByTestId("dialog");
    const save = within(dialog).getByRole("button", { name: tZh("assetGovernance.save") });

    expect(within(dialog).getByRole("checkbox", { name: tZh("assetGovernance.app_type_chat") })).toHaveAttribute("aria-checked", "true");
    expect(within(dialog).getByRole("combobox", { name: tZh("assetGovernance.template_status_label") })).toHaveValue("draft");
    expect(within(dialog).getByText(tZh("assetGovernance.json_valid"))).toBeInTheDocument();
    expect(save).toBeDisabled();

    fireEvent.change(document.getElementById("template-key")!, { target: { value: "qa-template" } });
    fireEvent.change(document.getElementById("template-name")!, { target: { value: "问答模板" } });
    await user.click(within(dialog).getByRole("checkbox", { name: tZh("assetGovernance.app_type_search") }));

    fireEvent.change(document.getElementById("template-payload")!, { target: { value: '{"description": "broken"' } });
    expect(within(dialog).getByRole("alert")).toHaveTextContent(tZh("assetGovernance.json_invalid_line", { line: 1 }));
    expect(save).toBeDisabled();

    fireEvent.change(document.getElementById("template-payload")!, { target: { value: '{"description":"ok"}' } });
    expect(within(dialog).getByText(tZh("assetGovernance.json_valid"))).toBeInTheDocument();
    expect(save).not.toBeDisabled();

    mocks.post.mockResolvedValue({ data: { code: 0, data: {} } });
    await user.click(save);
    await waitFor(() => expect(mocks.post).toHaveBeenCalledWith(
      "/scenario-template-assets",
      expect.objectContaining({
        key: "qa-template",
        name: "问答模板",
        app_types: ["chat", "search"],
        status: "draft",
        payload: { description: "ok" },
      }),
    ));
  });

  it("defaults prompt policy and eval set fields and blocks invalid JSON", async () => {
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");

    expect(screen.getByRole("combobox", { name: tZh("assetGovernance.scope") })).toHaveValue("tenant");
    expect(screen.getByRole("combobox", { name: tZh("assetGovernance.parameter_profile") })).toHaveValue("balanced");
    const policyPayload = document.getElementById("policy-payload") as HTMLTextAreaElement;
    expect(JSON.parse(policyPayload.value)).toEqual({ system: "", prologue: "", empty_response: "" });
    const policySave = screen.getByRole("button", { name: tZh("assetGovernance.save_new_version") });
    expect(policySave).not.toBeDisabled();

    fireEvent.change(policyPayload, { target: { value: "[1,2]" } });
    expect(await screen.findByText(tZh("assetGovernance.json_object_required"))).toBeInTheDocument();
    expect(policySave).toBeDisabled();

    expect(screen.getByRole("combobox", { name: tZh("assetGovernance.eval_app_type_label") })).toHaveValue("chat");
    const evalCases = document.getElementById("eval-cases") as HTMLTextAreaElement;
    expect(evalCases.value).toContain("报销流程是什么");
    fireEvent.change(document.getElementById("eval-name")!, { target: { value: "冒烟评测集" } });
    expect(screen.getByRole("button", { name: tZh("assetGovernance.create") })).not.toBeDisabled();
  });

  it("skips the tenant list when cross-workspace template copy is unavailable", async () => {
    access.copyAcrossWorkspaces = false;
    const first = render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");
    expect(mocks.getList.mock.calls.map(([resource]) => resource)).not.toContain("tenants");
    expect(screen.queryByLabelText(tZh("assetGovernance.target_workspace"))).not.toBeInTheDocument();
    first.unmount();

    mocks.getList.mockClear();
    access.copyAcrossWorkspaces = true;
    access.templateManage = false;
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");
    expect(mocks.getList.mock.calls.map(([resource]) => resource)).not.toContain("tenants");
    expect(screen.queryByLabelText(tZh("assetGovernance.target_workspace"))).not.toBeInTheDocument();
  });

  it("loads the tenant list only when template copy controls are available", async () => {
    mocks.getList.mockImplementation((resource: string) =>
      resource === "tenants"
        ? { data: [{ id: "ws-1", name: "目标工作区" }] }
        : { data: [] },
    );
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");

    expect(mocks.getList).toHaveBeenCalledWith("tenants", { pagination: { page: 1, perPage: 200 } });
    expect(screen.getByLabelText(tZh("assetGovernance.target_workspace"))).toHaveTextContent("目标工作区");
  });

  it("hides template write actions without scenario-template manage but keeps read actions", async () => {
    access.templateManage = false;
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");

    expect(screen.queryByRole("button", { name: tZh("assetGovernance.create_template") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.import") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.new_version") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.archive") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.copy") })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.export") })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.auto_fill_eval_sets") })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.generate_eval") })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("release_governance.create_candidate_from_template") })).toBeInTheDocument();
  });

  it("hides template-derived eval and release candidate actions without their permissions", async () => {
    access.evalManage = false;
    access.releaseManage = false;
    render(<AssetGovernanceBoard />);
    await screen.findByText("企业知识问答");

    expect(screen.queryByRole("button", { name: tZh("assetGovernance.auto_fill_eval_sets") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.generate_eval") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("release_governance.create_candidate_from_template") })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.create_template") })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.new_version") })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: tZh("assetGovernance.import") })).toBeInTheDocument();
  });

  it("hides prompt, lifecycle and eval set write controls without their permissions", async () => {
    access.promptManage = false;
    access.lifecycleManage = false;
    access.evalManage = false;
    mockApi({
      "/prompt-policies?page=1&page_size=100": { items: [promptPolicy], total: 1 },
      "/knowledge-lifecycle": [lifecycleDataset],
      "/eval-sets?page=1&page_size=100": { items: [evalSet], total: 1 },
      "/eval-sets/eval-1": { cases: [draftEvalCase] },
    });
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);
    await screen.findByText("制度文件");

    expect(screen.queryByText(tZh("assetGovernance.new_default_policy"))).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.save_new_version") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.rollback") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.delete") })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.edit") })).not.toBeInTheDocument();
    expect(screen.queryByText(tZh("assetGovernance.create_eval_set"))).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: tZh("assetGovernance.view") }));
    await screen.findByText("报销流程是什么");
    expect(screen.queryByRole("button", { name: tZh("assetGovernance.eval_confirm_action") })).not.toBeInTheDocument();
  });

  it("keeps eval set creation and draft confirmation with eval-set manage", async () => {
    mockApi({
      "/eval-sets?page=1&page_size=100": { items: [evalSet], total: 1 },
      "/eval-sets/eval-1": { cases: [draftEvalCase] },
    });
    const user = userEvent.setup();
    render(<AssetGovernanceBoard />);
    await screen.findByText("冒烟评测集");

    expect(screen.getByText(tZh("assetGovernance.create_eval_set"))).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: tZh("assetGovernance.view") }));
    await screen.findByText("报销流程是什么");
    expect(screen.getByRole("button", { name: tZh("assetGovernance.eval_confirm_action") })).toBeInTheDocument();
  });
});

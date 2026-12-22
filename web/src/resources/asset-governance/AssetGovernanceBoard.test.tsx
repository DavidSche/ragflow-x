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
}));

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => mocks.notify,
  useNavigate: () => mocks.navigate,
  useGetIdentity: () => ({ data: { role: "admin" } }),
  useGetList: () => ({ data: [] }),
  useCanAccess: () => ({ canAccess: true }),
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

describe("AssetGovernanceBoard", () => {
  beforeEach(() => {
    mocks.navigate.mockReset();
    mocks.notify.mockReset();
    mocks.post.mockReset();
    mocks.put.mockReset();
    mocks.del.mockReset();
    mocks.get.mockReset();
    const responses = apiResponses();
    mocks.get.mockImplementation((url: string) =>
      Promise.resolve({ data: { code: 0, data: responses[url as keyof typeof responses] ?? [] } }),
    );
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
});

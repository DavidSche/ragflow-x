import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { tZh } from "../../test/translate";
import { AssetGovernanceBoard } from "./index";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  del: vi.fn(),
}));

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNotify: () => vi.fn(),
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

    expect(await screen.findByText(tZh("assetGovernance.save_template_version"))).toBeInTheDocument();
    expect(screen.getByText(tZh("assetGovernance.template_name_label"))).toBeInTheDocument();
    expect(screen.getByText(tZh("assetGovernance.template_payload_label"))).toBeInTheDocument();
    await waitFor(() => {
      expect(mocks.get).toHaveBeenCalled();
    });
  });
});

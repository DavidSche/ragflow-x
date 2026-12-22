import { renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ScenarioTemplateView } from "../scenario-templates";
import { useScenarioWizard } from "./useScenarioWizard";

const mocks = vi.hoisted(() => ({
  fetchCatalog: vi.fn(),
}));

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
  useNotify: () => vi.fn(),
  useNavigate: () => vi.fn(),
  useCreatePath: () => () => "/",
  useLocale: () => ["zh"],
  useGetIdentity: () => ({ data: { tenant_id: "tenant-1" } }),
  useGetList: () => ({ data: [] }),
  useCanAccess: () => ({ canAccess: true }),
}));

vi.mock("../scenario-templates", () => ({
  fetchScenarioTemplateCatalog: mocks.fetchCatalog,
  fetchScenarioSkeletonCatalogSafe: vi.fn(async () => ({ items: [], sources: [], degraded: false, upstream_ok: true })),
  instantiateScenarioTemplate: vi.fn(),
  checkScenarioTemplateCapabilities: vi.fn(),
  importScenarioSkeleton: vi.fn(),
}));

function template(id: string, overrides: Partial<ScenarioTemplateView> = {}): ScenarioTemplateView {
  return {
    id,
    key: id,
    label: id,
    description: "",
    appTypes: ["chat", "search"],
    renderableAppTypes: ["chat", "search"],
    latestVersion: 1,
    source: "builtin",
    promptPresetId: "",
    profileId: "",
    prompt: { system: "", prologue: "", empty_response: "" },
    parameters: {
      top_n: 0,
      similarity_threshold: 0,
      vector_similarity_weight: 0,
      temperature: 0,
      top_p: 0,
      max_tokens: 0,
    },
    suggestedDatasetNames: [],
    sampleQuestions: [],
    evaluationQuestions: [],
    permissionAdvice: "",
    publishChecklist: [],
    expectedOutcome: "",
    translationMissing: false,
    lineageState: "",
    baselineKey: "",
    baselineVersion: 0,
    latestBaselineVersion: 0,
    baselineUpdateAvailable: false,
    evalGate: { required: false, passed: true },
    ...overrides,
  };
}

describe("useScenarioWizard template preselection", () => {
  beforeEach(() => {
    mocks.fetchCatalog.mockReset();
  });

  it("selects the template named by template_id after the catalog loads", async () => {
    mocks.fetchCatalog.mockResolvedValue([
      template("asset-a", { label: "模板 A" }),
      template("asset-b", { label: "模板 B", renderableAppTypes: ["search"], appTypes: ["search"] }),
    ]);

    const { result } = renderHook(() => useScenarioWizard("asset-b"));

    await waitFor(() => {
      expect(result.current.catalogState).toBe("ready");
    });
    expect(result.current.selection.template?.id).toBe("asset-b");
    expect(result.current.selection.name).toBe("模板 B");
    expect(result.current.selection.appType).toBe("search");
  });

  it("leaves the wizard untouched when template_id is not in the catalog", async () => {
    mocks.fetchCatalog.mockResolvedValue([template("asset-a")]);

    const { result } = renderHook(() => useScenarioWizard("missing"));

    await waitFor(() => {
      expect(result.current.catalogState).toBe("ready");
    });
    expect(result.current.selection.template).toBeNull();
  });

  it("ignores template_id whose template has no renderable app form", async () => {
    mocks.fetchCatalog.mockResolvedValue([
      template("asset-unrenderable", { renderableAppTypes: [] }),
    ]);

    const { result } = renderHook(() => useScenarioWizard("asset-unrenderable"));

    await waitFor(() => {
      expect(result.current.catalogState).toBe("ready");
    });
    expect(result.current.selection.template).toBeNull();
  });
});

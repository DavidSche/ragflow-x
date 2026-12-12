/**
 * The report card on step 3 (doc/276 §6.4).
 *
 * A report is not a fourth assistant form — there is nothing to create, only a run
 * over a scope — so it appears as a deep link that carries the datasets the reader
 * already picked into the report workspace. These tests pin the three states a
 * person can land in: ready, no datasets chosen yet, and no report permission.
 */
import { describe, expect, it, vi } from "vitest";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { tZh } from "../../../test/translate";
import { StepApplication } from "./StepApplication";
import type { ScenarioWizardApi } from "./useScenarioWizard";
import type { ScenarioTemplateView } from "../scenario-templates";
import type { WizardSelection } from "./types";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  canAccess: { canAccess: true } as { canAccess: boolean | undefined },
}));

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
  useNavigate: () => mocks.navigate,
  useCanAccess: () => mocks.canAccess,
}));
const api = vi.hoisted(() => ({
  get: vi.fn(async () => ({ data: { data: { chat: [] } } })),
}));

vi.mock("@/lib/api", () => ({ api }));
vi.mock("@/components/ui/input", () => ({
  Input: (props: Record<string, unknown>) => <input {...props} />,
}));
vi.mock("@/components/ui/label", () => ({
  Label: (props: Record<string, unknown>) => <label {...props} />,
}));

const template = {
  id: "tpl-1",
  key: "enterprise-qa",
  label: "企业知识问答",
  description: "",
  appTypes: ["chat", "search", "agent"],
  renderableAppTypes: ["chat", "search", "agent"],
  latestVersion: 3,
  source: "builtin",
  promptPresetId: "",
  profileId: "balanced",
  prompt: { system: "你是企业知识助手。", prologue: "", empty_response: "" },
  parameters: {
    top_n: 5,
    similarity_threshold: 0.2,
    temperature: 0.1,
    max_tokens: 1024,
  },
  suggestedDatasetNames: [],
  sampleQuestions: [],
  evaluationQuestions: [],
  permissionAdvice: "",
  publishChecklist: [],
  expectedOutcome: "",
  translationMissing: false,
  lineageState: "baseline",
  baselineKey: "",
  baselineVersion: 3,
  latestBaselineVersion: 3,
  baselineUpdateAvailable: false,
  evalGate: { required: false, passed: true },
} as unknown as ScenarioTemplateView;

function wizardWith(datasetIds: string[]) {
  const selection: WizardSelection = {
    template,
    appType: "chat",
    name: "制度问答助手",
    projectId: "",
    modelId: "",
    datasetIds,
  };
  return {
    selection,
    projects: [],
    canManageAgent: true,
    canManageChat: true,
    setAppType: vi.fn(),
    setName: vi.fn(),
    setProjectId: vi.fn(),
    setModelId: vi.fn(),
  } as unknown as ScenarioWizardApi;
}

/** Renders a step and lets the model-options fetch settle, so its state update is
 * inside `act` rather than trailing the assertions. */
async function renderStep(datasetIds: string[]) {
  render(<StepApplication wizard={wizardWith(datasetIds)} />);
  await act(async () => {
    await Promise.resolve();
  });
}

describe("StepApplication report entry", () => {
  it("hands the chosen datasets to the report workspace as a deep link", async () => {
    mocks.canAccess = { canAccess: true };
    const user = userEvent.setup();
    await renderStep(["d1", "d2"]);

    const card = screen.getByText(tZh("scenarioTemplates.wizard.reportEntryTitle"));
    expect(card).toBeInTheDocument();
    expect(
      screen.getByText(
        tZh("scenarioTemplates.wizard.reportEntryBody", { count: 2 }),
      ),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", {
        name: tZh("scenarioTemplates.wizard.reportEntryAction"),
      }),
    );
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/conversation-center?kind=report&datasets=d1%2Cd2",
    );
  });

  it("asks for datasets instead of offering a dead button", async () => {
    mocks.canAccess = { canAccess: true };
    await renderStep([]);

    expect(screen.getByRole("button", {
      name: tZh("scenarioTemplates.wizard.reportEntryAction"),
    })).toBeDisabled();
    expect(
      screen.getByText(tZh("scenarioTemplates.wizard.reportEntryNeedsDatasets")),
    ).toBeInTheDocument();
  });

  it("explains the missing permission rather than a bare disabled button", async () => {
    mocks.canAccess = { canAccess: false };
    await renderStep(["d1"]);

    expect(screen.getByRole("button", {
      name: tZh("scenarioTemplates.wizard.reportEntryAction"),
    })).toBeDisabled();
    expect(
      screen.getByText(tZh("scenarioTemplates.wizard.reportEntryNoAccess")),
    ).toBeInTheDocument();
  });
});

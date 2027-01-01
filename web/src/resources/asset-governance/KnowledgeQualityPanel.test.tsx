import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { KnowledgeQualityPanel } from "./KnowledgeQualityPanel";

const getMock = vi.fn();
const postMock = vi.fn();
const access = vi.hoisted(() => ({
  governanceRead: true,
  opsRead: true,
  opsManage: true,
  judgeRead: true,
  judgeManage: true,
}));

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
  useNotify: () => vi.fn(),
  useCanAccess: ({ resource, action }: { resource?: string; action?: string }) => {
    const canAccess =
      resource === "tenant" && action === "governance.read" ? access.governanceRead
        : resource === "knowledge-ops" && action === "read" ? access.opsRead
          : resource === "knowledge-ops" && action === "manage" ? access.opsManage
            : resource === "eval-judge" && action === "read" ? access.judgeRead
              : resource === "eval-judge" && action === "manage" ? access.judgeManage
                : false;
    return { canAccess };
  },
}));

vi.mock("../../lib/api", () => ({
  api: {
    get: (...args: unknown[]) => getMock(...args),
    post: (...args: unknown[]) => postMock(...args),
  },
  unwrap: async (promise: Promise<{ data: { data: unknown } }>) => (await promise).data.data,
  ApiError: class ApiError extends Error {},
}));

const layers = {
  as_of: "2026-12-20T00:00:00Z",
  layers: [
    {
      key: "L1",
      title: "知识质量",
      as_of: "2026-12-20T00:00:00Z",
      summary: "summary",
      how_to_improve: "improve",
      metrics: [
        {
          key: "governance_completeness",
          label: "治理完整度",
          numerator: 0,
          denominator: 0,
          value: null,
          reason: "暂无数据集，无法判定",
        },
      ],
    },
  ],
  binding_coverage: { bound: 3, partial: 1, unbound: 2, total: 6 },
  scoring_policy: "no_composite_score",
  scoring_note: "note",
  legacy_excluded: ["average_quality_score", "low_quality_score", "quality_score"],
};

describe("KnowledgeQualityPanel", () => {
  beforeEach(() => {
    access.governanceRead = true;
    access.opsRead = true;
    access.opsManage = true;
    access.judgeRead = true;
    access.judgeManage = true;
    getMock.mockReset();
    postMock.mockReset();
    postMock.mockResolvedValue({ data: { data: {} } });
    getMock.mockImplementation((url: string) => {
      if (url === "/eval-judge/runs?page=1&page_size=5") {
        return Promise.resolve({
          data: {
            data: {
              items: [
                {
                  id: "run-judge-1",
                  evaluation_run_id: "eval-1",
                  protocol_id: "proto-1",
                  model_route: "judge-model@instance-1",
                  model_version: "v1",
                  status: "degraded",
                  total: 2,
                  passed: 1,
                  failed: 0,
                  uncertain: 0,
                  unverifiable: 1,
                  accuracy: 0.5,
                  degraded: true,
                  reason: "model echo mismatch",
                  created_at: "2026-12-14T00:00:00Z",
                },
              ],
              total: 1,
            },
          },
        });
      }
      if (url === "/evaluation-runs?page=1&page_size=50") {
        return Promise.resolve({
          data: {
            data: {
              items: [
                {
                  id: "eval-1",
                  eval_set_id: "set-1",
                  status: "COMPLETED",
                  execution_mode: "manual_result",
                  created_at: "2026-12-13T00:00:00Z",
                },
              ],
              total: 1,
            },
          },
        });
      }
      if (url === "/quality/layers") {
        return Promise.resolve({ data: { data: layers } });
      }
      if (url === "/datasets/ds-1/quality-gates") {
        return Promise.resolve({
          data: {
            data: {
              dataset_id: "ds-1",
              retrieval_regression: { status: "advisory", detail: "retrieval dropped", source: "document_gate" },
              answer_regression: { status: "skipped", detail: "not calibrated", source: "document_gate" },
              retrieval_regression_mode: "advisory",
              advisory_accept_required: true,
              answer_judge_run_id: "run-judge-1",
              answer_judge_accuracy: 0.86,
              answer_judge_threshold: 0.8,
            },
          },
        });
      }
      if (url === "/knowledge-ops/weekly-reports?page=1&page_size=8") {
        return Promise.resolve({
          data: {
            data: {
              items: [
                {
                  id: "report-1",
                  week_start: "2026-12-07",
                  week_end: "2026-12-14",
                  version: 2,
                  generated_by: "user-1",
                  trigger_source: "scheduler",
                  generated_at: "2026-12-14T01:00:00Z",
                  updated_at: "2026-12-14T02:00:00Z",
                  content: {
                    week_start: "2026-12-07",
                    week_end: "2026-12-14",
                    as_of: "2026-12-14T01:00:00Z",
                    empty_tenant: false,
                    answer_quality: { turns: 10, answered: 8, abstained: 2 },
                    answer_note: "answer coverage note",
                    datasets: [],
                    sampling: { quota: 20, sampled_count: 5, pending: 1, passed: 3, issue: 1 },
                    answer_judge: {
                      calibration_id: "cal-1",
                      calibration_state: "valid",
                      latest_judge_run_id: "run-judge-1",
                      latest_judge_run_status: "completed",
                      latest_judge_accuracy: 0.86,
                      completed_judge_runs: 2,
                      degraded_judge_runs: 1,
                      note: "judge note",
                    },
                  },
                },
              ],
              total: 1,
            },
          },
        });
      }
      if (url === "/knowledge-ops/samples/batches?page=1&page_size=1") {
        return Promise.resolve({
          data: {
            data: {
              items: [
                {
                  id: "batch-1",
                  period_start: "2026-12-07",
                  period_end: "2026-12-14",
                  quota: 20,
                  sampled_count: 2,
                  triggered_by: "scheduler",
                  created_at: "2026-12-14T00:00:00Z",
                },
              ],
              total: 1,
            },
          },
        });
      }
      if (url === "/knowledge-ops/samples/batches/batch-1/items?page=1&page_size=500") {
        return Promise.resolve({
          data: {
            data: {
              items: [
                { id: "item-1", review_status: "passed" },
                { id: "item-2", review_status: "issue", attribution: "retrieval" },
                { id: "item-3", review_status: "pending" },
              ],
              total: 3,
            },
          },
        });
      }
      return Promise.reject(new Error(`unexpected url ${url}`));
    });
  });

  it("shows null denominators as indeterminate with numerator and denominator", async () => {
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);
    await waitFor(() => {
      expect(screen.getByTestId("quality-metric-governance_completeness")).toBeInTheDocument();
    });
    expect(screen.getByText("assetGovernance.quality_indeterminate")).toBeInTheDocument();
    expect(screen.getByText("0 / 0")).toBeInTheDocument();
    expect(screen.getByText("暂无数据集，无法判定")).toBeInTheDocument();
    expect(screen.queryByText("0%")).not.toBeInTheDocument();
    expect(screen.getByText(/average_quality_score/)).toBeInTheDocument();
  });

  it("shows gate status and waiting reasons for the selected dataset", async () => {
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);
    await waitFor(() => expect(getMock).toHaveBeenCalledWith("/quality/layers"));
    fireEvent.change(screen.getByLabelText("assetGovernance.quality_gates_dataset"), { target: { value: "ds-1" } });
    fireEvent.click(screen.getByText("assetGovernance.quality_gates_check"));
    await waitFor(() => expect(screen.getByTestId("quality-gate-retrieval")).toBeInTheDocument());
    expect(screen.getByText("assetGovernance.quality_gate_status_advisory")).toBeInTheDocument();
    expect(screen.getByText("retrieval dropped")).toBeInTheDocument();
    expect(screen.getByText("assetGovernance.quality_gate_status_skipped")).toBeInTheDocument();
    expect(screen.getByText(/assetGovernance.quality_gate_advisory_accept_required/)).toBeInTheDocument();
    expect(screen.getByTestId("quality-gate-answer-judge")).toHaveTextContent("assetGovernance.quality_gate_answer_judge_details");
  });

  it("shows weekly sampling summary and weekly quality brief with judge calibration state", async () => {
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);
    await waitFor(() => expect(screen.getByTestId("quality-weekly-report-report-1")).toBeInTheDocument());
    expect(screen.getByTestId("quality-weekly-report-report-1")).toHaveTextContent(
      "assetGovernance.quality_weekly_judge_line",
    );
    expect(screen.getByTestId("quality-weekly-report-report-1")).toHaveTextContent("judge note");
    expect(screen.getByTestId("quality-weekly-report-report-1")).toHaveTextContent("answer coverage note");
    await waitFor(() => expect(screen.getByTestId("quality-sampling-overview")).toHaveTextContent("2026-12-07"));
    expect(screen.getByTestId("quality-sampling-overview")).toHaveTextContent(
      "assetGovernance.quality_sampling_attribution_retrieval",
    );
  });

  it("hides weekly quality reports and skips their requests without tenant governance read", async () => {
    access.governanceRead = false;
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);
    await waitFor(() => expect(screen.getByTestId("quality-sampling-overview")).toHaveTextContent("2026-12-07"));
    expect(screen.queryByTestId("quality-weekly-reports")).not.toBeInTheDocument();
    expect(screen.queryByTestId("quality-weekly-generate")).not.toBeInTheDocument();
    const requested = getMock.mock.calls.map(([url]) => String(url));
    expect(requested).not.toContain("/knowledge-ops/weekly-reports?page=1&page_size=8");
    expect(postMock).not.toHaveBeenCalled();
  });

  it("hides quality layers and sampling without knowledge-ops read and skips their requests", async () => {
    access.opsRead = false;
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);

    await waitFor(() => expect(screen.getByLabelText("assetGovernance.quality_gates_dataset")).toBeInTheDocument());
    expect(screen.queryByTestId("quality-scoring-note")).not.toBeInTheDocument();
    expect(screen.queryByTestId("quality-binding-coverage")).not.toBeInTheDocument();
    expect(screen.queryByTestId("quality-sampling-overview")).not.toBeInTheDocument();
    const requested = getMock.mock.calls.map(([url]) => String(url));
    expect(requested).not.toContain("/quality/layers");
    expect(requested.some((url) => url.startsWith("/knowledge-ops/samples/batches"))).toBe(false);
    expect(requested).toContain("/knowledge-ops/weekly-reports?page=1&page_size=8");
  });

  it("shows judge status and lets admins generate a brief and request a judge run", async () => {
    render(<KnowledgeQualityPanel datasets={[{ id: "ds-1", name: "Dataset One" }]} />);
    await waitFor(() => expect(screen.getByTestId("quality-judge-run-run-judge-1")).toBeInTheDocument());
    expect(screen.getByTestId("quality-judge-run-run-judge-1")).toHaveTextContent("judge-model@instance-1");
    expect(screen.getByTestId("quality-judge-run-run-judge-1")).toHaveTextContent("model echo mismatch");

    fireEvent.click(screen.getByTestId("quality-weekly-generate"));
    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith("/knowledge-ops/weekly-reports/generate", {}),
    );

    await waitFor(() =>
      expect(screen.getByLabelText("assetGovernance.quality_judge_select_run")).toHaveValue(""),
    );
    fireEvent.change(screen.getByLabelText("assetGovernance.quality_judge_select_run"), {
      target: { value: "eval-1" },
    });
    fireEvent.click(screen.getByTestId("quality-judge-request"));
    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith("/eval-judge/runs", { evaluation_run_id: "eval-1" }),
    );
  });
});

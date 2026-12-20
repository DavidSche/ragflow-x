import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { KnowledgeQualityPanel } from "./KnowledgeQualityPanel";

const getMock = vi.fn();

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
  useNotify: () => vi.fn(),
}));

vi.mock("../../lib/api", () => ({
  api: { get: (...args: unknown[]) => getMock(...args) },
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
    getMock.mockReset();
    getMock.mockImplementation((url: string) => {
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
  });
});

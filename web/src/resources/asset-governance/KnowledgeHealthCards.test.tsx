import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { KnowledgeHealthCards } from "./KnowledgeHealthCards";

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
}));

describe("KnowledgeHealthCards", () => {
  it("renders explicit numerators, denominators and risk counters", () => {
    render(<KnowledgeHealthCards summary={{
      dataset_count: 10,
      lifecycle: { current: 8, due: 1, expired: 2, missing_owner: 3, unreviewed: 4 },
      parse: { task_count: 20, done: 19, running: 0, queued: 0, failed: 1, stopped: 0, ready_rate: 0.95 },
      governance: {
        dataset_count: 10,
        complete_count: 4,
        incomplete_count: 6,
        runtime_risk_count: 3,
        risk_counts: {
          governance_state_unavailable: 0,
          owner_missing: 3,
          owner_reassignment: 0,
          owner_unconfirmed: 0,
          sensitivity_unclassified: 1,
          sensitivity_unconfirmed: 0,
          sensitivity_invalid: 0,
          business_domain_unconfirmed: 0,
          validity_unconfirmed: 0,
          validity_invalid_config: 0,
          validity_expired: 2,
          review_overdue: 1,
        },
      },
      missing_classification: 1,
      citation_missing_count: 5,
      citation_window_days: 30,
    }} />);

    expect(screen.getByText("assetGovernance.knowledge_health_parse_ready_rate")).toBeInTheDocument();
    expect(screen.getByText("95%")).toBeInTheDocument();
    expect(screen.getByText("19 / 20")).toBeInTheDocument();
    expect(screen.getByText("8 / 10")).toBeInTheDocument();
    expect(screen.getByText("assetGovernance.knowledge_health_governance_complete")).toBeInTheDocument();
    expect(screen.getByText("4 / 10")).toBeInTheDocument();
    expect(screen.getByText("assetGovernance.knowledge_health_governance_runtime_risk")).toBeInTheDocument();
    expect(screen.getByText("3")).toBeInTheDocument();
    expect(screen.getByText("assetGovernance.knowledge_health_governance_risk_owner_missing: 3")).toBeInTheDocument();
    expect(screen.getByText("assetGovernance.knowledge_health_governance_risk_review_overdue: 1")).toBeInTheDocument();
    expect(screen.queryByText("assetGovernance.knowledge_health_quality")).not.toBeInTheDocument();
  });
});

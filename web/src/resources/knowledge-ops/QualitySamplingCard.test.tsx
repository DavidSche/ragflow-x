import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { QualitySamplingCard } from "./QualitySamplingCard";

const apiGet = vi.fn();
const apiPost = vi.fn();

vi.mock("ra-core", () => ({
  useTranslate: () => (key: string) => key,
  useNotify: () => vi.fn(),
  useCanAccess: () => ({ canAccess: true }),
}));

vi.mock("../../lib/api", () => ({
  ApiError: class ApiError extends Error {},
  api: {
    get: (...args: unknown[]) => apiGet(...args),
    post: (...args: unknown[]) => apiPost(...args),
  },
  unwrap: async (promise: Promise<{ data: { data: unknown } }>) => (await promise).data.data,
}));

const envelope = <T,>(data: T) => Promise.resolve({ data: { code: 0, data } });

const batch = {
  id: "batch-1",
  tenant_id: "tenant-1",
  period_start: "2026-12-07",
  period_end: "2026-12-14",
  quota: 20,
  sampled_count: 2,
  triggered_by: "scheduler",
  created_at: "2026-12-14T00:00:00Z",
  updated_at: "2026-12-14T00:00:00Z",
};

const items = [
  {
    id: "item-1",
    batch_id: "batch-1",
    period_start: "2026-12-07",
    request_id: "req-1",
    event_id: "ev-1",
    app_type: "chat",
    question: "差旅报销上限是多少？",
    answer_excerpt: "500 元",
    turn_status: "completed",
    citations_count: 1,
    tier: "negative_feedback",
    max_sensitivity: "internal",
    review_status: "pending",
  },
  {
    id: "item-2",
    batch_id: "batch-1",
    period_start: "2026-12-07",
    request_id: "req-2",
    event_id: "ev-2",
    app_type: "chat",
    question: "敏感引用问题",
    turn_status: "completed",
    citations_count: 0,
    tier: "sensitive_citation",
    max_sensitivity: "restricted",
    review_status: "issue",
    attribution: "retrieval",
  },
];

describe("QualitySamplingCard", () => {
  beforeEach(() => {
    apiGet.mockReset();
    apiPost.mockReset();
    apiGet.mockImplementation((url: string) => {
      if (url.startsWith("/knowledge-ops/samples/batches?")) {
        return envelope({ items: [batch], total: 1 });
      }
      if (url.startsWith("/knowledge-ops/samples/batches/batch-1/items?")) {
        return envelope({ items, total: items.length });
      }
      if (url.startsWith("/users?")) {
        return envelope({ items: [{ id: "user-1", username: "reviewer" }], total: 1 });
      }
      if (url.startsWith("/eval-sets?")) {
        return envelope({ items: [{ id: "set-1", name: "质量抽检集" }], total: 1 });
      }
      return envelope({ items: [], total: 0 });
    });
    apiPost.mockImplementation((url: string) => {
      if (url === "/knowledge-ops/samples/run") {
        return envelope({ batch: { ...batch, sampled_count: 3 }, result: { added: 1 } });
      }
      return envelope({});
    });
  });

  it("renders sampled items with tier and review status", async () => {
    render(<QualitySamplingCard />);
    await waitFor(() => expect(screen.getByTestId("quality-sample-item-item-1")).toBeInTheDocument());
    expect(screen.getByText("2026-12-07 ~ 2026-12-14")).toBeInTheDocument();
    expect(screen.getByText("差旅报销上限是多少？")).toBeInTheDocument();
    expect(screen.getByText("knowledgeOps.sampling_tier_negative_feedback")).toBeInTheDocument();
    expect(screen.getAllByText(/knowledgeOps.sampling_sensitivity/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/knowledgeOps.sampling_summary/).length).toBeGreaterThan(0);
  });

  it("runs sampling for last week and refreshes the batch", async () => {
    render(<QualitySamplingCard />);
    await waitFor(() => expect(screen.getByTestId("quality-sample-item-item-1")).toBeInTheDocument());
    fireEvent.click(screen.getByText("knowledgeOps.sampling_run"));
    await waitFor(() => expect(apiPost).toHaveBeenCalledWith("/knowledge-ops/samples/run", {}));
  });

  it("reviews, assigns and converts sampled items", async () => {
    render(<QualitySamplingCard />);
    await waitFor(() => expect(screen.getByTestId("quality-sample-item-item-1")).toBeInTheDocument());

    const first = screen.getByTestId("quality-sample-item-item-1");
    fireEvent.click(within(first).getByText("knowledgeOps.sampling_mark_passed"));
    await waitFor(() =>
      expect(apiPost).toHaveBeenCalledWith("/knowledge-ops/samples/items/item-1/review", {
        status: "passed",
        attribution: "",
        note: "",
      }),
    );

    fireEvent.change(within(first).getByLabelText("knowledgeOps.sampling_assignee"), {
      target: { value: "user-1" },
    });
    fireEvent.click(within(first).getByText("knowledgeOps.sampling_assign"));
    await waitFor(() =>
      expect(apiPost).toHaveBeenCalledWith("/knowledge-ops/samples/items/item-1/assign", {
        assignee_id: "user-1",
      }),
    );

    fireEvent.change(screen.getByLabelText("knowledgeOps.sampling_eval_set"), {
      target: { value: "set-1" },
    });
    const second = screen.getByTestId("quality-sample-item-item-2");
    fireEvent.click(within(second).getByText("knowledgeOps.sampling_convert"));
    await waitFor(() =>
      expect(apiPost).toHaveBeenCalledWith("/knowledge-ops/samples/items/item-2/convert", {
        eval_set_id: "set-1",
      }),
    );
  });
});

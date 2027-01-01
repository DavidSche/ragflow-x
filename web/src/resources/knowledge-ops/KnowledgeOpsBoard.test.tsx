import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { KnowledgeOpsBoard } from "./KnowledgeOpsBoard";

const apiGet = vi.fn();
const apiPost = vi.fn();
const apiPatch = vi.fn();
const notify = vi.fn();

interface TaskFixture {
  id: string;
  source_event_id?: string;
  source_request_id?: string;
  source_attribution?: string;
  title: string;
  description?: string;
  category: string;
  owner_id: string;
  due_at?: string;
  priority: string;
  status: string;
  requires_approval: boolean;
  regression_eval_set_id?: string;
  regression_eval_case_id?: string;
  regression_mode?: string;
  regression_status: string;
  regression_verified_at?: string;
  regression_evidence_json?: string;
  created_at: string;
}

let taskFixture: TaskFixture[] = [];

const translate = (key: string, _params?: Record<string, unknown>) => key;

vi.mock("ra-core", () => ({
  useTranslate: () => translate,
  useNotify: () => notify,
  useCanAccess: ({ action }: { action: string }) => ({
    canAccess: action === "execute" || action === "manage",
  }),
}));

vi.mock("../../lib/api", () => ({
  ApiError: class ApiError extends Error {},
  api: {
    get: (...args: unknown[]) => apiGet(...args),
    post: (...args: unknown[]) => apiPost(...args),
    patch: (...args: unknown[]) => apiPatch(...args),
  },
}));

const envelope = <T,>(data: T) => Promise.resolve({ data: { code: 0, data } });

describe("<KnowledgeOpsBoard />", () => {
  beforeEach(() => {
    apiGet.mockReset();
    apiPost.mockReset();
    apiPatch.mockReset();
    apiPatch.mockResolvedValue({ data: { code: 0, data: {} } });
    notify.mockReset();
    taskFixture = [{
      id: "task-1",
      source_event_id: "event-1",
      source_request_id: "request-1",
      source_attribution: "knowledge",
      title: "Update policy document",
      description: "Add the missing rule",
      category: "knowledge",
      owner_id: "owner-1",
      due_at: "2026-09-21T00:00:00Z",
      priority: "high",
      status: "in_progress",
      requires_approval: false,
      regression_eval_set_id: "set-1",
      regression_eval_case_id: "case-1",
      regression_status: "pending",
      created_at: "2026-09-20T00:00:00Z",
    }];
    apiGet.mockImplementation((url: string) => {
      if (url.startsWith("/knowledge-ops?")) {
        return envelope({
          total_turns: 1,
          active_users: 1,
          active_sessions: 1,
          completed: 1,
          no_answer: 0,
          failed: 0,
          with_citations: 1,
          tokens_in: 10,
          tokens_out: 5,
          positive: 0,
          negative: 1,
          attribution_summary: { knowledge: 1, unclassified: 0 },
          citation_rate: 1,
          no_answer_rate: 0,
          failure_rate: 0,
          satisfaction_rate: 0,
          avg_latency_ms: 100,
          avg_resolution_hours: 0,
          cost_attribution: [{
            tenant_id: "tenant-1",
            project_id: "project-1",
            dataset_id: "dataset-1",
            profile_id: "profile-1",
            assistant_id: "assistant-1",
            run_id: "run-1",
            requests: 1,
            tokens_in: 120,
            tokens_out: 0,
            estimated_cost: 0.1,
            budget_token_limit: 100,
            used_tokens: 120,
            status: "exceeded",
          }],
        });
      }
      if (url.startsWith("/knowledge-ops/top-queries?")) return envelope([]);
      if (url.startsWith("/knowledge-ops/events?")) {
        return envelope({
          items: [{
            id: "event-1",
            request_id: "request-1",
            app_type: "chat",
            app_id: "chat-1",
            question: "badcase",
            status: "completed",
            citations_count: 0,
            duration_ms: 100,
            tokens_in: 10,
            tokens_out: 5,
            created_at: "2026-09-20T00:00:00Z",
            review_status: "open",
            feedback_rating: "negative",
            feedback_attribution: "knowledge",
            // Decoded server-side from `answerability_json`.
            answerability: { answerable: false, abstain_reason: "no_evidence", citation_count: 0 },
          }],
          total: 2,
        });
      }
      if (url.startsWith("/knowledge-tasks/summary")) {
        return envelope({ open: 1, in_progress: 1, blocked: 0, pending_approval: 0, resolved: 2, canceled: 0, overdue: 0 });
      }
      if (url.startsWith("/knowledge-tasks?")) {
        return envelope({
          items: taskFixture,
          total: taskFixture.length,
        });
      }
      if (url.startsWith("/knowledge-ops/compilation/recovery?")) {
        return envelope({
          items: [{
            run: {
              id: "run-1", dataset_id: "dataset-1", kind: "page_index", state: "unknown",
              recovery_state: "needs_approval", failure_code: "unknown_state", approval_id: "",
              unknown_at: "2026-09-20T00:00:00Z", recovery_first_no_match_at: "2026-09-20T01:00:00Z",
              recovery_no_match_count: 2,
            },
            evidence: { queried_at: "2026-09-20T02:00:00Z", manifest_complete: true, no_match: true, artifact_total: 0 },
            unknown_seconds: 25 * 3600,
            unknown_age_bucket: "24-72h",
          },
          {
            run: {
              id: "run-2", dataset_id: "dataset-1", kind: "page_index", state: "reconciled",
              recovery_state: "downstream_absent_confirmed", failure_code: "downstream_not_found", approval_id: "approval-1",
              unknown_at: "2026-09-20T00:00:00Z", recovery_first_no_match_at: "2026-09-20T01:00:00Z",
              recovery_no_match_count: 2,
            },
            evidence: { queried_at: "2026-09-20T02:00:00Z", manifest_complete: true, no_match: true, artifact_total: 0 },
            unknown_seconds: 25 * 3600,
            unknown_age_bucket: "24-72h",
          }],
          total: 1,
        });
      }
      return envelope({ items: [], total: 0 });
    });
  });

  it("loads attribution summary and shows structured feedback attribution", async () => {
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getByText("knowledgeOps.pending_badcases")).toBeInTheDocument());
    expect(screen.getAllByText("knowledgeOps.attribution_knowledge").length).toBeGreaterThan(1);
    expect(apiGet).toHaveBeenCalledWith(
      expect.stringContaining("/knowledge-ops/events?"),
    );
  });

  it("shows enhancement cost attribution and budget status", async () => {
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getByText("knowledgeOps.cost_attribution_title")).toBeInTheDocument());
    expect(screen.getByText("knowledgeOps.cost_status_exceeded")).toBeInTheDocument();
    expect(screen.getByText("knowledgeOps.cost_tokens")).toBeInTheDocument();
  });

  it("filters pending badcases by attribution", async () => {
    render(<KnowledgeOpsBoard />);
    await waitFor(() => expect(screen.getByText("knowledgeOps.pending_badcases")).toBeInTheDocument());

    fireEvent.change(screen.getByLabelText("knowledgeOps.attribution_title"), {
      target: { value: "knowledge" },
    });

    await waitFor(() => expect(apiGet.mock.calls.some(([url]) => String(url).includes("attribution=knowledge"))).toBe(true));
  });

  // doc/301 T12 (QA-1): the board can be worked as "content gap" and "model
  // judgement" queues instead of one undifferentiated pile. The filter value is the
  // server reason ("no_evidence"), never the display label.
  it("filters pending badcases by abstain reason", async () => {
    render(<KnowledgeOpsBoard />);
    await waitFor(() => expect(screen.getByText("knowledgeOps.pending_badcases")).toBeInTheDocument());

    fireEvent.change(screen.getByLabelText("qa.answerability.label"), {
      target: { value: "no_evidence" },
    });

    await waitFor(() =>
      expect(apiGet.mock.calls.some(([url]) => String(url).includes("abstain_reason=no_evidence"))).toBe(true),
    );
  });

  // The row must say *why* the turn was not answerable: `no_evidence` and
  // `self_abstain` look identical in a bare "no answer" count.
  it("renders the per-turn answerability state in the badcase row", async () => {
    const { container } = render(<KnowledgeOpsBoard />);
    await waitFor(() => expect(screen.getByText("badcase")).toBeInTheDocument());
    expect(container.querySelector('[data-answerability="no_evidence"]')).not.toBeNull();
  });

  it("loads knowledge task loop data", async () => {
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getByText("knowledgeOps.task_title")).toBeInTheDocument());
    expect(await screen.findByText("Update policy document")).toBeInTheDocument();
    expect(screen.getByText("knowledgeOps.task_status_in_progress")).toBeInTheDocument();
    expect(apiGet).toHaveBeenCalledWith(expect.stringContaining("/knowledge-tasks/summary"));
  });

  it("loads unknown recovery queue and probes safely", async () => {
    apiPost.mockResolvedValue({ data: { code: 0, data: {} } });
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getByText("knowledgeOps.recovery_queue")).toBeInTheDocument());
    expect(screen.getByText("run-1")).toBeInTheDocument();
    expect(screen.getByText("knowledgeOps.recovery_state_needs_approval")).toBeInTheDocument();
    fireEvent.click(screen.getAllByText("knowledgeOps.recovery_probe")[0]);

    await waitFor(() => expect(apiPost).toHaveBeenCalledWith("/knowledge-ops/compilation/runs/run-1/recovery-probe", {}));
  });

  it("submits approval for two consistent no-match results", async () => {
    apiPost.mockResolvedValue({ data: { code: 0, data: {} } });
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getByText("knowledgeOps.recovery_request_confirmation")).toBeInTheDocument());
    fireEvent.click(screen.getByText("knowledgeOps.recovery_request_confirmation"));

    await waitFor(() => expect(apiPost).toHaveBeenCalledWith(
      "/knowledge-ops/compilation/runs/run-1/recovery-approval",
      expect.objectContaining({ action: "confirm_downstream_absent" }),
    ));
  });

  const taskCard = (title: string) => {
    const node = screen.getByText(title).closest(".rounded.border.p-3");
    if (!node) throw new Error(`task card not found for ${title}`);
    return node as HTMLElement;
  };

  it("runs an inline retrieval test and shows the updated evidence", async () => {
    apiPost.mockResolvedValue({
      data: {
        code: 0,
        data: {
          task: {
            id: "task-1",
            source_event_id: "event-1",
            source_request_id: "request-1",
            source_attribution: "knowledge",
            title: "Update policy document",
            description: "Add the missing rule",
            category: "knowledge",
            owner_id: "owner-1",
            due_at: "2026-09-21T00:00:00Z",
            priority: "high",
            status: "in_progress",
            requires_approval: false,
            regression_eval_set_id: "set-1",
            regression_eval_case_id: "case-1",
            regression_mode: "retrieval_test",
            regression_status: "passed",
            regression_verified_at: "2026-09-22T00:00:00Z",
            regression_evidence_json: JSON.stringify({
              status: "passed",
              target_document_ids: ["doc-1", "doc-2"],
              hit_document_ids: ["doc-1"],
              duration_ms: 42,
            }),
            created_at: "2026-09-20T00:00:00Z",
          },
          result: { status: "passed" },
        },
      },
    });
    render(<KnowledgeOpsBoard />);
    await screen.findByText("Update policy document");

    const card = taskCard("Update policy document");
    fireEvent.click(within(card).getByText("knowledgeOps.task_retrieval_test"));

    await waitFor(() =>
      expect(apiPost).toHaveBeenCalledWith("/knowledge-tasks/task-1/retrieval-test", {}),
    );
    expect(await within(card).findByText("knowledgeOps.task_retrieval_mode_retrieval_test")).toBeInTheDocument();
    expect(within(card).getByText("knowledgeOps.task_retrieval_test_passed")).toBeInTheDocument();
    expect(within(card).getByText("knowledgeOps.task_retrieval_targets")).toBeInTheDocument();
    expect(within(card).getByText("knowledgeOps.task_retrieval_duration")).toBeInTheDocument();
    expect(notify).toHaveBeenCalledWith("knowledgeOps.task_retrieval_test_passed", { type: "success" });
  });

  it("shows a failed retrieval test result without marking the task passed", async () => {
    apiPost.mockResolvedValue({
      data: {
        code: 0,
        data: {
          task: {
            id: "task-1",
            source_event_id: "event-1",
            source_request_id: "request-1",
            source_attribution: "knowledge",
            title: "Update policy document",
            category: "knowledge",
            owner_id: "owner-1",
            priority: "high",
            status: "in_progress",
            requires_approval: false,
            regression_mode: "retrieval_test",
            regression_status: "failed",
            regression_verified_at: "2026-09-22T00:00:00Z",
            regression_evidence_json: JSON.stringify({
              status: "failed",
              target_document_ids: ["doc-1"],
              hit_document_ids: [],
              duration_ms: 17,
            }),
            created_at: "2026-09-20T00:00:00Z",
          },
          result: { status: "failed" },
        },
      },
    });
    render(<KnowledgeOpsBoard />);
    await screen.findByText("Update policy document");

    const card = taskCard("Update policy document");
    fireEvent.click(within(card).getByText("knowledgeOps.task_retrieval_test"));

    expect(await within(card).findByText("knowledgeOps.task_retrieval_test_failed")).toBeInTheDocument();
    expect(within(card).queryByText("knowledgeOps.task_retrieval_test_passed")).toBeNull();
    expect(notify).toHaveBeenCalledWith("knowledgeOps.task_retrieval_test_failed", { type: "warning" });
  });

  it("keeps the stored regression state when the retrieval test call fails", async () => {
    apiPost.mockRejectedValue(new Error("provider unavailable"));
    render(<KnowledgeOpsBoard />);
    await screen.findByText("Update policy document");

    const card = taskCard("Update policy document");
    fireEvent.click(within(card).getByText("knowledgeOps.task_retrieval_test"));

    await waitFor(() => expect(apiPost).toHaveBeenCalledWith("/knowledge-tasks/task-1/retrieval-test", {}));
    expect(within(card).getByText("knowledgeOps.task_status_in_progress")).toBeInTheDocument();
    expect(within(card).queryByText("knowledgeOps.task_retrieval_mode_retrieval_test")).toBeNull();
    expect(within(card).queryByText("knowledgeOps.task_retrieval_test_passed")).toBeNull();
    expect(notify).toHaveBeenCalledWith("knowledgeOps.task_retrieval_test_failed_toast", { type: "error" });
  });

  it("resolves a retrieval-passed knowledge task without eval selection", async () => {
    taskFixture = [{
      id: "task-2",
      source_attribution: "knowledge",
      title: "Retrieval-passed task",
      category: "knowledge",
      owner_id: "owner-1",
      priority: "medium",
      status: "in_progress",
      requires_approval: false,
      regression_mode: "retrieval_test",
      regression_status: "passed",
      regression_verified_at: "2026-09-22T00:00:00Z",
      regression_evidence_json: JSON.stringify({
        status: "passed",
        target_document_ids: ["doc-1", "doc-2"],
        hit_document_ids: ["doc-1"],
        duration_ms: 42,
      }),
      created_at: "2026-09-20T00:00:00Z",
    }];
    render(<KnowledgeOpsBoard />);
    await screen.findByText("Retrieval-passed task");

    const card = taskCard("Retrieval-passed task");
    fireEvent.click(within(card).getByText("knowledgeOps.task_resolve"));

    await waitFor(() =>
      expect(apiPatch).toHaveBeenCalledWith(
        "/knowledge-tasks/task-2",
        expect.objectContaining({ status: "resolved" }),
      ),
    );
    const payload = apiPatch.mock.calls[0][1] as Record<string, unknown>;
    expect(payload.resolution_note).toBeTruthy();
    expect(payload).not.toHaveProperty("regression_eval_set_id");
    expect(payload).not.toHaveProperty("regression_eval_case_id");
    expect(payload).not.toHaveProperty("regression_status");
  });

  it("still requires an eval selection to resolve a task without retrieval evidence", async () => {
    render(<KnowledgeOpsBoard />);
    await screen.findByText("Update policy document");

    const card = taskCard("Update policy document");
    fireEvent.click(within(card).getByText("knowledgeOps.task_resolve"));

    await waitFor(() =>
      expect(notify).toHaveBeenCalledWith("knowledgeOps.task_regression_required", { type: "warning" }),
    );
    expect(apiPatch).not.toHaveBeenCalled();
  });

  it("submits approval for a confirmed replacement run", async () => {
    apiPost.mockResolvedValue({ data: { code: 0, data: {} } });
    render(<KnowledgeOpsBoard />);

    await waitFor(() => expect(screen.getAllByText("knowledgeOps.recovery_request_replacement")).toHaveLength(1));
    fireEvent.click(screen.getByText("knowledgeOps.recovery_request_replacement"));

    await waitFor(() => expect(apiPost).toHaveBeenCalledWith(
      "/knowledge-ops/compilation/runs/run-2/recovery-approval",
      expect.objectContaining({ action: "create_replacement_run" }),
    ));
  });
});

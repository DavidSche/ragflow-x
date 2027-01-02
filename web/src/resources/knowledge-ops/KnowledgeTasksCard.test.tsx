import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { tZh } from "../../test/translate";
import { KnowledgeTasksCard, type KnowledgeTask, type KnowledgeTaskSummary } from "./KnowledgeTasksCard";

vi.mock("ra-core", () => ({
  useTranslate: () => tZh,
}));

const summary: KnowledgeTaskSummary = {
  open: 1,
  in_progress: 1,
  blocked: 0,
  pending_approval: 0,
  resolved: 2,
  canceled: 0,
  overdue: 0,
};

function task(overrides: Partial<KnowledgeTask> = {}): KnowledgeTask {
  return {
    id: "task-1",
    source_event_id: "event-1",
    title: "修复考勤制度缺页",
    description: "补充缺失的请假条款",
    category: "knowledge",
    owner_id: "owner-1",
    due_at: "2027-01-05T00:00:00Z",
    priority: "high",
    status: "open",
    requires_approval: false,
    regression_eval_set_id: "set-1",
    regression_eval_case_id: "case-1",
    regression_status: "pending",
    created_at: "2027-01-01T00:00:00Z",
    ...overrides,
  };
}

function renderReadOnly(tasks: KnowledgeTask[]) {
  return render(
    <KnowledgeTasksCard
      tasks={tasks}
      summary={summary}
      canManage={false}
      reviewing={null}
      evalSets={[]}
      evalSetId=""
      onEvalSetIdChange={vi.fn()}
      onCreateTask={vi.fn()}
      onUpdateTask={vi.fn()}
      onRetrievalTest={vi.fn()}
    />,
  );
}

describe("<KnowledgeTasksCard />", () => {
  it("renders summary, task state and retrieval evidence without management controls", () => {
    renderReadOnly([
      task({
        status: "in_progress",
        regression_mode: "retrieval_test",
        regression_status: "passed",
        regression_verified_at: "2027-01-02T03:04:05Z",
        regression_evidence_json: JSON.stringify({
          target_document_ids: ["doc-1", "doc-2"],
          hit_document_ids: ["doc-1"],
          duration_ms: 12,
        }),
      }),
    ]);

    expect(screen.getByText("待处理 1 / 进行中 1 / 逾期 0 / 待审批 0")).toBeInTheDocument();
    expect(screen.getByText("修复考勤制度缺页")).toBeInTheDocument();
    expect(screen.getByText("补充缺失的请假条款")).toBeInTheDocument();
    expect(screen.getByText("知识")).toBeInTheDocument();
    expect(screen.getByText("进行中")).toBeInTheDocument();
    expect(screen.getByText("高")).toBeInTheDocument();
    expect(screen.getByText("责任人: owner-1")).toBeInTheDocument();
    expect(screen.getByText("回归用例 ID: case-1")).toBeInTheDocument();
    expect(screen.getByText("快筛通过")).toBeInTheDocument();
    expect(screen.getByText("目标文档 2 个（doc-1, doc-2）")).toBeInTheDocument();
    expect(screen.getByText("耗时 12 ms")).toBeInTheDocument();
    expect(screen.getByText(/最近快筛/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "创建任务" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "标记解决" })).not.toBeInTheDocument();
  });

  it("ignores malformed retrieval evidence instead of breaking the task list", () => {
    renderReadOnly([
      task({
        id: "task-2",
        title: "坏 JSON 任务",
        category: "retrieval",
        regression_mode: "retrieval_test",
        regression_status: "failed",
        regression_evidence_json: "{not-json",
      }),
    ]);

    expect(screen.getByText("坏 JSON 任务")).toBeInTheDocument();
    expect(screen.getByText("快筛未通过")).toBeInTheDocument();
    expect(screen.queryByText(/目标文档/)).not.toBeInTheDocument();
  });

  it("creates a task from the form and resets it after the callback resolves", async () => {
    const onCreateTask = vi.fn().mockResolvedValue(undefined);
    render(
      <KnowledgeTasksCard
        tasks={[]}
        summary={summary}
        canManage
        reviewing={null}
        evalSets={[{ id: "set-1", name: "质量抽检集" }]}
        evalSetId=""
        onEvalSetIdChange={vi.fn()}
        onCreateTask={onCreateTask}
        onUpdateTask={vi.fn()}
        onRetrievalTest={vi.fn()}
      />,
    );

    expect(screen.getByText("暂无知识任务。")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("来源事件 ID（可选）"), { target: { value: "ev-9" } });
    fireEvent.change(screen.getByLabelText("任务标题"), { target: { value: "修复缺页" } });
    fireEvent.change(screen.getByLabelText("责任人"), { target: { value: "user-1" } });
    fireEvent.change(screen.getByLabelText("归因类别"), { target: { value: "retrieval" } });
    fireEvent.change(screen.getByLabelText("优先级"), { target: { value: "critical" } });
    fireEvent.change(screen.getByLabelText("处理说明（可选）"), { target: { value: "补充规则" } });
    fireEvent.change(screen.getByLabelText("截止时间"), { target: { value: "2027-01-02T03:04" } });
    fireEvent.click(screen.getByLabelText("解决需审批"));
    fireEvent.click(screen.getByRole("button", { name: "创建任务" }));

    await waitFor(() =>
      expect(onCreateTask).toHaveBeenCalledWith({
        source_event_id: "ev-9",
        title: "修复缺页",
        description: "补充规则",
        category: "retrieval",
        owner_id: "user-1",
        due_at: "2027-01-02T03:04",
        priority: "critical",
        requires_approval: true,
      }),
    );
    await waitFor(() => expect(screen.getByLabelText("任务标题")).toHaveValue(""));
  });

  it("starts, resolves, cancels and retrieval-tests a managed task", async () => {
    const onUpdateTask = vi.fn().mockResolvedValue(undefined);
    const onRetrievalTest = vi.fn().mockResolvedValue(undefined);
    const onEvalSetIdChange = vi.fn();
    render(
      <KnowledgeTasksCard
        tasks={[task()]}
        summary={summary}
        canManage
        reviewing={null}
        evalSets={[{ id: "set-1", name: "质量抽检集" }]}
        evalSetId="set-1"
        onEvalSetIdChange={onEvalSetIdChange}
        onCreateTask={vi.fn()}
        onUpdateTask={onUpdateTask}
        onRetrievalTest={onRetrievalTest}
      />,
    );

    fireEvent.change(screen.getByLabelText("选择评测集"), { target: { value: "set-1" } });
    expect(onEvalSetIdChange).toHaveBeenCalledWith("set-1");
    fireEvent.change(screen.getByLabelText("回归用例 ID"), { target: { value: "case-9" } });

    fireEvent.click(screen.getByRole("button", { name: "检索快筛" }));
    await waitFor(() => expect(onRetrievalTest).toHaveBeenCalledWith(task()));

    fireEvent.click(screen.getByRole("button", { name: "开始处理" }));
    await waitFor(() =>
      expect(onUpdateTask).toHaveBeenCalledWith(task(), "in_progress", {
        evalSetId: "set-1",
        regressionCaseId: "case-9",
      }),
    );

    fireEvent.click(screen.getByRole("button", { name: "标记解决" }));
    await waitFor(() =>
      expect(onUpdateTask).toHaveBeenCalledWith(task(), "resolved", {
        evalSetId: "set-1",
        regressionCaseId: "case-9",
      }),
    );

    fireEvent.click(screen.getByRole("button", { name: "取消任务" }));
    await waitFor(() =>
      expect(onUpdateTask).toHaveBeenCalledWith(task(), "canceled", {
        evalSetId: "set-1",
        regressionCaseId: "case-9",
      }),
    );
  });

  it("lets a retrieval-passed task resolve without supplying another regression case", async () => {
    const onUpdateTask = vi.fn().mockResolvedValue(undefined);
    const passed = task({
      status: "in_progress",
      regression_mode: "retrieval_test",
      regression_status: "passed",
    });
    render(
      <KnowledgeTasksCard
        tasks={[passed]}
        summary={summary}
        canManage
        reviewing={null}
        evalSets={[]}
        evalSetId=""
        onEvalSetIdChange={vi.fn()}
        onCreateTask={vi.fn()}
        onUpdateTask={onUpdateTask}
        onRetrievalTest={vi.fn()}
      />,
    );

    expect(screen.queryByRole("button", { name: "开始处理" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "标记解决" }));
    await waitFor(() => expect(onUpdateTask).toHaveBeenCalledWith(passed, "resolved", undefined));
  });

  it("hides row actions while a task is being reviewed and for non-knowledge tasks hides retrieval test", () => {
    render(
      <KnowledgeTasksCard
        tasks={[
          task({ id: "t3", title: "等待中任务", status: "blocked" }),
          task({ id: "t4", title: "检索类任务", category: "retrieval" }),
        ]}
        summary={summary}
        canManage
        reviewing="task-t3"
        evalSets={[]}
        evalSetId=""
        onEvalSetIdChange={vi.fn()}
        onCreateTask={vi.fn()}
        onUpdateTask={vi.fn()}
        onRetrievalTest={vi.fn()}
      />,
    );

    const resolveButtons = screen.getAllByRole("button", { name: "标记解决" });
    expect(resolveButtons).toHaveLength(2);
    expect(resolveButtons[0]).toBeDisabled();
    expect(resolveButtons[1]).toBeEnabled();
    // Only the retrieval-category task (task-4) offers retrieval testing.
    expect(screen.getAllByRole("button", { name: "检索快筛" })).toHaveLength(1);
  });
});

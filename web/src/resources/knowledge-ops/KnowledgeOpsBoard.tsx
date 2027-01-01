import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { CheckCircle2, CircleAlert, Database, RefreshCw, Tags } from "lucide-react";
import { api, ApiError } from "../../lib/api";
import { AnswerabilityBadge } from "../workbench/AnswerabilityBadge";
import { ANSWERABILITY_FILTER_GROUPS, answerabilityLabel } from "../workbench/answerability";
import type { AnswerabilityClaim } from "../workbench/workbench-types";

import {
  KnowledgeTasksCard,
  type KnowledgeTaskForm,
  type KnowledgeTask,
  type KnowledgeTaskSummary,
} from "./KnowledgeTasksCard";
import { TraceRunLookup } from "./TraceRunLookup";
import { MetricContractBoard } from "./MetricContractBoard";
import { KnowledgeStrategyQualityGatePanel } from "./KnowledgeStrategyQualityGatePanel";
import { AnswerQualityProxyCard } from "./AnswerQualityProxyCard";
import { CitationAuditCard } from "./CitationAuditCard";
import { QualitySamplingCard } from "./QualitySamplingCard";
import { FeedbackLocalizationCard } from "./FeedbackLocalizationCard";

interface Envelope<T> {
  code: number;
  data: T;
}

interface PageEnvelope<T> {
  items: T[];
  total: number;
}

interface Summary {
  total_turns: number;
  active_users: number;
  active_sessions: number;
  /** Turns written before the actor-attribution fix; kept in totals, excluded from per-user metrics. */
  legacy_owner_turns?: number;
  completed: number;
  no_answer: number;
  failed: number;
  with_citations: number;
  tokens_in: number;
  tokens_out: number;
  positive: number;
  negative: number;
  attribution_summary?: Record<string, number>;
  citation_rate: number;
  no_answer_rate: number;
  failure_rate: number;
  satisfaction_rate: number;
  avg_latency_ms: number;
  avg_resolution_hours: number;
  cost_attribution?: CostAttribution[];
}

interface TopQuery {
  question: string;
  requests: number;
  last_asked_at: string;
  no_answer_count: number;
  failed_count: number;
  citation_missing_count: number;
  avg_latency_ms: number;
  content_redacted?: boolean;
}

interface CostAttribution {
  tenant_id: string;
  project_id: string;
  dataset_id: string;
  profile_id: string;
  assistant_id: string;
  run_id: string;
  requests: number;
  tokens_in: number;
  tokens_out: number;
  estimated_cost: number;
  budget_token_limit: number;
  used_tokens: number;
  status: string;
}

interface KnowledgeEvent {
  id: string;
  request_id: string;
  app_type: string;
  app_id: string;
  session_id?: string;
  /** actor | owner_legacy (doc/445 C-19 / DS-21). */
  attribution_source?: string;
  question: string;
  answer_excerpt?: string;
  status: string;
  citations_count: number;
  duration_ms: number;
  resolution_duration_ms?: number;
  resolved_at?: string;
  tokens_in: number;
  tokens_out: number;
  created_at: string;
  review_status: string;
  review_note?: string;
  reviewed_at?: string;
  feedback_rating?: string;
  feedback_attribution?: string;
  /** True when the account lacks knowledge-ops:read-content and only receives a policy summary. */
  content_redacted?: boolean;
  /** Decoded server-side from `answerability_json` (doc/301 T12). */
  answerability?: AnswerabilityClaim | null;
}

interface CompilationRecoveryRun {
  id: string;
  dataset_id: string;
  kind: string;
  state: string;
  recovery_state: string;
  failure_code: string;
  approval_id: string;
  unknown_at: string;
  recovery_first_no_match_at?: string;
  recovery_no_match_count: number;
}

interface CompilationRecoveryEvidence {
  queried_at?: string;
  manifest_complete?: boolean;
  no_match?: boolean;
  artifact_total?: number;
  binding_candidates?: string[];
  probe_error?: string;
}

interface CompilationRecoveryItem {
  run: CompilationRecoveryRun;
  evidence?: CompilationRecoveryEvidence;
  unknown_seconds: number;
  unknown_age_bucket: string;
}

interface EvalSetOption {
  id: string;
  name: string;
}

const emptySummary: Summary = {
  total_turns: 0,
  active_users: 0,
  active_sessions: 0,
  legacy_owner_turns: 0,
  completed: 0,
  no_answer: 0,
  failed: 0,
  with_citations: 0,
  tokens_in: 0,
  tokens_out: 0,
  positive: 0,
  negative: 0,
  attribution_summary: {},
  citation_rate: 0,
  no_answer_rate: 0,
  failure_rate: 0,
  satisfaction_rate: 0,
  avg_latency_ms: 0,
  avg_resolution_hours: 0,
};

const emptyTaskSummary: KnowledgeTaskSummary = {
  open: 0,
  in_progress: 0,
  blocked: 0,
  pending_approval: 0,
  resolved: 0,
  canceled: 0,
  overdue: 0,
};

const RANGES = [
  { value: "7", labelKey: "range_7" },
  { value: "30", labelKey: "range_30" },
  { value: "90", labelKey: "range_90" },
];

const ATTRIBUTIONS = [
  "unclassified",
  "knowledge",
  "retrieval",
  "template",
  "model",
  "routing",
  "tool",
];


const percent = (value: number) => `${Math.round(value * 100)}%`;
const compact = (value: number) => {
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (value >= 1_000) return `${(value / 1_000).toFixed(1)}K`;
  return String(value);
};

const statusLabelKey: Record<string, string> = {
  completed: "status_completed",
  no_answer: "status_no_answer",
  failed: "status_failed",
};

const reviewLabelKey: Record<string, string> = {
  open: "review_open",
  resolved: "review_resolved",
  ignored: "review_ignored",
};

export const KnowledgeOpsBoard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const [range, setRange] = useState("7");
  const [attributionFilter, setAttributionFilter] = useState("");
  // doc/301 T12: `no_evidence`/`low_similarity` are addressable content gaps;
  // `self_abstain` is a model judgement. The filter exists so the board can be worked
  // as two different queues instead of one undifferentiated "bad answer" pile.
  const [abstainFilter, setAbstainFilter] = useState("");
  const [summary, setSummary] = useState<Summary>(emptySummary);
  const [topQueries, setTopQueries] = useState<TopQuery[]>([]);
  const [costRows, setCostRows] = useState<CostAttribution[]>([]);
  const [events, setEvents] = useState<KnowledgeEvent[]>([]);
  const [eventTotal, setEventTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [reviewing, setReviewing] = useState<string | null>(null);
  const [evalSets, setEvalSets] = useState<EvalSetOption[]>([]);
  const [evalSetId, setEvalSetId] = useState("");
  const [taskSummary, setTaskSummary] = useState<KnowledgeTaskSummary>(emptyTaskSummary);
  const [tasks, setTasks] = useState<KnowledgeTask[]>([]);
  const [recoveries, setRecoveries] = useState<CompilationRecoveryItem[]>([]);
  const [recoveryTotal, setRecoveryTotal] = useState(0);
  const [localizationEventId, setLocalizationEventId] = useState("");
  const { canAccess: canManage } = useCanAccess({ resource: "knowledge-ops", action: "manage" });
  const { canAccess: canOperateCompilation } = useCanAccess({ resource: "compilation", action: "execute" });

  const load = useCallback(async () => {
    setLoading(true);
    const days = Number(range);
    const from = new Date(Date.now() - days * 86_400_000).toISOString().slice(0, 10);
    const query = new URLSearchParams({ date_from: from });
    const eventQuery = new URLSearchParams({
      ...Object.fromEntries(query),
      page: "1",
      page_size: "50",
      review_status: "open",
    });
    if (attributionFilter) eventQuery.set("attribution", attributionFilter);
    if (abstainFilter) eventQuery.set("abstain_reason", abstainFilter);
    try {
      const [summaryRes, topRes, eventRes, evalSetRes, taskSummaryRes, taskRes, recoveryRes] = await Promise.all([
        api.get<Envelope<Summary>>(`/knowledge-ops?${query.toString()}`),
        api.get<Envelope<TopQuery[]>>(`/knowledge-ops/top-queries?${new URLSearchParams({ ...Object.fromEntries(query), limit: "10" }).toString()}`),
        api.get<Envelope<PageEnvelope<KnowledgeEvent>>>(`/knowledge-ops/events?${eventQuery.toString()}`),
        api.get<Envelope<PageEnvelope<EvalSetOption>>>("/eval-sets?page=1&page_size=100"),
        api.get<Envelope<KnowledgeTaskSummary>>("/knowledge-tasks/summary"),
        api.get<Envelope<PageEnvelope<KnowledgeTask>>>("/knowledge-tasks?page=1&page_size=50"),
        api.get<Envelope<PageEnvelope<CompilationRecoveryItem>>>("/knowledge-ops/compilation/recovery?page=1&page_size=50"),
      ]);
      setSummary(summaryRes.data.data ?? emptySummary);
      setCostRows(summaryRes.data.data?.cost_attribution ?? []);
      setTopQueries(topRes.data.data ?? []);
      setEvents(eventRes.data.data?.items ?? []);
      setEventTotal(eventRes.data.data?.total ?? eventRes.data.data?.items.length ?? 0);
      setEvalSets(evalSetRes.data.data?.items ?? []);
      setTaskSummary(taskSummaryRes.data.data ?? emptyTaskSummary);
      setTasks(taskRes.data.data?.items ?? []);
      setRecoveries(recoveryRes.data.data?.items ?? []);
      setRecoveryTotal(recoveryRes.data.data?.total ?? 0);
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.load_failed"), { type: "error" });
    } finally {
      setLoading(false);
    }
  }, [abstainFilter, attributionFilter, notify, range, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const review = async (event: KnowledgeEvent, status: "resolved" | "ignored") => {
    setReviewing(event.id);
    try {
      await api.patch(`/knowledge-ops/events/${event.id}/review`, { status, note: "" });
      setEvents((prev) => prev.filter((item) => item.id !== event.id));
      setEventTotal((prev) => Math.max(0, prev - 1));
      notify(status === "resolved" ? t("knowledgeOps.marked_resolved") : t("knowledgeOps.marked_ignored"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.review_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const convertToEval = async (event: KnowledgeEvent) => {
    if (!evalSetId) {
      notify(t("knowledgeOps.select_eval_set_required"), { type: "warning" });
      return;
    }
    setReviewing(event.id);
    try {
      await api.post(`/knowledge-ops/events/${event.id}/to-eval-case`, { eval_set_id: evalSetId });
      notify(t("knowledgeOps.converted_to_eval"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.convert_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const createTask = async (form: KnowledgeTaskForm) => {
    setReviewing("task-create");
    try {
      await api.post("/knowledge-tasks", {
        ...form,
        due_at: form.due_at ? new Date(form.due_at).toISOString() : undefined,
      });
      notify(t("knowledgeOps.task_created"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.task_create_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const updateTask = async (
    task: KnowledgeTask,
    status: "in_progress" | "resolved" | "canceled",
    regression?: { evalSetId: string; regressionCaseId: string },
  ) => {
    const useRetrievalTest =
      status === "resolved" &&
      task.regression_mode === "retrieval_test" &&
      task.regression_status === "passed";
    if (
      status === "resolved" &&
      !useRetrievalTest &&
      (!regression?.evalSetId || !regression?.regressionCaseId)
    ) {
      notify(t("knowledgeOps.task_regression_required"), { type: "warning" });
      return;
    }
    setReviewing(`task-${task.id}`);
    const payload: Record<string, unknown> = { status };
    if (status === "resolved") {
      payload.resolution_note = t("knowledgeOps.task_default_resolution");
      if (!useRetrievalTest) {
        payload.regression_eval_set_id = regression?.evalSetId;
        payload.regression_eval_case_id = regression?.regressionCaseId;
        payload.regression_status = "passed";
      }
    }
    try {
      await api.patch(`/knowledge-tasks/${task.id}`, payload);
      notify(
        status === "resolved"
          ? t("knowledgeOps.task_resolved")
          : status === "canceled"
            ? t("knowledgeOps.task_canceled")
            : t("knowledgeOps.task_started"),
        { type: "success" },
      );
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.task_update_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const runTaskRetrievalTest = async (task: KnowledgeTask) => {
    setReviewing(`task-${task.id}:retrieval-test`);
    try {
      const response = await api.post<
        Envelope<{ task?: KnowledgeTask; result?: { status?: string } }>
      >(`/knowledge-tasks/${task.id}/retrieval-test`, {});
      const payload = response.data.data;
      if (payload?.task) {
        const updatedTask = payload.task;
        setTasks((prev) =>
          prev.map((item) => (item.id === updatedTask.id ? updatedTask : item)),
        );
      }
      const passed =
        payload?.result?.status === "passed" ||
        payload?.task?.regression_status === "passed";
      notify(
        passed
          ? t("knowledgeOps.task_retrieval_test_passed")
          : t("knowledgeOps.task_retrieval_test_failed"),
        { type: passed ? "success" : "warning" },
      );
    } catch (err) {
      notify(
        err instanceof ApiError
          ? err.displayMessage
          : t("knowledgeOps.task_retrieval_test_failed_toast"),
        { type: "error" },
      );
    } finally {
      setReviewing(null);
    }
  };

  const probeRecovery = async (run: CompilationRecoveryRun) => {
    setReviewing(run.id);
    try {
      await api.post(`/knowledge-ops/compilation/runs/${run.id}/recovery-probe`, {});
      notify(t("knowledgeOps.recovery_probed"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.recovery_probe_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const requestRecoveryApproval = async (run: CompilationRecoveryRun, action: "confirm_downstream_absent" | "create_replacement_run") => {
    setReviewing(run.id);
    try {
      const firstMatchedAt = run.recovery_first_no_match_at ?? new Date().toISOString();
      await api.post(`/knowledge-ops/compilation/runs/${run.id}/recovery-approval`, {
        action,
        idempotency_key: `${action}-${run.id}-${Date.now()}`,
        observation_window_seconds: 1800,
        observation_first_matched_at: firstMatchedAt,
        reason: t("knowledgeOps.recovery_reason"),
      });
      notify(t("knowledgeOps.recovery_approval_submitted"), { type: "success" });
      await load();
    } catch (err) {
      notify(err instanceof ApiError ? err.displayMessage : t("knowledgeOps.recovery_approval_failed"), { type: "error" });
    } finally {
      setReviewing(null);
    }
  };

  const attributionCount = (category: string) => summary.attribution_summary?.[category] ?? 0;
  const cards = [
    { label: t("knowledgeOps.total_turns"), value: compact(summary.total_turns), hint: t("knowledgeOps.sessions_hint", { sessions: summary.active_sessions }) },
    {
      label: t("knowledgeOps.active_users"),
      value: compact(summary.active_users),
      hint: summary.legacy_owner_turns
        ? t("knowledgeOps.legacy_owner_hint", { count: compact(summary.legacy_owner_turns) })
        : t("knowledgeOps.active_users_hint"),
    },
    { label: t("knowledgeOps.citation_rate"), value: percent(summary.citation_rate), hint: t("knowledgeOps.with_citations_hint", { count: compact(summary.with_citations) }) },
    { label: t("knowledgeOps.satisfaction"), value: percent(summary.satisfaction_rate), hint: t("knowledgeOps.satisfaction_hint", { positive: summary.positive, negative: summary.negative }) },
    { label: t("knowledgeOps.no_answer_rate"), value: percent(summary.no_answer_rate), hint: t("knowledgeOps.no_answer_hint", { count: compact(summary.no_answer) }) },
    { label: t("knowledgeOps.failure_rate"), value: percent(summary.failure_rate), hint: t("knowledgeOps.failure_hint", { count: compact(summary.failed) }) },
    { label: t("knowledgeOps.avg_latency"), value: `${Math.round(summary.avg_latency_ms)} ms`, hint: t("knowledgeOps.avg_latency_hint") },
    { label: t("knowledgeOps.resolution_duration"), value: `${summary.avg_resolution_hours.toFixed(1)} ${t("knowledgeOps.hours")}`, hint: t("knowledgeOps.resolution_hint") },
  ];

  return (
    <div className="space-y-5 p-4">
      <header className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-xl font-semibold">{t("knowledgeOps.title")}</h1>
          <p className="text-sm text-muted-foreground">{t("knowledgeOps.subtitle")}</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {RANGES.map((item) => (
            <Button
              key={item.value}
              size="sm"
              variant={range === item.value ? "default" : "outline"}
              onClick={() => setRange(item.value)}
            >
              {t(`knowledgeOps.${item.labelKey}`)}
            </Button>
          ))}
          <Button size="sm" variant="outline" onClick={() => void load()}>
            <RefreshCw className="size-4" /> {t("knowledgeOps.refresh")}
          </Button>
        </div>
      </header>

      {topQueries.some((item) => item.content_redacted) || events.some((event) => event.content_redacted) ? (
        <div className="rounded border border-amber-300 bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-200">
          {t("knowledgeOps.content_redacted_notice")}
        </div>
      ) : null}

      {summary.legacy_owner_turns ? (
        <div className="rounded border border-amber-300 bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-200">
          {t("knowledgeOps.legacy_owner_notice", { count: compact(summary.legacy_owner_turns) })}
        </div>
      ) : null}

      <section className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
        {loading
          ? Array.from({ length: 6 }).map((_, index) => <Skeleton key={index} className="h-24 rounded" />)
          : cards.map((item) => (
              <Card key={item.label}>
                <CardContent className="p-4">
                  <p className="text-sm text-muted-foreground">{item.label}</p>
                  <p className="mt-1 text-2xl font-semibold">{item.value}</p>
                  <p className="mt-1 text-xs text-muted-foreground">{item.hint}</p>
                </CardContent>
              </Card>
            ))}
      </section>

      <section className="grid gap-4 xl:grid-cols-3">
        <Card className="xl:col-span-2">
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm font-medium">
              <Database className="size-4" /> {t("knowledgeOps.top_queries")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {topQueries.length === 0 ? (
              <p className="py-6 text-center text-sm text-muted-foreground">{t("knowledgeOps.no_queries")}</p>
            ) : (
              topQueries.map((item) => (
                <div key={`${item.question}-${item.last_asked_at}`} className="rounded border p-3">
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <p className="line-clamp-2 text-sm">{item.question}</p>
                      {item.content_redacted ? (
                        <span className="mt-1 inline-block rounded bg-amber-100 px-1.5 py-0.5 text-[10px] text-amber-900 dark:bg-amber-900/40 dark:text-amber-100">
                          {t("knowledgeOps.content_redacted_badge")}
                        </span>
                      ) : null}
                    </div>
                    <span className="shrink-0 rounded bg-muted px-2 py-0.5 text-xs">
                      {t("knowledgeOps.requests", { count: compact(item.requests) })}
                    </span>
                  </div>
                  <div className="mt-2 flex flex-wrap gap-2 text-xs text-muted-foreground">
                    <span>
                      {t("knowledgeOps.last_asked")}
                      {new Date(item.last_asked_at).toLocaleString()}
                    </span>
                    {item.no_answer_count > 0 ? <span className="text-amber-600">{t("knowledgeOps.no_answer_count", { count: item.no_answer_count })}</span> : null}
                    {item.failed_count > 0 ? <span className="text-destructive">{t("knowledgeOps.failed_count", { count: item.failed_count })}</span> : null}
                    {item.citation_missing_count > 0 ? <span>{t("knowledgeOps.citation_missing_count", { count: item.citation_missing_count })}</span> : null}
                    {item.avg_latency_ms > 0 ? <span>{t("knowledgeOps.avg_latency_count", { count: Math.round(item.avg_latency_ms) })}</span> : null}
                  </div>
                </div>
              ))
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm font-medium">
              <Tags className="size-4" /> {t("knowledgeOps.attribution_title")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <p className="text-xs text-muted-foreground">{t("knowledgeOps.attribution_subtitle")}</p>
            <div className="grid grid-cols-2 gap-2">
              {ATTRIBUTIONS.map((category) => (
                <div key={category} className="flex items-center justify-between rounded border p-2 text-sm">
                  <span>{t(`knowledgeOps.attribution_${category}`)}</span>
                  <span className="font-medium">{compact(attributionCount(category))}</span>
                </div>
              ))}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="flex items-center gap-2 text-sm font-medium">
              <Database className="size-4" /> {t("knowledgeOps.cost_attribution_title")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            <p className="text-xs text-muted-foreground">{t("knowledgeOps.cost_attribution_subtitle")}</p>
            {costRows.length === 0 ? (
              <p className="py-4 text-center text-sm text-muted-foreground">{t("knowledgeOps.cost_attribution_empty")}</p>
            ) : (
              costRows.slice(0, 20).map((row) => (
                <div
                  key={`${row.tenant_id}-${row.project_id}-${row.dataset_id}-${row.profile_id}-${row.assistant_id}-${row.run_id}`}
                  className={`rounded border p-2 ${row.status === "exceeded" ? "border-destructive" : ""}`}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
                      <span className="rounded bg-muted px-1.5 py-0.5">{t("knowledgeOps.cost_dataset")}</span>
                      <span className="font-mono">{row.dataset_id || "—"}</span>
                      <span className="rounded bg-muted px-1.5 py-0.5">{t("knowledgeOps.cost_profile")}</span>
                      <span className="font-mono">{row.profile_id || "—"}</span>
                      <span className="rounded bg-muted px-1.5 py-0.5">{t("knowledgeOps.cost_assistant")}</span>
                      <span className="font-mono">{row.assistant_id || "—"}</span>
                    </div>
                    <span
                      className={
                        row.status === "exceeded" ? "text-destructive" : row.status === "warning" ? "text-amber-600" : "text-muted-foreground"
                      }
                    >
                      {t(`knowledgeOps.cost_status_${row.status}`)}
                    </span>
                  </div>
                  <div className="mt-2 flex flex-wrap gap-2 text-xs text-muted-foreground">
                    <span>{t("knowledgeOps.cost_requests", { count: compact(row.requests) })}</span>
                    <span>{t("knowledgeOps.cost_tokens", { count: compact(row.used_tokens) })}</span>
                    <span>{t("knowledgeOps.cost_budget", { count: row.budget_token_limit > 0 ? compact(row.budget_token_limit) : "—" })}</span>
                    <span>{t("knowledgeOps.cost_amount", { amount: row.estimated_cost.toFixed(4) })}</span>
                  </div>
                </div>
              ))
            )}
          </CardContent>
        </Card>
      </section>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="flex items-center gap-2 text-sm font-medium">
            <CircleAlert className="size-4" /> {t("knowledgeOps.pending_badcases")}
            <span className="ml-1 rounded bg-muted px-1.5 py-0.5 text-xs">{eventTotal}</span>
          </CardTitle>
          <select
            value={attributionFilter}
            onChange={(event) => setAttributionFilter(event.target.value)}
            aria-label={t("knowledgeOps.attribution_title")}
            className="mt-2 w-full max-w-56 rounded border bg-background px-2 py-1 text-sm"
          >
            <option value="">{t("knowledgeOps.attribution_filter_all")}</option>
            {ATTRIBUTIONS.map((category) => (
              <option key={category} value={category}>
                {t(`knowledgeOps.attribution_${category}`)}
              </option>
            ))}
          </select>
          <select
            value={abstainFilter}
            onChange={(event) => setAbstainFilter(event.target.value)}
            aria-label={t("qa.answerability.label")}
            className="mt-2 w-full max-w-56 rounded border bg-background px-2 py-1 text-sm"
          >
            <option value="">{t("qa.answerability.filter_all")}</option>
            {ANSWERABILITY_FILTER_GROUPS.map((group) => (
              <optgroup key={group.labelKey} label={t(group.labelKey)}>
                {group.reasons.map((reason) => (
                  <option key={reason} value={reason}>
                    {answerabilityLabel(t, reason)}
                  </option>
                ))}
              </optgroup>
            ))}
          </select>
        </CardHeader>
        <CardContent className="space-y-3">
          {canManage ? (
            <div className="flex flex-wrap items-center gap-2 rounded border p-2">
              <span className="text-xs text-muted-foreground">{t("knowledgeOps.convert_target")}</span>
              <select
                className="min-w-48 rounded border bg-background px-2 py-1 text-sm"
                value={evalSetId}
                onChange={(event) => setEvalSetId(event.target.value)}
              >
                <option value="">{t("knowledgeOps.select_eval_set")}</option>
                {evalSets.map((item) => (
                  <option key={item.id} value={item.id}>{item.name}</option>
                ))}
              </select>
            </div>
          ) : null}
          {events.length === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">{t("knowledgeOps.no_pending_badcases")}</p>
          ) : (
            events.map((event) => (
              <div key={event.id} className="rounded border p-3">
                <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                      <span className="rounded bg-muted px-1.5 py-0.5">{event.app_type}</span>
                      <span className={event.status === "failed" ? "text-destructive" : "text-amber-600"}>
                        {t(`knowledgeOps.${statusLabelKey[event.status] ?? "status_completed"}`)}
                      </span>
                      {event.attribution_source === "owner_legacy" ? (
                        <span className="rounded bg-amber-100 px-1.5 py-0.5 text-[10px] text-amber-900 dark:bg-amber-900/40 dark:text-amber-100">
                          {t("knowledgeOps.legacy_owner_badge")}
                        </span>
                      ) : null}
                      {event.feedback_rating === "negative" ? (
                        <span className="rounded bg-primary/10 px-1.5 py-0.5 text-primary">
                          {t(`knowledgeOps.attribution_${event.feedback_attribution || "unclassified"}`)}
                        </span>
                      ) : null}
                      <AnswerabilityBadge claim={event.answerability} showEvidence />
                      <span>{new Date(event.created_at).toLocaleString()}</span>
                      <span>{t("knowledgeOps.citations_count", { count: event.citations_count })}</span>
                      <span>{t("knowledgeOps.tokens_count", { count: compact(event.tokens_in + event.tokens_out) })}</span>
                    </div>
                    <p className="mt-2 line-clamp-2 text-sm font-medium">{event.question}</p>
                    {event.answer_excerpt ? (
                      <p className="mt-1 line-clamp-2 text-xs text-muted-foreground">{event.answer_excerpt}</p>
                    ) : null}
                    {event.content_redacted ? (
                      <span className="mt-1 inline-block rounded bg-amber-100 px-1.5 py-0.5 text-[10px] text-amber-900 dark:bg-amber-900/40 dark:text-amber-100">
                        {t("knowledgeOps.content_redacted_badge")}
                      </span>
                    ) : null}
                  </div>
                  <div className="flex shrink-0 flex-wrap gap-2">
                    {event.content_redacted ? null : (
                      <Button
                        size="sm"
                        variant={localizationEventId === event.id ? "default" : "outline"}
                        onClick={() => setLocalizationEventId(event.id)}
                      >
                        {t("knowledgeOps.localization_locate")}
                      </Button>
                    )}
                    {canManage && !event.content_redacted ? (
                      <>
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={reviewing === event.id}
                          onClick={() => void convertToEval(event)}
                        >
                          {t("knowledgeOps.convert_to_eval")}
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={reviewing === event.id}
                          onClick={() => void review(event, "resolved")}
                        >
                          <CheckCircle2 className="size-4" /> {t("knowledgeOps.mark_resolved")}
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={reviewing === event.id}
                          onClick={() => void review(event, "ignored")}
                        >
                          {t("knowledgeOps.ignore")}
                        </Button>
                      </>
                    ) : (
                      <span className="shrink-0 rounded bg-muted px-2 py-0.5 text-xs">
                        {t(`knowledgeOps.${reviewLabelKey[event.review_status] ?? "review_open"}`)}
                      </span>
                    )}
                  </div>
                </div>
              </div>
            ))
          )}
        </CardContent>
      </Card>

      <FeedbackLocalizationCard eventId={localizationEventId} />

      <KnowledgeTasksCard
        tasks={tasks}
        summary={taskSummary}
        canManage={Boolean(canManage)}
        reviewing={reviewing}
        evalSets={evalSets}
        evalSetId={evalSetId}
        onEvalSetIdChange={setEvalSetId}
        onCreateTask={createTask}
        onUpdateTask={updateTask}
        onRetrievalTest={runTaskRetrievalTest}
      />
      <MetricContractBoard />
      {/* doc/301 T20: proxy metrics are separate from the metric contract above on
          purpose — the contract states gate targets, this states what the product is
          doing right now, and merging them would make a proxy look like a gate. */}
      <AnswerQualityProxyCard />
      {/* doc/301 T19: the weekly sample is the *drill-down* of the citation-missing
          rate above — same question, different population (sampled turns, not all
          turns), so it is a separate card rather than another column. */}
      <CitationAuditCard />
      <QualitySamplingCard />
      <KnowledgeStrategyQualityGatePanel />
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-sm font-medium">
            <RefreshCw className="size-4" /> {t("knowledgeOps.recovery_queue")}
            <span className="ml-1 rounded bg-muted px-1.5 py-0.5 text-xs">{recoveryTotal}</span>
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          {recoveries.length === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">{t("knowledgeOps.recovery_empty")}</p>
          ) : (
            recoveries.map((item) => (
              <div key={item.run.id} className="rounded border p-3">
                <div className="flex flex-col gap-3 lg:flex-row lg:items-start lg:justify-between">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                      <span className="rounded bg-muted px-1.5 py-0.5">{item.run.kind}</span>
                      <span className="rounded bg-muted px-1.5 py-0.5">{item.unknown_age_bucket}</span>
                      <span className={item.unknown_seconds >= 72 * 3600 ? "text-destructive" : item.unknown_seconds >= 24 * 3600 ? "text-amber-600" : ""}>
                        {t("knowledgeOps.recovery_age", { seconds: item.unknown_seconds })}
                      </span>
                      <span className="rounded bg-muted px-1.5 py-0.5">
                        {t(`knowledgeOps.recovery_state_${item.run.recovery_state || "pending_recovery"}`)}
                      </span>
                      <span>{t("knowledgeOps.recovery_no_match_count", { count: item.run.recovery_no_match_count })}</span>
                      {item.evidence?.queried_at ? <span>{new Date(item.evidence.queried_at).toLocaleString()}</span> : null}
                    </div>
                    <p className="mt-2 font-mono text-xs">{item.run.id}</p>
                    {item.evidence?.probe_error ? (
                      <p className="mt-1 text-xs text-destructive">{t("knowledgeOps.recovery_probe_error")}: {item.evidence.probe_error}</p>
                    ) : null}
                    <p className="mt-1 text-xs text-muted-foreground">
                      {item.evidence?.manifest_complete
                        ? t("knowledgeOps.recovery_manifest_complete")
                        : t("knowledgeOps.recovery_manifest_incomplete")}
                      {item.evidence?.artifact_total ? ` · ${item.evidence.artifact_total}` : ""}
                    </p>
                  </div>
                  {canOperateCompilation ? (
                    <div className="flex shrink-0 flex-wrap gap-2">
                      <Button size="sm" variant="secondary" disabled={reviewing === item.run.id} onClick={() => void probeRecovery(item.run)}>
                        {t("knowledgeOps.recovery_probe")}
                      </Button>
                      {item.run.recovery_state === "needs_approval" ? (
                        <Button size="sm" disabled={reviewing === item.run.id} onClick={() => void requestRecoveryApproval(item.run, "confirm_downstream_absent")}>
                          {t("knowledgeOps.recovery_request_confirmation")}
                        </Button>
                      ) : null}
                      {item.run.state === "reconciled" && item.run.recovery_state === "downstream_absent_confirmed" ? (
                        <Button size="sm" disabled={reviewing === item.run.id} onClick={() => void requestRecoveryApproval(item.run, "create_replacement_run")}>
                          {t("knowledgeOps.recovery_request_replacement")}
                        </Button>
                      ) : null}
                    </div>
                  ) : null}
                </div>
              </div>
            ))
          )}
        </CardContent>
      </Card>
      <TraceRunLookup />
    </div>
  );
};

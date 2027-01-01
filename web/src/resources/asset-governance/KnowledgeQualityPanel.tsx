import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw } from "lucide-react";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";

export interface QualityLayerMetric {
  key: string;
  label: string;
  numerator: number;
  denominator: number;
  value: number | null;
  reason?: string;
  hint?: string;
}

export interface QualityLayerCard {
  key: string;
  title: string;
  as_of: string;
  summary: string;
  metrics: QualityLayerMetric[];
  how_to_improve: string;
}

export interface QualityLayersView {
  as_of: string;
  layers: QualityLayerCard[];
  binding_coverage: { bound: number; partial: number; unbound: number; total: number };
  scoring_policy: string;
  scoring_note: string;
  legacy_excluded: string[];
}

export interface QualityGateCheck {
  status: string;
  detail: string;
  wait_on?: string;
  source: string;
}

export interface QualityGateView {
  dataset_id: string;
  retrieval_regression: QualityGateCheck;
  answer_regression: QualityGateCheck;
  retrieval_regression_mode: string;
  advisory_accept_required: boolean;
  answer_judge_run_id?: string;
  answer_judge_accuracy?: number | null;
  answer_judge_threshold?: number | null;
}

interface QualitySampleBatch {
  id: string;
  period_start: string;
  period_end: string;
  quota: number;
  sampled_count: number;
  triggered_by: string;
  created_at: string;
}

interface QualitySampleItem {
  id: string;
  review_status: string;
  attribution?: string;
}

interface QualitySamplingOverview {
  batch: QualitySampleBatch;
  total: number;
  pending: number;
  passed: number;
  issue: number;
  attribution: Record<string, number>;
}

interface WeeklyQualityReportContent {
  week_start: string;
  week_end: string;
  as_of: string;
  empty_tenant: boolean;
  answer_quality?: { turns: number; answered: number; abstained: number };
  answer_note?: string;
  datasets?: Array<{
    dataset_id: string;
    name: string;
    retrieval_regression: QualityGateCheck;
    answer_regression: QualityGateCheck;
  }>;
  sampling?: {
    batch_id?: string;
    quota: number;
    sampled_count: number;
    pending: number;
    passed: number;
    issue: number;
    attribution?: Record<string, number>;
  } | null;
  sampling_note?: string;
  citation_note?: string;
  citation_audits?: Array<{ id: string; status?: string }>;
  answer_judge?: {
    calibration_id?: string;
    calibration_state?: string;
    threshold?: number | null;
    blocking?: boolean;
    active_protocols?: number;
    valid_calibrations?: number;
    completed_judge_runs?: number;
    degraded_judge_runs?: number;
    judge_runs_window_days?: number;
    latest_judge_run_id?: string;
    latest_judge_run_status?: string;
    latest_judge_accuracy?: number | null;
    latest_judge_degraded_reason?: string;
    note?: string;
  };
  judge_note?: string;
}

interface AnswerJudgeRun {
  id: string;
  evaluation_run_id: string;
  protocol_id: string;
  model_route: string;
  model_version: string;
  status: string;
  total: number;
  passed: number;
  failed: number;
  uncertain: number;
  unverifiable: number;
  accuracy?: number | null;
  degraded: boolean;
  reason?: string;
  created_at: string;
  completed_at?: string | null;
}

interface EvaluationRunOption {
  id: string;
  eval_set_id: string;
  status: string;
  execution_mode: string;
  created_at: string;
}

interface WeeklyQualityReport {
  id: string;
  week_start: string;
  week_end: string;
  version: number;
  generated_by: string;
  trigger_source: string;
  generated_at: string;
  updated_at: string;
  content: WeeklyQualityReportContent;
}

const percent = (value: number | null) =>
  value === null ? null : `${Math.round(value * 1000) / 10}%`;

export const KnowledgeQualityPanel = ({
  datasets,
  onOpenEvalCases,
}: {
  datasets: Array<{ id: string; name: string }>;
  onOpenEvalCases?: () => void;
}) => {
  const t = useTranslate();
  const notify = useNotify();
  const [view, setView] = useState<QualityLayersView | null>(null);
  const [loading, setLoading] = useState(true);
  const [datasetId, setDatasetId] = useState("");
  const [gates, setGates] = useState<QualityGateView | null>(null);
  const [gateLoading, setGateLoading] = useState(false);
  const [sampling, setSampling] = useState<QualitySamplingOverview | null>(null);
  const [reports, setReports] = useState<WeeklyQualityReport[]>([]);
  const [judgeRuns, setJudgeRuns] = useState<AnswerJudgeRun[]>([]);
  const [evalRuns, setEvalRuns] = useState<EvaluationRunOption[]>([]);
  const [selectedEvalRun, setSelectedEvalRun] = useState("");
  const [reportBusy, setReportBusy] = useState(false);
  const [judgeBusy, setJudgeBusy] = useState(false);
  const { canAccess: canReadGovernance } = useCanAccess({ resource: "tenant", action: "governance.read" });
  const { canAccess: canReadOps } = useCanAccess({ resource: "knowledge-ops", action: "read" });
  const { canAccess: canManageOps } = useCanAccess({ resource: "knowledge-ops", action: "manage" });
  const { canAccess: canReadJudge } = useCanAccess({ resource: "eval-judge", action: "read" });
  const { canAccess: canManageJudge } = useCanAccess({ resource: "eval-judge", action: "manage" });

  const fail = useCallback((error: unknown) => {
    notify(
      error instanceof ApiError
        ? error.displayMessage
        : error instanceof Error
          ? error.message
          : t("assetGovernance.operation_failed"),
      { type: "error" },
    );
  }, [notify, t]);

  const loadLayers = useCallback(async () => {
    if (!canReadOps) {
      setView(null);
      setLoading(false);
      return;
    }
    setLoading(true);
    try {
      const data = await unwrap(api.get<ApiEnvelope<QualityLayersView>>("/quality/layers"));
      setView(data);
    } catch (error) {
      fail(error);
    } finally {
      setLoading(false);
    }
  }, [canReadOps, fail]);

  const loadWeeklyReports = useCallback(async () => {
    if (!canReadGovernance) return;
    try {
      const reportPage = await unwrap(
        api.get<ApiEnvelope<{ items: WeeklyQualityReport[]; total: number }>>(
          "/knowledge-ops/weekly-reports?page=1&page_size=8",
        ),
      );
      setReports(reportPage?.items ?? []);
    } catch {
      setReports([]);
    }
  }, [canReadGovernance]);

  const loadSampling = useCallback(async () => {
    if (!canReadOps) {
      setSampling(null);
      return;
    }
    try {
      const batchPage = await unwrap(
        api.get<ApiEnvelope<{ items: QualitySampleBatch[]; total: number }>>(
          "/knowledge-ops/samples/batches?page=1&page_size=1",
        ),
      );
      const batch = batchPage?.items?.[0];
      if (!batch) {
        setSampling(null);
        return;
      }
      const itemPage = await unwrap(
        api.get<ApiEnvelope<{ items: QualitySampleItem[]; total: number }>>(
          `/knowledge-ops/samples/batches/${batch.id}/items?page=1&page_size=500`,
        ),
      );
      const items = itemPage?.items ?? [];
      const attribution: Record<string, number> = {};
      let pending = 0;
      let passed = 0;
      let issue = 0;
      for (const item of items) {
        if (item.review_status === "passed") passed++;
        else if (item.review_status === "issue") {
          issue++;
          if (item.attribution) {
            attribution[item.attribution] = (attribution[item.attribution] ?? 0) + 1;
          }
        } else pending++;
      }
      setSampling({
        batch,
        total: itemPage?.total ?? items.length,
        pending,
        passed,
        issue,
        attribution,
      });
    } catch {
      setSampling(null);
    }
  }, [canReadOps]);

  const loadJudgeRuns = useCallback(async () => {
    try {
      const page = await unwrap(
        api.get<ApiEnvelope<{ items: AnswerJudgeRun[]; total: number }>>(
          "/eval-judge/runs?page=1&page_size=5",
        ),
      );
      setJudgeRuns(page?.items ?? []);
    } catch {
      setJudgeRuns([]);
    }
  }, []);

  const loadEvalRuns = useCallback(async () => {
    try {
      const page = await unwrap(
        api.get<ApiEnvelope<{ items: EvaluationRunOption[]; total: number }>>(
          "/evaluation-runs?page=1&page_size=50",
        ),
      );
      setEvalRuns(
        (page?.items ?? []).filter(
          (run) => run.status === "COMPLETED" && run.execution_mode === "manual_result",
        ),
      );
    } catch {
      setEvalRuns([]);
    }
  }, []);

  useEffect(() => {
    if (canReadOps) void loadLayers();
    else {
      setView(null);
      setLoading(false);
    }
  }, [canReadOps, loadLayers]);

  useEffect(() => {
    if (canReadOps) void loadSampling();
    else setSampling(null);
  }, [canReadOps, loadSampling]);

  useEffect(() => {
    void loadWeeklyReports();
  }, [loadWeeklyReports]);

  useEffect(() => {
    if (canReadJudge) void loadJudgeRuns();
  }, [canReadJudge, loadJudgeRuns]);

  useEffect(() => {
    if (canManageJudge) void loadEvalRuns();
  }, [canManageJudge, loadEvalRuns]);

  const generateWeeklyReport = useCallback(async () => {
    if (!canReadGovernance) return;
    setReportBusy(true);
    try {
      await unwrap(api.post<ApiEnvelope<unknown>>("/knowledge-ops/weekly-reports/generate", {}));
      notify(t("assetGovernance.quality_weekly_generated"), { type: "success" });
      await loadWeeklyReports();
    } catch (error) {
      fail(error);
    } finally {
      setReportBusy(false);
    }
  }, [canReadGovernance, fail, loadWeeklyReports, notify, t]);

  const requestJudgeRun = useCallback(async () => {
    if (!selectedEvalRun) {
      notify(t("assetGovernance.quality_judge_select_required"), { type: "warning" });
      return;
    }
    setJudgeBusy(true);
    try {
      await unwrap(api.post<ApiEnvelope<unknown>>("/eval-judge/runs", { evaluation_run_id: selectedEvalRun }));
      notify(t("assetGovernance.quality_judge_run_started"), { type: "success" });
      setSelectedEvalRun("");
      await loadJudgeRuns();
    } catch (error) {
      fail(error);
    } finally {
      setJudgeBusy(false);
    }
  }, [fail, loadJudgeRuns, notify, selectedEvalRun, t]);

  const loadGates = useCallback(async (id: string) => {
    if (!id) {
      setGates(null);
      return;
    }
    setGateLoading(true);
    try {
      const data = await unwrap(api.get<ApiEnvelope<QualityGateView>>(`/datasets/${id}/quality-gates`));
      setGates(data);
    } catch (error) {
      fail(error);
    } finally {
      setGateLoading(false);
    }
  }, [fail]);

  const gateStatusKey = (status: string) => {
    switch (status) {
      case "passed":
        return "assetGovernance.quality_gate_status_passed";
      case "advisory":
        return "assetGovernance.quality_gate_status_advisory";
      case "blocking":
        return "assetGovernance.quality_gate_status_blocking";
      case "wait_human":
        return "assetGovernance.quality_gate_status_wait_human";
      default:
        return "assetGovernance.quality_gate_status_skipped";
    }
  };

  const statusTone = (status: string) =>
    status === "passed"
      ? "bg-emerald-500/10 text-emerald-700"
      : status === "blocking"
        ? "bg-destructive/10 text-destructive"
        : status === "advisory"
          ? "bg-amber-500/10 text-amber-700"
          : "bg-muted";

  const renderGate = (key: string, titleKey: string, check?: QualityGateCheck) => {
    if (!check) return null;
    return (
      <div className="rounded border p-3" data-testid={`quality-gate-${key}`}>
        <div className="flex items-center justify-between gap-2">
          <span className="text-sm font-medium">{t(titleKey)}</span>
          <span className={`rounded px-2 py-0.5 text-xs ${statusTone(check.status)}`}>
            {t(gateStatusKey(check.status))}
          </span>
        </div>
        <p className="mt-1 text-xs text-muted-foreground">{check.detail}</p>
        {key === "answer" && (gates?.answer_judge_accuracy !== undefined || gates?.answer_judge_threshold !== undefined) ? (
          <p className="mt-1 text-xs text-muted-foreground" data-testid="quality-gate-answer-judge">
            {t("assetGovernance.quality_gate_answer_judge_details", {
              accuracy: percent(gates?.answer_judge_accuracy ?? null) ?? t("assetGovernance.quality_indeterminate"),
              threshold: percent(gates?.answer_judge_threshold ?? null) ?? t("assetGovernance.quality_indeterminate"),
              run: gates?.answer_judge_run_id || "-",
            })}
          </p>
        ) : null}
        {check.wait_on ? (
          <p className="mt-1 text-xs text-muted-foreground">
            {t("assetGovernance.quality_gate_wait_on")}: {check.wait_on}
          </p>
        ) : null}
      </div>
    );
  };

  return (
    <div className="space-y-4">
      {canReadOps ? (
        <>
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <h2 className="text-lg font-semibold">{t("assetGovernance.quality_layers_title")}</h2>
          <p className="text-sm text-muted-foreground">{t("assetGovernance.quality_layers_subtitle")}</p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void loadLayers()} disabled={loading}>
          <RefreshCw className="size-4" /> {t("assetGovernance.refresh")}
        </Button>
      </div>

      <div className="rounded border bg-muted/40 p-3 text-xs text-muted-foreground" data-testid="quality-scoring-note">
        <p>{t("assetGovernance.quality_scoring_note")}</p>
        {view ? (
          <p className="mt-1">
            {t("assetGovernance.quality_legacy_excluded")}: {view.legacy_excluded.join(", ")}
          </p>
        ) : null}
      </div>

      {loading ? (
        <div className="grid gap-3 lg:grid-cols-3">
          {[0, 1, 2].map((index) => <Skeleton key={index} className="h-56 rounded" />)}
        </div>
      ) : (
        <div className="grid gap-3 lg:grid-cols-3">
          {(view?.layers ?? []).map((layer) => (
            <Card key={layer.key} data-testid={`quality-layer-${layer.key}`}>
              <CardHeader className="pb-2">
                <CardTitle className="text-base">
                  {t(`assetGovernance.quality_layer_${layer.key}`)}
                </CardTitle>
                <p className="text-xs text-muted-foreground">{layer.summary}</p>
              </CardHeader>
              <CardContent className="space-y-2">
                {layer.metrics.map((metric) => {
                  const displayed = percent(metric.value);
                  return (
                    <div key={metric.key} className="rounded border p-2" data-testid={`quality-metric-${metric.key}`}>
                      <div className="flex items-baseline justify-between gap-2">
                        <span className="text-sm">{t(`assetGovernance.quality_metric_${metric.key}`)}</span>
                        <span className="font-medium">
                          {displayed ?? t("assetGovernance.quality_indeterminate")}
                        </span>
                      </div>
                      <p className="text-xs text-muted-foreground">{metric.numerator} / {metric.denominator}</p>
                      {displayed === null && metric.reason ? (
                        <p className="text-xs text-amber-700">{metric.reason}</p>
                      ) : null}
                    </div>
                  );
                })}
                <p className="text-xs text-muted-foreground">{layer.how_to_improve}</p>
              </CardContent>
            </Card>
          ))}
        </div>
      )}

      {view ? (
        <Card data-testid="quality-binding-coverage">
          <CardContent className="flex flex-col gap-2 p-3 text-sm sm:flex-row sm:items-center sm:justify-between">
            <div>
              <span className="font-medium">{t("assetGovernance.quality_binding_coverage")}</span>
              <span className="ml-2 text-muted-foreground">
                {t("assetGovernance.quality_binding_bound")} {view.binding_coverage.bound} /{" "}
                {t("assetGovernance.quality_binding_partial")} {view.binding_coverage.partial} /{" "}
                {t("assetGovernance.quality_binding_unbound")} {view.binding_coverage.unbound} ·{" "}
                {t("assetGovernance.quality_binding_total")} {view.binding_coverage.total}
              </span>
            </div>
            {onOpenEvalCases ? (
              <Button size="sm" variant="outline" onClick={onOpenEvalCases}>
                {t("assetGovernance.quality_open_eval_cases")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
        </>
      ) : null}

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">{t("assetGovernance.quality_gates_title")}</CardTitle>
          <p className="text-xs text-muted-foreground">{t("assetGovernance.quality_gates_subtitle")}</p>
        </CardHeader>
        <CardContent className="space-y-3">
          <div className="flex flex-col gap-2 sm:flex-row">
            <select
              className="h-9 flex-1 rounded border bg-background px-2 text-sm"
              aria-label={t("assetGovernance.quality_gates_dataset")}
              value={datasetId}
              onChange={(event) => setDatasetId(event.target.value)}
            >
              <option value="">{t("assetGovernance.quality_gates_select_dataset")}</option>
              {datasets.map((item) => (
                <option key={item.id} value={item.id}>{item.name}</option>
              ))}
            </select>
            <Button
              size="sm"
              variant="outline"
              disabled={!datasetId || gateLoading}
              onClick={() => void loadGates(datasetId)}
            >
              {t("assetGovernance.quality_gates_check")}
            </Button>
          </div>
          {gates ? (
            <div className="space-y-3">
              <div className="grid gap-3 md:grid-cols-2">
                {renderGate(
                  "retrieval",
                  "assetGovernance.quality_gate_retrieval",
                  gates.retrieval_regression,
                )}
                {renderGate(
                  "answer",
                  "assetGovernance.quality_gate_answer",
                  gates.answer_regression,
                )}
              </div>
              <p className="text-xs text-muted-foreground">
                {t("assetGovernance.quality_gate_mode")}: {gates.retrieval_regression_mode} ·{" "}
                {gates.advisory_accept_required
                  ? t("assetGovernance.quality_gate_advisory_accept_required")
                  : t("assetGovernance.quality_gate_advisory_not_required")}
              </p>
            </div>
          ) : null}
        </CardContent>
      </Card>

      {canReadJudge ? (
        <Card data-testid="quality-answer-judge">
          <CardHeader className="pb-2">
            <CardTitle className="text-base">{t("assetGovernance.quality_judge_title")}</CardTitle>
            <p className="text-xs text-muted-foreground">{t("assetGovernance.quality_judge_subtitle")}</p>
          </CardHeader>
          <CardContent className="space-y-2 text-sm">
            {judgeRuns.length === 0 ? (
              <p className="text-muted-foreground">{t("assetGovernance.quality_judge_empty")}</p>
            ) : (
              judgeRuns.map((run) => (
                <div key={run.id} className="rounded border p-2 text-xs" data-testid={`quality-judge-run-${run.id}`}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="font-medium">
                      {run.model_route}
                      {run.model_version ? ` · ${run.model_version}` : ""}
                    </span>
                    <span className="text-muted-foreground">{run.status}</span>
                  </div>
                  <p className="mt-1 text-muted-foreground">
                    {t("assetGovernance.quality_judge_run_line", {
                      run: run.id,
                      accuracy:
                        run.accuracy !== undefined && run.accuracy !== null
                          ? percent(run.accuracy)
                          : t("assetGovernance.quality_indeterminate"),
                      total: run.total,
                      passed: run.passed,
                      failed: run.failed,
                      uncertain: run.uncertain,
                      unverifiable: run.unverifiable,
                    })}
                  </p>
                  {run.degraded || run.reason ? (
                    <p className="mt-1 text-amber-700">
                      {t("assetGovernance.quality_judge_degraded")}: {run.reason || "-"}
                    </p>
                  ) : null}
                </div>
              ))
            )}
            {canManageJudge ? (
              <div className="flex flex-wrap items-center gap-2 border-t pt-2">
                <select
                  className="h-8 rounded border bg-background px-2 text-xs"
                  aria-label={t("assetGovernance.quality_judge_select_run")}
                  value={selectedEvalRun}
                  onChange={(event) => setSelectedEvalRun(event.target.value)}
                >
                  <option value="">{t("assetGovernance.quality_judge_select_run")}</option>
                  {evalRuns.map((run) => (
                    <option key={run.id} value={run.id}>
                      {run.id} · {run.eval_set_id}
                    </option>
                  ))}
                </select>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={judgeBusy || !selectedEvalRun}
                  onClick={() => void requestJudgeRun()}
                  data-testid="quality-judge-request"
                >
                  {t("assetGovernance.quality_judge_run_action")}
                </Button>
              </div>
            ) : null}
          </CardContent>
        </Card>
      ) : null}

      {canReadOps || canReadGovernance ? (
      <div className="grid gap-3 lg:grid-cols-2">
        {canReadOps ? (
        <Card data-testid="quality-sampling-overview">
          <CardHeader className="pb-2">
            <CardTitle className="text-base">{t("assetGovernance.quality_sampling_title")}</CardTitle>
            <p className="text-xs text-muted-foreground">{t("assetGovernance.quality_sampling_subtitle")}</p>
          </CardHeader>
          <CardContent className="space-y-2 text-sm">
            {!sampling ? (
              <p className="text-muted-foreground">{t("assetGovernance.quality_sampling_empty")}</p>
            ) : (
              <>
                <p className="font-medium">
                  {sampling.batch.period_start} ~ {sampling.batch.period_end}
                </p>
                <p className="text-xs text-muted-foreground">
                  {t("assetGovernance.quality_sampling_counts", {
                    quota: sampling.batch.quota,
                    sampled: sampling.total,
                    pending: sampling.pending,
                    passed: sampling.passed,
                    issue: sampling.issue,
                  })}
                </p>
                {Object.keys(sampling.attribution).length > 0 ? (
                  <p className="text-xs text-muted-foreground">
                    {t("assetGovernance.quality_sampling_attribution")}:{" "}
                    {Object.entries(sampling.attribution)
                      .map(([key, value]) => `${t(`assetGovernance.quality_sampling_attribution_${key}`, { defaultValue: key })} ${value}`)
                      .join(" · ")}
                  </p>
                ) : null}
              </>
            )}
          </CardContent>
        </Card>
        ) : null}

        {canReadGovernance ? (
        <Card data-testid="quality-weekly-reports">
          <CardHeader className="pb-2">
            <div className="flex items-start justify-between gap-2">
              <div>
                <CardTitle className="text-base">{t("assetGovernance.quality_weekly_reports_title")}</CardTitle>
                <p className="text-xs text-muted-foreground">{t("assetGovernance.quality_weekly_reports_subtitle")}</p>
              </div>
              {canManageOps && canReadGovernance ? (
                <Button
                  size="sm"
                  variant="outline"
                  disabled={reportBusy}
                  onClick={() => void generateWeeklyReport()}
                  data-testid="quality-weekly-generate"
                >
                  {t("assetGovernance.quality_weekly_generate")}
                </Button>
              ) : null}
            </div>
          </CardHeader>
          <CardContent className="space-y-2">
            {reports.length === 0 ? (
              <p className="text-sm text-muted-foreground">{t("assetGovernance.quality_weekly_reports_empty")}</p>
            ) : (
              reports.map((report) => {
                const content = report.content ?? ({} as WeeklyQualityReportContent);
                const judge = content.answer_judge;
                return (
                  <div key={report.id} className="rounded border p-3 text-xs" data-testid={`quality-weekly-report-${report.id}`}>
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-sm font-medium">
                        {report.week_start} ~ {report.week_end}
                      </span>
                      <span className="text-muted-foreground">
                        v{report.version} · {t(`assetGovernance.quality_weekly_trigger_${report.trigger_source}`, {
                          defaultValue: report.trigger_source,
                        })}
                      </span>
                    </div>
                    {content.empty_tenant ? (
                      <p className="mt-1 text-muted-foreground">{t("assetGovernance.quality_weekly_empty_tenant")}</p>
                    ) : null}
                    <p className="mt-1 text-muted-foreground">
                      {t("assetGovernance.quality_weekly_answer_line", {
                        turns: content.answer_quality?.turns ?? 0,
                        answered: content.answer_quality?.answered ?? 0,
                        abstained: content.answer_quality?.abstained ?? 0,
                      })}
                    </p>
                    {content.answer_note ? <p className="mt-1 text-amber-700">{content.answer_note}</p> : null}
                    <p className="mt-1 text-muted-foreground">
                      {content.sampling
                        ? t("assetGovernance.quality_weekly_sampling_line", {
                            sampled: content.sampling.sampled_count,
                            pending: content.sampling.pending,
                            passed: content.sampling.passed,
                            issue: content.sampling.issue,
                          })
                        : content.sampling_note || t("assetGovernance.quality_weekly_sampling_none")}
                    </p>
                    <p className="mt-1 text-muted-foreground">
                      {t("assetGovernance.quality_weekly_judge_line", {
                        state: t(
                          `assetGovernance.quality_judge_state_${judge?.calibration_state || "unconfigured"}`,
                          { defaultValue: judge?.calibration_state || "unconfigured" },
                        ),
                        accuracy:
                          judge?.latest_judge_accuracy !== undefined && judge?.latest_judge_accuracy !== null
                            ? percent(judge.latest_judge_accuracy)
                            : t("assetGovernance.quality_indeterminate"),
                        completed: judge?.completed_judge_runs ?? 0,
                        degraded: judge?.degraded_judge_runs ?? 0,
                      })}
                    </p>
                    {judge?.latest_judge_degraded_reason ? (
                      <p className="mt-1 text-amber-700">{judge.latest_judge_degraded_reason}</p>
                    ) : null}
                    {judge?.note ? <p className="mt-1 text-muted-foreground">{judge.note}</p> : null}
                    <p className="mt-1 text-muted-foreground">
                      {content.citation_audits && content.citation_audits.length > 0
                        ? t("assetGovernance.quality_weekly_citation_line", {
                            count: content.citation_audits.length,
                          })
                        : content.citation_note || t("assetGovernance.quality_weekly_citation_line", { count: 0 })}
                    </p>
                    {content.datasets && content.datasets.length > 0 ? (
                      <p className="mt-1 text-muted-foreground">
                        {t("assetGovernance.quality_weekly_datasets_line", {
                          count: content.datasets.length,
                          blocking: content.datasets.filter(
                            (ds) =>
                              ds.retrieval_regression.status === "blocking" ||
                              ds.answer_regression.status === "blocking",
                          ).length,
                        })}
                      </p>
                    ) : null}
                    <p className="mt-1 text-muted-foreground">
                      {t("assetGovernance.quality_weekly_updated_at")}:{" "}
                      {new Date(report.updated_at || report.generated_at).toLocaleString()}
                    </p>
                  </div>
                );
              })
            )}
          </CardContent>
        </Card>
        ) : null}
      </div>
      ) : null}
    </div>
  );
};

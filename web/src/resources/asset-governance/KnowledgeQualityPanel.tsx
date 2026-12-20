import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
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
    setLoading(true);
    try {
      const data = await unwrap(api.get<ApiEnvelope<QualityLayersView>>("/quality/layers"));
      setView(data);
    } catch (error) {
      fail(error);
    } finally {
      setLoading(false);
    }
  }, [fail]);

  useEffect(() => {
    void loadLayers();
  }, [loadLayers]);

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
    </div>
  );
};

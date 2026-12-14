/**
 * KnowledgeFreshnessBoard – the workspace-wide freshness surface (doc/306 §14 P0a, doc/331).
 *
 * One endpoint, `GET /knowledge-freshness/overview`, and the same three rules the dataset
 * panel follows (see freshness-types.ts): three independent readings, `unknown` is not
 * healthy, and there is no merged score.
 *
 * The overview row also carries dimension-less convenience scalars (`failed`, `pending`,
 * `review_due`, `expired`). They are deliberately NOT what this page renders: a table cell
 * called "failed" that mixes a failed publish with a failed sync is exactly the collapsed
 * view doc/319 §R-01 is about. Every number below comes from `row.summary[dimension]`.
 *
 * The promise reading (`row.sla`, `totals.sla`) follows the same rule: it is printed per
 * dimension and never as one score, `within` stays neutral, and "0 overdue" is only shown
 * beside the number of rows that could be measured at all. Each row also names the scope
 * whose policy judges it, so a reader can tell "the workspace default" from "this dataset
 * tightened it" without leaving the page.
 */
import { useCallback, useEffect, useState } from "react";
import { useCreatePath, useNotify, useTranslate } from "ra-core";
import { Link } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw, TimerReset } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  coverageText,
  isUnmeasured,
  policySourceLabelKey,
  slaTotals,
  stateTone,
  type DimensionCounters,
  type FreshnessDimension,
  type KnowledgeFreshnessOverview,
  type SLACounts,
} from "../datasets/freshness-types";

const DIMENSION_TITLE_KEYS: Record<FreshnessDimension, string> = {
  sync_health: "datasets.freshness_sync_health",
  publication: "datasets.freshness_publication",
  validity: "datasets.freshness_validity",
};
const DIMENSION_HINT_KEYS: Record<FreshnessDimension, string> = {
  sync_health: "datasets.freshness_sync_health_hint",
  publication: "datasets.freshness_publication_hint",
  validity: "datasets.freshness_validity_hint",
};
const DIMENSIONS: FreshnessDimension[] = ["sync_health", "publication", "validity"];

export const KnowledgeFreshnessBoard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const createPath = useCreatePath();
  const [data, setData] = useState<KnowledgeFreshnessOverview | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setFailed(false);
    try {
      const overview = await unwrap(
        api.get<ApiEnvelope<KnowledgeFreshnessOverview>>("/knowledge-freshness/overview"),
      );
      setData(overview);
    } catch (error) {
      setFailed(true);
      setData(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.freshness_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
  }, [notify, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const totals = data?.totals;
  const datasets = data?.datasets ?? [];
  const promise = slaTotals(totals?.sla);

  return (
    <div className="space-y-3" data-testid="knowledge-freshness-board">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <TimerReset className="size-4" aria-hidden />
          <span className="font-medium">{t("datasets.freshness_center_title")}</span>
          <span className="text-xs text-muted-foreground">
            {t("datasets.freshness_center_subtitle")}
          </span>
          {totals && (
            <span
              className="text-xs text-muted-foreground"
              data-testid="freshness-center-sla"
              data-overdue={promise.overdue}
              data-measured={promise.measured}
            >
              {t("datasets.freshness_sla_summary", {
                overdue: promise.overdue,
                measured: promise.measured,
              })}
            </span>
          )}
        </div>
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => void load()}
          aria-label={t("datasets.freshness_refresh")}
          data-testid="freshness-center-refresh"
        >
          <RefreshCw className="size-3" aria-hidden />
          {t("datasets.freshness_refresh")}
        </button>
      </div>

      {loading && !data && <Skeleton className="h-24 w-full" data-testid="freshness-center-loading" />}

      {failed && (
        <div className="text-xs text-destructive" data-testid="freshness-center-error">
          {t("datasets.freshness_load_failed")}
        </div>
      )}

      {!loading && !failed && datasets.length === 0 && (
        <div className="text-xs text-muted-foreground" data-testid="freshness-center-empty">
          {t("datasets.freshness_center_empty")}
        </div>
      )}

      {totals && datasets.length > 0 && (
        <>
          <div className="grid gap-2 md:grid-cols-3">
            {DIMENSIONS.map((dimension) => {
              const counters = totals[dimension] as DimensionCounters;
              const dimensionSLA = (totals.sla?.[dimension] ?? undefined) as
                | SLACounts
                | undefined;
              return (
                <Card
                  key={dimension}
                  data-testid={`freshness-center-dimension-${dimension}`}
                  data-unmeasured={isUnmeasured(counters)}
                >
                  <CardHeader className="pb-2">
                    <CardTitle className="text-sm">{t(DIMENSION_TITLE_KEYS[dimension])}</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-1 text-xs text-muted-foreground">
                    <div data-testid={`freshness-center-coverage-${dimension}`}>
                      {t("datasets.freshness_coverage")}：{coverageText(counters)}
                    </div>
                    <div className="flex flex-wrap gap-1">
                      {Object.entries(counters)
                        .filter(([key]) => !["total", "observed", "coverage_pct"].includes(key))
                        .filter(([, value]) => typeof value === "number" && value > 0)
                        .map(([state, value]) => (
                          <Badge key={state} variant={stateTone(state).variant} data-state={state}>
                            {t(stateTone(state).labelKey, { _: state })} {value as number}
                          </Badge>
                        ))}
                    </div>
                    {dimensionSLA && (
                      <div data-testid={`freshness-center-sla-${dimension}`}>
                        {t("datasets.freshness_sla_dimension", {
                          overdue: dimensionSLA.overdue,
                          measured: dimensionSLA.measured,
                        })}
                      </div>
                    )}
                    {isUnmeasured(counters) && (
                      <div data-testid={`freshness-center-unmeasured-${dimension}`}>
                        {t(DIMENSION_HINT_KEYS[dimension])}
                      </div>
                    )}
                  </CardContent>
                </Card>
              );
            })}
          </div>

          <div className="space-y-1" data-testid="freshness-center-datasets">
            {datasets.map((row) => (
              <div
                key={row.dataset_id}
                className="flex flex-wrap items-center gap-2 rounded-md border p-2 text-xs"
                data-testid="freshness-center-row"
              >
                <Link
                  to={createPath({ resource: "datasets", type: "show", id: row.dataset_id })}
                  className="font-medium underline-offset-2 hover:underline"
                >
                  {row.name || row.dataset_id}
                </Link>
                <span className="text-muted-foreground">
                  {t("datasets.freshness_sources")} {row.total_sources}
                </span>
                {row.policy && (
                  <Badge
                    variant={row.policy.configured ? "secondary" : "outline"}
                    data-testid="freshness-center-policy"
                    data-source={row.policy.source}
                    title={row.policy.basis || undefined}
                  >
                    {t(policySourceLabelKey(row.policy.source))}
                  </Badge>
                )}
                {DIMENSIONS.map((dimension) => {
                  const counters = (row.summary?.[dimension] ?? {
                    total: 0,
                    observed: 0,
                    coverage_pct: 0,
                    unknown: 0,
                  }) as DimensionCounters;
                  const rowSLA = row.sla?.[dimension];
                  return (
                    <span key={dimension} data-testid={`freshness-center-row-${dimension}`}>
                      <span className="text-muted-foreground">
                        {t(DIMENSION_TITLE_KEYS[dimension])}
                      </span>{" "}
                      {coverageText(counters)}
                      {rowSLA && (
                        <span data-testid={`freshness-center-row-sla-${dimension}`}>
                          {" · "}
                          {t("datasets.freshness_sla_dimension", {
                            overdue: rowSLA.overdue,
                            measured: rowSLA.measured,
                          })}
                        </span>
                      )}
                    </span>
                  );
                })}
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  );
};

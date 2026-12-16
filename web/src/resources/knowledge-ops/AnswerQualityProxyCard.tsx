import { useCallback, useEffect, useState } from "react";
import type { ReactNode } from "react";
import { useTranslate } from "ra-core";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { StackedTable } from "@/components/ui/stacked-table";
import { api } from "../../lib/api";

// Q&A proxy metrics (doc/301 §5.9 QA-3 / T20).
//
// Two rules from the plan are enforced by the markup rather than by a comment:
//
//   - **A rate never renders without its denominator.** Every cell prints the ratio and,
//     underneath, `n/m`. A reader who distrusts the percentage can redo the division.
//   - **`null` is 暂无判定, never 0%.** `formatRate` answers the dictionary word when the
//     rate is null/undefined/NaN, because "no denominator" and "measured zero" are
//     different facts and only one of them is good news.
//
// The caveat line under the title is not decoration: the plan requires the page to state
// that these are online proxies with selection bias, so the coverage number is rendered
// from the payload's own `bias` block instead of being hard-coded in the UI.

interface Envelope<T> {
  code: number;
  data: T;
}

interface QualityBucket {
  week_start?: string;
  week_end?: string;
  turns: number;
  answered: number;
  abstained: number;
  citations_missing: number;
  feedback_answered: number;
  negative_answered: number;
  abstain_rate: number | null;
  citation_missing_rate: number | null;
  false_answer_proxy: number | null;
  feedback_coverage: number | null;
  similarity_samples: number;
  similarity_p50: number | null;
  similarity_p90: number | null;
}

interface QualityBias {
  methodology: string;
  week_basis: string;
  feedback_coverage: number | null;
  unlabelled_answered: number;
  window_weeks: number;
  weeks_clamped: boolean;
}

export interface AnswerQualityPayload {
  window: { from: string; to: string };
  weeks: QualityBucket[];
  totals: QualityBucket;
  bias: QualityBias;
}

/**
 * Shape check before the payload reaches the render.
 *
 * A card that trusts any 200 body blanks the whole board when the response shape moves:
 * React throws during render, and the page loses its other panels too. Treating an
 * unexpected shape as a failed load keeps the failure local and legible.
 */
export function isAnswerQualityPayload(value: unknown): value is AnswerQualityPayload {
  if (!value || typeof value !== "object") return false;
  const candidate = value as Partial<AnswerQualityPayload>;
  return (
    Array.isArray(candidate.weeks) &&
    typeof candidate.totals === "object" &&
    candidate.totals !== null &&
    typeof candidate.bias === "object" &&
    candidate.bias !== null
  );
}

/** Exported for the test: a `null` rate is a word, not a number. */
export function formatRate(
  value: number | null | undefined,
  t: (key: string, options?: Record<string, unknown>) => string,
): string {
  if (value === null || value === undefined || Number.isNaN(value)) {
    return t("knowledgeOps.quality_ratio_unavailable");
  }
  return `${(value * 100).toFixed(1)}%`;
}

/** The denominator hint under a rate: `n/m`, so the reader can recompute it. */
function denominator(
  numerator: number,
  total: number,
  t: (key: string, options?: Record<string, unknown>) => string,
): string {
  return t("knowledgeOps.quality_denominator", { numerator, denominator: total });
}

function weekLabel(bucket: QualityBucket): string {
  if (!bucket.week_start) return "";
  return bucket.week_start.slice(0, 10);
}

/** The four rate columns and the two counts each one divides, in one place. */
type RateKey =
  | "abstain_rate"
  | "citation_missing_rate"
  | "false_answer_proxy"
  | "feedback_coverage";

const RATE_DENOMINATORS: Record<
  RateKey,
  { numerator: keyof QualityBucket; denominator: keyof QualityBucket }
> = {
  abstain_rate: { numerator: "abstained", denominator: "turns" },
  citation_missing_rate: { numerator: "citations_missing", denominator: "answered" },
  false_answer_proxy: { numerator: "negative_answered", denominator: "feedback_answered" },
  feedback_coverage: { numerator: "feedback_answered", denominator: "answered" },
};

/** One metric value: rate on top, denominator underneath. */
function RateValue({
  rate,
  hint,
  label,
  unavailableLabel,
}: {
  rate: string;
  hint: string;
  label: string;
  unavailableLabel: string;
}) {
  const unavailable = rate === unavailableLabel;
  return (
    <div data-testid={`quality-cell-${label}`}>
      <div className={unavailable ? "text-sm text-muted-foreground" : "text-sm font-medium"}>
        {rate}
      </div>
      <div className="text-xs text-muted-foreground">{hint}</div>
    </div>
  );
}

/** The two similarity quantiles: three decimals, plus the sample count they rest on. */
function QuantileValue({
  value,
  samples,
  t,
  testId,
}: {
  value: number | null | undefined;
  samples: number;
  t: (key: string, options?: Record<string, unknown>) => string;
  testId?: string;
}) {
  return (
    <div data-testid={testId}>
      <div className="text-sm font-medium">
        {value === null || value === undefined
          ? t("knowledgeOps.quality_ratio_unavailable")
          : value.toFixed(3)}
      </div>
      <div className="text-xs text-muted-foreground">
        {t("knowledgeOps.quality_similarity_hint", { count: samples })}
      </div>
    </div>
  );
}

export function AnswerQualityProxyCard({ weeks = 8 }: { weeks?: number }) {
  const t = useTranslate();
  const [payload, setPayload] = useState<AnswerQualityPayload | null>(null);
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const res = await api.get<Envelope<AnswerQualityPayload>>(
        `/knowledge-ops/answer-quality?weeks=${weeks}`,
      );
      const data: unknown = res?.data?.data;
      if (!isAnswerQualityPayload(data)) {
        setPayload(null);
        setFailed(true);
        return;
      }
      setPayload(data);
      setFailed(false);
    } catch {
      // A failed load must not leave the previous numbers on screen: stale proxy metrics
      // are indistinguishable from current ones, and the board is used to decide staffing.
      setPayload(null);
      setFailed(true);
    } finally {
      setLoading(false);
    }
  }, [weeks]);

  useEffect(() => {
    void load();
  }, [load]);

  const unavailable = t("knowledgeOps.quality_ratio_unavailable");
  const totals = payload?.totals;

  /** A rate cell: the ratio, plus the two counts it was divided from. */
  const rateValue = (bucket: QualityBucket, key: RateKey, labelPrefix = "") => {
    const spec = RATE_DENOMINATORS[key];
    return (
      <RateValue
        label={`${labelPrefix}${key}`}
        unavailableLabel={unavailable}
        rate={formatRate(bucket[key], t)}
        hint={denominator(
          bucket[spec.numerator] as number,
          bucket[spec.denominator] as number,
          t,
        )}
      />
    );
  };

  /** The totals row, keyed by column: a footer is a row of values, not a record. */
  const footerCells = (bucket: QualityBucket): Record<string, ReactNode> => ({
    week: t("knowledgeOps.quality_week_total"),
    abstain_rate: rateValue(bucket, "abstain_rate", "total_"),
    citation_missing_rate: rateValue(bucket, "citation_missing_rate", "total_"),
    false_answer_proxy: rateValue(bucket, "false_answer_proxy", "total_"),
    feedback_coverage: rateValue(bucket, "feedback_coverage", "total_"),
    similarity_p50: (
      <QuantileValue
        t={t}
        value={bucket.similarity_p50}
        samples={bucket.similarity_samples}
        testId="quality-cell-total_similarity"
      />
    ),
    similarity_p90: (
      <QuantileValue t={t} value={bucket.similarity_p90} samples={bucket.similarity_samples} />
    ),
  });

  return (
    <Card data-testid="answer-quality-proxy">
      <CardHeader>
        <CardTitle>{t("knowledgeOps.quality_title")}</CardTitle>
        <p className="text-xs text-muted-foreground">{t("knowledgeOps.quality_subtitle")}</p>
      </CardHeader>
      <CardContent className="space-y-3">
        {loading ? (
          <Skeleton className="h-24 w-full" />
        ) : failed || !payload ? (
          <p className="text-sm text-muted-foreground">{t("knowledgeOps.quality_load_failed")}</p>
        ) : payload.weeks.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t("knowledgeOps.quality_empty")}</p>
        ) : (
          <>
            <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
              <span>{t(`knowledgeOps.quality_methodology_${payload.bias.methodology}`)}</span>
              <span>{t(`knowledgeOps.quality_week_basis_${payload.bias.week_basis}`)}</span>
              <span data-testid="quality-bias-coverage">
                {payload.bias.feedback_coverage === null ||
                payload.bias.feedback_coverage === undefined
                  ? t("knowledgeOps.quality_bias_coverage_unavailable")
                  : t("knowledgeOps.quality_bias_coverage", {
                      rate: formatRate(payload.bias.feedback_coverage, t),
                      count: payload.bias.unlabelled_answered,
                    })}
              </span>
              {payload.bias.weeks_clamped ? (
                <span>{t("knowledgeOps.quality_clamped", { weeks: payload.bias.window_weeks })}</span>
              ) : null}
            </div>
            <StackedTable
              testId="answer-quality"
              minWidth="md:min-w-[860px]"
              rowKey={(week) => week.week_start ?? week.week_end ?? "week"}
              rows={payload.weeks}
              footer={totals ? { className: "font-medium", cells: footerCells(totals) } : undefined}
              columns={[
                {
                  key: "week",
                  label: t("knowledgeOps.quality_week"),
                  className: "text-xs",
                  render: (week) => weekLabel(week),
                },
                {
                  key: "abstain_rate",
                  label: t("knowledgeOps.quality_abstain_rate"),
                  render: (week) => rateValue(week, "abstain_rate"),
                },
                {
                  key: "citation_missing_rate",
                  label: t("knowledgeOps.quality_citation_missing_rate"),
                  render: (week) => rateValue(week, "citation_missing_rate"),
                },
                {
                  key: "false_answer_proxy",
                  label: t("knowledgeOps.quality_false_answer_proxy"),
                  render: (week) => rateValue(week, "false_answer_proxy"),
                },
                {
                  key: "feedback_coverage",
                  label: t("knowledgeOps.quality_feedback_coverage"),
                  render: (week) => rateValue(week, "feedback_coverage"),
                },
                {
                  key: "similarity_p50",
                  label: t("knowledgeOps.quality_similarity_p50"),
                  render: (week) => (
                    <QuantileValue
                      t={t}
                      value={week.similarity_p50}
                      samples={week.similarity_samples}
                      testId="quality-cell-similarity_p50"
                    />
                  ),
                },
                {
                  key: "similarity_p90",
                  label: t("knowledgeOps.quality_similarity_p90"),
                  render: (week) => (
                    <QuantileValue
                      t={t}
                      value={week.similarity_p90}
                      samples={week.similarity_samples}
                      testId="quality-cell-similarity_p90"
                    />
                  ),
                },
              ]}
            />
          </>
        )}
      </CardContent>
    </Card>
  );
}

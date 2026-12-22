/**
 * DatasetFreshnessPanel – the P0a freshness surface for one dataset (doc/306 §9, doc/331).
 *
 * Reads two endpoints and renders what they say:
 *   GET /datasets/:id/freshness          counters per dimension + declared gaps
 *   GET /datasets/:id/freshness/sources  one row per source, with the backend's `actions`
 *
 * Four constraints, each of which has a test in DatasetFreshnessPanel.test.tsx:
 *
 *   a. the frontend does not decide a business state. Every badge prints the state the
 *      backend sent (`sync_health.state`, `publication_freshness.state`, `content_validity
 *      .state`); nothing here derives, upgrades or guesses one from timestamps or counts.
 *   b. `unknown` is never drawn as healthy. It is muted, labelled "未观测", and it carries
 *      the backend's `reason` verbatim — an operator reading "unknown" needs the reason,
 *      not a green dot.
 *   c. the three dimensions are never merged and never summed. Three cards, three
 *      coverages, no total, no score, no worst-of badge at the top.
 *   d. every button comes from the backend's `actions` list. An action this build cannot
 *      serve is shown as a chip with the reason, never as a button that 404s.
 *
 * Two readings that are easy to drop and are therefore rendered explicitly:
 *   * `unavailable_stages` — "we cannot produce `indexed_at` yet" is information;
 *   * `policy.configured === false` — no SLA is compared, so no due time is shown, and
 *     the panel says why instead of printing 0 minutes as if it were a threshold.
 *
 * The policy block also names *which* scope answered (this dataset or the workspace
 * default), because a threshold on screen is worthless if the reader cannot tell whose
 * it is: the same panel is read by someone tuning one dataset and by someone who set the
 * workspace promise, and only one of them is looking at their own edit.
 *
 * The SLA reading is a side reading, never a fourth dimension: it is printed next to each
 * of the three states (constraint `c` keeps them unmerged), `within` is drawn neutral
 * because a kept promise is not a success verdict, and the "N overdue" count divides by
 * the rows that were actually measured.
 *
 * The sources list folds by table (doc/410 §9.4). The fold is display only — see
 * `freshness-groups.ts` for the four rules it obeys — and it disappears when there is
 * nothing to fold (one group), so a single-binding dataset is unchanged. Headings carry
 * the table name and how many rows this page holds for it, never a state: the three
 * badges on each row stay the only verdicts, and they are never summed into one.
 */
import { useCallback, useEffect, useState } from "react";
import { useNotify, useRecordContext, useTranslate } from "ra-core";
import { Link } from "react-router-dom";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Clock3, Info, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { useDatasetFacts } from "@/lib/dataset-refresh";
import { useDatasetScope } from "./useDatasetScope";
import { groupFreshnessSources } from "./freshness-groups";
import {
  coverageText,
  isUnmeasured,
  ITEM_DIMENSION_KEYS,
  policySourceLabelKey,
  SLA_LABEL_KEYS,
  slaTone,
  slaTotals,
  stateTone,
  type DatasetFreshness,
  type DatasetFreshnessPage,
  type DimensionCounters,
  type DimensionReading,
  type FreshnessDimension,
  type FreshnessPolicy,
  type FreshnessSourceItem,
  type SLACounts,
} from "./freshness-types";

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

/**
 * Actions this build can serve, mirroring `service.FreshnessActionRoutes`.
 *
 * `view_status` opens the logical document's three dimensions — a page that exists
 * (`logical-documents/:id/show`). Anything else the backend may advertise later is drawn as
 * a chip with a reason, never as a button: a control that resolves to nothing is a worse lie
 * than an absent control.
 *
 * `rescan_dataset` used to be here as an unservable chip. It is gone from the backend too
 * (doc/339 §4 N-04: no route rescans a dataset), so this build keeps no copy of a capability
 * that does not exist; the tests still exercise the unservable path with a synthetic name, so
 * the guard survives the next backend slip.
 */
export const SERVEABLE_ACTIONS = ["view_status"] as const;

/**
 * Where a serveable action goes. Deliberately explicit: a backend action name that this map
 * does not know stays a chip, so adding an action to the API cannot silently create a link
 * to a route the frontend never implemented.
 */
export const ACTION_TARGETS: Record<string, (item: FreshnessSourceItem) => string> = {
  view_status: (item) => `/logical-documents/${encodeURIComponent(item.logical_document_id)}/show`,
};

const StateBadge = ({ block }: { block: DimensionReading }) => {
  const t = useTranslate();
  const tone = stateTone(block.state);
  return (
    <Badge variant={tone.variant} data-state={block.state} data-testid="freshness-state-badge">
      {t(tone.labelKey, { _: block.state })}
    </Badge>
  );
};

/**
 * The promise reading for one dimension. It is a sibling of StateBadge, never a
 * replacement: a row can be `failed` and `within` (the failure is not lateness), or
 * `healthy` and `overdue` (nothing is broken, we are just late).
 */
const SLABadge = ({ sla }: { sla: DimensionReading["sla"] }) => {
  const t = useTranslate();
  if (!sla) return null;
  const tone = slaTone(sla.state);
  const overdue =
    sla.state === "overdue" && sla.overdue_minutes ? ` +${sla.overdue_minutes}m` : "";
  return (
    <Badge
      variant={tone.variant}
      data-sla={sla.state}
      data-testid="freshness-sla-badge"
      title={t(SLA_LABEL_KEYS[sla.state])}
    >
      {t(tone.labelKey)}
      {overdue}
    </Badge>
  );
};

/**
 * The policy that judges this dataset, with the scope that answered it named out loud.
 * Four thresholds are printed even when they are empty: "not compared" is a reading, and
 * a blank line would look like a zero.
 */
const PolicyBlock = ({ policy, sla }: { policy: FreshnessPolicy; sla: SLACounts }) => {
  const t = useTranslate();
  const unconfigured = !policy.configured;
  const minutes = (value: number | null | undefined, emptyKey: string) =>
    value === null || value === undefined ? t(emptyKey) : `${value} min`;
  return (
    <div
      className="rounded-md border bg-muted/30 p-2 text-xs"
      data-testid="freshness-policy"
      data-configured={policy.configured}
      data-source={policy.source}
    >
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{t("datasets.freshness_policy_title")}</span>
        <Badge variant={unconfigured ? "outline" : "secondary"} data-testid="freshness-policy-source">
          {t(policySourceLabelKey(policy.source))}
        </Badge>
        <span className="text-muted-foreground" data-testid="freshness-policy-overdue">
          {t("datasets.freshness_sla_overdue_count", {
            overdue: sla.overdue,
            measured: sla.measured,
          })}
        </span>
      </div>
      {unconfigured ? (
        <div className="mt-1 text-muted-foreground" data-testid="freshness-policy-unconfigured">
          {policy.basis || t("datasets.freshness_policy_unconfigured")}
        </div>
      ) : (
        <div
          className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-muted-foreground"
          data-testid="freshness-policy-thresholds"
        >
          <span>
            {t("datasets.freshness_sync_health")}：
            {minutes(policy.sync_sla_minutes, "datasets.freshness_policy_not_compared")}
          </span>
          <span>
            {t("datasets.freshness_publication")}：
            {minutes(policy.publish_sla_minutes, "datasets.freshness_policy_not_compared")}
          </span>
          <span>
            {t("datasets.freshness_policy_check_interval")}：
            {minutes(policy.check_interval_minutes, "datasets.freshness_policy_stored_only")}
          </span>
          <span>
            {t("datasets.freshness_policy_review_days")}：
            {policy.content_review_days === null || policy.content_review_days === undefined
              ? t("datasets.freshness_policy_not_compared")
              : `${policy.content_review_days} ${t("datasets.freshness_policy_days")}`}
          </span>
        </div>
      )}
      {policy.updated_by && (
        <div className="mt-0.5 text-muted-foreground" data-testid="freshness-policy-updated-by">
          {t("datasets.freshness_policy_updated_by", { who: policy.updated_by })}
        </div>
      )}
    </div>
  );
};

const DimensionCard = ({
  dimension,
  counters,
  sla,
}: {
  dimension: FreshnessDimension;
  counters: DimensionCounters;
  sla?: SLACounts;
}) => {
  const t = useTranslate();
  const unmeasured = isUnmeasured(counters);
  return (
    <Card data-testid={`freshness-dimension-${dimension}`} data-unmeasured={unmeasured}>
      <CardHeader className="pb-2">
        <CardTitle className="text-sm">{t(DIMENSION_TITLE_KEYS[dimension])}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-1 text-xs text-muted-foreground">
        <div data-testid={`freshness-coverage-${dimension}`}>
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
        {sla && (
          <div data-testid={`freshness-sla-${dimension}`}>
            {t("datasets.freshness_sla_dimension", {
              overdue: sla.overdue,
              measured: sla.measured,
            })}
          </div>
        )}
        {unmeasured && (
          <div className="flex items-start gap-1" data-testid={`freshness-unmeasured-${dimension}`}>
            <Info className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>{t(DIMENSION_HINT_KEYS[dimension])}</span>
          </div>
        )}
      </CardContent>
    </Card>
  );
};

const ActionChips = ({ actions, item }: { actions: string[]; item: FreshnessSourceItem }) => {
  const t = useTranslate();
  if (!actions.length) return null;
  return (
    <div className="flex flex-wrap gap-1" data-testid="freshness-actions">
      {actions.map((action) => {
        const serveable = (SERVEABLE_ACTIONS as readonly string[]).includes(action);
        const target = serveable ? ACTION_TARGETS[action]?.(item) : undefined;
        const label = t(`datasets.freshness_action_${action}`, { _: action });
        if (target) {
          return (
            <Badge
              key={action}
              variant="secondary"
              asChild
              data-action={action}
              data-serveable="true"
            >
              <Link to={target}>{label}</Link>
            </Badge>
          );
        }
        // Not serveable, or serveable with no page behind it in this build: a chip that says
        // so, and no `button` element to click. The tests assert both halves.
        return (
          <Badge
            key={action}
            variant="outline"
            data-action={action}
            data-serveable="false"
            title={t("datasets.freshness_action_unknown")}
          >
            {label} · {t("datasets.freshness_action_unavailable")}
          </Badge>
        );
      })}
    </div>
  );
};

const SourceRow = ({ item }: { item: FreshnessSourceItem }) => {
  const t = useTranslate();
  return (
    <div className="rounded-md border p-2 text-xs" data-testid="freshness-source-row">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="freshness-source-name">
          {item.name || item.source_key}
        </span>
        {(["sync_health", "publication", "validity"] as FreshnessDimension[]).map((dimension) => {
          const reading = item[ITEM_DIMENSION_KEYS[dimension]] as DimensionReading | undefined;
          return (
            <span key={dimension} className="flex items-center gap-1">
              <span className="text-muted-foreground">{t(DIMENSION_TITLE_KEYS[dimension])}</span>
              <StateBadge block={reading as DimensionReading} />
              <SLABadge sla={reading?.sla} />
            </span>
          );
        })}
      </div>
      {item.ledger_failure_reason && (
        <div className="mt-1 text-destructive" data-testid="freshness-ledger-failure">
          {item.ledger_failure_reason}
        </div>
      )}
      <div className="mt-1 space-y-0.5 text-muted-foreground">
        {(["sync_health", "publication", "validity"] as FreshnessDimension[]).map((dimension) => {
          const block = item[ITEM_DIMENSION_KEYS[dimension]] as DimensionReading;
          return block?.reason ? (
            <div key={dimension} data-testid={`freshness-reason-${dimension}`}>
              {t(DIMENSION_TITLE_KEYS[dimension])}：{block.reason}
            </div>
          ) : null;
        })}
      </div>
      <div className="mt-1">
        <ActionChips actions={item.actions ?? []} item={item} />
      </div>
    </div>
  );
};

/**
 * The sources list, folded by table when there is something to fold.
 *
 * `page.total` counts the whole dataset while `items` is one page, so a per-page heading
 * would print "3 篇" for a table that has 300: the head says what the counts are scoped to
 * whenever the two differ, instead of letting the reader assume.
 */
const SourceList = ({
  items,
  total,
  truncated,
}: {
  items: FreshnessSourceItem[];
  total: number;
  truncated: boolean;
}) => {
  const t = useTranslate();
  const groups = groupFreshnessSources(items);
  // One group is not a grouping: headings that say "this whole list is one table" add a
  // level of nesting and no information. This is what keeps a single-binding dataset (and
  // an uploads-only one) reading exactly as before.
  const grouped = groups.length > 1;
  const pageScoped = items.length < total;

  return (
    <div className="space-y-1">
      <div className="text-xs text-muted-foreground" data-testid="freshness-sources-head">
        {t("datasets.freshness_sources")}（{total}）
        {truncated && ` · ${t("datasets.freshness_truncated")}`}
        {pageScoped && ` · ${t("datasets.freshness_group_page_hint")}`}
      </div>
      <div className="space-y-1" data-testid="freshness-source-list" data-grouped={grouped}>
        {grouped && (
          <div className="text-xs text-muted-foreground" data-testid="freshness-group-hint">
            {t("datasets.freshness_group_hint")}
          </div>
        )}
        {grouped
          ? groups.map((group, index) => (
              // A native <details> rather than a state toggle: it collapses without
              // JavaScript, it is keyboard reachable and announced as a disclosure, and
              // "open" is the default reading of the list rather than something to click
              // for. Open by default because the panel is a reading, not a table of
              // contents.
              <details
                key={`${index}:${group.table}`}
                open
                className="rounded-md border bg-muted/30"
                data-testid="freshness-source-group"
                data-table={group.table}
                data-untabled={group.table === ""}
              >
                <summary className="flex cursor-pointer flex-wrap items-center gap-2 rounded-md px-2 py-1.5 text-xs">
                  <span className="font-mono font-medium" data-testid="freshness-group-name">
                    {group.table || t("datasets.freshness_group_untabled")}
                  </span>
                  <span className="text-muted-foreground" data-testid="freshness-group-count">
                    {t("datasets.freshness_group_count", { count: group.items.length })}
                  </span>
                  {group.table === "" && (
                    <Badge variant="outline" data-testid="freshness-group-untabled-hint">
                      {t("datasets.freshness_group_untabled_hint")}
                    </Badge>
                  )}
                </summary>
                <div className="space-y-1 p-1.5 pt-0">
                  {group.items.map((item) => (
                    <SourceRow key={item.source_key} item={item} />
                  ))}
                </div>
              </details>
            ))
          : items.map((item) => <SourceRow key={item.source_key} item={item} />)}
      </div>
    </div>
  );
};

export const DatasetFreshnessPanel = () => {
  const record = useRecordContext<{ id?: string; tenant_id?: string }>();
  const datasetId = record?.id;
  const { scopePath, ready } = useDatasetScope(record);
  const t = useTranslate();
  const notify = useNotify();

  const [detail, setDetail] = useState<DatasetFreshness | null>(null);
  const [page, setPage] = useState<DatasetFreshnessPage | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    if (!datasetId || !ready) return;
    setLoading(true);
    setFailed(false);
    try {
      const [head, rows] = await Promise.all([
        unwrap(
          api.get<ApiEnvelope<DatasetFreshness>>(
            scopePath(`/datasets/${encodeURIComponent(datasetId)}/freshness`),
          ),
        ),
        unwrap(
          api.get<ApiEnvelope<DatasetFreshnessPage>>(
            scopePath(`/datasets/${encodeURIComponent(datasetId)}/freshness/sources?page=1&page_size=50`),
          ),
        ),
      ]);
      setDetail(head);
      setPage(rows);
    } catch (error) {
      setFailed(true);
      setDetail(null);
      setPage(null);
      notify(error instanceof ApiError ? error.displayMessage : t("datasets.freshness_load_failed"), {
        type: "error",
      });
    } finally {
      setLoading(false);
    }
  }, [datasetId, notify, ready, scopePath, t]);

  useEffect(() => {
    void load();
  }, [load]);
  // The load above is the mount read; this is the "someone else moved the ledger" read (doc/375).
  // Freshness is computed from the ledger rows a restore rewrites, so it is a `sources` reader.
  useDatasetFacts(["sources"], load);

  const header = (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex items-center gap-2">
        <Clock3 className="size-4" aria-hidden />
        <span className="font-medium">{t("datasets.freshness_title")}</span>
        <span className="text-xs text-muted-foreground">{t("datasets.freshness_subtitle")}</span>
      </div>
      <button
        type="button"
        className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
        onClick={() => void load()}
        aria-label={t("datasets.freshness_refresh")}
        data-testid="freshness-refresh"
      >
        <RefreshCw className="size-3" aria-hidden />
        {t("datasets.freshness_refresh")}
      </button>
    </div>
  );

  if (loading && !detail) {
    return (
      <Card data-testid="freshness-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <Skeleton className="h-20 w-full" data-testid="freshness-loading" />
        </CardContent>
      </Card>
    );
  }

  if (failed) {
    return (
      <Card data-testid="freshness-panel">
        <CardHeader>{header}</CardHeader>
        <CardContent>
          <div className="text-xs text-destructive" data-testid="freshness-error">
            {t("datasets.freshness_load_failed")}
          </div>
        </CardContent>
      </Card>
    );
  }

  // Empty means "this dataset has no source at all". That is not the same as "all healthy",
  // and it is not the same as "all unknown" either — so it gets its own line.
  const empty = !detail || (detail.summary?.total_sources ?? 0) === 0;

  return (
    <Card data-testid="freshness-panel">
      <CardHeader>{header}</CardHeader>
      <CardContent className="space-y-2">
        {empty ? (
          <div className="text-xs text-muted-foreground" data-testid="freshness-empty">
            {t("datasets.freshness_empty")}
          </div>
        ) : (
          <>
            <div className="grid gap-2 md:grid-cols-3">
              {(["sync_health", "publication", "validity"] as FreshnessDimension[]).map((dimension) => (
                <DimensionCard
                  key={dimension}
                  dimension={dimension}
                  counters={detail.summary[dimension]}
                  sla={detail.summary.sla?.[dimension]}
                />
              ))}
            </div>

            {detail.policy && (
              <PolicyBlock policy={detail.policy} sla={slaTotals(detail.summary.sla)} />
            )}

            {detail.unavailable_stages?.length > 0 && (
              <div className="text-xs text-muted-foreground" data-testid="freshness-unavailable-stages">
                <div>{t("datasets.freshness_unavailable_stages")}</div>
                <ul className="list-disc pl-4">
                  {detail.unavailable_stages.map((stage) => (
                    <li key={stage}>{stage}</li>
                  ))}
                </ul>
              </div>
            )}

            <SourceList
              items={page?.items ?? []}
              total={page?.total ?? 0}
              truncated={detail.summary.truncated}
            />
          </>
        )}
      </CardContent>
    </Card>
  );
};

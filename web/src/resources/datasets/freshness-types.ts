/**
 * freshness-types.ts – the P0a freshness payloads, verbatim (doc/306 §9, doc/330/331).
 *
 * Three rules this file exists to enforce, because a component that gets them
 * wrong looks correct on screen:
 *
 * 1. There is no merged freshness. Sync Health, Publication and Validity are three
 *    independent readings with their own closed state sets. `unknown` in one says
 *    nothing about the other two, and there is no total, score or worst-of verdict.
 * 2. `unknown` is not a synonym for healthy. It means "not measured" — the backend
 *    says why in `reason`, and the UI repeats that reason instead of inventing one.
 * 3. `unavailable_stages` and `policy.configured === false` are readings too. Hiding
 *    them (or rendering a 0 %/0-minute SLA as if a threshold existed) turns "we do
 *    not measure this yet" into a claim that we do.
 */

/** Closed state sets, mirroring internal/model/document_freshness.go. */
export type SyncHealthState = "healthy" | "delayed" | "failed" | "unknown";
export type PublicationFreshnessState =
  | "up_to_date"
  | "pending"
  | "blocked"
  | "failed"
  | "unknown";
export type ContentValidityState = "valid" | "review_due" | "expired" | "unknown";

export type FreshnessDimension = "sync_health" | "publication" | "validity";

export interface StateWithReason<S extends string = string> {
  state: S;
  reason: string;
}

/**
 * The SLA reading that sits *beside* a state, never instead of it.
 *
 * `within` only means "the clock has not passed the promise" — it is not a success
 * colour and it never overrides a `failed`/`blocked` state. `unmeasured` means no
 * promise applies (nothing configured, or no anchor to measure from) and is drawn as
 * neutral as `unknown`. A fourth dimension does not exist: this is a side reading of
 * one of the three, and `overdue_minutes` is present only when `overdue`.
 */
export type SLAState = "within" | "overdue" | "unmeasured";

export interface SLAVerdict {
  state: SLAState;
  overdue_minutes?: number;
}

export interface SLACounts {
  measured: number;
  within: number;
  overdue: number;
  unmeasured: number;
}

export type SLASummary = Record<FreshnessDimension, SLACounts>;

/** One dimension of one row: its state, its reason, and the promise reading beside it. */
export interface DimensionReading<S extends string = string> extends StateWithReason<S> {
  sla?: SLAVerdict | null;
}

/** Per-dimension counters. `observed` = total - unknown; `coverage_pct` is derived per dimension. */
export interface DimensionCounters {
  total: number;
  observed: number;
  coverage_pct: number;
  unknown: number;
  [state: string]: number;
}

export interface FreshnessSummary {
  total_sources: number;
  scanned: number;
  truncated: boolean;
  sync_health: DimensionCounters;
  publication: DimensionCounters;
  validity: DimensionCounters;
  /**
   * Per-dimension promise readings for the same rows. `measured` is the denominator of
   * "N overdue": with no policy saved every count is 0, which is "we compare nothing",
   * not "nothing is late".
   */
  sla?: SLASummary;
}

export interface FreshnessPolicy {
  configured: boolean;
  /** Which scope answered: `dataset`, `tenant`, or `unconfigured`. */
  source: string;
  sync_sla_minutes: number | null;
  publish_sla_minutes: number | null;
  check_interval_minutes: number | null;
  content_review_days: number | null;
  /** Why the policy is unconfigured. Shown verbatim when `configured` is false. */
  basis: string;
  /** Who last wrote the scope that answered, and when. Absent when nothing is saved. */
  updated_by?: string;
  updated_at?: string | null;
}

/** The effective policy of one dataset, plus the row it pins versus what it inherits. */
export interface FreshnessDatasetOverride {
  dataset_id: string;
  name: string;
  policy: FreshnessPolicy;
  /** Only the thresholds this dataset pins; `null` here means "inherits the default". */
  own: FreshnessThresholds;
}

/** The four nullable thresholds, as written. `null` = inherit (override) / not compared (default). */
export interface FreshnessThresholds {
  sync_sla_minutes: number | null;
  publish_sla_minutes: number | null;
  check_interval_minutes: number | null;
  content_review_days: number | null;
}

export interface FreshnessPolicySettings {
  tenant: FreshnessPolicy;
  overrides: FreshnessDatasetOverride[];
}

export interface SourceTimeline {
  source_updated_at: string | null;
  observed_at: string | null;
  staged_at: string | null;
  indexed_at: string | null;
  verified_at: string | null;
  published_at: string | null;
  detect_lag_seconds: number | null;
  stage_lag_seconds: number | null;
  index_lag_seconds: number | null;
  verify_lag_seconds: number | null;
  publish_lag_seconds: number | null;
  end_to_end_lag_seconds: number | null;
  content_age_days: number | null;
}

export interface FreshnessSourceItem {
  source_key: string;
  name: string;
  /**
   * The source table this document came from, read by the backend out of the source key
   * (`doc/410 §8.5`), and empty when the key carries no table identity: a v1 binding
   * published `postgresql:<db>:<pk>.md`, a REST source has no tables, an upload has none
   * either. Empty is a reading, not a missing field — so the UI never guesses a table
   * from the display name.
   */
  table: string;
  logical_document_id: string;
  binding_id: string;
  provider: string;
  ledger_state: string;
  ledger_failure_reason: string;
  timeline: SourceTimeline;
  sync_health: DimensionReading<SyncHealthState>;
  publication_freshness: DimensionReading<PublicationFreshnessState>;
  content_validity: DimensionReading<ContentValidityState>;
  active_revision: number | null;
  latest_observed_fingerprint: string;
  active_fingerprint: string;
  sync_sla_due_at: string | null;
  publish_sla_due_at: string | null;
  last_run_id: string;
  acl_status: string;
  /**
   * Entry points the backend can actually serve. The UI renders exactly these — never a
   * button it decided would be useful — so an action that resolves to no route cannot be
   * drawn as if it worked.
   */
  actions: string[];
}

export interface DatasetFreshness {
  dataset_id: string;
  name: string;
  policy: FreshnessPolicy;
  summary: FreshnessSummary;
  worst_sources: Record<string, string>;
  last_checked_at: string | null;
  needs_attention: FreshnessSourceItem[];
  /** Stages whose timestamps this build cannot produce, each with the reason. */
  unavailable_stages: string[];
}

export interface DatasetFreshnessPage {
  items: FreshnessSourceItem[];
  total: number;
  page: number;
  page_size: number;
}

export interface OverviewDatasetRow {
  dataset_id: string;
  name: string;
  total_sources: number;
  scanned: number;
  truncated: boolean;
  sync_health_coverage_pct: number;
  publication_coverage_pct: number;
  validity_coverage_pct: number;
  failed: number;
  pending: number;
  review_due: number;
  expired: number;
  oldest_content_days: number | null;
  summary: FreshnessSummary;
  /** The promise this dataset is judged against, and whether it is its own or inherited. */
  policy?: FreshnessPolicy;
  sla?: SLASummary;
}

export interface KnowledgeFreshnessOverview {
  datasets: OverviewDatasetRow[];
  totals: FreshnessSummary & { datasets: number };
}

/** The dimension keys in the order the UI shows them; each is its own reading. */
export const FRESHNESS_DIMENSIONS: readonly FreshnessDimension[] = [
  "sync_health",
  "publication",
  "validity",
] as const;

/** Item-level keys: the same three readings, named for one document rather than a dataset. */
export const ITEM_DIMENSION_KEYS = {
  sync_health: "sync_health",
  publication: "publication_freshness",
  validity: "content_validity",
} as const;

export interface StateTone {
  /** Badge variant; `outline` is the muted "not measured" tone. */
  variant: "default" | "secondary" | "destructive" | "outline";
  /** i18n key for the label. Every state has one; none is ever blank. */
  labelKey: string;
  /** True for `unknown`: rendered muted, never with a success colour. */
  unknown: boolean;
}

/**
 * stateTone maps a backend state to how it is drawn. Pure and total: an unrecognised
 * state falls back to `unknown` rather than to a success tone — a new backend state must
 * show up as "not measured" in this build, not as "healthy".
 */
export function stateTone(state: string): StateTone {
  const key = `datasets.freshness_state_${state}`;
  switch (state) {
    case "healthy":
    case "up_to_date":
    case "valid":
      return { variant: "default", labelKey: key, unknown: false };
    case "delayed":
    case "pending":
    case "review_due":
      return { variant: "secondary", labelKey: key, unknown: false };
    case "failed":
    case "blocked":
    case "expired":
      return { variant: "destructive", labelKey: key, unknown: false };
    case "unknown":
      return { variant: "outline", labelKey: key, unknown: true };
    default:
      // Unknown vocabulary: still `unknown`, and the raw state is shown beside the label
      // by the component so a backend addition is visible instead of silently greyed.
      return { variant: "outline", labelKey: key, unknown: true };
  }
}

/**
 * SLA_LABEL_KEYS maps the three promise readings to their labels. There is no fourth
 * state, and no wording that turns `within` into "healthy": a row can be `failed` and
 * `within` at the same time, which is exactly why the reading is printed beside the
 * state instead of replacing it.
 */
export const SLA_LABEL_KEYS: Record<SLAState, string> = {
  within: "datasets.freshness_sla_within",
  overdue: "datasets.freshness_sla_overdue",
  unmeasured: "datasets.freshness_sla_unmeasured",
};

/**
 * slaTone keeps `within` deliberately neutral. Only `overdue` is drawn as a problem,
 * because a promise kept says nothing about the state it was kept for.
 */
export function slaTone(state: SLAState | undefined): StateTone {
  if (state === "overdue") {
    return { variant: "destructive", labelKey: SLA_LABEL_KEYS.overdue, unknown: false };
  }
  if (state === "within") {
    return { variant: "outline", labelKey: SLA_LABEL_KEYS.within, unknown: false };
  }
  return { variant: "outline", labelKey: SLA_LABEL_KEYS.unmeasured, unknown: true };
}

/** Sums the three promise readings into one "N overdue of M measured" reading. */
export function slaTotals(sla: SLASummary | undefined): SLACounts {
  const sum: SLACounts = { measured: 0, within: 0, overdue: 0, unmeasured: 0 };
  if (!sla) return sum;
  for (const dimension of FRESHNESS_DIMENSIONS) {
    const counts = sla[dimension];
    if (!counts) continue;
    sum.measured += counts.measured ?? 0;
    sum.within += counts.within ?? 0;
    sum.overdue += counts.overdue ?? 0;
    sum.unmeasured += counts.unmeasured ?? 0;
  }
  return sum;
}

/** i18n key naming the scope that answered a policy, so a panel never says "policy" alone. */
export function policySourceLabelKey(source: string): string {
  switch (source) {
    case "dataset":
      return "datasets.freshness_policy_source_dataset";
    case "tenant":
      return "datasets.freshness_policy_source_tenant";
    default:
      return "datasets.freshness_policy_source_unconfigured";
  }
}

/**
 * coverageText renders a dimension's coverage without inventing precision: 0 % observed is
 * reported as "0%（未观测）", not as a quality verdict.
 */
export function coverageText(counters: DimensionCounters): string {
  const observed = counters.observed ?? 0;
  const total = counters.total ?? 0;
  const pct = counters.coverage_pct ?? 0;
  return total === 0 ? "—" : `${pct}%（${observed}/${total}）`;
}

/** True when this dimension measured nothing at all — the honest "unknown" floor. */
export function isUnmeasured(counters: DimensionCounters): boolean {
  return (counters.observed ?? 0) === 0;
}

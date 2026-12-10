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
}

export interface FreshnessPolicy {
  configured: boolean;
  source: string;
  sync_sla_minutes: number | null;
  publish_sla_minutes: number | null;
  check_interval_minutes: number | null;
  content_review_days: number | null;
  /** Why the policy is unconfigured. Shown verbatim when `configured` is false. */
  basis: string;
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
  sync_health: StateWithReason<SyncHealthState>;
  publication_freshness: StateWithReason<PublicationFreshnessState>;
  content_validity: StateWithReason<ContentValidityState>;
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

/**
 * logical-document-status.ts – the payload behind `GET /api/v1/logical-documents/:id/status`
 * (doc/306 §9, doc/330/331), typed verbatim.
 *
 * This is the page `actions: ["view_status"]` points at, so it inherits the three rules of
 * freshness-types.ts:
 *
 * 1. The three dimensions are read, never merged. There is no total on this page either.
 * 2. `unknown` means "not measured" and carries the backend's `reason`; it is never drawn
 *    as a success.
 * 3. A timestamp that does not exist is `null` — and a `null` lag is *not* zero. The table
 *    renders "not produced" instead of a number, so `detect_lag_seconds: null` cannot be
 *    read as "detected instantly".
 */
import type {
  ContentValidityState,
  PublicationFreshnessState,
  SourceTimeline,
  StateWithReason,
  SyncHealthState,
} from "../datasets/freshness-types";

export type { SourceTimeline, StateWithReason };

export interface DocumentStatusBinding {
  connector_id: string;
  provider: string;
  enabled: boolean;
  status: string;
  last_run_at: string | null;
  last_error: string;
}

export interface DocumentStatusRuns {
  bindings: DocumentStatusBinding[];
  last_run_id: string;
  last_run_status: string;
  last_run_at: string | null;
  last_run_finished_at: string | null;
}

export interface DocumentStatusPublication {
  product_status: string;
  active_revision: number | null;
  active_ragflow_document_id: string;
  active_fingerprint: string;
  latest_observed_fingerprint: string;
  newest_revision: number | null;
  newest_revision_status: string;
  open_publish_attempt_id: string;
  open_publish_attempt_state: string;
  open_publish_attempt_engine_phase: string;
  last_publish_attempt_state: string;
  last_publish_attempt_error: string;
}

export interface DocumentStatus {
  logical_document_id: string;
  dataset_id: string;
  name: string;
  timeline: SourceTimeline;
  sync_health: StateWithReason<SyncHealthState>;
  publication_freshness: StateWithReason<PublicationFreshnessState>;
  content_validity: StateWithReason<ContentValidityState>;
  runs: DocumentStatusRuns;
  publication: DocumentStatusPublication;
  ledger_state: string;
  ledger_failure_reason: string;
  /** Stages this tenancy cannot answer yet, each `name: reason`, verbatim. */
  unavailable_stages: string[];
}

/** One row of the six-timestamp timeline plus its five derived lags. */
export interface TimelineRow {
  /** Timestamp field on the payload. */
  field: keyof SourceTimeline;
  /** i18n label key. */
  labelKey: string;
  /** The lag this timestamp anchors, if it anchors one. */
  lagField?: keyof SourceTimeline;
  lagLabelKey?: string;
}

/**
 * The timeline in the order an update travels: detected → staged → indexed → verified →
 * published. A missing stage stays a row with a null value; dropping the row would make a
 * deployment that cannot measure indexing look like a deployment with nothing to measure.
 */
export const TIMELINE_ROWS: readonly TimelineRow[] = [
  {
    field: "source_updated_at",
    labelKey: "logical_documents.timeline_source_updated_at",
  },
  {
    field: "observed_at",
    labelKey: "logical_documents.timeline_observed_at",
    lagField: "detect_lag_seconds",
    lagLabelKey: "logical_documents.lag_detect",
  },
  {
    field: "staged_at",
    labelKey: "logical_documents.timeline_staged_at",
    lagField: "stage_lag_seconds",
    lagLabelKey: "logical_documents.lag_stage",
  },
  {
    field: "indexed_at",
    labelKey: "logical_documents.timeline_indexed_at",
    lagField: "index_lag_seconds",
    lagLabelKey: "logical_documents.lag_index",
  },
  {
    field: "verified_at",
    labelKey: "logical_documents.timeline_verified_at",
    lagField: "verify_lag_seconds",
    lagLabelKey: "logical_documents.lag_verify",
  },
  {
    field: "published_at",
    labelKey: "logical_documents.timeline_published_at",
    lagField: "publish_lag_seconds",
    lagLabelKey: "logical_documents.lag_publish",
  },
] as const;

/** Length of `unavailable_stages` measured as data, not as a boolean. */
export function unmeasuredStages(status: DocumentStatus): string[] {
  return status.unavailable_stages ?? [];
}

/**
 * stageName splits the `name: reason` lines the backend emits so the UI can show the stage
 * as a label and the reason as its explanation. A line without a colon is a name with no
 * reason, not something to invent a reason for.
 */
export function stageName(line: string): string {
  const idx = line.indexOf(":");
  return idx === -1 ? line : line.slice(0, idx).trim();
}

export function stageReason(line: string): string {
  const idx = line.indexOf(":");
  return idx === -1 ? "" : line.slice(idx + 1).trim();
}

/**
 * lagText renders a lag without inventing zero for "not produced". `null` has three causes
 * (a missing endpoint timestamp, an unmeasured stage, a stage that has not happened yet) and
 * the page says so once instead of pretending the difference is a duration.
 */
export function lagText(seconds: number | null | undefined): string | null {
  if (seconds === null || seconds === undefined) return null;
  if (seconds < 60) return `${seconds}s`;
  if (seconds < 3600) return `${Math.round(seconds / 60)}m`;
  if (seconds < 86400) return `${(seconds / 3600).toFixed(1)}h`;
  return `${(seconds / 86400).toFixed(1)}d`;
}

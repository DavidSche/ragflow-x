/**
 * document-version-types.ts – one revision row of
 * `GET /api/v1/logical-documents/:id/versions` (doc/306 §5.4 A, §11.4, P1a).
 *
 * Three rules, each with a test in DocumentVersionTimeline.test.tsx:
 *
 * 1. `product_status` is printed, never derived. The backend projects it per read from
 *    the lifecycle and the stage (§5.3). A UI that guesses it a second time gets a
 *    different word on the same row after a release, which is how two screens start
 *    disagreeing about whether a revision is live.
 * 2. A missing timestamp stays a missing cell. `indexed_at` absent means "never parsed",
 *    not "parsed instantly": the `.omitempty` in the payload is the fact, and the row
 *    renders an em dash rather than `new Date(undefined)`.
 * 3. The six timestamps are six facts in travel order. They are not collapsed into a
 *    duration or a progress bar — "staged 3 days ago, never verified" and "verified 3
 *    days ago, never published" have the same age and opposite meanings.
 */

/** Stage closed set from `model.DocumentStages()`. `published` is deliberately absent. */
export const DOCUMENT_STAGES = [
  "staged",
  "parsing",
  "parsed",
  "verifying",
  "verified",
  "evaluating",
  "evaluated",
  "ready",
  "publishing",
  "needs_review",
  "failed",
] as const;

export type DocumentStage = (typeof DOCUMENT_STAGES)[number];

/** Product status closed set from `model.ProjectProductStatus`. */
export const PRODUCT_STATUSES = [
  "unpublished",
  "staging",
  "verifying",
  "review",
  "publishing",
  "published",
  "failed",
  "superseded",
  "archived",
] as const;

export type ProductStatus = (typeof PRODUCT_STATUSES)[number];

export interface DocumentVersionRow {
  id: string;
  logical_document_id: string;
  ragflow_document_id: string;
  version: number;
  status: string;
  effective_from: string;
  effective_to?: string | null;
  content_hash: string;
  change_summary: string;
  supersedes_version?: number | null;
  created_by: string;
  created_at: string;
  updated_at: string;
  /** Computed by the backend on read (doc/306 §5.3). */
  product_status?: string;
  processing_stage?: string;
  source_event_id?: string;
  last_source_event_id?: string;
  source_fingerprint?: string;
  source_updated_at?: string | null;
  observed_at?: string | null;
  staged_at?: string | null;
  indexed_at?: string | null;
  verified_at?: string | null;
  published_at?: string | null;
  superseded_at?: string | null;
  valid_from?: string | null;
  valid_until?: string | null;
  review_due_at?: string | null;
  reviewed_at?: string | null;
  reviewed_by?: string;
  parser_policy_hash?: string;
  embedding_model_version?: string;
  model_config_snapshot_json?: string;
  content_snapshot_path?: string;
  /** Computed by the backend on read from the file itself (doc/376). */
  content_snapshot_status?: string;
  eval_run_id?: string;
  approval_id?: string;
  retention_class?: string;
  retain_until?: string | null;
}

/**
 * The six timestamps in the order an update travels (doc/306 §5.4 A). `superseded_at`
 * is deliberately not one of them: it is the end of a revision's life, and putting it
 * in the travel sequence would suggest an update that never happened.
 */
export const VERSION_TIMELINE: readonly {
  field: keyof DocumentVersionRow;
  labelKey: string;
}[] = [
  { field: "source_updated_at", labelKey: "logical_documents.version_ts_source" },
  { field: "observed_at", labelKey: "logical_documents.version_ts_observed" },
  { field: "staged_at", labelKey: "logical_documents.version_ts_staged" },
  { field: "indexed_at", labelKey: "logical_documents.version_ts_indexed" },
  { field: "verified_at", labelKey: "logical_documents.version_ts_verified" },
  { field: "published_at", labelKey: "logical_documents.version_ts_published" },
] as const;

/**
 * The three answers about a revision's original bytes (doc/376, `model.ContentSnapshotStatuses`).
 *
 * `not_recorded` is not `missing`: the first says this deployment never wrote a copy for
 * that revision (an older release, an API client that registered a hash it never
 * uploaded), the second says a copy was written and the file is no longer there. They
 * have different next moves — "do not expect to re-read it here" versus "something
 * removed it, find out what" — so the panel prints two different sentences.
 */
export const CONTENT_SNAPSHOT_STATUSES = ["present", "missing", "not_recorded"] as const;

export type ContentSnapshotStatus = (typeof CONTENT_SNAPSHOT_STATUSES)[number];

export function knownContentSnapshotStatus(value: string | undefined): ContentSnapshotStatus | null {
  if (!value) return null;
  return (CONTENT_SNAPSHOT_STATUSES as readonly string[]).includes(value)
    ? (value as ContentSnapshotStatus)
    : null;
}

/** A status the build knows how to colour; anything else is drawn as plain text. */
export function knownProductStatus(value: string | undefined): ProductStatus | null {
  if (!value) return null;
  return (PRODUCT_STATUSES as readonly string[]).includes(value)
    ? (value as ProductStatus)
    : null;
}

export function knownStage(value: string | undefined): DocumentStage | null {
  if (!value) return null;
  return (DOCUMENT_STAGES as readonly string[]).includes(value)
    ? (value as DocumentStage)
    : null;
}

/**
 * stageText answers what this revision has finished. A revision from an older release
 * has no `processing_stage`; calling that "unpublished" would be a guess about work we
 * never recorded, so the row says "未记录" and leaves the product status to the backend.
 */
export function stageText(row: DocumentVersionRow): { stage: string; recorded: boolean } {
  const stage = row.processing_stage?.trim();
  if (stage) return { stage, recorded: true };
  return { stage: "", recorded: false };
}

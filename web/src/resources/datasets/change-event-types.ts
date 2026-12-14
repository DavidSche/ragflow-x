/**
 * change-event-types.ts – the change-event queue as the API sends it (doc/342, doc/306 P0b).
 *
 * The payloads mirror `internal/service/change_event_ops.go` verbatim. Two rules this file
 * exists to keep true, because a panel that gets either of them wrong still looks correct:
 *
 * 1. **`can_requeue` / `can_dismiss` are readings, not derivations.** The backend owns the
 *    definition of "this event can be handed back" (`model.ChangeEvent.CanBeRequeued`) and of
 *    "this event can be closed for good" (`CanBeDismissed`). If the console re-derived them
 *    from `status === "failed"`, the two definitions would be equal until the day they are
 *    not — and the failure mode is a button whose press answers 409/46002 (or 409/46003). The
 *    helpers below therefore refuse to invent the answer: `requeueable()` / `dismissable()`
 *    read the fields, and they are two fields rather than one because the row carries two
 *    different presses.
 * 2. **`ledger_revision: null` means "not associated", not revision 0.** Deletes of a key
 *    that was never uploaded, `acl_update` events, and rows written before migration 196 all
 *    have no revision. Drawing that as `rev 0` would claim the event announced a revision
 *    that does not exist.
 *
 * The status and op sets are closed and live next to the model in Go; they are repeated here
 * only to build the filter dropdown and the badge tone table. A name that this file does not
 * know still renders — as its raw string — because a status the console cannot label is a
 * deployment where the backend is newer than the bundle, and hiding the row would be worse
 * than showing a word the operator has to look up.
 */
import type { ApiSchemas } from "@/types/api";

/** Closed set, mirroring `model.ChangeEventStatuses()`. */
export const CHANGE_EVENT_STATUSES = [
  "pending",
  "staged",
  "published",
  "failed",
  "ignored",
] as const;

export type ChangeEventStatus = (typeof CHANGE_EVENT_STATUSES)[number];

/** Closed set, mirroring `model.ChangeOps()`. */
export const CHANGE_EVENT_OPS = ["upsert", "delete", "move", "acl_update"] as const;

/**
 * The filter value that means "the unfinished queue" — the API's own default.
 *
 * It is a filter value, not a status: the backend expands it to
 * `model.ChangeEventOpenStatuses()` (pending + staged + failed). `failed` belongs to it
 * because a dead letter still holds its stream slot; it is a state that *waits for a
 * person*, which is exactly what this screen is for.
 */
export const CHANGE_EVENT_OPEN_FILTER = "open";

/** One row, mirroring `service.ChangeEventSummary`. */
export interface ChangeEventSummary {
  id: string;
  source_key: string;
  op: string;
  status: string;
  source_event_seq: number;
  attempts: number;
  observation_count: number;
  /** Which ledger revision this event announced. `null` = unassociated (see file header). */
  ledger_revision: number | null;
  ignored_reason: string | null;
  /** Verbatim from the Worker, already truncated to 240 runes by the backend. */
  last_error: string;
  observed_at: string;
  last_seen_at: string;
  next_retry_at: string | null;
  /** The backend's answer to "may this be handed back". Never re-derive it. */
  can_requeue: boolean;
  /** The backend's answer to "may this be closed for good". A separate field, not a copy. */
  can_dismiss: boolean;
}

/** One page of the queue, mirroring `service.ChangeEventListing`. */
export interface ChangeEventListing {
  items: ChangeEventSummary[];
  /** The filter the server applied, echoed back ("" and "open" both come back as sent). */
  status: string;
  /** "there were more than `limit`" — the honest alternative to a stale `total`. */
  truncated: boolean;
}

/**
 * Badge tones for a status. A tone is presentation, not a verdict: `failed` is muted-danger
 * because it needs a person, `published` is muted-success, and an unknown status is neutral
 * rather than green — the same rule the freshness panel follows for `unknown`.
 */
export function changeEventStatusTone(status: string): {
  variant: "default" | "secondary" | "destructive" | "outline";
  needsPerson: boolean;
} {
  switch (status) {
    case "failed":
      return { variant: "destructive", needsPerson: true };
    case "published":
      return { variant: "secondary", needsPerson: false };
    case "pending":
    case "staged":
      return { variant: "outline", needsPerson: false };
    case "ignored":
      return { variant: "outline", needsPerson: false };
    default:
      return { variant: "outline", needsPerson: false };
  }
}

/**
 * The label key for a status/op, falling back to the raw value.
 *
 * `t(key, { _: value })` is how the rest of this app prints a name it may not have a
 * translation for; the fallback keeps an unknown enum visible instead of rendering a key.
 */
export function changeEventStatusLabelKey(status: string): string {
  return `datasets.change_events_status_${status}`;
}

export function changeEventOpLabelKey(op: string): string {
  return `datasets.change_events_op_${op}`;
}

/**
 * The one thing this file decides about the requeue: it is allowed to *ask the row*.
 *
 * Written as a function (rather than inline `item.can_requeue` in the JSX) so that the
 * test that flips the field has one place to look, and so that a future reader cannot
 * "simplify" the condition into a status comparison without changing a named thing.
 */
export function requeueable(item: Pick<ChangeEventSummary, "can_requeue">): boolean {
  return item.can_requeue === true;
}

/** The second verdict's gate, read the same way (doc/411 T28).
 *
 * It is a named function for the same reason as `requeueable`, and it is *not*
 * `requeueable` renamed: today the server's two answers agree, but "may be retried" and
 * "may be ended" are decisions a later release can separate (a `failed` event whose dataset
 * is gone is dismissable and not requeueable). Reading the field is what keeps this panel
 * honest across that day. */
export function dismissable(item: Pick<ChangeEventSummary, "can_dismiss">): boolean {
  return item.can_dismiss === true;
}

/**
 * The label key for a recorded `ignored_reason`, falling back to the raw token.
 *
 * The set is closed in Go (`model.ChangeIgnoredReasons()`), and this is the same
 * unknown-passes-through rule as the status badge: a bundle older than the backend renders the
 * token rather than a key. It matters most for `dismissed`, because that row is the *result of a
 * press in this panel* — printing `dismissed` in a Chinese screen right after the operator
 * clicked 「终止」 reads like the request failed.
 */
export function changeEventIgnoredReasonLabelKey(reason: string): string {
  return `datasets.change_events_ignored_reason_${reason}`;
}

/** The revision number, verbatim — and 「未关联」 (null) rather than `rev 0`.
 *
 * The cell prints the digits alone on purpose: the live probe
 * (`ui_change_events_probe.mjs` → `verdictRevision`) requires the rendered cell to
 * repeat `ledger_revision` exactly and fails a decorated one (`rev 7`), because a
 * reader copies this number into an engine request by hand. The null branch is what
 * carries the rule that matters — a revision the ledger never associated is a
 * sentence, never a zero. */
export function ledgerRevisionText(item: Pick<ChangeEventSummary, "ledger_revision">): string | null {
  return item.ledger_revision === null ? null : String(item.ledger_revision);
}

/**
 * The workspace feed (doc/344), mirroring `service.GetTenantChangeEventFeed`.
 *
 * It is a different payload from `ChangeEventListing` on purpose: it carries exact counts
 * *and* a page, because the two truncate independently. The dataset row repeats the counts
 * per dataset so a screen can say "this one has three dead letters" without the three having
 * to be inside the page it happened to load.
 */
export interface TenantChangeEventItem extends ChangeEventSummary {
  dataset_id: string;
  /** Empty when the dataset link is gone — see `ChangeEventDatasetQueue.dataset_deleted`. */
  dataset_name: string;
}

export interface ChangeEventQueueTotals {
  pending: number;
  staged: number;
  failed: number;
  /** Datasets with at least one unfinished event, not the tenant's dataset count. */
  datasets: number;
}

export interface ChangeEventDatasetQueue {
  dataset_id: string;
  dataset_name: string;
  /** The dataset was deleted and its events outlived it (nothing cascades the queue). */
  dataset_deleted: boolean;
  pending: number;
  staged: number;
  failed: number;
  oldest_observed_at: string | null;
  /** Server-computed age of the oldest event: a browser clock must not shorten a wait. */
  oldest_waiting_seconds: number | null;
}

export interface TenantChangeEventFeed {
  /** The filter the server applied. `""` comes back as `""` and meant `failed`. */
  status: string;
  /** Always the unfinished queue, whatever `status` asked for. */
  totals: ChangeEventQueueTotals;
  datasets: ChangeEventDatasetQueue[];
  items: TenantChangeEventItem[];
  truncated: boolean;
  datasets_truncated: boolean;
}

/**
 * The reconcile report's two kinds (doc/develop/345). They are two sentences, not two shades
 * of one: `published_without_active_revision` means a reader is being shown content the queue
 * says was never published; `open_without_head` means nothing will ever finish the event and
 * its source key cannot accept the next change. Summing them would be a headline nobody can
 * act on.
 */
export const CHANGE_EVENT_ORPHAN_KINDS = [
  "published_without_active_revision",
  "open_without_head",
] as const;
export type ChangeEventOrphanKind = (typeof CHANGE_EVENT_ORPHAN_KINDS)[number];

/**
 * Why a row disagrees with the rest of the schema. A closed set so the console can say the
 * sentence in its own language; the English `detail` stays in the payload for the log and for
 * anyone reading with curl, and the panel never parses it.
 */
export const CHANGE_EVENT_ORPHAN_REASONS = [
  "no_active_revision",
  "newest_not_active",
  "no_head_row",
  "slot_vacant",
  "slot_held_by_other",
] as const;
export type ChangeEventOrphanReason = (typeof CHANGE_EVENT_ORPHAN_REASONS)[number];

/** Two numbers, one per kind. Deliberately not a sum. */
export interface ChangeEventOrphanTotals {
  published_without_active_revision: number;
  open_without_head: number;
}

/**
 * The denominator: what the sweep actually read. It travels with `totals` because "0 findings"
 * over 0 scanned events is not health, it is a sweep that looked at nothing — and because a
 * paged sweep can only count what it read, which is what the two truncation flags admit.
 */
export interface ChangeEventReconcileCounts {
  scanned_published: number;
  scanned_open: number;
  /** Not an orphan (it holds its slot by design), but the one row class that needs a person. */
  dead_letters: number;
}

/** One finding, with the two readings the reconciler does not need: a name and an age. */
export interface TenantChangeEventOrphan {
  kind: ChangeEventOrphanKind;
  event_id: string;
  tenant_id: string;
  dataset_id: string;
  source_key: string;
  op: string;
  status: string;
  observed_at: string;
  reason: ChangeEventOrphanReason;
  /** The newest ledger state, when `reason` is `newest_not_active`. */
  reason_state?: string;
  /** The event that actually holds the slot, when `reason` is `slot_held_by_other`. */
  holder_event_id?: string;
  /** The log's English sentence. Kept for curl readers; the panel reads `reason`. */
  detail: string;
  dataset_name: string;
  /** The dataset is gone: the finding is real and there is nowhere to apply the answer. */
  dataset_deleted: boolean;
  /** Server-computed, so a browser clock cannot turn a month-old contradiction into a new one. */
  age_seconds: number | null;
}

export interface TenantChangeEventOrphanListing {
  /** The filter the server applied. `""` means both kinds were asked for. */
  kind: string;
  /** Both kinds, whatever `kind` asked for: the headline describes the workspace. */
  totals: ChangeEventOrphanTotals;
  checked: ChangeEventReconcileCounts;
  items: TenantChangeEventOrphan[];
  /** One flag per class — a single boolean could not say which count is a floor. */
  published_truncated: boolean;
  open_truncated: boolean;
}

/**
 * Compile-time drift guard against the generated contract.
 *
 * This app hand-writes its payload types (the generated `openapi.d.ts` is a build artifact, not
 * an import source), so a field the backend starts sending would normally reach the screen as
 * `undefined` and nobody would notice until someone missed it. `tsc -b` (and therefore
 * `npm run build`) now fails here the moment the Go struct grows a key this file does not
 * mention: the guard widens `never` to a string literal union, and assigning `true` to that
 * union is a type error naming the missing key.
 *
 * It reads the schemas through `@/types/api` rather than importing `@/types/openapi` directly:
 * `api.ts` is the single alias layer (doc/specification/14 §3, enforced by S-6-d), and a second
 * importer of the raw artifact would give one schema key two readable names.
 */
type ApiSummary = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventSummary"];
type ApiListing = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventListing"];
type ApiFeed = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.TenantChangeEventFeed"];
type ApiFeedItem = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.TenantChangeEventItem"];
type ApiDatasetQueue = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventDatasetQueue"];
type ApiTotals = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventQueueTotals"];
type ApiOrphanListing = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.TenantChangeEventOrphanListing"];
type ApiOrphanItem = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.TenantChangeEventOrphan"];
type ApiOrphanTotals = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventOrphanTotals"];
type ApiReconcileCounts = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.ChangeEventReconcileCounts"];

type SummaryKeysMissing = Exclude<keyof ApiSummary, keyof ChangeEventSummary>;
type ListingKeysMissing = Exclude<keyof ApiListing, keyof ChangeEventListing>;
type FeedKeysMissing = Exclude<keyof ApiFeed, keyof TenantChangeEventFeed>;
type FeedItemKeysMissing = Exclude<keyof ApiFeedItem, keyof TenantChangeEventItem>;
type DatasetQueueKeysMissing = Exclude<keyof ApiDatasetQueue, keyof ChangeEventDatasetQueue>;
type TotalsKeysMissing = Exclude<keyof ApiTotals, keyof ChangeEventQueueTotals>;
type OrphanListingKeysMissing = Exclude<keyof ApiOrphanListing, keyof TenantChangeEventOrphanListing>;
type OrphanItemKeysMissing = Exclude<keyof ApiOrphanItem, keyof TenantChangeEventOrphan>;
type OrphanTotalsKeysMissing = Exclude<keyof ApiOrphanTotals, keyof ChangeEventOrphanTotals>;
type ReconcileCountsKeysMissing = Exclude<keyof ApiReconcileCounts, keyof ChangeEventReconcileCounts>;

export const changeEventTypesCoverTheApi: [
  SummaryKeysMissing extends never ? true : SummaryKeysMissing,
  ListingKeysMissing extends never ? true : ListingKeysMissing,
  FeedKeysMissing extends never ? true : FeedKeysMissing,
  FeedItemKeysMissing extends never ? true : FeedItemKeysMissing,
  DatasetQueueKeysMissing extends never ? true : DatasetQueueKeysMissing,
  TotalsKeysMissing extends never ? true : TotalsKeysMissing,
  OrphanListingKeysMissing extends never ? true : OrphanListingKeysMissing,
  OrphanItemKeysMissing extends never ? true : OrphanItemKeysMissing,
  OrphanTotalsKeysMissing extends never ? true : OrphanTotalsKeysMissing,
  ReconcileCountsKeysMissing extends never ? true : ReconcileCountsKeysMissing,
] = [true, true, true, true, true, true, true, true, true, true];

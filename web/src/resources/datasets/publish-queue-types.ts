/**
 * publish-queue-types.ts – the staging queue as the API sends it (doc/306 §11.4/§11.8, P1b).
 *
 * The payloads mirror `internal/service/publication_gate.go` verbatim. Three rules this file
 * exists to keep true, because a panel that gets any of them wrong still looks correct:
 *
 * 1. **`can_decide` is a reading, not a derivation.** The service owns the definition of "a
 *    person may settle this refusal" (`publicationOverrideVerdict`, which re-derives it from
 *    `PublishBlockedReasons` on every read). A console that re-derived it from
 *    `blocked_reason === "needs_review"` would agree with the server until the day the
 *    overridable set changes — and the symptom is an approve button that answers 409/41194.
 *    `decidable()` therefore refuses to invent the answer.
 * 2. **Three words, three facts.** `status` is the lifecycle (`active` is the only online one),
 *    `processing_stage` is where the pipeline stopped, and `blocked` is "an intent exists and
 *    the gate refused". `blocked` is not a stage and not a status; the product word lives in
 *    `product_status`, projected by the backend (§5.3). Nothing here maps one to another.
 * 3. **Totals are the queue's, the rows are the page's.** `totals` is computed before the
 *    filter is applied, so a counter that disagrees with the visible rows is correct and
 *    informative — the panel prints both rather than reconciling them.
 */
import type { ApiSchemas } from "@/types/api";

/** Closed set, mirroring `model.PublishBlockedReasons()`. */
export const PUBLISH_BLOCKED_REASONS = [
  "needs_review",
  "stage_not_ready",
  "stage_failed",
  "acl_not_ready",
  /**
   * The parse produced nothing, contains blank chunks, or could not be read (doc/306 §8.4).
   * Its own reason and not `stage_failed`: the stage column is written by the pipeline, and a
   * revision whose stage says `ready` can still have a parse nobody looked at.
   */
  "parse_integrity",
] as const;

export type PublishBlockedReason = (typeof PUBLISH_BLOCKED_REASONS)[number];

/** Closed set, mirroring `service.PublishDecisions()`. */
export const PUBLISH_DECISIONS = ["approve", "reject"] as const;

export type PublishDecision = (typeof PUBLISH_DECISIONS)[number];

/**
 * The filter values the blocked dropdown offers. `""` is "both kinds", which is what a queue
 * page should open on: a screen that hides ready rows by default answers "what is stuck" and
 * silently refuses to answer "what can I publish".
 */
export const PUBLISH_QUEUE_FILTERS = ["", "blocked", "ready"] as const;

export type PublishQueueFilterValue = (typeof PUBLISH_QUEUE_FILTERS)[number];

/**
 * Closed set, mirroring `model.PublishQueueOrders()` (doc/377).
 *
 * The order is a *query parameter of the read*, not a sort of the page. The queue is paged by the
 * service, so a console that sorted `items` after receiving them would show `page_size` rows in the
 * requested order and the rest of the queue in the default one — and the second page would then
 * repeat a row the first page already showed. There is nothing on screen that looks wrong, which is
 * why the panel sends the order it displays and never reorders what it got.
 *
 * `oldest_first` is the default because the queue's question is "what can I publish next": the row
 * that has waited longest is the one to look at.
 */
export const PUBLISH_QUEUE_ORDERS = ["oldest_first", "newest_first", "document_name"] as const;

export type PublishQueueOrder = (typeof PUBLISH_QUEUE_ORDERS)[number];

/** The order a fresh panel opens on; also what the backend does when `order` is absent. */
export const PUBLISH_QUEUE_ORDER_DEFAULT: PublishQueueOrder = "oldest_first";

/** Membership, so an i18n label is never printed for a word this build does not know. */
export const knownPublishQueueOrder = (value: string | undefined): value is PublishQueueOrder =>
  (PUBLISH_QUEUE_ORDERS as readonly string[]).includes(value ?? "");

/**
 * One row, mirroring `service.PublishQueueItem` (which embeds `model.DocumentVersion`).
 *
 * Only the fields the panel reads are named. The embedded revision carries ~40 more; listing
 * them here would duplicate `document-version-types.ts` and give the same column two spellings
 * the day one of them changes.
 */
export interface PublishQueueItem {
  /** The document *version* id — the row is a revision, not a logical document. */
  id: string;
  logical_document_id: string;
  ragflow_document_id: string;
  /** The logical document's display name, resolved by the queue query. */
  document_name: string;
  version: number;
  status: string;
  processing_stage?: string;
  /**
   * Whether a worker will advance this row on its own (doc/383). Computed by the backend from the
   * stage column, printed, never re-derived here: a console that decided this from
   * `processing_stage` would keep working until the pipeline grew a stage, and then it would poll a
   * queue that cannot move — or stop watching one that can. A revision with no stage is `false`
   * ("we do not know" is not "about to move"), which is what keeps a page open on an old dataset
   * from sending a request every few seconds forever.
   */
  stage_moving?: boolean;
  /** Computed by the backend on read (doc/306 §5.3). Printed, never derived. */
  product_status?: string;
  product_blocked_reason?: string;
  blocked: boolean;
  blocked_reason?: string;
  blocked_detail?: string;
  publish_intent_id?: string;
  publish_intent_requested_by?: string;
  can_publish: boolean;
  /** The backend's answer to "may a person settle this". Never re-derive it. */
  can_decide: boolean;
  /** Why a decision would be refused anyway, when the backend already knows. */
  decide_refusal?: string;
  /**
   * The stored change summary (P1c). Absent when the row predates P1c or the column could not be
   * parsed — never present-and-empty, so "no diff" and "no changes" stay distinguishable.
   */
  diff?: DocumentDiffSummary;
  /**
   * The structural gate derived from the same summary (§8.4). A *preview*: the approval path
   * recomputes it, because a re-parse can change the chunk counts under the same version id.
   */
  gate?: DocumentGateReport;
  /**
   * The same report counted by who unblocks the skipped rows (doc/386). Sent by the queue so
   * that the *filter* and the count can be read off one list: `wait_on` runs on the server, and
   * the chip beside the row prints the server's own arithmetic rather than re-counting twelve
   * checks with a second implementation that happens to agree today. Absent means a backend that
   * predates the field; `queueGateWaits` then counts the report it received.
   */
  gate_waits?: { wait_on: string; count: number }[];
  observed_at?: string;
  staged_at?: string;
  indexed_at?: string;
  verified_at?: string;
  published_at?: string;
  updated_at?: string;
  /**
   * Whether the original bytes of this revision can be re-read here (doc/376). Computed by the
   * backend from the file, never from the stored path: `missing` means a copy was written and is
   * gone, `not_recorded` means this deployment kept none. Absent is a fourth sentence (a backend
   * that predates the field) and must not be printed as either.
   */
  content_snapshot_status?: string;
}

/**
 * How many of these rows the page may expect to change without anybody acting (doc/383).
 *
 * `stage_moving` is read, not derived, and only `=== true` counts: a backend that predates the
 * field sends nothing, and "no answer" must not become "something is moving" — that would make an
 * old deployment poll a queue whose next read is identical.
 */
export const queueRowsMovingByThemselves = (items: readonly PublishQueueItem[]): number =>
  items.filter((item) => item.stage_moving === true).length;

/**
 * The stage part of each row's identity, so a reader can tell "the queue changed" from "the read
 * came back the same". Position is part of it: the queue is ordered by the server, and a reorder is
 * a change a person can see. Ids are included because two rows swapping stages must not hash alike.
 */
export const queueStageFingerprint = (items: readonly PublishQueueItem[]): string =>
  items.map((item) => `${item.id}:${item.processing_stage ?? ""}`).join("|");

/** The unfiltered denominator. `ready + blocked == total`, and `decisions` is a subset. */
export interface PublishQueueTotals {
  total: number;
  ready: number;
  blocked: number;
  /** Blocked rows whose reason a decision can settle — never added to `blocked`. */
  decisions: number;
}

/** One page plus the totals, mirroring `service.PublishQueue`. */
export interface PublishQueue {
  items: PublishQueueItem[];
  totals: PublishQueueTotals;
}

/**
 * The change summary the approval acts on (doc/306 §8.3, P1c), mirroring
 * `model.DocumentDiffSummary`.
 *
 * Three statuses, and the panel must keep all three apart:
 *
 *  - `computed` — two complete chunk sets were compared; the counts mean what they say.
 *  - `no_previous` — this is the document's first revision. It is *not* "0 changed": there was
 *    nothing to compare, and printing "0 added / 0 removed" would claim a comparison happened.
 *  - `unavailable` — the engine could not be read, so there are no counts at all. The backend
 *    refuses an approval on this one, which is why the panel warns instead of showing an
 *    approve button that would answer 409/41195.
 */
export const DOCUMENT_DIFF_STATUSES = ["computed", "no_previous", "unavailable"] as const;

export type DocumentDiffStatus = (typeof DOCUMENT_DIFF_STATUSES)[number];

export interface DocumentDiffSample {
  chunk_id?: string;
  previous_chunk_id?: string;
  excerpt: string;
  /** Only set for `modified`: the number that explains why two chunks were paired. */
  similarity?: number;
}

export interface DocumentChunkDiff {
  previous: number;
  current: number;
  added: number;
  removed: number;
  modified: number;
  unchanged: number;
  added_samples?: DocumentDiffSample[];
  removed_samples?: DocumentDiffSample[];
  modified_samples?: DocumentDiffSample[];
  /** Excerpts were truncated; the counts never are. */
  samples_truncated?: boolean;
  /** Current-side chunks whose text is empty after normalization (§8.4 「无空 chunk」). */
  empty: number;
  /**
   * Current-side chunks the engine could place on a page (doc/306 §8.4 引用完整性).
   *
   * `locatable + unlocatable` is the denominator the citation check uses, and the pair exists
   * because the two zeroes are different facts: `locatable: 0` with a full chunk count is a
   * *text* parse (nothing to point at), while `unlocatable > 0` beside a non-zero `locatable`
   * means citations were lost. The panel prints the fraction and never colours `0 / 0` red.
   */
  locatable: number;
  /** Current-side chunks with no locator at all. Meaningless without `locatable` beside it. */
  unlocatable: number;
  /**
   * Current-side chunks that match an instruction-override marker (8 fixed phrases). An
   * *advisory* fact: a security handbook quoting an attack contains the attack, so a match is
   * a reason to read, not a reason to refuse.
   */
  injections: number;
  /** The first marker that matched, so `injections: 1` names itself. */
  injection_marker?: string;
}

/**
 * One field that moved between the two revisions (§8.3 layer 3), mirroring
 * `model.DocumentFieldDiff`.
 *
 * The list is *only* what moved: a field whose value did not change is absent, and an empty
 * list is a real answer ("nothing this row records moved"). Values are already truncated and
 * formatted by the backend, so the panel prints them verbatim — a second formatter here would
 * be a second answer to "what does this column say".
 */
export interface DocumentFieldDiff {
  field: string;
  /** Empty means "not recorded on this side", which is a value like any other. */
  previous?: string;
  current?: string;
}

/**
 * The row layer of the diff (§8.3 layer 2, doc/381), mirroring `model.DocumentRowDiff`.
 *
 * Four statuses, because the four absences are different facts and the panel prints a different
 * sentence for each:
 *
 *  - `computed` — two row planes were compared (multiset of row content hashes);
 *  - `no_previous` — a first revision: the current plane is measured, there is nothing on the
 *    other side;
 *  - `not_tabular` — the source is not a table this build can read rows out of (a PDF, or a
 *    revision whose bytes predate the writer);
 *  - `unavailable` — a plane exists but could not be read (the database did not answer).
 *
 * `identity` is not decoration: without a declared key an edited row is one removal plus one
 * addition, so `modified` does not exist here and a reader must not read its absence as "no row
 * was edited".
 */
export const DOCUMENT_ROW_STATUSES = ["computed", "no_previous", "not_tabular", "unavailable"] as const;

export type DocumentRowStatus = (typeof DOCUMENT_ROW_STATUSES)[number];

export const DOCUMENT_ROW_IDENTITIES = ["content"] as const;

export type DocumentRowIdentity = (typeof DOCUMENT_ROW_IDENTITIES)[number];

export interface DocumentRowDiff {
  status: string;
  reason?: string;
  previous?: number;
  current?: number;
  added?: number;
  removed?: number;
  unchanged?: number;
  /** At least one side is a window (the first N rows); every count is then about that window. */
  truncated?: boolean;
  /** What the counts are aligned on. `content` is the only identity this build can prove. */
  identity?: string;
  format?: string;
  /** The file's row count. Differs from `current` exactly when `truncated` is set. */
  source_rows?: number;
  /** Declared width: the header's cell count. */
  width?: number;
  ragged?: number;
  /** 1-based source row number of the first ragged row; 0 when every row matched. */
  ragged_first?: number;
  empty_rows?: number;
  duplicate_rows?: number;
}

/**
 * The schema layer (§8.4 「schema 兼容」), mirroring `model.DocumentSchemaDiff`.
 *
 * `types_declared` is `false` in this build (a CSV declares no types) and is carried so the
 * panel can print the half of the requirement the check did **not** look at: a check that
 * silently covers half a requirement is a check that reads as complete.
 */
export interface DocumentSchemaDiff {
  status: string;
  reason?: string;
  previous_columns?: string[];
  current_columns?: string[];
  added?: string[];
  removed?: string[];
  /** Same column set, different order — a positional mapping now reads different data. */
  reordered?: boolean;
  duplicate_columns?: number;
  types_declared?: boolean;
}

export interface DocumentDiffSummary {
  status: string;
  reason?: string;
  previous_version_id?: string;
  previous_version?: number;
  new_version_id?: string;
  new_version?: number;
  chunks: DocumentChunkDiff;
  /**
   * The field-level diff (§8.3 layer 3). Absent on `no_previous` (nothing to compare) and on
   * summaries stored before this release; `[]` means the comparison ran and nothing moved.
   */
  fields?: DocumentFieldDiff[];
  /**
   * The row layer. Absent — not empty — when the summary was stored before this layer existed,
   * which is a different sentence from `not_tabular` and must not be printed as one.
   */
  rows?: DocumentRowDiff;
  /** The column-set layer. Same absence rule as `rows`. */
  schema?: DocumentSchemaDiff;
  computed_at?: string;
}

/**
 * The structural half of the evaluation gate (doc/306 §8.4, P1c), mirroring
 * `model.DocumentGateReport`.
 *
 * Four statuses, and the panel keeps all four apart because three would force one of the two
 * collapses this file exists to prevent:
 *
 *  - `blocking` — measured, failed, and the refusal is nobody's to approve.
 *  - `advisory` — measured, past a threshold, and a human must confirm (it surfaces as
 *    `needs_review`).
 *  - `passed` — measured and cleared the bar.
 *  - `skipped` — **not measured**, for a named reason. Never rendered as a pass.
 */
export const DOCUMENT_GATE_STATUSES = ["passed", "blocking", "advisory", "skipped"] as const;

export type DocumentGateStatus = (typeof DOCUMENT_GATE_STATUSES)[number];

/**
 * Closed set, mirroring `model.DocumentGateChecks()` — **all twelve** checks of §8.4, in the
 * order the report prints them.
 *
 * Slice 2 shipped two keys in this list because only two checks existed; the other ten were
 * absent from the *report*, which read as "not applicable" and was in fact "not implemented".
 * The list is now the full section: a check this build cannot measure arrives as `skipped`
 * with a reason and what would unblock it, so the panel can print "measured 5 of 12" and an
 * operator can act on the gap instead of trusting a two-line green report.
 */
export const DOCUMENT_GATE_CHECKS = [
  "parse_integrity",
  "vector_integrity",
  "retrieval_regression",
  "answer_regression",
  "citation_integrity",
  "sensitivity",
  "acl_integrity",
  "prompt_injection",
  "volume_anomaly",
  "structured_integrity",
  "schema_compat",
  "knowledge_model_preview",
] as const;

export type DocumentGateCheckKey = (typeof DOCUMENT_GATE_CHECKS)[number];

export interface DocumentGateCheck {
  key: string;
  status: string;
  /** The sentence the operator reads. Required for every status except `passed`. */
  detail?: string;
  /**
   * Who unblocks a `skipped` row: one of `DOCUMENT_GATE_WAITS`, empty for every measured row.
   * Serialized because the headline counts it (doc/385) — the `detail` sentence says the same
   * thing to a person, and a person is not what adds up a breakdown.
   */
  wait_on?: string;
  /**
   * Whether this row was actually measured. Derived from `status` by the backend, and printed
   * as the "measured N of 12" headline — the report never counts a `skipped` row here.
   */
  measured?: boolean;
  /** The refusal reason a `blocking` row maps to; empty for every other status. */
  reason?: string;
}

export interface DocumentGateReport {
  checks: DocumentGateCheck[];
}

/** What a decision answers, mirroring `service.PublishIntentDecision`. */
export interface PublishIntentDecision {
  decision: string;
  intent: { id: string; state: string; blocked_reason?: string };
  /** Present only when the decision released the intent and it published. */
  published?: unknown;
  /** The diff the approval acted on, recomputed at decision time. */
  diff?: DocumentDiffSummary;
  /** The gate the approval acted on, recomputed at decision time. */
  gate?: DocumentGateReport;
}

/**
 * The one thing this file decides about the buttons: it is allowed to *ask the row*.
 *
 * A function rather than an inline `item.can_decide` so the test that flips the field has one
 * place to look, and so a future reader cannot "simplify" it into a `blocked_reason` comparison
 * without deleting a named thing.
 */
export function decidable(item: Pick<PublishQueueItem, "can_decide">): boolean {
  return item.can_decide === true;
}

/** The label key of a blocked reason, falling back to the raw value. */
export function blockedReasonLabelKey(reason: string): string {
  return `datasets.publish_queue_reason_${reason}`;
}

/** The stage word. Reuses the timeline's closed-set labels (`logical_documents.stage_*`). */
export function stageLabelKey(stage: string): string {
  return `logical_documents.stage_${stage}`;
}

/**
 * `rev 7` — a queue row is always a revision, so there is no "unassociated" case here (unlike
 * the change-event queue, where `ledger_revision: null` is a real state).
 */
export function revisionText(item: Pick<PublishQueueItem, "version">): string {
  return `rev ${item.version}`;
}

/**
 * The queue's own sentence about its shape: `ready + blocked == total` is the invariant, and a
 * page where it does not hold means the totals were computed from different rows than the ones
 * being shown (a dataset deleted mid-read). The panel prints the totals either way and says so
 * only when it is broken.
 */
export function totalsConsistent(totals: PublishQueueTotals): boolean {
  return totals.ready + totals.blocked === totals.total;
}

/**
 * Whether a person may approve on this summary.
 *
 * This is *not* a copy of the backend's rule (`DocumentDiffUsable`): the backend also checks
 * that the summary names the revision being approved, which the panel cannot see from the row.
 * It answers the weaker question the screen needs — "is there anything to show here" — and the
 * authoritative refusal stays where it belongs, in the approve call.
 */
export function diffShowsSomething(diff: DocumentDiffSummary | undefined): boolean {
  if (!diff) return false;
  return diff.status === "computed" || diff.status === "no_previous";
}

/** Label key for a diff status, falling back to the raw value like `blockedReasonLabelKey`. */
export function diffStatusLabelKey(status: string): string {
  return `datasets.publish_queue_diff_status_${status}`;
}

/**
 * Whether the row layer carries counts worth printing.
 *
 * `not_tabular` and `unavailable` do not: the first has no rows to count and the second has no
 * answer, and a panel that printed `0 → 0` for either would be inventing a table.
 */
export function rowDiffHasCounts(rows: DocumentRowDiff | undefined): boolean {
  if (!rows) return false;
  return rows.status === "computed" || rows.status === "no_previous";
}

/** Whether the schema layer has a comparison in it (`computed` only: a first revision has none). */
export function schemaDiffHasComparison(schema: DocumentSchemaDiff | undefined): boolean {
  return schema?.status === "computed";
}

/** Total number of columns on the current side, from whichever field carries it. */
export function schemaColumnCount(schema: DocumentSchemaDiff | undefined): number {
  return schema?.current_columns?.length ?? 0;
}

/** Identity label key, falling back to the raw value like the other label helpers. */
export function rowIdentityLabelKey(identity: string): string {
  return `datasets.publish_queue_diff_rows_identity_${identity}`;
}

/** Label key for one gate check, falling back to the raw key. */
export function gateCheckLabelKey(key: string): string {
  return `datasets.publish_queue_gate_check_${key}`;
}

/** Label key for a gate status, falling back to the raw value. */
export function gateStatusLabelKey(status: string): string {
  return `datasets.publish_queue_gate_status_${status}`;
}

/**
 * How many of the twelve checks this report actually measured.
 *
 * A `skipped` row is not a pass, and the difference between "12 rows, all quiet" and "5 rows
 * measured, 7 unmeasured" is the difference between a trustworthy gate and a green screen. The
 * total is the *closed set*, not `checks.length`: a backend that stopped sending a check would
 * otherwise silently shrink the denominator and raise the ratio.
 */
export function gateMeasured(gate: DocumentGateReport | undefined): { measured: number; total: number } {
  const measured = (gate?.checks ?? []).filter((check) => check.measured === true).length;
  return { measured, total: DOCUMENT_GATE_CHECKS.length };
}

/**
 * Closed set, mirroring `model.DocumentGateWaits()`: who unblocks an unmeasured row.
 *
 * The three are not interchangeable, which is why they are not one word: `dataset` is somebody's
 * next action on this screen (run the eval set, classify the dataset, upload a second revision),
 * `build` is a release nobody here can ship (a vector view, a calibrated judge, a renderer), and
 * `pass` is a read *this caller* skipped. The queue loads everything, so it never prints a
 * `pass` — if one ever appears there, it is a bug and the line shows it.
 */
export const DOCUMENT_GATE_WAITS = ["dataset", "build", "pass"] as const;

export type DocumentGateWait = (typeof DOCUMENT_GATE_WAITS)[number];

/**
 * The `wait_on` filter of the queue read (doc/386): "only show me the rows I can unblock today".
 *
 * It is a *parameter of the read*, for the reason the order is: the queue is paged on the server,
 * so a filter applied to the loaded page would print "3 rows waiting on you" out of a fifty-row
 * queue whose other pages hold five more. `""` is the no-filter spelling the other filters use,
 * and it must not be read as `pass` — that value would empty the page and read as an empty queue.
 */
export const PUBLISH_QUEUE_WAIT_FILTERS = ["", ...DOCUMENT_GATE_WAITS] as const;

export type PublishQueueWaitFilterValue = (typeof PUBLISH_QUEUE_WAIT_FILTERS)[number];

/**
 * One row's wait summary, in the closed-set order with zero counts dropped.
 *
 * The queue sends `gate_waits` because its *filter* runs on the server and the chip must print the
 * number the filter acted on — two counts of the same report that could disagree are two claims
 * about one row. A backend without the field is counted here from the report it did send, with the
 * same closed set and the same drop rules as `gateWaitBreakdown`, so an older deployment degrades
 * to a correct local count instead of a blank line.
 */
export function queueGateWaits(item: PublishQueueItem): { wait: DocumentGateWait; count: number }[] {
  if (!item.gate_waits) return gateWaitBreakdown(item.gate);
  const counts = new Map<string, number>();
  for (const wait of item.gate_waits) {
    if (!wait.wait_on || wait.count <= 0) continue;
    counts.set(wait.wait_on, wait.count);
  }
  return DOCUMENT_GATE_WAITS.filter((wait) => (counts.get(wait) ?? 0) > 0).map((wait) => ({
    wait,
    count: counts.get(wait) ?? 0,
  }));
}

/** Label key for one `wait_on` value, falling back to the raw value like the other helpers. */
export function gateWaitLabelKey(wait: string): string {
  return `datasets.publish_queue_gate_wait_${wait}`;
}

/**
 * The breakdown printed beside "measured 9 of 12": how many unmeasured rows wait on this
 * dataset, on a build, on a read this pass did not do.
 *
 * Zero counts are dropped (a line saying "0 waiting on a build" is noise), and a `wait_on`
 * outside the closed set is not counted at all: a free string is a vocabulary nobody can add up,
 * so such a row keeps its own sentence and stays out of the totals rather than inventing a line
 * nobody can translate.
 */
export function gateWaitBreakdown(
  gate: DocumentGateReport | undefined,
): { wait: DocumentGateWait; count: number }[] {
  const counts = new Map<string, number>();
  for (const check of gate?.checks ?? []) {
    if (check.measured === true) continue;
    if (!check.wait_on) continue;
    counts.set(check.wait_on, (counts.get(check.wait_on) ?? 0) + 1);
  }
  return DOCUMENT_GATE_WAITS.filter((wait) => (counts.get(wait) ?? 0) > 0).map((wait) => ({
    wait,
    count: counts.get(wait) ?? 0,
  }));
}

/**
 * Whether the report contains a check a person cannot settle. The panel uses it to explain the
 * `parse_integrity` refusal without re-deriving it: the *reason* still comes from the row.
 */
export function gateBlocks(gate: DocumentGateReport | undefined): boolean {
  return (gate?.checks ?? []).some((check) => check.status === "blocking");
}

/**
 * The checks worth printing. `skipped` rows are shown too — that is the point: a report that hid
 * its unmeasured checks would look like a report where everything passed.
 */
export function gateChecks(gate: DocumentGateReport | undefined): DocumentGateCheck[] {
  return gate?.checks ?? [];
}

/**
 * Compile-time drift guard against the generated contract (same rule as
 * `change-event-types.ts`: the generated file is a build artifact, not an import source, so a
 * field the backend starts sending would reach the screen as `undefined`).
 *
 * `PublishQueueItem` is not guarded field-by-field here: it embeds `model.DocumentVersion`, so
 * the guard would fail on every provenance column this panel deliberately does not read. Its
 * keys are covered by `document-version-types.ts` through the timeline, and the two queue-level
 * shapes — the denominator and the decision — are guarded below.
 */
type ApiQueue = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishQueue"];
type ApiTotals = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishQueueTotals"];
type ApiDecision = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishIntentDecision"];
type ApiDiff = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentDiffSummary"];
type ApiChunkDiff = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentChunkDiff"];
type ApiRowDiff = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentRowDiff"];
type ApiSchemaDiff = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentSchemaDiff"];
type ApiGate = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentGateReport"];
type ApiGateCheck = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_model.DocumentGateCheck"];

type QueueKeysMissing = Exclude<keyof ApiQueue, keyof PublishQueue>;
type TotalsKeysMissing = Exclude<keyof ApiTotals, keyof PublishQueueTotals>;
type DecisionKeysMissing = Exclude<keyof ApiDecision, keyof PublishIntentDecision>;
type DiffKeysMissing = Exclude<keyof ApiDiff, keyof DocumentDiffSummary>;
type ChunkDiffKeysMissing = Exclude<keyof ApiChunkDiff, keyof DocumentChunkDiff>;
type RowDiffKeysMissing = Exclude<keyof ApiRowDiff, keyof DocumentRowDiff>;
type SchemaDiffKeysMissing = Exclude<keyof ApiSchemaDiff, keyof DocumentSchemaDiff>;
type GateKeysMissing = Exclude<keyof ApiGate, keyof DocumentGateReport>;
type GateCheckKeysMissing = Exclude<keyof ApiGateCheck, keyof DocumentGateCheck>;

export const publishQueueTypesCoverTheApi: [
  QueueKeysMissing extends never ? true : QueueKeysMissing,
  TotalsKeysMissing extends never ? true : TotalsKeysMissing,
  DecisionKeysMissing extends never ? true : DecisionKeysMissing,
  DiffKeysMissing extends never ? true : DiffKeysMissing,
  ChunkDiffKeysMissing extends never ? true : ChunkDiffKeysMissing,
  RowDiffKeysMissing extends never ? true : RowDiffKeysMissing,
  SchemaDiffKeysMissing extends never ? true : SchemaDiffKeysMissing,
  GateKeysMissing extends never ? true : GateKeysMissing,
  GateCheckKeysMissing extends never ? true : GateCheckKeysMissing,
] = [true, true, true, true, true, true, true, true, true];

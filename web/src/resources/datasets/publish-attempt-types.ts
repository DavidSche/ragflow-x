/**
 * publish-attempt-types.ts – the evidence page of a stuck publish (D2 read side, doc/366).
 *
 * The payloads mirror `internal/service/publish_attempt.go` verbatim. Four rules this file
 * exists to keep true, because a panel that gets any of them wrong still looks correct:
 *
 * 1. **`provable_phase` is a reading, `engine_phase` is a claim.** `provable_phase` comes from
 *    `model.VersionPublishEnginePhase`, which projects what a stored row can prove *on its own*
 *    (`blocked` → `not_applied`, `ragflow_updated` → `applied`, everything else → `unknown`).
 *    `engine_phase` is what the writer recorded at the time — possibly a crash later than the
 *    write it describes, possibly about an engine that has since moved. Printing the claim where
 *    the reading belongs is how a `preparing` row starts reading as "already applied".
 * 2. **`can_resolve` is a reading, not a derivation.** The service owns "may a human release
 *    this" (`PublishAttemptResolveRefusal` is the single derivation behind the list's buckets,
 *    its `can_resolve`, and the release endpoint's guard). A console that re-derived it from
 *    `state === "manual_review"` would agree until the day the releasable set grows, and the
 *    symptom is a button that answers 409/41196.
 * 3. **Three buckets, disjoint, covering every open row**: `resolvable + blocked + reconciling
 *    == open`. The panel prints the three and says so when the sum disagrees — it never
 *    "repairs" the numbers, because a broken sum means the counters were computed from
 *    different rows.
 * 4. **Totals are the dataset's, the rows are the page's.** `totals` is computed before the
 *    filter, so under a filter it is not the number of rows being paged through.
 *
 * 5. **The receipt is the server's, not the console's.** D5 added the exit: the operator types a
 *    declaration (`applied` / `not_applied`) and a reason, the service proves it against the
 *    engine, and the response carries the actor the audit was *actually* signed with
 *    (`released_by`, `resolved_at`), the phase it verified, and what happened to the revision.
 *    The console prints those fields verbatim. Its own identity is "who I believe I am"; a
 *    receipt that prints that instead can stay green while the audit names someone else.
 * 6. **A declaration is never defaulted.** `PublishAttemptResolutionInput["resolution"]` is
 *    `"" | applied | not_applied` so an un-answered form has a spelling that is not one of the
 *    two words: a pre-selected `applied` turns "I am not sure" into a statement of fact, and the
 *    reason box exists to hold the sentence a person knows and the machinery does not.
 */
import type { ApiSchemas } from "@/types/api";

/**
 * Closed set, mirroring `model.OpenVersionPublishStates()` — the four states in which an
 * attempt still holds the document's partial-unique-index slot. Anything else is closed and
 * cannot appear on this page.
 */
export const PUBLISH_ATTEMPT_STATES = ["preparing", "ragflow_updated", "blocked", "manual_review"] as const;

export type PublishAttemptState = (typeof PUBLISH_ATTEMPT_STATES)[number];

/**
 * Closed set, mirroring `model.VersionPublishEnginePhases()`. These are the *provable* phases;
 * `unknown` is a real answer and not an empty string — "the row cannot prove either way" is the
 * only honest reading of a `preparing` attempt that crashed.
 */
export const PUBLISH_ATTEMPT_PROVABLE_PHASES = ["applied", "not_applied", "unknown"] as const;

export type PublishAttemptProvablePhase = (typeof PUBLISH_ATTEMPT_PROVABLE_PHASES)[number];

/** `resolvable` is tri-state: absent asks "every open row", `false` is a real question too. */
export const PUBLISH_ATTEMPT_RESOLVABLE_FILTERS = ["", "true", "false"] as const;

export type PublishAttemptResolvableFilter = (typeof PUBLISH_ATTEMPT_RESOLVABLE_FILTERS)[number];

/**
 * The two words a release may declare (D5), mirroring `service.PublishResolutions()`. Declared
 * here so the release form cannot invent a third word or spell these two differently from the
 * service.
 */
export const PUBLISH_ATTEMPT_RESOLUTIONS = ["applied", "not_applied"] as const;

export type PublishAttemptResolution = (typeof PUBLISH_ATTEMPT_RESOLUTIONS)[number];

/**
 * The server's reason rule, mirrored (`ResolveVersionPublishAttempt`: trimmed, 1–512 characters,
 * `400/40090`). Mirroring it is not a second derivation of the rule — the server still decides —
 * it is the reason a person does not learn the rule by watching a request be refused. The counter
 * to that argument: the moment the two disagree, the server is right and the form must not
 * rewrite the reason to fit itself.
 */
export const PUBLISH_ATTEMPT_REASON_MAX = 512;

export type PublishAttemptReasonProblem = "" | "reason_required" | "reason_too_long";

/** `""` when the reason would be accepted; otherwise which sentence to show, never a rewrite. */
export function releaseReasonProblem(reason: string): PublishAttemptReasonProblem {
  const trimmed = reason.trim();
  if (trimmed === "") return "reason_required";
  if (trimmed.length > PUBLISH_ATTEMPT_REASON_MAX) return "reason_too_long";
  return "";
}

/**
 * The release body, mirroring `service.PublishAttemptResolutionInput`. `resolution` admits `""`
 * here and only here: the wire never sends it (the form treats it as "no answer yet"), and giving
 * that state a spelling of its own is what keeps it out of the two declarations.
 */
export interface PublishAttemptResolutionInput {
  resolution: PublishAttemptResolution | "";
  reason: string;
}

/**
 * What the release wrote, mirroring `service.PublishAttemptResolution`. `attempt` is the row
 * *after* the write (`committed` or `compensated`), so the receipt does not have to infer it.
 */
export interface PublishAttemptResolutionEcho {
  resolution?: string;
  observed_engine_phase?: string;
  released_by?: string;
  resolved_at?: string;
  attempt?: PublishAttemptItem;
  revision_status_restored?: string;
  revision_note?: string;
}

/**
 * Which refusal a failed release is, by code — the two `409`s have different remedies
 * (`errors.ts` carries the sentences) and the read failure is not a refusal at all:
 *
 *   not_yours      41196 — the row moved on; the list on screen is stale, re-read it.
 *   engine_mismatch 41197 — the engine disagrees with the declaration; nothing was written, so
 *                          the typed reason is still worth keeping while the person goes to look.
 *   read_failed    50200 — "I could not look": retrying is the remedy, not rephrasing.
 */
export type PublishAttemptReleaseRefusalBranch = "" | "not_yours" | "engine_mismatch" | "read_failed";

export function releaseRefusalBranch(code: number): PublishAttemptReleaseRefusalBranch {
  if (code === 41196) return "not_yours";
  if (code === 41197) return "engine_mismatch";
  if (code === 50200) return "read_failed";
  return "";
}

/** Label key for one of the two declarations (never for `""`). */
export function resolutionLabelKey(resolution: string): string {
  return `datasets.publish_attempt_release_choice_${resolution}`;
}

/** Label key for the paragraph that says what declaring this actually claims. */
export function resolutionExplainKey(resolution: string): string {
  return `datasets.publish_attempt_release_explain_${resolution}`;
}

/**
 * One open attempt, mirroring `service.PublishAttemptItem` (which embeds
 * `model.VersionPublishAttempt`). Every field the backend sends is named, because the generated
 * schema inlines the embedded row: a column added on the model would otherwise reach this panel
 * as `undefined` and be silently dropped.
 */
export interface PublishAttemptItem {
  id?: string;
  tenant_id?: string;
  logical_document_id?: string;
  new_version_id?: string;
  previous_version_id?: string | null;
  /** The coordination record: who may publish this document. */
  state?: string;
  /** The writer's record of how far the engine was written. A claim, not proof. */
  engine_phase?: string;
  /** What the row can prove on its own (`model.VersionPublishEnginePhase`). The badge shows this. */
  provable_phase?: string;
  source_status?: string;
  desired_metadata?: string;
  rollback_metadata?: string;
  attempts?: number;
  last_error?: string;
  claimed_at?: string;
  claim_expires_at?: string;
  created_at?: string;
  updated_at?: string;
  blocked_reason?: string;
  blocked_detail?: string;
  requested_by?: string;
  decided_by?: string;
  decided_at?: string;
  /** Resolved by the dataset query; empty means the logical document is gone. */
  document_name?: string;
  /** Revision numbers the attempt names; 0 means it points at nothing (a deleted revision). */
  version?: number;
  previous_version?: number;
  /** The backend's answer to "is a human release the only way forward". Never re-derive it. */
  can_resolve?: boolean;
  /** Why a release would be refused (`41196`), verbatim — the sentence names the right exit. */
  resolve_refusal?: string;
  /**
   * What the requester asked for (`model.VersionPublishKinds`, N-02). A blocked intent is one
   * action waiting for a decision, so an approver who sees only "blocked" cannot tell a rollback
   * from a publish — and approving is approving *that* action. Absent on a payload from before
   * migration 213, which is the truth: those rows could only have been ordinary publishes.
   */
  kind?: string;
  /** The citation reading the requester saw, carried so the decision survives its dialog (N-02). */
  citations?: number;
  citations_acknowledged?: boolean;
}

/**
 * The kind, as the closed set this console knows. Unknown values stay unknown rather than being
 * folded into `publish`: a fourth kind the backend invents must print verbatim, not disguise
 * itself as the common case.
 */
export function attemptIntentKind(item: Pick<PublishAttemptItem, "kind">): string {
  const kind = (item.kind ?? "").trim();
  return kind === "" ? "publish" : kind;
}

/** Only a rollback changes which revision is live, so only it carries the citation reading. */
export function attemptIsRollback(item: Pick<PublishAttemptItem, "kind">): boolean {
  return attemptIntentKind(item) === "rollback";
}

/**
 * The dataset's buckets. Disjoint and covering: `resolvable + blocked + reconciling == open`.
 * `blocked` is its own bucket and never counted as resolvable: a blocked intent is released by
 * deciding it, not by declaring what the engine shows (it never called the engine).
 */
export interface PublishAttemptTotals {
  open: number;
  resolvable: number;
  blocked: number;
  reconciling: number;
}

/** One page plus the dataset's buckets, mirroring `service.PublishAttemptList`. */
export interface PublishAttemptList {
  items: PublishAttemptItem[];
  totals: PublishAttemptTotals;
  page: number;
  page_size: number;
}

/** The label key of an open state, falling back to the raw value like `blockedReasonLabelKey`. */
export function attemptStateLabelKey(state: string): string {
  return `datasets.publish_attempt_state_${state}`;
}

/**
 * The word for what the row can prove. Unknown words collapse to `unknown` — a phase this build
 * does not know is not evidence that the engine holds the new revision, and styling it like
 * `applied` would be the panel inventing proof the backend refused to give.
 */
export function provablePhase(phase: string | undefined): PublishAttemptProvablePhase {
  const value = (phase ?? "").trim();
  return (PUBLISH_ATTEMPT_PROVABLE_PHASES as readonly string[]).includes(value)
    ? (value as PublishAttemptProvablePhase)
    : "unknown";
}

/** Label key for a provable phase (always one of the three words above). */
export function provablePhaseLabelKey(phase: string | undefined): string {
  return `datasets.publish_attempt_phase_${provablePhase(phase)}`;
}

/**
 * Whether the recorded `engine_phase` says something the badge does not. When it does, the row
 * prints it *as the writer's claim*: two different sentences about the engine on one row are
 * evidence (a writer that got further than its state admits), not noise to be reconciled.
 */
export function recordedPhaseDiffers(item: Pick<PublishAttemptItem, "engine_phase" | "provable_phase">): boolean {
  const recorded = (item.engine_phase ?? "").trim();
  if (recorded === "") return false;
  return recorded !== provablePhase(item.provable_phase);
}

/**
 * `rev 7` — or `""` when the attempt points at a revision that no longer exists. The panel prints
 * its own sentence for the empty case instead of `rev 0`, which would name a revision that never
 * existed.
 */
export function attemptRevisionText(item: Pick<PublishAttemptItem, "version">): string {
  const version = item.version ?? 0;
  return version > 0 ? `rev ${version}` : "";
}

/** Same rule for the revision this publish was replacing. */
export function attemptPreviousRevisionText(item: Pick<PublishAttemptItem, "previous_version">): string {
  const version = item.previous_version ?? 0;
  return version > 0 ? `rev ${version}` : "";
}

/**
 * The panel is allowed to *ask the row* whether a human can act. A function rather than an
 * inline `item.can_resolve` so the test that flips the field has one place to look, and so
 * nobody "simplifies" it into a `state` comparison without deleting a named thing.
 */
export function resolvable(item: Pick<PublishAttemptItem, "can_resolve">): boolean {
  return item.can_resolve === true;
}

/**
 * The buckets' own sentence about their shape. `resolvable + blocked + reconciling == open` is
 * the invariant the service guarantees (one predicate, three branches); a page where it does not
 * hold means the counters came from different rows than the ones on screen.
 */
export function attemptBucketsConsistent(totals: PublishAttemptTotals): boolean {
  return totals.resolvable + totals.blocked + totals.reconciling === totals.open;
}

/**
 * Compile-time drift guard against the generated contract (same rule as `publish-queue-types.ts`:
 * the generated file is a build artifact, not an import source, so a field the backend starts
 * sending would reach the screen as `undefined`).
 */
type ApiList = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishAttemptList"];
type ApiItem = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishAttemptItem"];
type ApiTotals = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishAttemptTotals"];
type ApiResolution = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.PublishAttemptResolution"];

type ListKeysMissing = Exclude<keyof ApiList, keyof PublishAttemptList>;
type ItemKeysMissing = Exclude<keyof ApiItem, keyof PublishAttemptItem>;
type TotalsKeysMissing = Exclude<keyof ApiTotals, keyof PublishAttemptTotals>;
type ResolutionKeysMissing = Exclude<keyof ApiResolution, keyof PublishAttemptResolutionEcho>;

export const publishAttemptTypesCoverTheApi: [
  ListKeysMissing extends never ? true : ListKeysMissing,
  ItemKeysMissing extends never ? true : ItemKeysMissing,
  TotalsKeysMissing extends never ? true : TotalsKeysMissing,
  ResolutionKeysMissing extends never ? true : ResolutionKeysMissing,
] = [true, true, true, true];

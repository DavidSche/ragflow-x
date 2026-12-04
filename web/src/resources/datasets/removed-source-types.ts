/**
 * removed-source-types.ts – the exit of a removed source (B-2, doc/371 §2).
 *
 * The payloads mirror `internal/service/incremental_restore.go` verbatim. Five rules, each with
 * a test in RemovedSourcePanel.test.tsx:
 *
 * 1. **`can_restore` is a reading, not a derivation.** The server computes it from the same
 *    `planIncrementalRestore` the write endpoint uses, so the panel never compares
 *    `state === "tombstone"` to decide whether to draw a button. A console that re-derived it
 *    would agree until the day a row is a tombstone whose revision cannot go online — and the
 *    symptom is a button whose only output is a `409`.
 * 2. **A refusal is a sentence, and the word is a closed set.** `restore_refusal` is one of five
 *    words (`model.IncrementalRestoreBlocked*` plus the two the revision row adds); anything else
 *    is rendered as the server's own `restore_detail` rather than guessed at. Same rule as
 *    `provablePhase`: an unknown word is not evidence.
 * 3. **`restore_action` names which of two repairs a restore performs.** `republish` re-runs the
 *    publish gate over a superseded revision (`restorable_version` says which number); `reenable`
 *    only flips the engine document back on, because the previous call already published. They
 *    are different promises, so the button's label says which one it is making.
 * 4. **The reason is the server's rule, mirrored** — trimmed, 1–512 (`400/40090`), exactly like the
 *    publish-attempt release (`releaseReasonProblem`). Mirroring it is why nobody learns the rule
 *    by watching a request be refused; the form never rewrites the text to fit it.
 * 5. **`totals` is the dataset's, and it is printed before anything else.** `expired` is the count
 *    of rows whose only remedy is a re-scan — the one number that answers "why is there no button
 *    on any of these".
 */
import type { ApiSchemas } from "@/types/api";

/**
 * Closed set, mirroring `model.IncrementalRestoreBlocked*` plus the two words only the revision
 * row can say (`service.IncrementalRestoreNoRevision` / `...RevisionUnrestorable`). Declared here
 * so the panel cannot invent a sixth word or spell these differently from the service.
 */
export const REMOVED_SOURCE_REFUSALS = [
  "not_a_tombstone",
  "restore_window_closed",
  "already_purged",
  "revision_missing",
  "revision_not_restorable",
] as const;

export type RemovedSourceRefusal = (typeof REMOVED_SOURCE_REFUSALS)[number];

/** Closed set, mirroring `service.RestoreActionRepublish` / `...Reenable`. */
export const REMOVED_SOURCE_ACTIONS = ["republish", "reenable"] as const;

export type RemovedSourceAction = (typeof REMOVED_SOURCE_ACTIONS)[number];

/**
 * The server's reason rule, mirrored (`RestoreIncrementalSource`: trimmed, 1–512 characters,
 * `400/40090`). Deliberately the same shape as `PUBLISH_ATTEMPT_REASON_MAX`: one rule, one number,
 * so an operator who has written a release reason already knows how long a restore reason may be.
 */
export const RESTORE_REASON_MAX = 512;

export type RestoreReasonProblem = "" | "reason_required" | "reason_too_long";

/** `""` when the reason would be accepted; otherwise which sentence to show, never a rewrite. */
export function restoreReasonProblem(reason: string): RestoreReasonProblem {
  const trimmed = reason.trim();
  if (trimmed === "") return "reason_required";
  if (trimmed.length > RESTORE_REASON_MAX) return "reason_too_long";
  return "";
}

/**
 * One removed source, mirroring `service.RemovedSourceSummary`. Every field the backend sends is
 * named, because the generated schema is inlined: a column added on the model would otherwise
 * reach this panel as `undefined` and be silently dropped.
 */
export interface RemovedSourceItem {
  source_key?: string;
  name?: string;
  /** `tombstone` or `deleted` — the two states a scan removes a source into. */
  state?: string;
  /** The ledger's revision counter, the same number `restore` writes into the audit row. */
  revision?: number;
  ragflow_document_id?: string;
  tombstoned_at?: string | null;
  /** After this instant maintenance deletes the engine document; the row expires with it. */
  purge_after_at?: string | null;
  /** The backend's answer to "would restore work". Never re-derive it. */
  can_restore?: boolean;
  /** Why it would not, verbatim (`41174`/`41176` carry the same words). */
  restore_refusal?: string;
  restore_detail?: string;
  /** `republish` or `reenable`; empty exactly when `can_restore` is false. */
  restore_action?: string;
  /** The revision a `republish` would publish again; 0 when the restore only repairs the switch. */
  restorable_version?: number;
}

/** The dataset's counts, computed before any client-side filtering (doc/371 §2). */
export interface RemovedSourceTotals {
  removed: number;
  restorable: number;
  expired: number;
}

/** The whole payload of `GET /datasets/{id}/incremental/removed`. */
export interface RemovedSourceList {
  items: RemovedSourceItem[];
  totals: RemovedSourceTotals;
}

/**
 * What the restore wrote, mirroring `service.RestoreIncrementalSourceResult`. `ledger` is the row
 * *after* the write, so the receipt prints the state the server stored instead of assuming the
 * restore produced `active`.
 */
export interface RemovedSourceRestoreEcho {
  revision_restored?: boolean;
  published_version?: number;
  ledger?: {
    source_key?: string;
    state?: string;
    revision?: number;
    last_seen_at?: string | null;
  };
}

/**
 * Which refusal a failed restore is, by code. Three of the four are refusals and one is not:
 *
 *   expired        41174 — the window closed or the document is gone; only a re-scan helps.
 *   not_applicable 41176 — this row is not a removed source, or its revision cannot go online.
 *   gate_blocked   41194 — the publish gate refused it again, so the source is back but the
 *                          content still may not go online (doc/363 §4: restore is a publish).
 *   read_failed    50330 — "the engine did not answer": retrying is the remedy, not rephrasing.
 *
 * `40995` (a state the machine does not allow) is deliberately *not* a branch: the server's
 * sentence names the transition, and inventing a remedy here would be the console guessing.
 */
export type RemovedSourceRestoreBranch = "" | "expired" | "not_applicable" | "gate_blocked" | "read_failed";

export function restoreRefusalBranch(code: number): RemovedSourceRestoreBranch {
  if (code === 41174) return "expired";
  if (code === 41176) return "not_applicable";
  if (code === 41194) return "gate_blocked";
  if (code === 50330) return "read_failed";
  return "";
}

/**
 * The word for why a row cannot be restored, falling back to `""` for anything this build does
 * not know — the caller prints the server's `restore_detail` in that case, because an unrecognised
 * refusal is still a refusal and the sentence that came with it is the only honest thing to show.
 */
export function removedSourceRefusal(refusal: string | undefined): RemovedSourceRefusal | "" {
  const value = (refusal ?? "").trim();
  return (REMOVED_SOURCE_REFUSALS as readonly string[]).includes(value) ? (value as RemovedSourceRefusal) : "";
}

/** Label key for a refusal word; `""` when the word is unknown (see above). */
export function removedSourceRefusalLabelKey(refusal: string | undefined): string {
  const value = removedSourceRefusal(refusal);
  return value === "" ? "" : `datasets.removed_source_refusal_${value}`;
}

/** The two repairs have two labels, because they make two different promises. */
export function removedSourceActionLabelKey(action: string | undefined): string {
  const value = (action ?? "").trim();
  return `datasets.removed_source_action_${value || "unknown"}`;
}

/** Label key for the state word (`tombstone` / `deleted`), falling back to the raw value. */
export function removedSourceStateLabelKey(state: string | undefined): string {
  return `datasets.removed_source_state_${(state ?? "").trim() || "unknown"}`;
}

/**
 * The panel is allowed to *ask the row* whether it can be restored. A function rather than an
 * inline `item.can_restore` so the test that flips the field has one place to look, and so nobody
 * "simplifies" it into a `state` comparison without deleting a named thing.
 */
export function restorable(item: Pick<RemovedSourceItem, "can_restore">): boolean {
  return item.can_restore === true;
}

/**
 * `rev 7` — or `""` when the ledger never recorded a revision. The panel prints its own sentence
 * for the empty case instead of `rev 0`, which would name a revision that never existed.
 */
export function removedSourceRevisionText(item: Pick<RemovedSourceItem, "revision">): string {
  const revision = item.revision ?? 0;
  return revision > 0 ? `rev ${revision}` : "";
}

/** Same rule for the revision a `republish` would publish again. */
export function restorableVersionText(item: Pick<RemovedSourceItem, "restorable_version">): string {
  const version = item.restorable_version ?? 0;
  return version > 0 ? `rev ${version}` : "";
}

/**
 * Compile-time drift guard against the generated contract (same rule as `publish-attempt-types.ts`:
 * the generated file is a build artifact, not an import source, so a field the backend starts
 * sending would reach the screen as `undefined`).
 */
type ApiList = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.RemovedSourceList"];
type ApiItem = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.RemovedSourceSummary"];
type ApiTotals = ApiSchemas["github_com_ragflow-x_ragflow-x_internal_service.RemovedSourceTotals"];

type ListKeysMissing = Exclude<keyof ApiList, keyof RemovedSourceList>;
type ItemKeysMissing = Exclude<keyof ApiItem, keyof RemovedSourceItem>;
type TotalsKeysMissing = Exclude<keyof ApiTotals, keyof RemovedSourceTotals>;

export const removedSourceTypesCoverTheApi: [
  ListKeysMissing extends never ? true : ListKeysMissing,
  ItemKeysMissing extends never ? true : ItemKeysMissing,
  TotalsKeysMissing extends never ? true : TotalsKeysMissing,
] = [true, true, true];

/**
 * rollback-types – the vocabulary of `POST /logical-documents/:id/rollback` (doc/411 M1 / N-02).
 *
 * The route is the *same publish gate* as supersede, with a different intent, so this module
 * keeps two things the console must not decide for itself:
 *
 *   a. **what a confirmation is.** The server's rule is "the number the operator saw, and it
 *      must still be the number". A boolean tick without a number would let a dialog that
 *      printed no warning satisfy a gate that exists because a warning was shown — that is why
 *      `rollbackAcknowledges` asks about a count, and why `0` needs no tick at all.
 *   b. **which of the two answers came back.** The route answers `200` (published now) or
 *      `202` (blocked, an intent is waiting for approval), and `unwrap` drops the status. The
 *      payloads are distinguishable — a publish result carries `published_version`, an intent
 *      carries `state` — so `rollbackOutcome` reads the answer instead of guessing from it.
 *
 * The refusal branches are *remedies*, not sentences: `citations_stale` re-reads the count on
 * the same dialog, `source_removed` leaves for the removed-sources panel. Collapsing them
 * would send half the operators to a screen that cannot help them.
 */
import type { CitationImpact, RevisionCitationImpact } from "./citation-impact-types";

/** Mirrors `service.RollbackDocumentVersionInput.Reason` (1–512 after trimming, 400/40090). */
export const ROLLBACK_REASON_MAX = 512;

export type RollbackReasonProblem = "" | "reason_required" | "reason_too_long";

/**
 * `""` when the reason would be accepted; otherwise which sentence to show. This never
 * rewrites the text to fit: if the console and the service ever disagree, the service wins and
 * the operator's own sentence is what gets refused — quietly trimmed text would be a second,
 * invisible edit to an audited field.
 */
export function rollbackReasonProblem(reason: string): RollbackReasonProblem {
  const trimmed = reason.trim();
  if (trimmed === "") return "reason_required";
  if (trimmed.length > ROLLBACK_REASON_MAX) return "reason_too_long";
  return "";
}

/** The request body, mirroring `service.RollbackDocumentVersionInput`. */
export interface RollbackDocumentVersionInput {
  version_id: string;
  reason: string;
  acknowledge_citations?: boolean;
}

/**
 * Which revision the timeline may offer to roll back to. The service refuses anything that is
 * not `superseded` (40995) and an `archived` revision cannot come back at all, so offering the
 * button there would be a promise the server cannot keep. This is the same predicate the
 * service applies — not a derivation of it: a row that went stale between the read and the
 * click is still answered by 40995, which is why the branch exists.
 */
export function rollbackTargetable(row: { status?: string | null }): boolean {
  return (row.status ?? "") === "superseded";
}

/**
 * The citation reading *for this revision*, or `null` when the survey did not answer for it.
 *
 * `null` is not zero: a refused survey reports zeros because nothing was computed, and a dialog
 * that printed "no citations, no confirmation needed" over that would state the opposite of
 * what the server may find. The form says the count is unavailable and leaves the decision to
 * the service, which refuses with 41201 if the revision is in fact still cited.
 */
export function revisionCitationReading(
  impact: CitationImpact | null,
  versionID: string,
): number | null {
  if (!impact || (impact.status ?? "") !== "computed") return null;
  const line = (impact.revisions ?? []).find(
    (item: RevisionCitationImpact) => (item.version_id ?? "") === versionID,
  );
  // A computed survey without a line for this revision is a counted zero: the endpoint lists
  // every revision it surveyed. A line with a missing counter is not a number, so it stays
  // unreadable rather than being rounded to 0 by `count` in citation-impact-types.
  if (!line) return 0;
  const citations = line.citations;
  return typeof citations === "number" && Number.isInteger(citations) && citations >= 0
    ? citations
    : null;
}

/** A count above zero needs the operator's tick; zero needs nothing, and "unknown" cannot ask. */
export function rollbackNeedsAcknowledgment(citations: number | null): boolean {
  return citations !== null && citations > 0;
}

/**
 * What the request will send as `acknowledge_citations`. Sent only when there was a number to
 * confirm and the operator ticked it — an "unknown" count must not travel as a confirmation of
 * something nobody saw.
 */
export function rollbackAcknowledges(
  citations: number | null,
  acknowledged: boolean,
): boolean {
  return rollbackNeedsAcknowledgment(citations) && acknowledged;
}

export function rollbackSubmitBlocked(input: {
  reason: string;
  citations: number | null;
  acknowledged: boolean;
  submitting: boolean;
}): boolean {
  if (input.submitting) return true;
  if (rollbackReasonProblem(input.reason) !== "") return true;
  return rollbackNeedsAcknowledgment(input.citations) && !input.acknowledged;
}

export type RollbackRefusalBranch =
  | ""
  | "citations_stale"
  | "source_removed"
  | "not_rollbackable"
  | "forbidden"
  | "not_found";

/**
 * Code → remedy. `41201` and `41202` are the two refusals this route owns; `40995` is the shared
 * "not in the state this door needs" answer (the revision was published or archived meanwhile),
 * `403` is the middleware's answer (`execute` on `logical-document`), and `404` means the id is
 * unknown to this tenant. Anything else is `""`: the server's own sentence is printed verbatim
 * rather than dressed in a branch the console invented.
 */
export function rollbackRefusalBranch(code: number): RollbackRefusalBranch {
  if (code === 41201) return "citations_stale";
  if (code === 41202) return "source_removed";
  if (code === 40995) return "not_rollbackable";
  if (code === 403) return "forbidden";
  if (code === 404) return "not_found";
  return "";
}

/** What a publish result must carry for the receipt: the revision that is now online. */
export interface RollbackPublishEcho {
  published_version?: number | null;
  previous_version?: number | null;
  publish_attempt_id?: string;
  effective_from?: string;
  old_cleanup_pending?: boolean;
}

/** What a blocked intent carries (a `model.VersionPublishAttempt`, which is the 202 payload). */
export interface RollbackIntentEcho {
  id?: string;
  state?: string;
  kind?: string;
  blocked_reason?: string;
  citations?: number | null;
  citations_acknowledged?: boolean | null;
}

export type RollbackOutcome =
  | { kind: "published"; result: RollbackPublishEcho }
  | { kind: "held"; intent: RollbackIntentEcho }
  | { kind: "unknown"; payload: unknown };

/**
 * Read the answer instead of assuming one: `200` carries the publish result, `202` the intent.
 * A payload that is neither is reported as unknown — the caller then re-reads the revision list,
 * because "the server did something this build cannot name" is not a failure the operator should
 * be told to retry (a second click could publish a second time).
 */
export function rollbackOutcome(data: unknown): RollbackOutcome {
  if (!data || typeof data !== "object") return { kind: "unknown", payload: data };
  const record = data as Record<string, unknown>;
  if (typeof record.published_version === "number") {
    return { kind: "published", result: data as RollbackPublishEcho };
  }
  if (typeof record.state === "string") {
    return { kind: "held", intent: data as RollbackIntentEcho };
  }
  return { kind: "unknown", payload: data };
}

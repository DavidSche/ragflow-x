/**
 * citation-impact-types – the vocabulary of `GET /logical-documents/:id/citation-impact`
 * (doc/374, doc/306 §8.7).
 *
 * The server answers three different questions and the panel must not merge them:
 *
 *   a. **how much** — `totals` (citations, sessions, chats);
 *   b. **how much of it is no longer online** — `offline` (citations, revisions);
 *   c. **who** — `chats`, bounded, with `chats_truncated` saying whether the bound bit.
 *
 * Two mistakes this module exists to prevent, both of them ways of making an absent answer
 * look like a measured one:
 *
 *   - `status: "unavailable"` with zeros is **not** "nothing cited this document". The
 *     verdict helper has its own word for it and the panel prints the reason.
 *   - the per-revision lines may not add up to the totals if the two reads disagree; the
 *     panel prints that mismatch instead of picking one of the two numbers to believe.
 *     `citationSumMatches` is the only place that comparison happens.
 *
 * Nothing here derives a count the server did not send: every number printed on screen is
 * either a field of the answer or a sum of fields of the same answer.
 */

/** The four sentences the panel can say. A closed set: an unknown status is `unavailable`. */
export type CitationImpactVerdict =
  | "unavailable"
  | "no_citations"
  | "offline_citations"
  | "all_online";

export interface CitationImpactTotals {
  citations: number;
  chats: number;
  sessions: number;
}

export interface CitationImpactOffline {
  // Optional like every JSON field here: the panel must be able to render an answer that
  // omits a counter rather than invent one to fill the shape.
  citations?: number | null;
  revisions?: number | null;
}

export interface RevisionCitationImpact {
  version_id?: string | null;
  version: number;
  status?: string | null;
  is_active?: boolean | null;
  citations?: number | null;
  chats?: number | null;
  sessions?: number | null;
  last_cited_at?: string | null;
}

export interface ChatCitationImpact {
  chat_id: string;
  name?: string | null;
  citations?: number | null;
  sessions?: number | null;
  last_cited_at?: string | null;
}

export interface CitationImpact {
  logical_document_id?: string | null;
  dataset_id?: string | null;
  status?: string | null;
  reason?: string | null;
  totals?: CitationImpactTotals | null;
  offline?: CitationImpactOffline | null;
  revisions?: RevisionCitationImpact[] | null;
  chats?: ChatCitationImpact[] | null;
  chats_truncated?: boolean | null;
}

/** The single refusal this endpoint can answer with; unknown reasons print verbatim. */
export const IMPACT_REASONS = ["revision_history_too_long"] as const;

// A count is a non-negative integer or it is not a count: a negative or fractional payload is
// not rounded (rounding invents a number) and not passed through (a fraction on screen is a
// malformed answer printed as if it were measured). It reads as 0, and the totals/mismatch
// check is what exposes the disagreement.
const count = (value: number | null | undefined): number =>
  typeof value === "number" && Number.isInteger(value) && value > 0 ? value : 0;

export const impactTotals = (impact: CitationImpact): CitationImpactTotals => ({
  citations: count(impact.totals?.citations),
  chats: count(impact.totals?.chats),
  sessions: count(impact.totals?.sessions),
});

export const impactOffline = (impact: CitationImpact): { citations: number; revisions: number } => ({
  citations: count(impact.offline?.citations),
  revisions: count(impact.offline?.revisions),
});

/**
 * `unavailable` takes precedence over every count: a refused survey reports zeros because
 * nothing was computed, and saying "no citations" over that would be the exact defect the
 * `status`/`reason` pair exists to prevent. `offline_citations` outranks `all_online` only
 * when there is something to report — an empty answer is `no_citations`, not "all online".
 */
export const citationImpactVerdict = (impact: CitationImpact): CitationImpactVerdict => {
  if ((impact.status ?? "") !== "computed") return "unavailable";
  const totals = impactTotals(impact);
  if (totals.citations === 0) return "no_citations";
  return impactOffline(impact).citations > 0 ? "offline_citations" : "all_online";
};

/** Sum of the per-revision lines. Used only to check the totals, never printed as a total. */
export const revisionCitationSum = (impact: CitationImpact): number =>
  (impact.revisions ?? []).reduce((sum, row) => sum + count(row.citations), 0);

/**
 * Whether the two reads agree on how many citations exist. Only meaningful for a computed
 * survey: with a refused one both sides are zero for the same uninteresting reason, and
 * claiming agreement there would turn "we did not look" into "we checked".
 */
export const citationSumMatches = (impact: CitationImpact): boolean => {
  if ((impact.status ?? "") !== "computed") return true;
  return revisionCitationSum(impact) === impactTotals(impact).citations;
};

/** A row's `is_active` is the publish pointer's answer; a missing field is not `true`. */
export const isRevisionOnline = (row: RevisionCitationImpact): boolean => row.is_active === true;

/**
 * The label a chat row prints. Citation evidence outlives the chat it came from, so a
 * missing shadow leaves an id — an id is a fact, an empty label is not.
 */
export const chatImpactLabel = (row: ChatCitationImpact): string => {
  const name = (row.name ?? "").trim();
  return name === "" ? row.chat_id : name;
};

/** A null timestamp is "not produced" and the caller prints its own word for that. */
export const impactTimestamp = (value: string | null | undefined): string | null =>
  value === null || value === undefined || value === "" ? null : value;

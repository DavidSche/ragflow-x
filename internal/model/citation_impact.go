package model

import "time"

// Citation impact: the read side of doc/306 §8.7's first question — "which saved
// answers and sessions cited an older revision?" (doc/374).
//
// Two rules come from that section and are why these types look the way they do:
//
//   - Revision identity is the engine document id, not the `revision` column on
//     `rgx_citation_reference`. That column is written by a different reader at answer
//     time and is 0 whenever the ledger row was missing; the engine document id is what
//     the citation itself carried. Alignment follows §8.3's priority order, whose first
//     rung is a stable identity.
//   - An impact survey either covers every revision of the document or says it did not
//     (`Status`/`Reason`). A count computed from a truncated revision list would be a
//     number no reader can verify, which is the failure mode every panel in this
//     codebase is written against.
const (
	// CitationImpactComputed means every revision of the logical document was surveyed
	// and the numbers describe the whole history.
	CitationImpactComputed = "computed"
	// CitationImpactUnavailable means the survey was refused rather than truncated. The
	// reason names what the caller could do about it; the numbers are zero because they
	// were never computed, not because nothing cited the document.
	CitationImpactUnavailable = "unavailable"
)

// CitationImpactReasonRevisionHistoryTooLong is the only refusal in this slice: one
// logical document has more revisions than a single survey reads. The read is bounded by
// `maxPageSize` per call, so "survey everything" is not something the repository can
// answer in one page.
const CitationImpactReasonRevisionHistoryTooLong = "revision_history_too_long"

// CitationImpactTotals counts the citations that belong to this logical document. `Chats`
// and `Sessions` count distinct ids, so `Citations >= Sessions >= 0` and a turn that
// cited five chunks of the same document is one session and five citations.
type CitationImpactTotals struct {
	Citations int64 `json:"citations"`
	Chats     int64 `json:"chats"`
	Sessions  int64 `json:"sessions"`
}

// CitationImpactOffline is the finding the question was asked for: citations whose
// revision is not the one online now. It is not an error and not a defect — an answer
// given last month legitimately cites last month's revision — which is why it is a count
// with a name rather than a `stale: true` flag.
type CitationImpactOffline struct {
	// Citations is the number of citations pointing at a revision that is not active.
	Citations int64 `json:"citations"`
	// Revisions is how many non-active revisions are still cited. Zero citations on an
	// old revision is the normal, healthy case and is not counted here.
	Revisions int64 `json:"revisions"`
}

// RevisionCitationImpact is one revision's line in the survey. Every revision of the
// document is listed, including ones nothing cited: "we asked and the answer was zero"
// is a different fact from "this revision is not in the survey".
type RevisionCitationImpact struct {
	VersionID string `json:"version_id"`
	Version   int64  `json:"version"`
	Status    string `json:"status"`
	// IsActive is asked of `GetActiveDocumentVersion` — the same call the publish path
	// makes — rather than re-deriving `Status == "active"` here (doc/371's lesson: a second
	// derivation is how two readers start disagreeing). The schema keeps at most one active
	// revision per logical document (`idx_rgx_document_version_active`).
	IsActive    bool       `json:"is_active"`
	Citations   int64      `json:"citations"`
	Chats       int64      `json:"chats"`
	Sessions    int64      `json:"sessions"`
	LastCitedAt *time.Time `json:"last_cited_at"`
}

// ChatCitationImpact names one assistant that cited this document. `Name` is empty when
// the chat shadow is gone (the citation evidence outlives the chat, which is the point of
// keeping it); a client must render the id in that case rather than an empty label.
type ChatCitationImpact struct {
	ChatID      string     `json:"chat_id"`
	Name        string     `json:"name,omitempty"`
	Citations   int64      `json:"citations"`
	Sessions    int64      `json:"sessions"`
	LastCitedAt *time.Time `json:"last_cited_at"`
}

// CitationImpact is the answer to `GET /logical-documents/{id}/citation-impact`.
type CitationImpact struct {
	LogicalDocumentID string                   `json:"logical_document_id"`
	DatasetID         string                   `json:"dataset_id"`
	Status            string                   `json:"status"`
	Reason            string                   `json:"reason,omitempty"`
	Totals            CitationImpactTotals     `json:"totals"`
	Offline           CitationImpactOffline    `json:"offline"`
	Revisions         []RevisionCitationImpact `json:"revisions"`
	Chats             []ChatCitationImpact     `json:"chats"`
	// ChatsTruncated says the chat list was cut at `citationImpactChatLimit`. The totals
	// are still complete, so a truncated list never makes the counts lie.
	ChatsTruncated bool `json:"chats_truncated"`
}

// CitationImpactByDocument is the repository's per-revision aggregate: citation/chunk
// counts keyed by the engine document id the citation carried.
type CitationImpactByDocument struct {
	RAGFlowDocumentID string
	Citations         int64
	Chats             int64
	Sessions          int64
	LastRetrievedAt   *time.Time
}

// CitationImpactByChat is the repository's per-chat aggregate, ordered by citation count
// so a bounded list keeps the assistants that matter.
type CitationImpactByChat struct {
	ChatID          string
	Citations       int64
	Sessions        int64
	LastRetrievedAt *time.Time
}

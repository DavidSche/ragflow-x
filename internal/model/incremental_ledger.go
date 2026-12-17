package model

import "time"

const (
	IncrementalStateActive      = "active"
	IncrementalStateParsing     = "parsing"
	IncrementalStateReplaced    = "replaced"
	IncrementalStateTombstone   = "tombstone"
	IncrementalStateDeleted     = "deleted"
	IncrementalStateFailed      = "failed"
	IncrementalStateNeedsReview = "needs_review"

	IncrementalTombstoneObservation = 7 * 24 * time.Hour
)

// IncrementalUnsettledStates are the ledger states the converge pass can still
// move on its own (doc/409 T25's dirty set).
//
// `parsing` is the engine not having landed the revision yet. `needs_review` is
// the other direction: the pass put the revision there because a verification
// failed (a document disabled behind the scanner's back, a key-count mismatch),
// and only a later pass can clear it. Leaving it out of the set means a
// quarantined revision waits for the next full sweep — the one thing the
// narrowed pass is not allowed to make slower.
//
// It is deliberately not "every state that is not terminal": `failed` is a
// verdict a pass reached and a person has to change (the ledger records why),
// and re-walking it every minute would turn one broken source into permanent
// work with no reader.
func IncrementalUnsettledStates() []string {
	return []string{IncrementalStateParsing, IncrementalStateNeedsReview}
}

// IncrementalStateDeleted is the terminal state of a source whose RAGFlow
// document is confirmed gone because a human deleted it.
//
// It is deliberately *not* `tombstone`: a tombstone means "the source vanished
// from a scan and the observation window is protecting the document", which is
// a governance question. Recording a completed deletion as a tombstone with
// `purge_after_at = now` (the pre-v0.8 behaviour) turned every retried delete
// into "expired tombstones require governance approval" forever, because an
// expired tombstone is exactly what the approval executor is asked to remove.
// A deleted row blocks nothing and answers a repeat delete with the same result.

// IncrementalLedger is the workspace-scoped logical revision projection for a
// stable source document. RAGFlow remains the parser/index owner; this ledger
// only decides whether an upload is unchanged, changed, or removed.
type IncrementalLedger struct {
	ID               string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID         string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_incremental_revision,priority:1" json:"tenant_id"`
	DatasetID        string `gorm:"column:dataset_id;size:32;not null;uniqueIndex:uk_incremental_revision,priority:2" json:"dataset_id"`
	SourceKey        string `gorm:"column:source_key;size:255;not null;uniqueIndex:uk_incremental_revision,priority:3" json:"source_key"`
	Revision         int64  `gorm:"column:revision;not null;uniqueIndex:uk_incremental_revision,priority:4" json:"revision"`
	Name             string `gorm:"column:name;size:255;not null" json:"name"`
	ContentSHA256    string `gorm:"column:content_sha256;size:64;not null" json:"content_sha256"`
	ParserPolicyHash string `gorm:"column:parser_policy_hash;size:64;not null" json:"parser_policy_hash"`
	// MappingTag is the `rgx_source_mapping` revision tag the content was rendered
	// for (`map/…`), empty for a source that has no mapping row.
	//
	// It sits in the revision identity for the same reason `ParserPolicyHash` does:
	// an upload that compared only the bytes would answer "unchanged" for a document
	// rendered by a mapping nobody has seen, which is exactly the failure doc/409 T09
	// exists to prevent (the edit becomes a new revision or it does nothing). The
	// width is 160 because a tag carries four version segments plus the renderer's
	// own prefix; a column that cannot hold its producer's value is migration 205's
	// mistake and this column is not going to repeat it.
	MappingTag         string     `gorm:"column:mapping_tag;size:160;not null;default:''" json:"mapping_tag"`
	EmbeddingRef       string     `gorm:"column:embedding_ref;size:255;not null" json:"embedding_ref"`
	RAGFlowDocumentID  string     `gorm:"column:ragflow_document_id;size:64;not null;index" json:"ragflow_document_id"`
	PreviousDocumentID string     `gorm:"column:previous_document_id;size:64;index" json:"previous_document_id"`
	ParseTaskID        string     `gorm:"column:parse_task_id;size:32;index" json:"parse_task_id"`
	State              string     `gorm:"column:state;size:24;not null;default:parsing;index" json:"state"`
	Version            int64      `gorm:"column:version;not null;default:0" json:"version"`
	FailureReason      string     `gorm:"column:failure_reason;type:text" json:"failure_reason"`
	VerifiedAt         *time.Time `gorm:"column:verified_at" json:"verified_at"`
	LastSeenAt         *time.Time `gorm:"column:last_seen_at" json:"last_seen_at"`
	TombstonedAt       *time.Time `gorm:"column:tombstoned_at" json:"tombstoned_at"`
	PurgeAfterAt       *time.Time `gorm:"column:purge_after_at;index" json:"purge_after_at"`
	// NameCheckedAt is when the converge pass last ran this source's revision-name
	// reconciliation to completion. NULL means "not looked at yet", which is what
	// the converge scope reads: a settled dataset carrying name debt has no other
	// signal (doc/411 T13, doc/develop/419 row 20). The extended rationale — why
	// the stamp is written by a targeted update and why the field stays out of
	// `UpdateIncrementalLedger` — lives on `TouchIncrementalLedgerNameChecked`.
	NameCheckedAt *time.Time `gorm:"column:name_checked_at" json:"name_checked_at"`
	// Legacy marks a row this product *adopted* rather than wrote: an engine
	// document that existed before the ledger did, recognised by content hash and
	// recorded so the ledger can be the only description of what is in a dataset
	// (doc/develop/419 row 19).
	//
	// It is separate from `revision = 0` on purpose. `0` says "older than every
	// revision this source produced through ingestion" — a fact about ordering;
	// `legacy` says "nobody uploaded this through us" — a fact about provenance. A
	// reader that only wants the served revision needs neither, a purge or an audit
	// needs both, and folding them into one bit makes either question unaskable.
	//
	// Defaulted false, not nullable: every row written before migration 216 was
	// written by a path that had already recorded its source, so `false` is the
	// truth about it rather than a guess.
	Legacy    bool      `gorm:"column:legacy;not null;default:false" json:"legacy"`
	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (IncrementalLedger) TableName() string { return "rgx_incremental_ledger" }

// Restore refusal reasons (doc/306 §8.6). The set is closed because the words are
// carried to a client that has to render one sentence and must not re-derive the
// verdict from `state` on its own: a panel that re-derives "can this be restored"
// from the state string is a second answer to a question the ledger already
// answered, and the two drift the first time a state is added.
const (
	IncrementalRestoreBlockedNotTombstone = "not_a_tombstone"
	IncrementalRestoreBlockedWindowClosed = "restore_window_closed"
	IncrementalRestoreBlockedPurged       = "already_purged"
)

// RestoreBlocker reports why a row cannot be switched back on *right now*, or the
// empty string when it can. It is a pure function of the row and the clock, so the
// service and any reader that needs the same sentence call it once instead of
// copying the rules.
//
// Why a closed window is a refusal rather than a warning: past `purge_after_at` the
// row is a purge candidate, and purging it deletes the engine document. Re-enabling
// content that maintenance may physically delete a minute later would answer
// "restored" to a request whose knowledge is about to stop existing; the honest
// repair past the window is a re-scan, which creates a revision that the window no
// longer covers.
//
// A tombstone with no deadline is restorable: an older release could write one, no
// purge can ever select it (`purge_after_at IS NULL` is never expired), and the
// content behind it is therefore still there.
func (l *IncrementalLedger) RestoreBlocker(now time.Time) string {
	switch l.State {
	case IncrementalStateTombstone:
		if l.PurgeAfterAt != nil && !l.PurgeAfterAt.After(now) {
			return IncrementalRestoreBlockedWindowClosed
		}
		return ""
	case IncrementalStateDeleted:
		// `deleted` is terminal, not a tombstone: a human already confirmed the
		// deletion, so there is no document left to switch back on.
		return IncrementalRestoreBlockedPurged
	default:
		return IncrementalRestoreBlockedNotTombstone
	}
}

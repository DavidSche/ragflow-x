package model

import "time"

// Change events: the durable record of "the source said something changed"
// (doc/306 §5.2, P0b). The event is *not* the publication — it is the intent to
// publish, and the two are deliberately different rows (`rgx_change_event.status`
// describes the envelope only; parse/evaluate/publish progress lives on the
// revision's `processing_stage`). doc/306 §75 and §1014 both name the mistake this
// split exists to prevent: a source upload that already moved its checkpoint reads
// exactly like a published document.
//
// Two tables, and they answer two different questions:
//
//	rgx_change_event      what did the source say, and how far did this one intent get?
//	rgx_source_event_head what is the newest intent for this (dataset, source key)?
//
// The head is the serialization point. `observed_at`, `created_at` and commit order
// are all *not* a total order (doc/306 §5.2 constraint 10), so every write, supersede
// and publication CAS for one source key takes the head row first. The sequence is
// then `latest_event_seq + 1` inside that same transaction, which is why the head
// carries the number and the event only carries its own.
//
// The closed sets below are small on purpose. `ChangeStreamOf` is the single place
// that decides which stream an operation belongs to, because the "at most one open
// event per stream" partial indexes in the migration encode that decision too: two
// places writing the same grouping is how a content event ends up blocking an ACL
// update that should have been allowed to run alongside it.

// Change event statuses. `published` and `ignored` are terminal.
const (
	// ChangeEventPending: persisted, not yet staged. The envelope exists; nothing
	// downstream has consumed it.
	ChangeEventPending = "pending"
	// ChangeEventStaged: a staging revision was created for it. Still open — a
	// staging revision is not a publication.
	ChangeEventStaged = "staged"
	// ChangeEventPublished: terminal. The revision it carried is the active one.
	ChangeEventPublished = "published"
	// ChangeEventFailed: the attempt failed. Deliberately *open*: the row keeps its
	// dedupe key so the same observed change does not enqueue a second event, and
	// retrying is a `failed → pending` CAS that increments `attempts`, never a silent
	// resurrection.
	ChangeEventFailed = "failed"
	// ChangeEventIgnored: terminal. Superseded, reverted, expired or dismissed. The
	// open key must be cleared, or A→B→A's third A would be blocked by history.
	ChangeEventIgnored = "ignored"
)

// ChangeEventStatuses returns the closed set of envelope statuses.
func ChangeEventStatuses() []string {
	return []string{ChangeEventPending, ChangeEventStaged, ChangeEventPublished, ChangeEventFailed, ChangeEventIgnored}
}

// ChangeEventStatusIsTerminal reports whether a status closes the event. A terminal
// event holds no dedupe key and cannot be superseded again.
func ChangeEventStatusIsTerminal(status string) bool {
	return status == ChangeEventPublished || status == ChangeEventIgnored
}

// ChangeEventStatusIsOpen reports whether a status still occupies its stream's one
// open slot. `failed` is open by design (see ChangeEventFailed), and it is the reason
// the migration's partial unique index is not simply "status not terminal".
func ChangeEventStatusIsOpen(status string) bool {
	return status == ChangeEventPending || status == ChangeEventStaged || status == ChangeEventFailed
}

// Change operations. New writes use the normalized set; the two legacy names the
// incremental API already accepts (`added`, `changed`, `removed`) are normalized at
// the service boundary, not stored.
const (
	// ChangeOpUpsert: create or replace the document's content.
	ChangeOpUpsert = "upsert"
	// ChangeOpDelete: remove the document.
	ChangeOpDelete = "delete"
	// ChangeOpMove: the document changed identity/parent. Audited as one business
	// event carrying from/to, expanded to delete+upsert internally.
	ChangeOpMove = "move"
	// ChangeOpACLUpdate: only the permission projection changed. Never creates a
	// content revision, and never competes with a content event for the open slot.
	ChangeOpACLUpdate = "acl_update"
)

// ChangeOps returns the closed set of operations.
func ChangeOps() []string {
	return []string{ChangeOpUpsert, ChangeOpDelete, ChangeOpMove, ChangeOpACLUpdate}
}

// Change streams. An operation belongs to exactly one.
const (
	ChangeStreamContent = "content"
	ChangeStreamACL     = "acl"
)

// ChangeStreams returns the closed set of streams.
func ChangeStreams() []string {
	return []string{ChangeStreamContent, ChangeStreamACL}
}

// ChangeStreamOf maps an operation to its stream. This is the only place the mapping
// exists: the migration's two partial unique indexes encode the same grouping in
// their `WHERE op <> 'acl_update'` / `WHERE op = 'acl_update'` predicates, and
// change_event_test.go fails if this function and those predicates disagree about a
// single operation.
func ChangeStreamOf(op string) string {
	if op == ChangeOpACLUpdate {
		return ChangeStreamACL
	}
	return ChangeStreamContent
}

// Reasons an event may leave the queue without publishing. Each names one specific
// way the intent became moot, so an operator reading `ignored` still knows what
// happened.
const (
	// ChangeIgnoredSuperseded: a newer event for the same source key was committed.
	ChangeIgnoredSuperseded = "superseded"
	// ChangeIgnoredReverted: the source returned to the fingerprint the active
	// revision already has, so this observed change is no longer a change.
	ChangeIgnoredReverted = "reverted"
	// ChangeIgnoredExpired: age or retry budget ran out.
	ChangeIgnoredExpired = "expired"
	// ChangeIgnoredDismissed: an operator closed it.
	ChangeIgnoredDismissed = "dismissed"
)

// ChangeEventIgnoredReasons returns the closed set of terminal reasons.
func ChangeEventIgnoredReasons() []string {
	return []string{ChangeIgnoredSuperseded, ChangeIgnoredReverted, ChangeIgnoredExpired, ChangeIgnoredDismissed}
}

// ChangeEvent is one observed source change, and its progress as a work item.
//
// `idempotency_key` identifies one delivery/retry of the same observation;
// `open_dedupe_key` identifies "the same unfinished logical change" and is the column
// the per-stream partial unique indexes are built on. They are separate because a
// retry of a finished event must be a no-op (idempotency), while a *new* change that
// happens to look like history must still be able to run (A→B→A, doc/306 §5.2
// constraint 9). Making (source_key, fingerprint, op) a permanent unique key is the
// exact mistake that would reject the third A as a duplicate.
type ChangeEvent struct {
	ID        string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID  string `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	DatasetID string `gorm:"column:dataset_id;index;size:32;not null" json:"dataset_id"`
	BindingID string `gorm:"column:binding_id;index;size:32;not null" json:"binding_id"`
	SourceKey string `gorm:"column:source_key;type:text" json:"source_key"`
	Op        string `gorm:"column:op;size:16;not null" json:"op"`

	// SourceKeyHash is the identity the head row is keyed by. It is a hash so the
	// head table stays indexable when the source key is a long path or a composite.
	SourceKeyHash     string  `gorm:"column:source_key_hash;size:64;not null" json:"source_key_hash"`
	SourceChangeID    string  `gorm:"column:source_change_id;size:128" json:"source_change_id"`
	IdempotencyKey    string  `gorm:"column:idempotency_key;size:64;not null" json:"idempotency_key"`
	OpenDedupeKey     *string `gorm:"column:open_dedupe_key;size:64" json:"open_dedupe_key"`
	SourceFingerprint string  `gorm:"column:source_fingerprint;size:128;not null" json:"source_fingerprint"`
	ScanID            string  `gorm:"column:scan_id;size:32;not null" json:"scan_id"`
	SourceEventSeq    int64   `gorm:"column:source_event_seq;not null;default:0" json:"source_event_seq"`

	Status              string  `gorm:"column:status;size:16;not null" json:"status"`
	SupersededByEventID *string `gorm:"column:superseded_by_event_id;size:32" json:"superseded_by_event_id"`
	IgnoredReason       *string `gorm:"column:ignored_reason;size:32" json:"ignored_reason"`

	ObservedAt       time.Time `gorm:"column:observed_at;not null" json:"observed_at"`
	LastSeenAt       time.Time `gorm:"column:last_seen_at;not null" json:"last_seen_at"`
	ObservationCount int       `gorm:"column:observation_count;not null;default:1" json:"observation_count"`

	Attempts       int        `gorm:"column:attempts;not null;default:0" json:"attempts"`
	NextRetryAt    *time.Time `gorm:"column:next_retry_at" json:"next_retry_at"`
	ClaimedAt      *time.Time `gorm:"column:claimed_at" json:"claimed_at"`
	ClaimExpiresAt *time.Time `gorm:"column:claim_expires_at" json:"claim_expires_at"`
	LastError      string     `gorm:"column:last_error;type:text" json:"last_error"`

	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at" json:"updated_at"`
}

// TableName keeps the `rgx_` prefix the rest of the schema uses.
func (ChangeEvent) TableName() string { return "rgx_change_event" }

// Stream reports which stream this event occupies, from its operation.
func (e ChangeEvent) Stream() string { return ChangeStreamOf(e.Op) }

// SourceEventHead is the per-(tenant, dataset, source key) sequence anchor and the
// per-stream pointer to the one open event.
//
// One row per source key, enforced by a unique index — not "one row per open event",
// because the sequence must survive the moment when nothing is open. Keeping
// `latest_event_seq` on a row that also holds the open pointers is what makes
// "newest" a fact rather than an inference from timestamps.
type SourceEventHead struct {
	ID            string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID      string `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	DatasetID     string `gorm:"column:dataset_id;index;size:32;not null" json:"dataset_id"`
	SourceKeyHash string `gorm:"column:source_key_hash;size:64;not null" json:"source_key_hash"`

	// LatestEventSeq/LatestEventID are history: they keep the highest number ever
	// handed out even after the event they name has gone terminal.
	LatestEventSeq int64  `gorm:"column:latest_event_seq;not null;default:0" json:"latest_event_seq"`
	LatestEventID  string `gorm:"column:latest_event_id;size:32" json:"latest_event_id"`

	// The open pointers are per stream, so a content event never supersedes an ACL
	// event and vice versa.
	OpenContentEventID  *string `gorm:"column:open_content_event_id;size:32" json:"open_content_event_id"`
	OpenContentEventSeq *int64  `gorm:"column:open_content_event_seq" json:"open_content_event_seq"`
	OpenACLEventID      *string `gorm:"column:open_acl_event_id;size:32" json:"open_acl_event_id"`
	OpenACLEventSeq     *int64  `gorm:"column:open_acl_event_seq" json:"open_acl_event_seq"`

	// LatestContentFingerprint is the fingerprint of the newest content event ever
	// observed (open or terminal). It exists so "the source went back to what is
	// already active" can be answered without scanning event history, and so the
	// revert path (doc/306 §5.2 constraint 9) updates one column instead of a table.
	LatestContentFingerprint string `gorm:"column:latest_content_fingerprint;size:128" json:"latest_content_fingerprint"`

	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at" json:"updated_at"`
}

// TableName keeps the `rgx_` prefix the rest of the schema uses.
func (SourceEventHead) TableName() string { return "rgx_source_event_head" }

// OpenEventID returns the open pointer of a stream. A stream name outside the closed
// set returns nil rather than the content pointer: answering with the wrong stream's
// event would make a Worker publish an ACL event's content.
func (h SourceEventHead) OpenEventID(stream string) *string {
	switch stream {
	case ChangeStreamContent:
		return h.OpenContentEventID
	case ChangeStreamACL:
		return h.OpenACLEventID
	default:
		return nil
	}
}

// OpenEventSeq returns the sequence of the open event in a stream, with the same
// closed-set discipline as OpenEventID.
func (h SourceEventHead) OpenEventSeq(stream string) *int64 {
	switch stream {
	case ChangeStreamContent:
		return h.OpenContentEventSeq
	case ChangeStreamACL:
		return h.OpenACLEventSeq
	default:
		return nil
	}
}

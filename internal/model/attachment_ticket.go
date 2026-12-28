package model

import "time"

// Attachment purposes form a closed set (doc/develop/448 §3.2).
const (
	AttachmentPurposeChat  = "chat_attachment"
	AttachmentPurposeAgent = "agent_attachment"

	AttachmentTicketStateIssued   = "issued"
	AttachmentTicketStateConsumed = "consumed"
	AttachmentTicketStateExpired  = "expired"

	AttachmentConsumeStateInProgress = "in_progress"
	AttachmentConsumeStateSucceeded  = "succeeded"
	AttachmentConsumeStateFailed     = "failed"

	AttachmentCleanupNotApplicable = "not_applicable"
	AttachmentCleanupPending       = "pending"
	AttachmentCleanupDone          = "done"
	AttachmentCleanupFailed        = "failed"

	AttachmentExtractionExtracted      = "extracted"
	AttachmentExtractionPartial        = "partial"
	AttachmentExtractionNoUsableText   = "no_usable_text"
	AttachmentExtractionUnsupported    = "unsupported_type"
	AttachmentExtractionCorrupt        = "corrupt"
	AttachmentExtractionTooLarge       = "too_large"
	AttachmentExtractionFailed         = "failed"
	AttachmentOrphanStatePending       = "pending"
	AttachmentOrphanStateDone          = "done"
	AttachmentOrphanStateFailed        = "failed"
	AttachmentCleanupUnavailableReason = "temporary_attachment_cleanup_unavailable"
	AttachmentCleanupMaxAttempts       = 5
)

func IsAttachmentPurpose(v string) bool {
	return v == AttachmentPurposeChat || v == AttachmentPurposeAgent
}

// AttachmentTicket is the authoritative, server-side state of one signed upload
// ticket. Signed claims are only a proof of integrity; every authorization and
// one-time consumption decision reads this row and compares it field by field
// with the claims.
type AttachmentTicket struct {
	TicketID          string     `gorm:"column:ticket_id;primaryKey;size:64"`
	TenantID          string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_att_ticket_file,priority:1"`
	ActorID           string     `gorm:"column:actor_id;size:64;not null"`
	Purpose           string     `gorm:"column:purpose;size:32;not null;uniqueIndex:uk_rgx_att_ticket_file,priority:2"`
	AppID             string     `gorm:"column:app_id;size:64;not null"`
	FileID            string     `gorm:"column:file_id;size:128;not null;uniqueIndex:uk_rgx_att_ticket_file,priority:3"`
	FileMetaJSON      string     `gorm:"column:file_meta_json;type:text;not null"`
	ContentDigest     string     `gorm:"column:content_digest;size:64;not null"`
	ExtractionDigest  string     `gorm:"column:extraction_digest;size:64;not null"`
	ExtractionVersion string     `gorm:"column:extraction_version;size:64;not null"`
	ExtractionState   string     `gorm:"column:extraction_state;size:32;not null"`
	State             string     `gorm:"column:state;size:16;not null;index:idx_rgx_att_ticket_state"`
	IssuedAt          time.Time  `gorm:"column:issued_at;not null"`
	ExpiresAt         time.Time  `gorm:"column:expires_at;not null;index:idx_rgx_att_ticket_expiry"`
	ConsumedAt        *time.Time `gorm:"column:consumed_at"`
	ConsumeRequestID  string     `gorm:"column:consume_request_id;size:64;not null;default:''"`
	ConsumeAgentRunID string     `gorm:"column:consume_agent_run_id;size:128;not null;default:''"`
	CleanupState      string     `gorm:"column:cleanup_state;size:24;not null;default:'pending'"`
	CleanupAttempts   int        `gorm:"column:cleanup_attempts;not null;default:0"`
	CleanupLastError  string     `gorm:"column:cleanup_last_error;size:128;not null;default:''"`
	CreatedAt         time.Time  `gorm:"column:created_at;not null"`
	UpdatedAt         time.Time  `gorm:"column:updated_at;not null"`
}

func (AttachmentTicket) TableName() string { return "rgx_attachment_ticket" }

// AttachmentConsumeRequest is the idempotent logical request record. Every key
// column is non-NULL (session absent is normalized to "") so SQLite and
// PostgreSQL share identical unique-key semantics.
type AttachmentConsumeRequest struct {
	ConsumeID           string     `gorm:"column:consume_id;primaryKey;size:64"`
	TenantID            string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_att_consume_scope,priority:1"`
	ActorID             string     `gorm:"column:actor_id;size:64;not null;uniqueIndex:uk_rgx_att_consume_scope,priority:2"`
	Purpose             string     `gorm:"column:purpose;size:32;not null;uniqueIndex:uk_rgx_att_consume_scope,priority:3"`
	AppID               string     `gorm:"column:app_id;size:64;not null;uniqueIndex:uk_rgx_att_consume_scope,priority:4"`
	RequestedSessionID  string     `gorm:"column:requested_session_id;size:128;not null;default:'';uniqueIndex:uk_rgx_att_consume_scope,priority:5"`
	IdempotencyKey      string     `gorm:"column:idempotency_key;size:128;not null;uniqueIndex:uk_rgx_att_consume_scope,priority:6"`
	QuestionHash        string     `gorm:"column:question_hash;size:64;not null"`
	TicketSetDigest     string     `gorm:"column:ticket_set_digest;size:64;not null"`
	AgentRunID          string     `gorm:"column:agent_run_id;size:128;not null;default:''"`
	State               string     `gorm:"column:state;size:16;not null;index:idx_rgx_att_consume_state"`
	ResultRef           string     `gorm:"column:result_ref;size:128;not null;default:''"`
	ResultExpiresAt     *time.Time `gorm:"column:result_expires_at"`
	FailureCode         string     `gorm:"column:failure_code;size:64;not null;default:''"`
	LeaseOwner          string     `gorm:"column:lease_owner;size:128;not null;default:''"`
	ProcessingStartedAt time.Time  `gorm:"column:processing_started_at"`
	LastHeartbeatAt     time.Time  `gorm:"column:last_heartbeat_at"`
	LeaseExpiresAt      *time.Time `gorm:"column:lease_expires_at;index:idx_rgx_att_consume_lease"`
	CreatedAt           time.Time  `gorm:"column:created_at;not null"`
	CompletedAt         *time.Time `gorm:"column:completed_at"`
}

func (AttachmentConsumeRequest) TableName() string { return "rgx_attachment_consume_request" }

// AttachmentResultSnapshot persists the replayable successful result behind a
// consume request's result_ref. Replay is always re-authorized and revoked when
// the retention deadline passes.
type AttachmentResultSnapshot struct {
	ResultID          string    `gorm:"column:result_id;primaryKey;size:64"`
	TenantID          string    `gorm:"column:tenant_id;size:32;not null"`
	ActorID           string    `gorm:"column:actor_id;size:64;not null"`
	Purpose           string    `gorm:"column:purpose;size:32;not null"`
	AppID             string    `gorm:"column:app_id;size:64;not null"`
	SessionID         string    `gorm:"column:session_id;size:128;not null;default:''"`
	ConsumeID         string    `gorm:"column:consume_id;size:64;not null;uniqueIndex:uk_rgx_att_result_consume"`
	ResultJSON        string    `gorm:"column:result_json;type:text;not null"`
	ResultDigest      string    `gorm:"column:result_digest;size:64;not null"`
	EvidenceSourcesJS string    `gorm:"column:evidence_sources_json;type:text;not null"`
	ExpiresAt         time.Time `gorm:"column:expires_at;not null"`
	CreatedAt         time.Time `gorm:"column:created_at;not null"`
}

func (AttachmentResultSnapshot) TableName() string { return "rgx_attachment_result_snapshot" }

// AttachmentOrphanCleanup records an upstream upload whose ticket could not be
// persisted. It is deliberately a separate durable table from the ticket store,
// and the service also writes an fsync'd spool file so a database outage still
// leaves an independent compensation trail.
type AttachmentOrphanCleanup struct {
	ID          string     `gorm:"column:id;primaryKey;size:64"`
	TenantID    string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_att_orphan_file,priority:1"`
	FileID      string     `gorm:"column:file_id;size:128;not null;uniqueIndex:uk_rgx_att_orphan_file,priority:2"`
	ActorID     string     `gorm:"column:actor_id;size:64;not null"`
	Purpose     string     `gorm:"column:purpose;size:32;not null"`
	AppID       string     `gorm:"column:app_id;size:64;not null"`
	Reason      string     `gorm:"column:reason;size:128;not null"`
	State       string     `gorm:"column:state;size:16;not null"`
	Attempts    int        `gorm:"column:attempts;not null;default:0"`
	LastError   string     `gorm:"column:last_error;size:256;not null;default:''"`
	SpoolPath   string     `gorm:"column:spool_path;size:512;not null;default:''"`
	CreatedAt   time.Time  `gorm:"column:created_at;not null"`
	UpdatedAt   time.Time  `gorm:"column:updated_at;not null"`
	CompletedAt *time.Time `gorm:"column:completed_at"`
}

func (AttachmentOrphanCleanup) TableName() string { return "rgx_attachment_orphan_cleanup" }

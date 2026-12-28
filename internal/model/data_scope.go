package model

import "time"

// G1 DataScope contracts frozen by doc/develop/450. DataScope is a second
// authorization layer over data visibility/use. It never grants write or
// execute actions; RBAC keeps owning those.
const (
	DataScopePolicySchemaVersion = "authorization.v2"

	DataScopeSubjectUser   = "user"
	DataScopeSubjectTeam   = "team"
	DataScopeSubjectRole   = "role"
	DataScopeSubjectTenant = "tenant"

	DataScopeResourceDataset   = "dataset"
	DataScopeResourceProject   = "project"
	DataScopeResourceAssistant = "assistant"

	DataScopeSelectorTenant    = "tenant"
	DataScopeSelectorProject   = "project"
	DataScopeSelectorDataset   = "dataset"
	DataScopeSelectorAssistant = "assistant"

	DataScopeEffectAllow = "allow"
	DataScopeEffectDeny  = "deny"

	DataScopeReasonAllowed            = "allowed"
	DataScopeReasonStateMissing       = "state_missing"
	DataScopeReasonExplicitDeny       = "explicit_deny"
	DataScopeReasonNoAllow            = "no_matching_allow"
	DataScopeReasonExpired            = "expired"
	DataScopeReasonReviewOverdue      = "review_overdue"
	DataScopeReasonEvidenceUnverified = "evidence_unverifiable"
	DataScopeReasonRestrictedMode     = "restricted_mode"
	DataScopeReasonEmergencyException = "emergency_exception"

	// DataScope runtime modes after activation (closed set, doc/448 §2.3).
	// Persisted state only stores enforcing/restricted; emergency_exception is
	// the effective mode derived from an active approved exception row and is
	// never persisted, so expiry restores enforcing without a cleanup job.
	DataScopeModeEnforcing          = "enforcing"
	DataScopeModeRestricted         = "restricted"
	DataScopeModeEmergencyException = "emergency_exception"
)

// DataScopeModes returns the closed set of post-activation runtime modes.
func DataScopeModes() []string {
	return []string{DataScopeModeEnforcing, DataScopeModeRestricted, DataScopeModeEmergencyException}
}

// IsDataScopeMode reports whether mode is in the post-activation closed set.
func IsDataScopeMode(v string) bool { return dataScopeContains(DataScopeModes(), v) }

// Retention windows frozen in doc/develop/450. Fact cleanup never runs earlier
// than the audit reconstruct window: grant audit events are kept 365 days while
// expired/grant facts are purged after 90 days.
const (
	DataScopeAuditRetentionDays    = 365
	DataScopeFactCleanupDays       = 90
	DataScopeDecisionRetentionDays = 90
)

func DataScopeSubjects() []string {
	return []string{DataScopeSubjectUser, DataScopeSubjectTeam, DataScopeSubjectRole, DataScopeSubjectTenant}
}

func DataScopeResources() []string {
	return []string{DataScopeResourceDataset, DataScopeResourceProject, DataScopeResourceAssistant}
}

func DataScopeSelectors() []string {
	return []string{DataScopeSelectorTenant, DataScopeSelectorProject, DataScopeSelectorDataset, DataScopeSelectorAssistant}
}

func DataScopeEffects() []string {
	return []string{DataScopeEffectAllow, DataScopeEffectDeny}
}

func IsDataScopeSubject(v string) bool  { return dataScopeContains(DataScopeSubjects(), v) }
func IsDataScopeResource(v string) bool { return dataScopeContains(DataScopeResources(), v) }
func IsDataScopeSelector(v string) bool { return dataScopeContains(DataScopeSelectors(), v) }
func IsDataScopeEffect(v string) bool   { return dataScopeContains(DataScopeEffects(), v) }

func dataScopeContains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

// DataScopeGrant is an un-revoked authorization fact. Revocation deletes the row
// and writes an immutable audit snapshot in the same transaction; re-granting
// always creates a new ID.
type DataScopeGrant struct {
	ID           string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID     string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:1" json:"tenant_id"`
	SubjectType  string     `gorm:"column:subject_type;size:16;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:2" json:"subject_type"`
	SubjectID    string     `gorm:"column:subject_id;size:64;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:3" json:"subject_id"`
	ResourceType string     `gorm:"column:resource_type;size:16;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:4" json:"resource_type"`
	SelectorType string     `gorm:"column:selector_type;size:16;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:5" json:"selector_type"`
	SelectorID   string     `gorm:"column:selector_id;size:64;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:6" json:"selector_id"`
	Effect       string     `gorm:"column:effect;size:8;not null;uniqueIndex:uk_rgx_dsgrant_scope_key,priority:7" json:"effect"`
	Reason       string     `gorm:"column:reason;size:512;not null;default:''" json:"reason"`
	ApprovalID   string     `gorm:"column:approval_id;size:64;not null;default:''" json:"approval_id"`
	ExpiresAt    *time.Time `gorm:"column:expires_at" json:"expires_at,omitempty"`
	ReviewDueAt  *time.Time `gorm:"column:review_due_at" json:"review_due_at,omitempty"`
	CreatedBy    string     `gorm:"column:created_by;size:32;not null;default:''" json:"created_by"`
	CreatedAt    time.Time  `gorm:"column:created_at;not null" json:"created_at"`
	// PolicyVersion is the tenant policy generation at which this fact was
	// written. It is informational; effective authorization always reads the
	// current state row.
	PolicyVersion int64 `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
}

func (DataScopeGrant) TableName() string { return "rgx_data_scope_grant" }

// DataScopeState is the per-tenant policy generation. A missing row is not
// version 0: evaluation fails closed with data_scope_state_missing.
type DataScopeState struct {
	TenantID            string    `gorm:"column:tenant_id;primaryKey;size:32" json:"tenant_id"`
	PolicyVersion       int64     `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	ActivatedBy         string    `gorm:"column:activated_by;size:32;not null;default:''" json:"activated_by"`
	ActivatedApprover   string    `gorm:"column:activated_approver;size:32;not null;default:''" json:"activated_approver"`
	ActivatedAt         time.Time `gorm:"column:activated_at;not null" json:"activated_at"`
	// Mode is the persisted post-activation runtime mode: enforcing or
	// restricted. Empty on legacy rows is read as enforcing.
	Mode             string     `gorm:"column:mode;size:16;not null;default:enforcing" json:"mode"`
	RestrictedReason string     `gorm:"column:restricted_reason;size:512;not null;default:''" json:"restricted_reason,omitempty"`
	RestrictedAt     *time.Time `gorm:"column:restricted_at" json:"restricted_at,omitempty"`
	UpdatedAt        time.Time  `gorm:"column:updated_at;not null" json:"updated_at"`
}

func (DataScopeState) TableName() string { return "rgx_data_scope_state" }

// DataScopeAuditEvent is immutable, hash-chained per tenant (tenant_id, seq).
// It is append-only through the repository (no update/delete path).
type DataScopeAuditEvent struct {
	ID                  string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_dsaudit_tenant_seq,priority:1" json:"tenant_id"`
	Seq                 int64     `gorm:"column:seq;not null;uniqueIndex:uk_rgx_dsaudit_tenant_seq,priority:2" json:"seq"`
	EventType           string    `gorm:"column:event_type;size:48;not null;index" json:"event_type"`
	AggregateType       string    `gorm:"column:aggregate_type;size:32;not null;default:''" json:"aggregate_type"`
	AggregateID         string    `gorm:"column:aggregate_id;size:64;not null;default:''" json:"aggregate_id"`
	ActorID             string    `gorm:"column:actor_id;size:32;not null;default:''" json:"actor_id"`
	ApproverID          string    `gorm:"column:approver_id;size:32;not null;default:''" json:"approver_id"`
	Reason              string    `gorm:"column:reason;size:512;not null;default:''" json:"reason"`
	ApprovalID          string    `gorm:"column:approval_id;size:64;not null;default:''" json:"approval_id"`
	OldPolicyVersion    int64     `gorm:"column:old_policy_version;not null;default:0" json:"old_policy_version"`
	NewPolicyVersion    int64     `gorm:"column:new_policy_version;not null;default:0" json:"new_policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	BeforeJSON          string    `gorm:"column:before_json;type:text;not null;default:('{}')" json:"before_json"`
	AfterJSON           string    `gorm:"column:after_json;type:text;not null;default:('{}')" json:"after_json"`
	RequestID           string    `gorm:"column:request_id;size:64;not null;default:''" json:"request_id"`
	Source              string    `gorm:"column:source;size:32;not null;default:''" json:"source"`
	PrevHash            string    `gorm:"column:prev_hash;size:64;not null;default:''" json:"prev_hash"`
	EventHash           string    `gorm:"column:event_hash;size:64;not null;default:''" json:"event_hash"`
	CreatedAt           time.Time `gorm:"column:created_at;not null" json:"created_at"`
}

func (DataScopeAuditEvent) TableName() string { return "rgx_data_scope_audit_event" }

// DataScopeDecision is the structured explanation of one evaluation. Full
// explanations are stored for every decision so DS-31 reconstruction never
// depends on recomputing a deleted fact table.
type DataScopeDecision struct {
	ID                  string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string    `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	RequestID           string    `gorm:"column:request_id;size:64;not null;uniqueIndex:uk_rgx_dsdecision_request" json:"request_id"`
	ActorID             string    `gorm:"column:actor_id;size:32;not null;default:''" json:"actor_id"`
	ResourceType        string    `gorm:"column:resource_type;size:16;not null" json:"resource_type"`
	ResourceID          string    `gorm:"column:resource_id;size:64;not null" json:"resource_id"`
	Decision            string    `gorm:"column:decision;size:16;not null" json:"decision"`
	ReasonCode          string    `gorm:"column:reason_code;size:64;not null" json:"reason_code"`
	PolicyVersion       int64     `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	MatchedAllowID      string    `gorm:"column:matched_allow_id;size:32;not null;default:''" json:"matched_allow_id"`
	WinningDenyID       string    `gorm:"column:winning_deny_id;size:32;not null;default:''" json:"winning_deny_id"`
	ExplanationHash     string    `gorm:"column:explanation_hash;size:64;not null;default:''" json:"explanation_hash"`
	ExplanationJSON     string    `gorm:"column:explanation_json;type:text;not null;default:('{}')" json:"explanation_json"`
	CreatedAt           time.Time `gorm:"column:created_at;not null;index" json:"created_at"`
}

func (DataScopeDecision) TableName() string { return "rgx_data_scope_decision" }

// DataScopeCapabilityDeclaration is the governed proof that a source only has
// dataset-level isolation (no document-level narrowing). Missing policy rows or
// bare mode names are not proof (DS-28).
type DataScopeCapabilityDeclaration struct {
	ID                  string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_dscap_dataset,priority:1" json:"tenant_id"`
	DatasetID           string    `gorm:"column:dataset_id;size:64;not null;uniqueIndex:uk_rgx_dscap_dataset,priority:2" json:"dataset_id"`
	ConnectorID         string    `gorm:"column:connector_id;size:64;not null" json:"connector_id"`
	Capability          string    `gorm:"column:capability;size:32;not null" json:"capability"` // dataset_only
	Evidence            string    `gorm:"column:evidence;size:256;not null" json:"evidence"`
	DeclaredBy          string    `gorm:"column:declared_by;size:32;not null" json:"declared_by"`
	ApprovedBy          string    `gorm:"column:approved_by;size:32;not null" json:"approved_by"`
	ApprovalID          string    `gorm:"column:approval_id;size:64;not null" json:"approval_id"`
	Version             int64     `gorm:"column:version;not null;default:1" json:"version"`
	ValidUntil          time.Time `gorm:"column:valid_until;not null" json:"valid_until"`
	PolicyVersion       int64     `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	CreatedAt           time.Time `gorm:"column:created_at;not null" json:"created_at"`
	UpdatedAt           time.Time `gorm:"column:updated_at;not null" json:"updated_at"`
}

func (DataScopeCapabilityDeclaration) TableName() string {
	return "rgx_data_scope_capability_declaration"
}

// DataScopePassthroughException is the approval-gated, default-off G1-05
// exception. It never substitutes for the G1-03 emergency object.
type DataScopePassthroughException struct {
	ID                  string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string    `gorm:"column:tenant_id;size:32;not null" json:"tenant_id"`
	DatasetID           string    `gorm:"column:dataset_id;size:32;not null" json:"dataset_id"`
	AssistantID         string    `gorm:"column:assistant_id;size:32;not null;default:''" json:"assistant_id"`
	ApprovalID          string    `gorm:"column:approval_id;size:64;not null" json:"approval_id"`
	Reason              string    `gorm:"column:reason;size:512;not null" json:"reason"`
	ResidualRiskNotice  string    `gorm:"column:residual_risk_notice;size:512;not null" json:"residual_risk_notice"`
	ApprovedBy          string    `gorm:"column:approved_by;size:32;not null" json:"approved_by"`
	RequestedBy         string    `gorm:"column:requested_by;size:32;not null" json:"requested_by"`
	ExpiresAt           time.Time `gorm:"column:expires_at;not null" json:"expires_at"`
	PolicyVersion       int64     `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	CreatedAt           time.Time `gorm:"column:created_at;not null" json:"created_at"`
}

func (DataScopePassthroughException) TableName() string {
	return "rgx_data_scope_passthrough_exception"
}

// DataScopeEmergencyException is the G1-03 scoped safety exception. It cannot
// override an explicit deny (R4).
type DataScopeEmergencyException struct {
	ID                  string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string    `gorm:"column:tenant_id;size:32;not null" json:"tenant_id"`
	ScopeType           string    `gorm:"column:scope_type;size:16;not null" json:"scope_type"`
	ScopeID             string    `gorm:"column:scope_id;size:64;not null" json:"scope_id"`
	ApprovalID          string    `gorm:"column:approval_id;size:64;not null" json:"approval_id"`
	Reason              string    `gorm:"column:reason;size:512;not null" json:"reason"`
	ApprovedBy          string    `gorm:"column:approved_by;size:32;not null" json:"approved_by"`
	RequestedBy         string    `gorm:"column:requested_by;size:32;not null" json:"requested_by"`
	ExpiresAt           time.Time `gorm:"column:expires_at;not null" json:"expires_at"`
	PolicyVersion       int64     `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string    `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	CreatedAt           time.Time `gorm:"column:created_at;not null" json:"created_at"`
}

func (DataScopeEmergencyException) TableName() string {
	return "rgx_data_scope_emergency_exception"
}

// DataScopeAssistantRelation records the verified upstream relation hash for an
// assistant (DS-32). Cache valid_until must not exceed RelationValidUntil.
type DataScopeAssistantRelation struct {
	ID                  string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_dsrelation_assistant,priority:1" json:"tenant_id"`
	AssistantID         string     `gorm:"column:assistant_id;size:32;not null;uniqueIndex:uk_rgx_dsrelation_assistant,priority:2" json:"assistant_id"`
	RelationHash        string     `gorm:"column:relation_hash;size:64;not null" json:"relation_hash"`
	Source              string     `gorm:"column:source;size:32;not null;default:''" json:"source"`
	RelationStatus      string     `gorm:"column:relation_status;size:16;not null;default:unverifiable" json:"relation_status"`
	RelationVerifiedAt  *time.Time `gorm:"column:relation_verified_at" json:"relation_verified_at,omitempty"`
	UpstreamRevision    string     `gorm:"column:upstream_revision;size:128;not null;default:''" json:"upstream_revision"`
	RelationValidUntil  time.Time  `gorm:"column:relation_valid_until;not null" json:"relation_valid_until"`
	PolicyVersion       int64      `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion string     `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	UpdatedAt           time.Time  `gorm:"column:updated_at;not null" json:"updated_at"`
}

func (DataScopeAssistantRelation) TableName() string {
	return "rgx_data_scope_assistant_relation"
}

// DataScopeTurnEvidence stores the conservative snapshot for re-verifying a
// historical turn (DS-24/DS-30). Missing or expired evidence fails closed.
type DataScopeTurnEvidence struct {
	ID                      string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID                string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_dsturn_key,priority:1" json:"tenant_id"`
	ConversationID          string     `gorm:"column:conversation_id;size:64;not null;uniqueIndex:uk_rgx_dsturn_key,priority:2" json:"conversation_id"`
	TurnID                  string     `gorm:"column:turn_id;size:64;not null;uniqueIndex:uk_rgx_dsturn_key,priority:3" json:"turn_id"`
	ActorID                 string     `gorm:"column:actor_id;size:32;not null" json:"actor_id"`
	AssistantID             string     `gorm:"column:assistant_id;size:32;not null;default:''" json:"assistant_id"`
	TargetKind              string     `gorm:"column:target_kind;size:16;not null;default:''" json:"target_kind"`
	EvidenceMode            string     `gorm:"column:evidence_mode;size:16;not null;default:passthrough" json:"evidence_mode"`
	AttributionCompleteness string     `gorm:"column:attribution_completeness;size:16;not null;default:unknown" json:"attribution_completeness"`
	DatasetIDsJSON          string     `gorm:"column:dataset_ids_json;type:text;not null;default:('[]')" json:"dataset_ids_json"`
	SourcesJSON             string     `gorm:"column:sources_json;type:text;not null;default:('[]')" json:"sources_json"`
	ACLSummaryJSON          string     `gorm:"column:acl_summary_json;type:text;not null;default:('{}')" json:"acl_summary_json"`
	EvidenceDigest          string     `gorm:"column:evidence_digest;size:64;not null;default:''" json:"evidence_digest"`
	RelationValidUntil      *time.Time `gorm:"column:relation_valid_until" json:"relation_valid_until,omitempty"`
	PolicyVersion           int64      `gorm:"column:policy_version;not null;default:0" json:"policy_version"`
	PolicySchemaVersion     string     `gorm:"column:policy_schema_version;size:32;not null;default:authorization.v2" json:"policy_schema_version"`
	InputHash               string     `gorm:"column:input_hash;size:64;not null;default:''" json:"input_hash"`
	ValidUntil              time.Time  `gorm:"column:valid_until;not null" json:"valid_until"`
	CreatedAt               time.Time  `gorm:"column:created_at;not null" json:"created_at"`
}

func (DataScopeTurnEvidence) TableName() string { return "rgx_data_scope_turn_evidence" }

// DataScopePreActivationWindow records an approved, finite compatibility
// window for an active workspace tenant that has not yet been activated.
// The row is written only by the shared approval execution path and is read
// by the DS-27 release acceptance checklist (doc/448 §2.3).
type DataScopePreActivationWindow struct {
	TenantID   string    `gorm:"column:tenant_id;primaryKey;size:32" json:"tenant_id"`
	Owner      string    `gorm:"column:owner;size:128;not null" json:"owner"`
	Deadline   time.Time `gorm:"column:deadline;not null" json:"deadline"`
	ApprovalID string    `gorm:"column:approval_id;size:32;not null" json:"approval_id"`
	Reason     string    `gorm:"column:reason;type:text;not null" json:"reason"`
	CreatedBy  string    `gorm:"column:created_by;size:32;not null;default:''" json:"created_by"`
	CreatedAt  time.Time `gorm:"column:created_at;not null" json:"created_at"`
	UpdatedBy  string    `gorm:"column:updated_by;size:32;not null;default:''" json:"updated_by"`
	UpdatedAt  time.Time `gorm:"column:updated_at;not null" json:"updated_at"`
}

func (DataScopePreActivationWindow) TableName() string {
	return "rgx_data_scope_pre_activation_window"
}

// DataScope relation verification states (DS-32). Only a relation whose hash
// was parsed from live RAGFlow may be "verified"; every other state fails
// closed for data-scope passthrough and projection boundaries.
const (
	DataScopeRelationVerified     = "verified"
	DataScopeRelationUnverifiable = "unverifiable"
)

// IsDataScopeRelationStatus reports whether status is one of the persisted
// DS-32 relation states.
func IsDataScopeRelationStatus(status string) bool {
	return status == DataScopeRelationVerified || status == DataScopeRelationUnverifiable
}

package model

import "time"

// E2 asset dependency and lifecycle constants (doc/develop/430 v1.1).
const (
	AssetDependencyApplicationReference = "application_reference"
	AssetDependencyReleaseReference     = "release_reference"
	AssetDependencyEvaluationReference  = "evaluation_reference"
	AssetDependencyReportSnapshot       = "report_snapshot"
	AssetDependencyAssetRelation        = "asset_relation"

	LifecycleAssetTypeDataset         = "dataset"
	LifecycleAssetTypeLogicalDocument = "logical_document"
	LifecycleAssetTypeDocumentVersion = "document_version"

	ChangeTypeUpdate     = "update"
	ChangeTypeRetire     = "retire"
	ChangeTypeRestore    = "restore"
	ChangeTypeRevalidate = "revalidate"

	CaseStateDetected          = "detected"
	CaseStateImpactPending     = "impact_pending"
	CaseStateValidationPending = "validation_pending"
	CaseStateValidationFailed  = "validation_failed"
	CaseStateApprovalPending   = "approval_pending"
	CaseStatePublishPending    = "publish_pending"
	CaseStatePublished         = "published"
	CaseStateRetirementPending = "retirement_pending"
	CaseStateRetired           = "retired"
	CaseStateCancelled         = "cancelled"

	CaseCloseReasonCompleted        = "completed"
	CaseCloseReasonApprovalRejected = "approval_rejected"
	CaseCloseReasonWithdrawn        = "withdrawn"
	CaseCloseReasonSuperseded       = "superseded"
	CaseCloseReasonRestored         = "restored"

	ImpactLevelUnknown = "unknown"

	ImpactIndexComplete = "complete"
	ImpactIndexPartial  = "partial"
	ImpactIndexNotBuilt = "not_built"
	ImpactIndexFailed   = "failed"

	ImpactStatusAffected   = "affected"
	ImpactStatusUnaffected = "unaffected"
	ImpactStatusUnknown    = "unknown"

	RequiredActionRevalidate   = "revalidate"
	RequiredActionRepublish    = "republish"
	RequiredActionNotify       = "notify"
	RequiredActionKeepSnapshot = "keep_snapshot"
	RequiredActionNone         = "none"

	RetrievalTargetDataset         = "dataset"
	RetrievalTargetLogicalDocument = "logical_document"

	RetrievalScopeDatasetWide   = "dataset_wide"
	RetrievalScopeDocumentLevel = "document_level"

	RetrievalControlBlocked  = "blocked"
	RetrievalControlReleased = "released"

	CleanupPending          = "pending"
	CleanupDisabledInEngine = "disabled_in_engine"
	CleanupVerified         = "verified"
	CleanupFailed           = "failed"
)

// CaseOpenStates are the states that still own the single-open-case slot
// for one (tenant, asset, change_type). Published, retired and cancelled are
// terminal per doc/develop/430 §4.2.
func CaseOpenStates() []string {
	return []string{
		CaseStateDetected, CaseStateImpactPending, CaseStateValidationPending,
		CaseStateValidationFailed, CaseStateApprovalPending, CaseStatePublishPending,
		CaseStateRetirementPending,
	}
}

func CaseTerminalStates() []string {
	return []string{
		CaseStatePublished, CaseStateRetired, CaseStateCancelled,
	}
}

type AssetDependency struct {
	ID             string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID       string    `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	DependencyType string    `gorm:"column:dependency_type;size:32;not null" json:"dependency_type"`
	SourceType     string    `gorm:"column:source_type;size:32;not null" json:"source_type"`
	SourceID       string    `gorm:"column:source_id;size:64;not null" json:"source_id"`
	TargetType     string    `gorm:"column:target_type;size:32;not null" json:"target_type"`
	TargetID       string    `gorm:"column:target_id;size:64;not null" json:"target_id"`
	SourceVersion  string    `gorm:"column:source_version;size:64;not null;default:''" json:"source_version"`
	TargetVersion  string    `gorm:"column:target_version;size:64;not null;default:''" json:"target_version"`
	EvidenceRef    string    `gorm:"column:evidence_ref;size:128;not null;default:''" json:"evidence_ref"`
	Pinned         bool      `gorm:"column:pinned;not null;default:false" json:"pinned"`
	Active         bool      `gorm:"column:active;not null;default:true" json:"active"`
	DiscoveredAt   time.Time `gorm:"column:discovered_at" json:"discovered_at"`
	CreatedAt      time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (AssetDependency) TableName() string { return "rgx_asset_dependency" }

type KnowledgeChangeCase struct {
	ID                   string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID             string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	ProjectID            string     `gorm:"column:project_id;size:32;not null;default:''" json:"project_id"`
	AssetType            string     `gorm:"column:asset_type;size:32;not null" json:"asset_type"`
	AssetID              string     `gorm:"column:asset_id;size:64;not null" json:"asset_id"`
	ChangeType           string     `gorm:"column:change_type;size:16;not null" json:"change_type"`
	State                string     `gorm:"column:state;size:24;not null" json:"state"`
	CloseReason          *string    `gorm:"column:close_reason;size:24" json:"close_reason"`
	OpenMarker           *string    `gorm:"column:open_marker;size:16" json:"-"`
	ImpactLevel          string     `gorm:"column:impact_level;size:16;not null;default:'unknown'" json:"impact_level"`
	ImpactIndexStatus    string     `gorm:"column:impact_index_status;size:16;not null;default:'not_built'" json:"impact_index_status"`
	ImpactIndexReasons   string     `gorm:"column:impact_index_reasons_json;type:text;not null" json:"impact_index_reasons_json"`
	AnalysisSeq          int        `gorm:"column:analysis_seq;not null;default:0" json:"analysis_seq"`
	SourceEventID        string     `gorm:"column:source_event_id;size:64;not null;default:''" json:"source_event_id"`
	SourceRevisionID     string     `gorm:"column:source_revision_id;size:64;not null;default:''" json:"source_revision_id"`
	TargetVersionID      string     `gorm:"column:target_version_id;size:64;not null;default:''" json:"target_version_id"`
	TargetVersionLabel   string     `gorm:"column:target_version_label;size:64;not null;default:''" json:"target_version_label"`
	ValidationRunID      string     `gorm:"column:validation_run_id;size:64;not null;default:''" json:"validation_run_id"`
	ValidationDecision   string     `gorm:"column:validation_decision;size:32;not null;default:''" json:"validation_decision"`
	ValidationCoverage   string     `gorm:"column:validation_coverage;size:32;not null;default:''" json:"validation_coverage"`
	ValidationEvalSetID  string     `gorm:"column:validation_eval_set_id;size:32;not null;default:''" json:"validation_eval_set_id"`
	ValidationWaitReason string     `gorm:"column:validation_wait_reason;size:512;not null;default:''" json:"validation_wait_reason"`
	ApprovalID           string     `gorm:"column:approval_id;size:32;not null;default:''" json:"approval_id"`
	PublishAttemptID     string     `gorm:"column:publish_attempt_id;size:64;not null;default:''" json:"publish_attempt_id"`
	RetirementRequestID  string     `gorm:"column:retirement_request_id;size:32;not null;default:''" json:"retirement_request_id"`
	RiskAcceptedBy       *string    `gorm:"column:risk_accepted_by;size:32" json:"risk_accepted_by"`
	RiskAcceptedAt       *time.Time `gorm:"column:risk_accepted_at" json:"risk_accepted_at"`
	RiskAcceptanceReason *string    `gorm:"column:risk_acceptance_reason;size:512" json:"risk_acceptance_reason"`
	LastError            string     `gorm:"column:last_error;size:512;not null;default:''" json:"last_error"`
	AttemptCount         int        `gorm:"column:attempt_count;not null;default:0" json:"attempt_count"`
	IdempotencyKey       string     `gorm:"column:idempotency_key;size:128;not null;default:''" json:"idempotency_key"`
	IdempotencyMarker    *string    `gorm:"column:idempotency_marker;size:128" json:"-"`
	RowVersion           int64      `gorm:"column:row_version;not null;default:1" json:"row_version"`
	CreatedBy            string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	UpdatedBy            string     `gorm:"column:updated_by;size:32;not null" json:"updated_by"`
	CreatedAt            time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt            time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (KnowledgeChangeCase) TableName() string { return "rgx_knowledge_change_case" }

type ChangeImpactItem struct {
	ID             string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID       string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	CaseID         string     `gorm:"column:case_id;size:32;not null;index" json:"case_id"`
	AnalysisSeq    int        `gorm:"column:analysis_seq;not null" json:"analysis_seq"`
	DependencyID   string     `gorm:"column:dependency_id;size:32;not null;default:''" json:"dependency_id"`
	DependencyType string     `gorm:"column:dependency_type;size:32;not null" json:"dependency_type"`
	SourceType     string     `gorm:"column:source_type;size:32;not null" json:"source_type"`
	SourceID       string     `gorm:"column:source_id;size:64;not null" json:"source_id"`
	SourceVersion  string     `gorm:"column:source_version;size:64;not null;default:''" json:"source_version"`
	TargetType     string     `gorm:"column:target_type;size:32;not null" json:"target_type"`
	TargetID       string     `gorm:"column:target_id;size:64;not null" json:"target_id"`
	TargetVersion  string     `gorm:"column:target_version;size:64;not null;default:''" json:"target_version"`
	OwnerID        string     `gorm:"column:owner_id;size:32;not null;default:''" json:"owner_id"`
	ProjectID      string     `gorm:"column:project_id;size:32;not null;default:''" json:"project_id"`
	ImpactStatus   string     `gorm:"column:impact_status;size:16;not null" json:"impact_status"`
	RequiredAction string     `gorm:"column:required_action;size:20;not null" json:"required_action"`
	Reason         string     `gorm:"column:reason;size:256;not null;default:''" json:"reason"`
	ResolvedBy     *string    `gorm:"column:resolved_by;size:32" json:"resolved_by"`
	ResolvedAt     *time.Time `gorm:"column:resolved_at" json:"resolved_at"`
	CreatedAt      time.Time  `gorm:"column:created_at" json:"created_at"`
}

func (ChangeImpactItem) TableName() string { return "rgx_change_impact_item" }

type RetrievalControl struct {
	ID                  string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID            string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	TargetType          string     `gorm:"column:target_type;size:32;not null" json:"target_type"`
	TargetID            string     `gorm:"column:target_id;size:64;not null" json:"target_id"`
	Scope               string     `gorm:"column:scope;size:32;not null" json:"scope"`
	ContainingDatasetID string     `gorm:"column:containing_dataset_id;size:64;not null;default:''" json:"containing_dataset_id"`
	CaseID              string     `gorm:"column:case_id;size:32;not null;default:''" json:"case_id"`
	State               string     `gorm:"column:state;size:16;not null" json:"state"`
	CleanupState        string     `gorm:"column:cleanup_state;size:24;not null;default:'pending'" json:"cleanup_state"`
	CleanupAttempts     int        `gorm:"column:cleanup_attempts;not null;default:0" json:"cleanup_attempts"`
	CleanupError        string     `gorm:"column:cleanup_error;size:512;not null;default:''" json:"cleanup_error"`
	EffectiveAt         time.Time  `gorm:"column:effective_at" json:"effective_at"`
	ControlSeq          int64      `gorm:"column:control_seq;not null" json:"control_seq"`
	Reason              string     `gorm:"column:reason;size:256;not null;default:''" json:"reason"`
	CreatedBy           string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	ReleasedBy          *string    `gorm:"column:released_by;size:32" json:"released_by"`
	ReleasedAt          *time.Time `gorm:"column:released_at" json:"released_at"`
	CreatedAt           time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (RetrievalControl) TableName() string { return "rgx_retrieval_control" }

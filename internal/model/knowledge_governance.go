package model

import "time"

// Knowledge governance closed sets (doc/develop/434, 435).
const (
	GovernanceAssetTypeDataset         = "dataset"
	GovernanceAssetTypeLogicalDocument = "logical_document"

	GovernanceFieldOwner          = "owner"
	GovernanceFieldSensitivity    = "sensitivity"
	GovernanceFieldBusinessDomain = "business_domain"
	GovernanceFieldValidity       = "validity"
	GovernanceFieldReview         = "review"

	GovernanceStateUnclassified        = "unclassified"
	GovernanceStateSuggested           = "suggested"
	GovernanceStatePendingConfirmation = "pending_confirmation"
	GovernanceStateConfirmed           = "confirmed"

	OriginGovernanceSourceTenantDefault = "tenant_default"
	OriginGovernanceSourceCreator       = "creator"
	OriginGovernanceSourceManual        = "manual"
	OriginGovernanceSourceApproval      = "approval"
	OriginGovernanceSourceSystemSync    = "system_sync"

	ValidityModeUnset      = "unset"
	ValidityModeExpires    = "expires"
	ValidityModeIndefinite = "indefinite"

	GovernanceDefaultUpdatedBySystem = "system"
)

// TenantGovernanceDefault is the single tenant-level default governance policy row.
type TenantGovernanceDefault struct {
	ID                        string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID                  string    `gorm:"column:tenant_id;size:32;not null" json:"tenant_id"`
	DefaultOwnerTeamID        *string   `gorm:"column:default_owner_team_id;size:32" json:"default_owner_team_id"`
	DefaultSensitivity        *string   `gorm:"column:default_sensitivity;size:32" json:"default_sensitivity"`
	DefaultBusinessDomain     *string   `gorm:"column:default_business_domain;size:64" json:"default_business_domain"`
	DefaultValidityMode       *string   `gorm:"column:default_validity_mode;size:16" json:"default_validity_mode"`
	DefaultValidityDays       *int      `gorm:"column:default_validity_days;type:integer" json:"default_validity_days"`
	DefaultReviewIntervalDays *int      `gorm:"column:default_review_interval_days;type:integer" json:"default_review_interval_days"`
	PolicyVersion             int64     `gorm:"column:policy_version;not null;default:1" json:"policy_version"`
	UpdatedBy                 string    `gorm:"column:updated_by;size:32;not null;default:''" json:"updated_by"`
	CreatedAt                 time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt                 time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (TenantGovernanceDefault) TableName() string { return "rgx_tenant_governance_default" }

// AssetGovernanceOrigin is field-level governance metadata; business values stay in
// rgx_dataset_link (dataset) and existing document tables (logical_document).
type AssetGovernanceOrigin struct {
	ID                string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID          string     `gorm:"column:tenant_id;size:32;not null" json:"tenant_id"`
	AssetType         string     `gorm:"column:asset_type;size:32;not null" json:"asset_type"`
	AssetID           string     `gorm:"column:asset_id;size:64;not null" json:"asset_id"`
	Field             string     `gorm:"column:field;size:32;not null" json:"field"`
	ConfirmationState string     `gorm:"column:confirmation_state;size:32;not null" json:"confirmation_state"`
	Source            *string    `gorm:"column:source;size:32" json:"source"`
	ConfirmedBy       *string    `gorm:"column:confirmed_by;size:32" json:"confirmed_by"`
	ConfirmedAt       *time.Time `gorm:"column:confirmed_at" json:"confirmed_at"`
	ConfirmReason     *string    `gorm:"column:confirm_reason;size:1024" json:"confirm_reason"`
	PolicyVersion     *int64     `gorm:"column:policy_version" json:"policy_version"`
	CreatedBy         string     `gorm:"column:created_by;size:32;not null;default:''" json:"created_by"`
	UpdatedBy         string     `gorm:"column:updated_by;size:32;not null;default:''" json:"updated_by"`
	CreatedAt         time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (AssetGovernanceOrigin) TableName() string { return "rgx_asset_governance_origin" }

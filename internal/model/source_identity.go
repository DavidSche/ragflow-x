package model

import "time"

// Source identity mapping (doc/306 §11.7, P1a).
//
// The question this table answers is "which logical document does this source
// key belong to" — and it answers it *explicitly*, never by guessing. Three
// failures are the reason the mapping is a row and not a column on
// `rgx_logical_document`:
//
//  1. Two files with the same name are two documents. A filename is a display
//     string, and deriving identity from it merges `制度.docx` from HR with
//     `制度.docx` from Legal — silently, and unrecoverably once both revisions
//     share one logical id.
//  2. One asset can arrive through two sources (a shared drive and a connector).
//     The same logical document therefore has more than one source key, so the
//     mapping cannot live on the logical document as a single `source_key`.
//  3. An upload has no connector row at all. Its `source_key` is derived from the
//     upload namespace, so `binding_id` cannot be part of the unique key: a NULL
//     binding in a unique index is skipped by MySQL/PostgreSQL/SQLite, which
//     would let the same upload key be registered twice.
//
// The unique key is therefore `(tenant_id, dataset_id, source_key_hash)`, and
// `source_key` itself is kept only for troubleshooting. The hash is what the
// lookup uses, so a source that hands us a 255-character key with trailing
// whitespace still lands on one row.
const (
	SourceIdentityOriginConnector = "connector"
	SourceIdentityOriginManual    = "manual"
	SourceIdentityOriginLegacy    = "legacy"
	SourceIdentityOriginConfirmed = "confirmed"

	SourceIdentityConfidenceExact   = "exact"
	SourceIdentityConfidenceDerived = "derived"
	SourceIdentityConfidenceManual  = "manual"

	SourceIdentityActive   = "active"
	SourceIdentityPending  = "pending"
	SourceIdentityConflict = "conflict"
	SourceIdentityDisabled = "disabled"
)

// SourceIdentityOrigins is the closed set of `mapping_origin` values.
func SourceIdentityOrigins() []string {
	return []string{
		SourceIdentityOriginConnector, SourceIdentityOriginManual,
		SourceIdentityOriginLegacy, SourceIdentityOriginConfirmed,
	}
}

// SourceIdentityStatuses is the closed set of `status` values.
func SourceIdentityStatuses() []string {
	return []string{SourceIdentityActive, SourceIdentityPending, SourceIdentityConflict, SourceIdentityDisabled}
}

// SourceIdentityConfidences is the closed set of `confidence` values. `derived`
// is not publishable on its own: doc/306 §11.7 requires a human confirmation
// before a derived mapping may route a source automatically, because a
// confidently wrong merge is worse than a pending one.
func SourceIdentityConfidences() []string {
	return []string{SourceIdentityConfidenceExact, SourceIdentityConfidenceDerived, SourceIdentityConfidenceManual}
}

type SourceIdentityMap struct {
	ID string `gorm:"column:id;primaryKey;size:32" json:"id"`
	// TenantID and DatasetID are both in the unique key: the same source key may
	// legitimately appear in two workspaces, and a dataset-level duplicate would
	// otherwise be registrable twice inside one tenant.
	TenantID  string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_source_identity_map_key" json:"tenant_id"`
	DatasetID string `gorm:"column:dataset_id;size:32;not null;uniqueIndex:uk_rgx_source_identity_map_key" json:"dataset_id"`
	// SourceKey is the raw key including its connector namespace; it is display
	// and debugging only.
	SourceKey         string `gorm:"column:source_key;size:255" json:"source_key"`
	SourceKeyHash     string `gorm:"column:source_key_hash;size:64;not null;uniqueIndex:uk_rgx_source_identity_map_key" json:"source_key_hash"`
	BindingID         string `gorm:"column:binding_id;size:64" json:"binding_id,omitempty"`
	LogicalDocumentID string `gorm:"column:logical_document_id;size:32;not null;index" json:"logical_document_id"`
	MappingOrigin     string `gorm:"column:mapping_origin;size:16;not null" json:"mapping_origin"`
	Confidence        string `gorm:"column:confidence;size:16;not null" json:"confidence"`
	Status            string `gorm:"column:status;size:16;not null;index" json:"status"`
	// Reason is the audit sentence for a confirmation, a conflict or a disable.
	// `status` without a reason is a verdict nobody can review later.
	Reason      string     `gorm:"column:reason;size:512" json:"reason,omitempty"`
	CreatedBy   string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	ConfirmedBy string     `gorm:"column:confirmed_by;size:32" json:"confirmed_by,omitempty"`
	CreatedAt   time.Time  `gorm:"column:created_at" json:"created_at"`
	ConfirmedAt *time.Time `gorm:"column:confirmed_at" json:"confirmed_at,omitempty"`
	UpdatedAt   time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (SourceIdentityMap) TableName() string { return "rgx_source_identity_map" }

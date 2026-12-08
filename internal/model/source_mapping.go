package model

import (
	"strconv"
	"time"
)

// SourceKnowledgeModelRow is the only knowledge model this release accepts. The
// column is a varchar because the design reserves `document`/`sheet`/`objects`, but
// the API refuses every value it cannot render: storing a model that no renderer
// understands would produce a mapping row that looks configured and silently falls
// back to `row` rendering (doc/306 §11.3, doc/409 T09).
const SourceKnowledgeModelRow = "row"

// SourceRendererVersion is the version of the row renderer (doc/306 §6.2.1's
// "Canonical Typed Record → KnowledgeModel Renderer"). Bumping it changes what the
// same row renders to, so every mapping must be re-previewed: it is part of the
// revision identity for exactly that reason.
const SourceRendererVersion = "row/v1"

// SourceCanonicalizationVersion versions the type-normalization layer
// (`DECIMAL` kept as text, timestamps in UTC, JSON key-sorted). It is separate
// from the renderer because a canonicalization change can alter content without
// altering the template.
const SourceCanonicalizationVersion = "canon/v1"

// SourceMapping is the structured-source mapping of one object (doc/306 §11.3).
//
// It exists because the mapping used to live inside `rgx_connector.spec_json`,
// where it had no version and no owner: changing a column alias was
// indistinguishable from editing an unrelated setting, every document was
// re-published as "changed", and there was nowhere to record "a human confirmed
// this renderer". A mapping row gives the mapping its own version so the two things
// that can invalidate a document — the field set and the renderer — are visible
// numbers rather than a diff nobody reads.
type SourceMapping struct {
	ID         string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID   string `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_source_mapping,priority:1" json:"tenant_id"`
	BindingID  string `gorm:"column:binding_id;size:64;not null;uniqueIndex:uk_source_mapping,priority:2" json:"binding_id"`
	ObjectName string `gorm:"column:object_name;size:256;not null;uniqueIndex:uk_source_mapping,priority:3" json:"object_name"`

	PrimaryKeyJSON          string    `gorm:"column:primary_key_json;type:text" json:"primary_key_json"`
	WatermarkColumn         string    `gorm:"column:watermark_column;size:128" json:"watermark_column"`
	TieBreaker              string    `gorm:"column:tie_breaker;size:128" json:"tie_breaker"`
	LookbackSeconds         int       `gorm:"column:lookback_seconds;not null;default:600" json:"lookback_seconds"`
	SoftDeleteColumn        string    `gorm:"column:soft_delete_column;size:128" json:"soft_delete_column"`
	FieldsJSON              string    `gorm:"column:fields_json;type:text" json:"fields_json"`
	FilterJSON              string    `gorm:"column:filter_json;type:text" json:"filter_json"`
	KnowledgeModel          string    `gorm:"column:knowledge_model;size:32;not null;default:row" json:"knowledge_model"`
	ModelConfigJSON         string    `gorm:"column:model_config_json;type:text" json:"model_config_json"`
	ModelVersion            int       `gorm:"column:model_version;not null;default:1" json:"model_version"`
	MappingVersion          int       `gorm:"column:mapping_version;not null;default:1" json:"mapping_version"`
	RendererVersion         string    `gorm:"column:renderer_version;size:32;not null" json:"renderer_version"`
	CanonicalizationVersion string    `gorm:"column:canonicalization_version;size:32;not null" json:"canonicalization_version"`
	SchemaFingerprint       string    `gorm:"column:schema_fingerprint;size:128" json:"schema_fingerprint"`
	StableIdentity          bool      `gorm:"column:stable_identity;not null;default:false" json:"stable_identity"`
	CreatedAt               time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt               time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (SourceMapping) TableName() string { return "rgx_source_mapping" }

// RevisionTag is the string appended to every source revision a binding produces.
//
// It is the mechanism behind "a mapping change produces a new revision": the
// source did not change, but what we make of it did, so the ledger must not answer
// "unchanged" for rows rendered by a template nobody has seen. Version 1 of a
// fresh mapping still contributes a tag — an untagged revision would be
// indistinguishable from one produced before mappings existed, and the first
// mapping adoption must re-render.
func (m *SourceMapping) RevisionTag() string {
	if m == nil {
		return ""
	}
	return "map=" + strconv.Itoa(m.MappingVersion) +
		";model=" + strconv.Itoa(m.ModelVersion) +
		";rnd=" + m.RendererVersion +
		";canon=" + m.CanonicalizationVersion
}

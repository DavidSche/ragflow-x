package model

import "time"

// KnowledgeTag is a tenant-level tag in the knowledge catalogue (G3). One tag
// can be attached to any number of datasets and documents in the same tenant,
// so the same topic is spelled once across knowledge bases.
type KnowledgeTag struct {
	ID          string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID    string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:idx_knowledge_tag_tenant_name" json:"tenant_id"`
	Name        string    `gorm:"column:name;size:64;not null;uniqueIndex:idx_knowledge_tag_tenant_name" json:"name"`
	Description string    `gorm:"column:description;size:255;not null;default:''" json:"description"`
	Color       string    `gorm:"column:color;size:16;not null;default:''" json:"color"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updated_at"`
}

// TableName is the physical table name.
func (KnowledgeTag) TableName() string { return "rgx_knowledge_tag" }

// DatasetTag links a tenant tag to a platform dataset link.
type DatasetTag struct {
	ID        string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID  string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:idx_dataset_tag_scope" json:"tenant_id"`
	DatasetID string    `gorm:"column:dataset_id;size:32;not null;uniqueIndex:idx_dataset_tag_scope;index" json:"dataset_id"`
	TagID     string    `gorm:"column:tag_id;size:32;not null;uniqueIndex:idx_dataset_tag_scope;index" json:"tag_id"`
	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
}

// TableName is the physical table name.
func (DatasetTag) TableName() string { return "rgx_dataset_tag" }

// DocumentTag links a tenant tag to one engine document inside a dataset.
type DocumentTag struct {
	ID         string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID   string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:idx_document_tag_scope" json:"tenant_id"`
	DatasetID  string    `gorm:"column:dataset_id;size:32;not null;uniqueIndex:idx_document_tag_scope;index" json:"dataset_id"`
	DocumentID string    `gorm:"column:document_id;size:64;not null;uniqueIndex:idx_document_tag_scope;index" json:"document_id"`
	TagID      string    `gorm:"column:tag_id;size:32;not null;uniqueIndex:idx_document_tag_scope;index" json:"tag_id"`
	CreatedAt  time.Time `gorm:"column:created_at" json:"created_at"`
}

// TableName is the physical table name.
func (DocumentTag) TableName() string { return "rgx_document_tag" }

package model

import (
	"time"

	"gorm.io/gorm"
)

// Data-source connector lifecycle (doc/225 §5). Providers are constrained to a
// deterministic first-release set; SaaS connectors enter through the adapter
// layer (doc/225 §8.1) rather than bespoke scanning code.
const (
	ConnectorProviderLocalFolder = "local_folder"
	ConnectorProviderS3          = "s3"
	ConnectorProviderWebDAV      = "webdav"
	// ConnectorProviderMySQL / ConnectorProviderPostgreSQL are the structured
	// sources of doc/306 §10.3: one table per connector, read-only, rows rendered
	// through the typed-record normalizer before they reach the engine. Their
	// provider keys are the `source_id` prefixes doc/306 §6.2.1 fixes
	// (`mysql:<db>:<id>` / `postgresql:<db>:<id>`), so an event names the row it
	// came from without a second lookup.
	ConnectorProviderMySQL      = "mysql"
	ConnectorProviderPostgreSQL = "postgresql"
	// ConnectorProviderREST is the doc/306 §P2b structured HTTP source: a JSON
	// collection endpoint with a configured id field and optional next-page token.
	ConnectorProviderREST = "rest_json"

	// ConnectorAdapterNative executes the source scan inside RAGFlow-X, so all
	// governance semantics (preview, approval, cursor, run detail) are owned by
	// X (doc/227 §4.2.0).
	ConnectorAdapterNative = "native"
	// ConnectorAdapterRAGFlow reserves the RAGFlow-backed adapter slot. It is
	// modelled now so bindings never need a destructive migration when the
	// adapter lands, but this release fails closed instead of pretending the
	// remote connector semantics are equivalent (doc/227 C2.3).
	ConnectorAdapterRAGFlow = "ragflow"

	ConnectorScheduleManual   = "manual"
	ConnectorScheduleInterval = "interval"
	ConnectorScheduleDaily    = "daily"

	ConnectorStatusIdle     = "idle"
	ConnectorStatusDegraded = "degraded"
	ConnectorStatusDisabled = "disabled"

	ConnectorRunTriggerManual    = "manual"
	ConnectorRunTriggerScheduled = "scheduled"

	ConnectorRunStatusPending   = "pending"
	ConnectorRunStatusRunning   = "running"
	ConnectorRunStatusSucceeded = "succeeded"
	ConnectorRunStatusFailed    = "failed"
	ConnectorRunStatusSkipped   = "skipped"
	// ConnectorRunStatusPartial is a multi-table run that finished with some tables
	// scanned and some not (doc/410 §4.8). It is neither success nor failure: the
	// documents of the healthy tables did update, and the run is asking for
	// attention in the per-table list rather than for a retry of the whole database.
	ConnectorRunStatusPartial   = "partial"
	ConnectorRunStatusCancelled = "cancelled"

	// ConnectorRetentionDefaultDays is the default run-history retention (doc/225 §6.2 F4).
	ConnectorRetentionDefaultDays = 90
	// ConnectorSnapshotRetentionDefaultDays / ...Keep bound `rgx_source_snapshot`
	// (doc/409 T26). One row is one table's scan, so the keep floor is per
	// (binding, object) and not per binding: a table that this run did not scan — a
	// missing table in the source, or one deferred by the run budget — must not lose
	// its last completeness proof because a busier table in the same binding wrote
	// more rows.
	ConnectorSnapshotRetentionDefaultDays = 30
	ConnectorSnapshotRetentionDefaultKeep = 20
	// ConnectorDefaultMaxConcurrent bounds concurrent connector syncs process-wide
	// (doc/225 §6.2; overridable through connector.max_concurrent).
	ConnectorDefaultMaxConcurrent = 3
	// ConnectorDefaultRunTimeoutSec is the per-run hard deadline (doc/225 §6.2).
	ConnectorDefaultRunTimeoutSec = 1800
	// ConnectorDefaultTZOffsetMin is the default display offset (+08:00, doc/225 F7).
	ConnectorDefaultTZOffsetMin = 480
	// ConnectorMaxBatch is the per-poll provider scan budget before the cursor
	// advances and the loop re-checks context/cancellation (doc/225 §8 F5/F8).
	ConnectorMaxBatch = 100
)

// Connector is the workspace-scoped dataset-content ingestion runtime binding.
// Credentials are sealed with crypto.Encrypt under the shared EncryptKey and
// never serialized by API views (doc/225 §9 F1).
type Connector struct {
	ID       string `gorm:"column:id;primaryKey;size:64" json:"id"`
	TenantID string `gorm:"column:tenant_id;size:32;not null;index:idx_connector_tenant" json:"tenant_id"`
	Name     string `gorm:"column:name;size:128;not null" json:"name"`
	Provider string `gorm:"column:provider;size:32;not null;index" json:"provider"`
	// AdapterKind records who executes the source scan. Native keeps the whole
	// business loop inside X; ragflow is reserved for the Tier-B adapter and is
	// currently rejected at create/update time.
	AdapterKind     string `gorm:"column:adapter_kind;size:16;not null;default:native;index" json:"adapter_kind"`
	TargetDatasetID string `gorm:"column:target_dataset_id;size:32;not null;index:idx_connector_tenant" json:"target_dataset_id"`
	// SourceOwnershipKey is the canonical "one logical source, one connector"
	// identity (tenant + provider + target dataset + source target) and backs a
	// unique index. Credentials are deliberately excluded so rotation never
	// changes identity (doc/227 C2.3).
	SourceOwnershipKey string `gorm:"column:source_ownership_key;size:128;not null;default:''" json:"source_ownership_key"`
	// ExternalConnectorID is the remote connector id for a RAGFlow-backed
	// adapter. Empty for native bindings.
	ExternalConnectorID string `gorm:"column:external_connector_id;size:128;not null;default:''" json:"external_connector_id,omitempty"`
	SpecJSON            string `gorm:"column:spec_json;type:text;not null" json:"spec_json"`
	CredentialCrypted   string `gorm:"column:credential_crypted;type:text;not null" json:"-"`
	HasCredential       bool   `gorm:"column:has_credential;not null;default:false" json:"has_credential"`
	// CredentialVersion increments on every successful rotation so run/audit
	// evidence can be tied to the credential generation in use.
	CredentialVersion int    `gorm:"column:credential_version;not null;default:0" json:"credential_version"`
	CursorJSON        string `gorm:"column:cursor_json;type:text;not null;default:'{}'" json:"-"`
	// SchemaFingerprint is the table shape this binding is allowed to publish
	// through (doc/409 T07). The first successful run records it; a later run
	// that sees a different shape refuses instead of silently re-publishing
	// every row through columns nobody reviewed.
	SchemaFingerprint string `gorm:"column:schema_fingerprint;size:64;not null;default:''" json:"schema_fingerprint,omitempty"`
	// SchemaPreviewFingerprint is the shape a human has just seen in a preview.
	// A scan may adopt it as the new SchemaFingerprint, which is what makes the
	// recovery from drift one deliberate act (preview) instead of a flag.
	SchemaPreviewFingerprint string `gorm:"column:schema_preview_fingerprint;size:64;not null;default:''" json:"-"`
	// RekeyApprovedAt is when an operator confirmed the one-way identity migration
	// (doc/410 §4.3): the documents of this binding move from the old keys to the
	// table-scoped ones, the old ones are retired, and there is no way back.
	//
	// Nil means "nobody has read the numbers yet", which is not the same as
	// "nothing to migrate": whether there is work is a fact about the ledger (old
	// keys still live), not about this column. The column is the permission, and a
	// run that would need the permission is refused (409/40347) rather than
	// quietly retiring a knowledge base nobody approved.
	RekeyApprovedAt     *time.Time `gorm:"column:rekey_approved_at" json:"rekey_approved_at,omitempty"`
	ScheduleKind        string     `gorm:"column:schedule_kind;size:16;not null" json:"schedule_kind"`
	ScheduleValue       int        `gorm:"column:schedule_value;not null;default:0" json:"schedule_value"`
	ScheduleTZOffsetMin int        `gorm:"column:schedule_tz_offset_min;not null;default:0" json:"schedule_tz_offset_min"` // doc/225 F7
	Sensitive           bool       `gorm:"column:sensitive;not null;default:false" json:"sensitive"`
	// Enabled is the explicit scheduling switch (doc/225 §5.1). Status is the
	// runtime health signal (idle|degraded|disabled); keeping both avoids
	// overloading a health field with operator intent. The column default is
	// false (fail-closed for raw inserts); CreateConnector explicitly opts in,
	// because GORM replaces zero values with a true default and would silently
	// re-enable a connector created with enabled=false.
	Enabled       bool       `gorm:"column:enabled;not null;default:false;index" json:"enabled"`
	Status        string     `gorm:"column:status;size:16;not null;default:idle;index" json:"status"`
	LastRunAt     *time.Time `gorm:"column:last_run_at" json:"last_run_at,omitempty"`
	LastRunStatus string     `gorm:"column:last_run_status;size:16;not null;default:''" json:"last_run_status"`
	// CreatedBy is the user who submitted the binding (approval requester when
	// governed). It is immutable after creation.
	CreatedBy string         `gorm:"column:created_by;size:32;not null;default:''" json:"created_by"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index" json:"-"`
	CreatedAt time.Time      `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time      `gorm:"column:updated_at" json:"updated_at"`
}

// TableName is the physical table name.
func (Connector) TableName() string { return "rgx_connector" }

// ConnectorRun is one sync execution record (doc/225 §5.2). Rows are pruned by
// the retention janitor (JobKindConnectorRetention) after the configurable
// retention window; removal never touches the ledger or target documents.
type ConnectorRun struct {
	ID          string `gorm:"column:id;primaryKey;size:64" json:"id"`
	ConnectorID string `gorm:"column:connector_id;size:64;not null;index:idx_connector_run_rel" json:"connector_id"`
	TenantID    string `gorm:"column:tenant_id;size:32;not null;index:idx_connector_run_tenant" json:"tenant_id"`
	Trigger     string `gorm:"column:trigger;size:16;not null" json:"trigger"`
	// TriggeredBy is the acting user for manual runs and "system" for scheduled
	// runs, so the run row is self-describing without joining audit logs.
	TriggeredBy string `gorm:"column:triggered_by;size:32;not null;default:''" json:"triggered_by"`
	// ExternalRunID is the remote run id for a RAGFlow-backed adapter, kept on
	// the X run row so operators never have to open the engine to explain a run.
	ExternalRunID string     `gorm:"column:external_run_id;size:128;not null;default:''" json:"external_run_id,omitempty"`
	Status        string     `gorm:"column:status;size:16;not null;index:idx_connector_run_rel" json:"status"`
	StartedAt     *time.Time `gorm:"column:started_at" json:"started_at,omitempty"`
	FinishedAt    *time.Time `gorm:"column:finished_at;index" json:"finished_at,omitempty"`
	Added         int        `gorm:"column:added;not null;default:0" json:"added"`
	Changed       int        `gorm:"column:changed;not null;default:0" json:"changed"`
	Deleted       int        `gorm:"column:deleted;not null;default:0" json:"deleted"`
	Skipped       int        `gorm:"column:skipped;not null;default:0" json:"skipped"`
	Failed        int        `gorm:"column:failed;not null;default:0" json:"failed"`
	DurationMS    int64      `gorm:"column:duration_ms;not null;default:0" json:"duration_ms"`
	ErrorSummary  string     `gorm:"column:error_summary;size:512;not null;default:''" json:"error_summary"`
	DetailJSON    string     `gorm:"column:detail_json;type:text;not null;default:'{}'" json:"-"`
	TraceID       string     `gorm:"column:trace_id;size:64;not null;default:''" json:"trace_id"`
	CreatedAt     time.Time  `gorm:"column:created_at;index:idx_connector_run_rel" json:"created_at"`
}

// TableName is the physical table name.
func (ConnectorRun) TableName() string { return "rgx_connector_run" }

// ConnectorScheduleCadence answers "how often is this binding supposed to scan" — the
// yardstick doc/409 T12's snapshot lag is measured against (doc/409 T12, service
// `RefreshOperationalMetrics`).
//
// It is deliberately *not* ConnectorScheduleRunAfter ("when is the next run due"): that one
// walks a clock and a display offset to a point in time, and reusing it here would let a
// change to "when the next run is armed" silently change what "late" means on a dashboard.
// `daily` is 24h because `schedule_value` for a daily binding is a minute-of-day, not a
// cadence; `manual` has no cadence, and `false` is the honest answer rather than 0 (which
// would make every manual source infinitely late).
func ConnectorScheduleCadence(kind string, value int) (time.Duration, bool) {
	switch kind {
	case ConnectorScheduleInterval:
		if value <= 0 {
			return 0, false
		}
		return time.Duration(value) * time.Minute, true
	case ConnectorScheduleDaily:
		return 24 * time.Hour, true
	default: // manual, and any future on-demand kind
		return 0, false
	}
}

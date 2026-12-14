package model

import "time"

// Snapshot modes (doc/306 §11.6). The mode says what the run was trying to prove:
// `full` reads the whole scope because no checkpoint exists, `incremental` walks
// on from a checkpoint (and therefore cannot prove anything about the rows before
// it), and `reconcile` deliberately re-reads the whole scope to decide whether
// something is gone.
const (
	SnapshotModeFull        = "full"
	SnapshotModeIncremental = "incremental"
	SnapshotModeReconcile   = "reconcile"
)

// Snapshot statuses. Only `complete` may produce a deletion candidate; `aborted`
// is the honest word for "the scan stopped being a proof" (a repeated page, a
// gap, a row count that does not match its own primary-key set) and is kept
// separate from `failed`, which means the source or the runtime raised an error.
const (
	SnapshotStatusRunning  = "running"
	SnapshotStatusComplete = "complete"
	SnapshotStatusFailed   = "failed"
	SnapshotStatusAborted  = "aborted"
)

// SnapshotStatuses is the closed set, in publication order. The metrics family publishes
// every member for every binding (zeros included) so "nothing is aborted" and "the aborted
// label vanished" cannot read alike (doc/409 T12).
func SnapshotStatuses() []string {
	return []string{SnapshotStatusRunning, SnapshotStatusComplete, SnapshotStatusFailed, SnapshotStatusAborted}
}

// Snapshot abort reasons are a closed set: the string is carried to an operator
// who has to decide whether to re-run or to look at the source, and a free-form
// message would make "why was nothing deleted" unanswerable.
//
// Every member is produced by the scan in internal/service/connector.go, and
// `TestEverySnapshotAbortReasonHasAProducer` fails when one is not: a reason nobody
// can emit is a promise in a closed set that no run can keep. `duplicate_page` and
// `empty_page_without_eof` used to sit here with no producer — a repeated page is
// caught as duplicated *keys* or a cycled token, and an empty page that arrives
// with a next token is a withheld page the scan must walk past, not an aborted
// proof (`TestSyncConnectorWalksPastAWithheldEmptyPage`).
const (
	SnapshotAbortDuplicateKey = "duplicate_key"
	SnapshotAbortKeyCount     = "primary_key_count_mismatch"
	SnapshotAbortNotAtEOF     = "scan_did_not_reach_eof"
	SnapshotAbortTokenCycle   = "pagination_token_cycled"
)

// SourceSnapshot is the completeness proof a deletion needs (doc/306 §8.6/§11.6).
//
// The table exists because "the scan finished without an error" is not the same
// claim as "I saw every row that exists". A source can list fine, answer every
// page, and still be half-permissioned; a paginated provider can repeat a page or
// skip one and end politely. Both look like success from the outside, and both
// would retire documents nobody asked to retire. So each run writes down what it
// expected to cover (`expected_scope_json`, `scope_hash`), what it actually
// covered (`shards_json`, `pages_scanned`, `eof`), and a hash of the primary keys
// it saw (`primary_key_set_hash`, recomputable from the rows). A run whose proof
// does not close is recorded as `aborted` and produces no deletion candidate.
//
// `expected_scope_json` must describe the source (table, filters, shard list),
// never "how much this run scanned": a number the run produces cannot be the
// yardstick for its own completeness.
type SourceSnapshot struct {
	ID                 string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID           string     `gorm:"column:tenant_id;size:32;not null;index:idx_source_snapshot_binding,priority:1" json:"tenant_id"`
	BindingID          string     `gorm:"column:binding_id;size:64;not null;index:idx_source_snapshot_binding,priority:2" json:"binding_id"`
	DatasetID          string     `gorm:"column:dataset_id;size:32;not null;index" json:"dataset_id"`
	ObjectName         string     `gorm:"column:object_name;size:255;not null" json:"object_name"`
	Mode               string     `gorm:"column:mode;size:16;not null" json:"mode"`
	Status             string     `gorm:"column:status;size:16;not null;index" json:"status"`
	StartedAt          time.Time  `gorm:"column:started_at;not null" json:"started_at"`
	FinishedAt         *time.Time `gorm:"column:finished_at" json:"finished_at"`
	ExpectedScopeJSON  string     `gorm:"column:expected_scope_json;type:text" json:"expected_scope_json"`
	ScopeHash          string     `gorm:"column:scope_hash;size:80;not null" json:"scope_hash"`
	ShardsJSON         string     `gorm:"column:shards_json;type:text" json:"shards_json"`
	PageCount          int        `gorm:"column:page_count;not null;default:0" json:"page_count"`
	PagesScanned       int        `gorm:"column:pages_scanned;not null;default:0" json:"pages_scanned"`
	RowsScanned        int64      `gorm:"column:rows_scanned;not null;default:0" json:"rows_scanned"`
	DistinctPKCount    int64      `gorm:"column:distinct_pk_count;not null;default:0" json:"distinct_pk_count"`
	MaxWatermark       string     `gorm:"column:max_watermark;size:64" json:"max_watermark"`
	LastKeyJSON        string     `gorm:"column:last_key_json;type:text" json:"last_key_json"`
	EOF                bool       `gorm:"column:eof;not null;default:false" json:"eof"`
	PrimaryKeySetHash  string     `gorm:"column:primary_key_set_hash;size:80" json:"primary_key_set_hash"`
	CursorJSON         string     `gorm:"column:cursor_json;type:text" json:"cursor_json"`
	SnapshotIsolation  string     `gorm:"column:snapshot_isolation;size:32" json:"snapshot_isolation"`
	CompleteReason     string     `gorm:"column:complete_reason;size:64" json:"complete_reason"`
	Error              string     `gorm:"column:error;type:text" json:"error"`
	DeletionCandidates int        `gorm:"column:deletion_candidates;not null;default:0" json:"deletion_candidates"`
	CreatedAt          time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt          time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (SourceSnapshot) TableName() string { return "rgx_source_snapshot" }

// Snapshot complete reasons. `key_set` is the strong proof (a recomputable hash of
// every primary key in the scope); `pages_only` is the honest weaker one a source
// without a stable identity can give (walked to the end, repeated no page).
const (
	SnapshotCompleteKeySet    = "key_set"
	SnapshotCompletePagesOnly = "pages_only"
)

// SnapshotAllowsDeletion is the single rule the deletion path is allowed to ask:
// only a complete snapshot may hand out candidates (doc/306 §8.6). It is a
// function rather than a field check at each call site so a future status cannot
// quietly enter the allowed set by being spelled differently.
func SnapshotAllowsDeletion(status string) bool {
	return status == SnapshotStatusComplete
}

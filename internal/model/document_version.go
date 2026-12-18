package model

import "time"

const (
	DocumentVersionDraft      = "draft"
	DocumentVersionPublishing = "publishing"
	DocumentVersionActive     = "active"
	DocumentVersionSuperseded = "superseded"
	DocumentVersionArchived   = "archived"
	// DocumentVersionFailed is a lifecycle value, not a queue state (doc/306 §5.3).
	// A failed revision is recoverable through a dedicated retry attempt, which is why
	// `documentVersionTransitionAllowed` has to allow leaving it rather than treating it
	// as terminal — the defect doc/306 §0.9 P1 names is a revision that fails to parse
	// and can then never be republished because 409 refuses every edge out.
	DocumentVersionFailed = "failed"
)

// Revision processing stages (doc/306 §5.3). The set deliberately has no
// `published` member: `status=active` is the only online fact, so a stage called
// published would be a second answer to the same question and would eventually
// disagree with the first one. `ready` is the last stage before publication.
const (
	DocumentStageStaged      = "staged"
	DocumentStageParsing     = "parsing"
	DocumentStageParsed      = "parsed"
	DocumentStageVerifying   = "verifying"
	DocumentStageVerified    = "verified"
	DocumentStageEvaluating  = "evaluating"
	DocumentStageEvaluated   = "evaluated"
	DocumentStageReady       = "ready"
	DocumentStagePublishing  = "publishing"
	DocumentStageNeedsReview = "needs_review"
	DocumentStageFailed      = "failed"
)

// documentStageFacts is the one place a stage is declared (doc/384).
//
// Before this table there were two lists: `DocumentStages()` for "is this a stage"
// and a `switch` in `DocumentStageIsMoving` for "will a worker advance it". Adding a
// stage meant remembering both, and forgetting the second one produced no build
// error — only a row that never refreshes, which looks exactly like a row that has
// nothing to refresh. `TestEveryStageConstantIsInTheTable` now reads this file and
// refuses a `DocumentStage*` constant that is not here, so the reminder is a red test
// instead of a review comment.
//
// `moving` answers "may this row still change while somebody is looking at it". It is
// a per-stage fact, not a property of the pipeline, because the three stages a person
// settles wait for an act and polling them is pure noise.
type documentStageFact struct {
	stage  string
	moving bool
}

var documentStageFacts = []documentStageFact{
	{DocumentStageStaged, true},
	{DocumentStageParsing, true},
	{DocumentStageParsed, true},
	{DocumentStageVerifying, true},
	{DocumentStageVerified, true},
	{DocumentStageEvaluating, true},
	{DocumentStageEvaluated, true},
	{DocumentStagePublishing, true},
	// The three stages a person settles: `ready` waits for a publish click,
	// `needs_review` for a decision, `failed` for a retry.
	{DocumentStageReady, false},
	{DocumentStageNeedsReview, false},
	{DocumentStageFailed, false},
}

// DocumentStages is the closed set every writer validates against, in declaration
// order. It is derived from `documentStageFacts` so the set and the moving flag can
// never describe two different pipelines.
func DocumentStages() []string {
	stages := make([]string, 0, len(documentStageFacts))
	for _, fact := range documentStageFacts {
		stages = append(stages, fact.stage)
	}
	return stages
}

// IsDocumentStage reports whether a string belongs to the closed set above. An
// unknown stage written by a future release must be rejected at the boundary, not
// stored and later read by a projection that cannot name it.
func IsDocumentStage(stage string) bool {
	for _, fact := range documentStageFacts {
		if fact.stage == stage {
			return true
		}
	}
	return false
}

// DocumentStageIsMoving reports whether a worker will advance this stage on its own,
// with no person acting (doc/383).
//
// It exists because the console has to answer one question about a queue row — "may
// this row still change while I look at it" — and the row cannot answer it from the
// stage word alone without re-deriving the pipeline's shape.
//
// Two consequences of the reading are worth naming, because they are what makes it a
// reading rather than a hint:
//
//   - An empty stage is **not** moving, and neither is an unknown one. This is
//     deliberately not the negation of "settled": a revision written by an older
//     release has no stage, and calling "we do not know" a state that is about to
//     move would poll it forever. A stage added to the table later must be given its
//     flag on purpose; the failure mode of getting it wrong in the cautious direction
//     is a stale row on screen, not a request loop.
//   - `staged` counts as moving even though no worker has touched the row yet: being
//     picked up is exactly what it is waiting for.
func DocumentStageIsMoving(stage string) bool {
	for _, fact := range documentStageFacts {
		if fact.stage == stage {
			return fact.moving
		}
	}
	return false
}

// Product status projection (doc/306 §5.3): computed, never stored. It exists so
// the UI and the alerting rules read one word instead of re-deriving it from
// `status + processing_stage + blocker` — two derivations of the same word is how
// a panel says "published" while retrieval says "draft".
const (
	ProductStatusUnpublished = "unpublished"
	ProductStatusStaging     = "staging"
	ProductStatusVerifying   = "verifying"
	ProductStatusReview      = "review"
	// ProductStatusBlocked is the one product word that has no lifecycle value
	// behind it: a revision is `draft`, its stage may even be `ready`, and yet the
	// publication gate refuses it because an ACL projection it would inherit cannot
	// be proven current (doc/306 §11.4, P1b). Folding that into `review` would tell
	// the operator to approve something that approval cannot fix — the reason set
	// below is what decides whether a human decision is even the remedy.
	ProductStatusBlocked    = "blocked"
	ProductStatusPublishing = "publishing"
	ProductStatusPublished  = "published"
	ProductStatusFailed     = "failed"
	ProductStatusSuperseded = "superseded"
	ProductStatusArchived   = "archived"
)

// LogicalDocument is the stable business identity of knowledge across
// RAGFlow document revisions.
type LogicalDocument struct {
	ID          string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID    string    `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	DatasetID   string    `gorm:"column:dataset_id;index;size:32;not null" json:"dataset_id"`
	Name        string    `gorm:"column:name;size:256;not null" json:"name"`
	SourceURI   string    `gorm:"column:source_uri;size:512" json:"source_uri"`
	Description string    `gorm:"column:description;size:1024" json:"description"`
	CreatedBy   string    `gorm:"column:created_by;size:32;not null" json:"created_by"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (LogicalDocument) TableName() string { return "rgx_logical_document" }

// DocumentVersion is the immutable business-version identity. RAGFlow remains
// the execution-plane document owner; this table only records governance state.
type DocumentVersion struct {
	ID                string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID          string     `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	LogicalDocumentID string     `gorm:"column:logical_document_id;index;size:32;not null;uniqueIndex:uk_rgx_document_version_number;uniqueIndex:uk_rgx_document_version_content_hash" json:"logical_document_id"`
	RAGFlowDocumentID string     `gorm:"column:ragflow_document_id;index;size:64;not null" json:"ragflow_document_id"`
	Version           int64      `gorm:"column:version;not null;uniqueIndex:uk_rgx_document_version_number" json:"version"`
	Status            string     `gorm:"column:status;index;size:32;not null" json:"status"`
	EffectiveFrom     time.Time  `gorm:"column:effective_from;not null" json:"effective_from"`
	EffectiveTo       *time.Time `gorm:"column:effective_to" json:"effective_to"`
	ContentHash       string     `gorm:"column:content_hash;size:64;not null;uniqueIndex:uk_rgx_document_version_content_hash" json:"content_hash"`
	ChangeSummary     string     `gorm:"column:change_summary;size:1024" json:"change_summary"`
	SupersedesVersion *int64     `gorm:"column:supersedes_version" json:"supersedes_version"`
	CreatedBy         string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	CreatedAt         time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"column:updated_at" json:"updated_at"`

	// --- doc/306 §11.4 (P1a): identity, latency and provenance -------------
	//
	// Every column below is nullable or defaulted. A revision written by an older
	// release must read as "this fact was never recorded" and must never be
	// backfilled by inference: `indexed_at` guessed from `created_at` would make a
	// queue that never parsed anything look like it parsed in zero seconds, and a
	// backfilled `verified_at` would let an unverified revision past a gate that
	// asks "was this verified".

	// SourceEventID is the event that first created this revision; it survives
	// content reuse (A→B→A) unchanged. LastSourceEventID is the newest event that
	// drove a publish or restore of it. Keeping both is what lets an audit answer
	// "why does this revision exist" and "why is it online now" separately.
	SourceEventID     *string `gorm:"column:source_event_id;size:32" json:"source_event_id,omitempty"`
	LastSourceEventID *string `gorm:"column:last_source_event_id;size:32" json:"last_source_event_id,omitempty"`
	SourceFingerprint string  `gorm:"column:source_fingerprint;size:128" json:"source_fingerprint,omitempty"`
	// The six timestamps of doc/306 §5.4 A. None of them can stand in for
	// another: source→observed is detection lag, staged→indexed is parsing lag,
	// indexed→verified is verification lag, verified→published is approval lag.
	SourceUpdatedAt *time.Time `gorm:"column:source_updated_at" json:"source_updated_at,omitempty"`
	ObservedAt      *time.Time `gorm:"column:observed_at" json:"observed_at,omitempty"`
	StagedAt        *time.Time `gorm:"column:staged_at" json:"staged_at,omitempty"`
	IndexedAt       *time.Time `gorm:"column:indexed_at" json:"indexed_at,omitempty"`
	VerifiedAt      *time.Time `gorm:"column:verified_at" json:"verified_at,omitempty"`
	PublishedAt     *time.Time `gorm:"column:published_at" json:"published_at,omitempty"`
	SupersededAt    *time.Time `gorm:"column:superseded_at" json:"superseded_at,omitempty"`
	// ValidFrom/ValidUntil describe the *content's* validity window, not the
	// revision's lifetime. Empty means unknown; a retention job must not read an
	// empty `valid_until` as "expired".
	ValidFrom   *time.Time `gorm:"column:valid_from" json:"valid_from,omitempty"`
	ValidUntil  *time.Time `gorm:"column:valid_until" json:"valid_until,omitempty"`
	ReviewDueAt *time.Time `gorm:"column:review_due_at" json:"review_due_at,omitempty"`
	ReviewedAt  *time.Time `gorm:"column:reviewed_at" json:"reviewed_at,omitempty"`
	ReviewedBy  string     `gorm:"column:reviewed_by;size:32" json:"reviewed_by,omitempty"`

	// Provenance snapshots. `model_config_snapshot_json` is what makes a revision
	// reproducible after the strategy or the embedding model has moved on.
	SourceSchemaVersion     string     `gorm:"column:source_schema_version;size:64" json:"source_schema_version,omitempty"`
	KnowledgeModelVersion   int        `gorm:"column:knowledge_model_version" json:"knowledge_model_version,omitempty"`
	MappingVersion          int        `gorm:"column:mapping_version" json:"mapping_version,omitempty"`
	RendererVersion         string     `gorm:"column:renderer_version;size:32" json:"renderer_version,omitempty"`
	ParserPolicyHash        string     `gorm:"column:parser_policy_hash;size:64" json:"parser_policy_hash,omitempty"`
	EmbeddingModelVersion   string     `gorm:"column:embedding_model_version;size:128" json:"embedding_model_version,omitempty"`
	ModelConfigSnapshotJSON string     `gorm:"column:model_config_snapshot_json;type:text" json:"model_config_snapshot_json,omitempty"`
	ContentSnapshotPath     string     `gorm:"column:content_snapshot_path;size:1024" json:"content_snapshot_path,omitempty"`
	DiffSummaryJSON         string     `gorm:"column:diff_summary_json;type:text" json:"diff_summary_json,omitempty"`
	EvalRunID               string     `gorm:"column:eval_run_id;size:32" json:"eval_run_id,omitempty"`
	ApprovalID              string     `gorm:"column:approval_id;size:32" json:"approval_id,omitempty"`
	ProcessingStage         string     `gorm:"column:processing_stage;size:24;index" json:"processing_stage,omitempty"`
	RetentionClass          string     `gorm:"column:retention_class;size:16" json:"retention_class,omitempty"`
	RetainUntil             *time.Time `gorm:"column:retain_until" json:"retain_until,omitempty"`

	// ContentSnapshotStatus is computed on read from the file itself, never from
	// the column beside it (doc/306 §7.3). `present` / `missing` / `not_recorded`
	// are three sentences: a recorded path proves an intention, and a purge, a
	// moved volume or a write that failed all look identical to a reader that only
	// prints the column.
	ContentSnapshotStatus string `gorm:"-" json:"content_snapshot_status,omitempty"`

	// ProductStatus is computed on read (doc/306 §5.3). `gorm:"-"` keeps it out of
	// the table: a stored projection is a second truth that can go stale.
	ProductStatus string `gorm:"-" json:"product_status,omitempty"`
	// ProductBlockedReason is the gate's closed-set reason beside the projected
	// word (P1b). It is empty unless `product_status == blocked`, and it is the
	// only field a client may use to decide whether a decision can settle the row:
	// re-deriving "is this overridable" from the word `blocked` would be the panel
	// guessing what the service knows.
	ProductBlockedReason string `gorm:"-" json:"product_blocked_reason,omitempty"`
}

func (DocumentVersion) TableName() string { return "rgx_document_version" }

// ProjectProductStatus derives the one word the UI shows from the lifecycle,
// the processing stage and whether a publish attempt is blocking (doc/306 §5.3).
// `blocked` is the attempt-derived fact that the stage alone cannot express.
func (v *DocumentVersion) ProjectProductStatus(blocked bool) string {
	switch v.Status {
	case DocumentVersionActive:
		return ProductStatusPublished
	case DocumentVersionSuperseded:
		return ProductStatusSuperseded
	case DocumentVersionArchived:
		return ProductStatusArchived
	case DocumentVersionFailed:
		return ProductStatusFailed
	case DocumentVersionPublishing:
		return ProductStatusPublishing
	}
	stage := v.ProcessingStage
	switch {
	case blocked:
		// `blocked` outranks the stage, `needs_review` included: a revision the gate
		// refused is not `staging` (nothing is running) and not `review` (that word
		// is also what a stage of needs_review says with no intent behind it — the
		// gate's own reason is the more specific answer). Which remedy applies is
		// carried beside the word in `product_blocked_reason`, never implied by it.
		return ProductStatusBlocked
	case stage == DocumentStageNeedsReview:
		return ProductStatusReview
	case stage == DocumentStageFailed:
		return ProductStatusReview
	case stage == DocumentStageStaged || stage == DocumentStageParsing || stage == DocumentStageParsed:
		return ProductStatusStaging
	case stage == DocumentStageVerifying || stage == DocumentStageVerified ||
		stage == DocumentStageEvaluating || stage == DocumentStageEvaluated:
		return ProductStatusVerifying
	case stage == "":
		// A revision from an older release has no stage. Calling it `unpublished`
		// is the only honest answer: we do not know that it is staged or verified.
		return ProductStatusUnpublished
	default:
		return ProductStatusUnpublished
	}
}

// VersionFilterPolicy controls when version IDs are pushed down to RAGFlow.
type VersionFilterPolicy struct {
	ID              string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID        string    `gorm:"column:tenant_id;uniqueIndex:uk_rgx_version_filter_policy_tenant;size:32;not null" json:"tenant_id"`
	MaxPushdownIDs  int       `gorm:"column:max_pushdown_ids;not null;default:200" json:"max_pushdown_ids"`
	MaxRequestBytes int       `gorm:"column:max_request_bytes;not null;default:32768" json:"max_request_bytes"`
	CreatedAt       time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt       time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (VersionFilterPolicy) TableName() string { return "rgx_version_filter_policy" }

const (
	VersionPublishPreparing     = "preparing"
	VersionPublishRAGFlowUpdate = "ragflow_updated"
	VersionPublishCommitted     = "committed"
	VersionPublishFailed        = "failed"
	VersionPublishCompensated   = "compensated"
	VersionPublishManualReview  = "manual_review"
	// VersionPublishBlocked is the recorded intent of a publish the publication
	// gate refused (P1b). It is an *open* state: the partial unique index keeps one
	// per logical document, the worker never claims it, and a human decision is the
	// only exit. This is the row that makes the `blocked` product word have a
	// producer instead of a hard-coded `false` (doc/306 §11.4, doc/360).
	VersionPublishBlocked = "blocked"
)

// Publication gate reasons — the closed set a blocked intent may carry. Each one
// names a different remedy, which is exactly why they are not one code: `needs_review`
// is settled by a human decision, the other four are settled by the work finishing
// (parse, retry, ACL refresh) and a decision that claimed to override them would be
// a lie in the audit log.
// The three answers a reader may get about a revision's original bytes. They are a
// closed set because the panel prints one of exactly three sentences, and "empty
// column" is not the same fact as "the file is gone" (doc/376).
const (
	ContentSnapshotPresent     = "present"
	ContentSnapshotMissing     = "missing"
	ContentSnapshotNotRecorded = "not_recorded"
)

// ContentSnapshotStatuses is the closed set above, in one place, so a filter or a
// test cannot grow a fourth word by typo.
func ContentSnapshotStatuses() []string {
	return []string{ContentSnapshotPresent, ContentSnapshotMissing, ContentSnapshotNotRecorded}
}

const (
	PublishBlockedStageNotReady = "stage_not_ready"
	PublishBlockedNeedsReview   = "needs_review"
	PublishBlockedStageFailed   = "stage_failed"
	PublishBlockedACLNotReady   = "acl_not_ready"
	// PublishBlockedParseIntegrity is the structural check from doc/306 §8.4
	// (chunk count > 0, no empty chunk). It is deliberately its own reason and not a
	// flavour of `stage_failed`: the stage column is written by the pipeline, and a
	// revision whose stage says `ready` can still have a parse nobody looked at. The
	// remedy is the same work (`re-parse`), but the evidence is different — and an
	// audit row that said `stage_failed` about a revision whose stage was `ready`
	// would be quoting a column that disagreed with it.
	PublishBlockedParseIntegrity = "parse_integrity"
)

// PublishBlockedReasons is the closed set above, in one place, so the handler can
// validate a filter and the service can refuse an unknown reason.
func PublishBlockedReasons() []string {
	return []string{
		PublishBlockedStageNotReady, PublishBlockedNeedsReview, PublishBlockedStageFailed,
		PublishBlockedACLNotReady, PublishBlockedParseIntegrity,
	}
}

// The orders the staging queue can be walked in (doc/377, D7).
//
// Why this is a closed set and not a free-form `ORDER BY`: the queue is paged in
// the service, so the order has to be decided *before* the slice — a caller that
// sorts the page it got back is sorting a window, and the two windows of the same
// queue then claim an order the whole queue does not have. Naming the orders here
// means the handler validates one list, the service sorts by one switch, and the
// panel mirrors one array.
const (
	// PublishQueueOrderOldestFirst is the default and the reason the queue is
	// shaped this way at all: the row that has been waiting longest is the one a
	// person should look at first.
	PublishQueueOrderOldestFirst = "oldest_first"
	// PublishQueueOrderNewestFirst answers the other question ("what did we just
	// stage"), which is what an operator asks while checking their own upload.
	PublishQueueOrderNewestFirst = "newest_first"
	// PublishQueueOrderDocumentName answers "which document is this", for the
	// operator who has a name and not an id.
	PublishQueueOrderDocumentName = "document_name"
)

// PublishQueueOrders is the closed set above, in one place, so the handler can
// refuse an unknown order (silently falling back to the default would let a caller
// believe a sorted screen it never got) and the panel has one array to mirror.
func PublishQueueOrders() []string {
	return []string{PublishQueueOrderOldestFirst, PublishQueueOrderNewestFirst, PublishQueueOrderDocumentName}
}

// IsPublishQueueOrder reports membership in the set above.
func IsPublishQueueOrder(order string) bool {
	for _, candidate := range PublishQueueOrders() {
		if candidate == order {
			return true
		}
	}
	return false
}

// OpenVersionPublishStates is the single definition of "this attempt is still the
// document's live coordination record". Three readers depend on it and they must
// not drift: the partial unique index (a second insert must be refused), the
// read path that projects `blocked`, and `GetOpenVersionPublishAttempt`. It lives
// here rather than in the repository because the projection in the service needs
// the same answer and a service that imported a repository helper for it would be
// reaching across a layer boundary for one string comparison.
func OpenVersionPublishStates() []string {
	return []string{VersionPublishPreparing, VersionPublishRAGFlowUpdate, VersionPublishManualReview, VersionPublishBlocked}
}

// IsOpenVersionPublishState reports membership in the set above.
func IsOpenVersionPublishState(state string) bool {
	for _, candidate := range OpenVersionPublishStates() {
		if candidate == state {
			return true
		}
	}
	return false
}

// Engine phases: how far a publish attempt got *into the engine*. There are three
// values because those are the only three honest answers — nothing was written,
// the desired metadata is there, or we cannot prove either.
//
// The distinction is not cosmetic: releasing the coordination record (the partial
// unique index on `preparing`/`ragflow_updated`) is only safe when nothing was
// written. If the engine already holds the new version, a manual review would free
// the slot while RAGFlow still answers from the new document, and the next publish
// would start from a state nobody recorded (doc/306 §11.4, line 1178).
const (
	VersionPublishEngineNotApplied = "not_applied"
	VersionPublishEngineApplied    = "applied"
	VersionPublishEngineUnknown    = "unknown"
)

// VersionPublishEnginePhases is the closed set the read path may emit.
func VersionPublishEnginePhases() []string {
	return []string{VersionPublishEngineNotApplied, VersionPublishEngineApplied, VersionPublishEngineUnknown}
}

// VersionPublishEnginePhase is what a *stored* attempt row can prove about the
// engine, given only its state. It is deliberately pessimistic:
//
//   - `blocked` is `not_applied` because a refusal never calls the engine at all
//     (recordBlockedPublishIntent writes the intent and nothing else).
//   - `ragflow_updated` is `applied` because the state is written only after every
//     metadata replacement returned without error.
//   - `preparing` is `unknown`, not `not_applied`: there is a real window between
//     the first ReplaceDatasetDocumentMetadata and the state write, so a crash
//     leaves `preparing` with the engine already changed. The status page used to
//     print this row as `ragflow_updated` unconditionally, which claimed the engine
//     held a version that a `preparing` attempt may never have reached.
//   - everything else (`committed`/`compensated`/`manual_review`) is `unknown` for
//     the same reason: the row says a decision was made, not what the engine shows.
//
// The reconciler does not use this function to decide anything; it compares live
// metadata against the durable snapshots (observedVersionPublishPhase). This one is
// the read-side projection, and it must never be more confident than the writer.
func VersionPublishEnginePhase(state string) string {
	switch state {
	case VersionPublishBlocked:
		return VersionPublishEngineNotApplied
	case VersionPublishRAGFlowUpdate:
		return VersionPublishEngineApplied
	default:
		return VersionPublishEngineUnknown
	}
}

// Publish steps: how far a publish got *into the engine*, one value per step with
// an observable side effect (doc/306 §8.5 steps 3-5).
//
// This is a second column rather than another member of `VersionPublishStates`
// because the two answer different questions. `state` is the coordination record
// ("may anyone else publish this document?\") and it is what the partial unique
// index reads; `engine_phase` is the engine's ledger ("is the previous document
// still enabled?\"). The case that used to be unrepresentable is a publish that
// *succeeded* while the old engine document is still enabled: `committed` cannot
// say it, and `manual_review` would turn a finished publish into an open attempt
// that blocks every later one while freeing nothing.
//
// Nothing here is a claim about the future: an empty phase means "a row written
// before this column existed, or a publish that never reached step 3".
const (
	VersionPublishStepNewEnabled        = "new_enabled"
	VersionPublishStepActiveCommitted   = "active_committed"
	VersionPublishStepOldDisabled       = "old_disabled"
	VersionPublishStepOldCleanupPending = "old_cleanup_pending"
	// VersionPublishStepCompensationRequired means the publisher could not prove the
	// engine is back where it started *after* it changed it (doc/306 §8.5 "启用/回滚结果
	// 不确定"). The attempt stays open on purpose: it is the only value that both says
	// "do not publish again" and "do not pretend this failed", because whether the
	// engine holds the new revision is exactly what nobody knows yet.
	VersionPublishStepCompensationRequired = "compensation_required"
)

// VersionPublishSteps is the closed set every writer validates against.
func VersionPublishSteps() []string {
	return []string{
		VersionPublishStepNewEnabled, VersionPublishStepActiveCommitted,
		VersionPublishStepOldDisabled, VersionPublishStepOldCleanupPending,
		VersionPublishStepCompensationRequired,
	}
}

// IsVersionPublishStep reports membership in the set above, so a writer cannot
// store a phase no reader can name.
func IsVersionPublishStep(phase string) bool {
	for _, candidate := range VersionPublishSteps() {
		if candidate == phase {
			return true
		}
	}
	return false
}

// Publish intent kinds: what the request behind an attempt asked for (M1 / N-02).
//
// One column, three values, because the three are the same coordination record with
// different publish semantics and different audit verbs:
//
//   - `publish` is a revision that has never been online (a staging revision going
//     live, or a superseding one).
//   - `rollback` is a revision readers *used* to get, brought back because the one
//     after it was wrong (doc/306 §8.6). It rebinds `effective_from` to now and clears
//     `superseded_at`: the same reactivation a restore performs, with the citation
//     reading recorded on the request. The timeline is its door.
//   - `restore` is a removed source coming back inside its observation window, whose
//     door is the removed-sources panel and `planIncrementalRestore`'s window check.
//
// `rollback` and `restore` therefore share a *mechanism* (reactivation) and must not
// share a *door* (N-02 decision, doc/specification/16 §10): rolling a tombstoned
// revision back from the timeline would bypass the window the restore gate enforces.
const (
	VersionPublishKindPublish  = "publish"
	VersionPublishKindRollback = "rollback"
	VersionPublishKindRestore  = "restore"
)

// VersionPublishKinds is the closed set every writer validates against.
func VersionPublishKinds() []string {
	return []string{VersionPublishKindPublish, VersionPublishKindRollback, VersionPublishKindRestore}
}

// IsVersionPublishKind reports membership in the set above.
func IsVersionPublishKind(kind string) bool {
	for _, candidate := range VersionPublishKinds() {
		if candidate == kind {
			return true
		}
	}
	return false
}

// PublishBlockedReasonOverridable reports whether a human decision may release the
// intent. Only the review stage is a decision waiting for an approver; a stage that
// is still parsing, a parse that produced nothing, or an ACL that is stale is not
// something an approver can fix by clicking, so offering them a button would make
// the audit log claim an override that never happened.
func PublishBlockedReasonOverridable(reason string) bool {
	return reason == PublishBlockedNeedsReview
}

// VersionPublishAttempt is the durable coordination record for a logical
// atomic publish across ragflow-x state and RAGFlow metadata.
type VersionPublishAttempt struct {
	ID                string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID          string     `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	LogicalDocumentID string     `gorm:"column:logical_document_id;index;size:32;not null" json:"logical_document_id"`
	NewVersionID      string     `gorm:"column:new_version_id;index;size:32;not null" json:"new_version_id"`
	PreviousVersionID *string    `gorm:"column:previous_version_id;size:32" json:"previous_version_id"`
	State             string     `gorm:"column:state;index;size:32;not null" json:"state"`
	SourceStatus      string     `gorm:"column:source_status;size:32" json:"source_status"`
	DesiredMetadata   string     `gorm:"column:desired_metadata;type:text" json:"desired_metadata"`
	RollbackMetadata  string     `gorm:"column:rollback_metadata;type:text" json:"rollback_metadata"`
	Attempts          int        `gorm:"column:attempts;not null;default:0" json:"attempts"`
	LastError         string     `gorm:"column:last_error;size:1024" json:"last_error"`
	ClaimedAt         *time.Time `gorm:"column:claimed_at" json:"claimed_at"`
	ClaimExpiresAt    *time.Time `gorm:"column:claim_expires_at" json:"claim_expires_at"`
	CreatedAt         time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"column:updated_at" json:"updated_at"`
	// A blocked intent is a recorded *request*, not an attempt: `blocked_reason`
	// non-empty means the gate refused it and no engine call was made. Four
	// separate columns instead of a JSON blob because the queue has to answer
	// "which reason, decided by whom, when" in SQL, and a blob would make the
	// reason set unenforceable at the boundary.
	BlockedReason string     `gorm:"column:blocked_reason;size:40;not null;default:''" json:"blocked_reason,omitempty"`
	BlockedDetail string     `gorm:"column:blocked_detail;size:512" json:"blocked_detail,omitempty"`
	RequestedBy   string     `gorm:"column:requested_by;size:32" json:"requested_by,omitempty"`
	DecidedBy     string     `gorm:"column:decided_by;size:32" json:"decided_by,omitempty"`
	DecidedAt     *time.Time `gorm:"column:decided_at" json:"decided_at,omitempty"`
	// EnginePhase is the last publish step that touched the engine (see
	// VersionPublishSteps). It is deliberately independent of `state`: a committed
	// attempt with `old_cleanup_pending` says "the new revision is online, the old
	// engine document may still be enabled, and the reconciler still owes one
	// `SetDocumentsStatus(previous, false)`". Without this column the only way to
	// record that debt was `manual_review`, which doc/306 §8.5 forbids for this case
	// because it both lies about the publish failing and keeps the open-attempt
	// index occupied.
	EnginePhase string `gorm:"column:engine_phase;size:40;not null;default:''" json:"engine_phase,omitempty"`
	// Kind is what the request asked for (see `VersionPublishKinds`). Defaulted to
	// `publish`, not left nullable: every attempt written before migration 213 could only
	// have been an ordinary publish, so the default is the truth about those rows rather
	// than a guess — and an empty string must not become a fourth, unnamed kind.
	Kind string `gorm:"column:intent_kind;size:16;not null;default:'publish'" json:"kind"`
	// Citations and CitationsAcknowledged are the citation reading the requester saw
	// when the intent was recorded (N-02). They live on the attempt because the reading
	// is part of *why* the request was accepted: a rollback that retires a revision 20
	// saved answers still cite is a decision, and the decision's evidence has to survive
	// the dialog that showed it. Zero citations with `false` is "nobody counted yet or
	// nothing cited it"; zero citations with `true` is "the survey said zero and the
	// requester confirmed that number", which is a different fact.
	Citations             int64 `gorm:"column:citations;not null;default:0" json:"citations,omitempty"`
	CitationsAcknowledged bool  `gorm:"column:citations_acknowledged;not null;default:false" json:"citations_acknowledged,omitempty"`
}

// IntentKind is `kind` with the pre-213 default applied. Readers use this instead of
// the raw column so an attempt written before the column existed reads as an ordinary
// publish, which is the only kind that could create one.
func (a VersionPublishAttempt) IntentKind() string {
	if a.Kind == "" {
		return VersionPublishKindPublish
	}
	return a.Kind
}

func (VersionPublishAttempt) TableName() string { return "rgx_version_publish_attempt" }

const (
	EventTypeDocumentVersionPublished = "document_version_published"
	// EventTypeDocumentVersionActivated is the ingestion plane's counterpart to
	// DocumentVersionPublished. It carries the ledger citation instead of a
	// publish attempt because no publish decision happened; its consumer stales
	// the same downstream evaluation evidence without inventing an attempt id.
	EventTypeDocumentVersionActivated = "document_version_activated"
	AggregateTypeDocumentVersion      = "document_version"
	EventTypeMemoryOperationDispatch  = "memory_operation_dispatch"
	AggregateTypeMemoryOperation      = "memory_operation"
	// EventTypeReportJobFinalize is the internal delivery type that asks the
	// finalize consumer to write a report job's terminal state (doc/288 §8.2).
	// It is deliberately NOT in the SSE event-type closed set: outbox types are
	// delivery mechanics, and mixing the two registries would let a mechanical
	// retry type leak into the UI contract.
	EventTypeReportJobFinalize = "report_job_finalize"
	AggregateTypeReportJob     = "report_job"
)

// OutboxEvent is a durable domain event written in the same transaction as
// its triggering state change. Worker dispatch is therefore at-least-once.
type OutboxEvent struct {
	ID             string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID       string     `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	EventType      string     `gorm:"column:event_type;index;size:64;not null" json:"event_type"`
	AggregateType  string     `gorm:"column:aggregate_type;index;size:64;not null" json:"aggregate_type"`
	AggregateID    string     `gorm:"column:aggregate_id;index;size:32;not null" json:"aggregate_id"`
	Payload        string     `gorm:"column:payload;type:text;not null" json:"payload"`
	Result         string     `gorm:"column:result;type:text" json:"result"`
	OccurredAt     time.Time  `gorm:"column:occurred_at;not null" json:"occurred_at"`
	PublishedAt    *time.Time `gorm:"column:published_at" json:"published_at"`
	Attempts       int        `gorm:"column:attempts;not null;default:0" json:"attempts"`
	NextRetryAt    *time.Time `gorm:"column:next_retry_at" json:"next_retry_at"`
	ClaimedAt      *time.Time `gorm:"column:claimed_at" json:"claimed_at"`
	ClaimExpiresAt *time.Time `gorm:"column:claim_expires_at" json:"claim_expires_at"`
	LastError      string     `gorm:"column:last_error;type:text" json:"last_error"`
	CreatedAt      time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (OutboxEvent) TableName() string { return "rgx_outbox_event" }

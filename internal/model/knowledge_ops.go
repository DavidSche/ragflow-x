package model

import "time"

// KnowledgeOpsEvent is the per-turn knowledge quality ledger. It captures the
// question, answer state, citation evidence and usage required by the
// knowledge-operations board without joining engine-internal tables.
type KnowledgeOpsEvent struct {
	ID        string `gorm:"column:id;primaryKey;size:32" json:"id"`
	RequestID string `gorm:"column:request_id;size:64;not null;uniqueIndex:uk_knowledge_ops_request" json:"request_id"`
	TenantID  string `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	UserID    string `gorm:"column:user_id;size:32;not null;index" json:"user_id"`
	// AttributionSource is actor | owner_legacy (doc/445 C-19 / DS-21): rows
	// written before the actor-attribution fix stay marked owner_legacy and are
	// excluded from per-user metrics rather than disguised as actor attribution.
	AttributionSource string `gorm:"column:attribution_source;size:16;not null;default:owner_legacy;index" json:"attribution_source"`
	AppType           string `gorm:"column:app_type;size:16;not null;index" json:"app_type"` // chat | search | agent
	AppID             string `gorm:"column:app_id;size:64;not null;index" json:"app_id"`
	SessionID         string `gorm:"column:session_id;size:64;index" json:"session_id"`
	Question          string `gorm:"column:question;type:text" json:"question"`
	QuestionHash      string `gorm:"column:question_hash;size:64;not null;index" json:"question_hash"`
	AnswerExcerpt     string `gorm:"column:answer_excerpt;size:1024" json:"answer_excerpt"`
	Status            string `gorm:"column:status;size:16;not null;index" json:"status"` // completed | no_answer | failed
	CitationsCount    int    `gorm:"column:citations_count;not null;default:0" json:"citations_count"`
	// AnswerabilityJSON is the per-turn honesty claim (report §13.2 P0-B):
	// {answerable, confidence, source, abstain_reason, citation_count, distinct_docs}.
	// It annotates the turn without rewriting the engine answer.
	AnswerabilityJSON string `gorm:"column:answerability_json;type:text" json:"answerability_json,omitempty"`
	// AbstainReason is `answerability_json.abstain_reason` projected into a column
	// so the board can *filter* on it (doc/301 T12/QA-1). A JSON text column cannot
	// be filtered portably across sqlite and postgres, and filtering after the page
	// is fetched would make the total wrong rather than merely slow. One writer
	// (`attachAnswerabilityClaim`) sets both, so the projection cannot disagree with
	// the JSON it came from; "" means the field predates the claim or the claim was
	// never evaluated — the UI shows that as "not recorded", never as "answerable".
	AbstainReason string `gorm:"column:abstain_reason;size:24;index" json:"abstain_reason,omitempty"`
	// TopSimilarity is the highest retrieval similarity observed for the turn
	// (engine reference similarity key); 0 means no measurable reference
	// (P2 operations observability).
	TopSimilarity float64   `gorm:"column:top_similarity;not null;default:0" json:"top_similarity"`
	DurationMs    int64     `gorm:"column:duration_ms;not null;default:0" json:"duration_ms"`
	TokensIn      int64     `gorm:"column:tokens_in;not null;default:0" json:"tokens_in"`
	TokensOut     int64     `gorm:"column:tokens_out;not null;default:0" json:"tokens_out"`
	CreatedAt     time.Time `gorm:"column:created_at;index" json:"created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at" json:"updated_at"`

	// Review state closes the loop from badcase detection to a disposition.
	ReviewStatus         string     `gorm:"column:review_status;size:16;not null;default:open;index" json:"review_status"` // open | resolved | ignored
	ReviewNote           string     `gorm:"column:review_note;size:1024" json:"review_note"`
	ReviewedBy           string     `gorm:"column:reviewed_by;size:32" json:"reviewed_by"`
	ReviewedAt           *time.Time `gorm:"column:reviewed_at" json:"reviewed_at"`
	ResolvedAt           *time.Time `gorm:"column:resolved_at" json:"resolved_at"`
	ResolutionDurationMs int64      `gorm:"column:resolution_duration_ms;not null;default:0" json:"resolution_duration_ms"`
	EvalSetID            string     `gorm:"column:eval_set_id;size:32;index" json:"eval_set_id"`
	EvalCaseID           string     `gorm:"column:eval_case_id;size:32;index" json:"eval_case_id"`
	FeedbackID           string     `gorm:"column:feedback_id;size:32;index" json:"feedback_id"`
	FeedbackRating       string     `gorm:"column:feedback_rating;size:16" json:"feedback_rating"`
	FeedbackAttribution  string     `gorm:"column:feedback_attribution;size:32" json:"feedback_attribution"`
	FeedbackComment      string     `gorm:"column:feedback_comment;size:1024" json:"feedback_comment"`
	FeedbackAt           *time.Time `gorm:"column:feedback_at" json:"feedback_at"`

	// Citation audit state (doc/301 §5.10 QA-2 / T19). The weekly sample writes
	// its disposition back here so the existing badcase queue can filter on it —
	// without a second queue table and without rewriting any other field of the
	// turn. Both strings stay "" until the turn is sampled, which is what
	// "never audited" looks like; `skipped` is a different value on purpose.
	CitationAuditStatus string     `gorm:"column:citation_audit_status;size:16;index" json:"citation_audit_status,omitempty"`
	CitationAuditReason string     `gorm:"column:citation_audit_reason;size:48" json:"citation_audit_reason,omitempty"`
	CitationAuditRunID  string     `gorm:"column:citation_audit_run_id;size:32;index" json:"citation_audit_run_id,omitempty"`
	CitationAuditedAt   *time.Time `gorm:"column:citation_audited_at" json:"citation_audited_at,omitempty"`

	// DS-25 / G4-01 dataset attribution. The four JSON columns record the
	// authorized configured set, the explicitly requested (authorized) filter,
	// the datasets actually present in model context, and the datasets finally
	// cited. Completeness is per observed set and never defaults to complete:
	// passthrough retrieval cannot expose its internal chunk sources.
	ConfiguredDatasetIDsJSON         string `gorm:"column:configured_dataset_ids_json;type:text" json:"configured_dataset_ids_json,omitempty"`
	RequestedDatasetIDsJSON          string `gorm:"column:requested_dataset_ids_json;type:text" json:"requested_dataset_ids_json,omitempty"`
	RetrievedDatasetIDsJSON          string `gorm:"column:retrieved_dataset_ids_json;type:text" json:"retrieved_dataset_ids_json,omitempty"`
	CitedDatasetIDsJSON              string `gorm:"column:cited_dataset_ids_json;type:text" json:"cited_dataset_ids_json,omitempty"`
	RetrievedAttributionCompleteness string `gorm:"column:retrieved_attribution_completeness;size:16;not null;default:unknown" json:"retrieved_attribution_completeness"`
	CitedAttributionCompleteness     string `gorm:"column:cited_attribution_completeness;size:16;not null;default:unknown" json:"cited_attribution_completeness"`
	AttributionCompleteness          string `gorm:"column:attribution_completeness;size:16;not null;default:unknown" json:"attribution_completeness"`

	// ContentRedacted marks a response carrying a policy summary instead of the
	// full question/answer body. It is computed per response and never stored.
	ContentRedacted bool `gorm:"-" json:"content_redacted,omitempty"`
}

// TableName is the physical table name.
func (KnowledgeOpsEvent) TableName() string { return "rgx_knowledge_ops_event" }

// Knowledge Ops event statuses and review dispositions.
const (
	KnowledgeOpsCompleted = "completed"
	KnowledgeOpsNoAnswer  = "no_answer"
	KnowledgeOpsFailed    = "failed"

	KnowledgeOpsReviewOpen     = "open"
	KnowledgeOpsReviewResolved = "resolved"
	KnowledgeOpsReviewIgnored  = "ignored"

	AttributionCompletenessComplete = "complete"
	AttributionCompletenessPartial  = "partial"
	AttributionCompletenessUnknown  = "unknown"
)

// KnowledgeOpsSummary is the aggregate block rendered by the operations board.
type KnowledgeOpsSummary struct {
	TotalTurns     int64 `json:"total_turns"`
	ActiveUsers    int64 `json:"active_users"`
	ActiveSessions int64 `json:"active_sessions"`
	// LegacyOwnerTurns counts turns marked owner_legacy (pre-DS-21 search/agent
	// rows). They stay in the totals but are excluded from ActiveUsers and any
	// per-user metric so old owner attribution cannot distort user behavior.
	LegacyOwnerTurns   int64            `json:"legacy_owner_turns"`
	Completed          int64            `json:"completed"`
	NoAnswer           int64            `json:"no_answer"`
	Failed             int64            `json:"failed"`
	WithCitations      int64            `json:"with_citations"`
	TokensIn           int64            `json:"tokens_in"`
	TokensOut          int64            `json:"tokens_out"`
	Positive           int64            `json:"positive"`
	Negative           int64            `json:"negative"`
	AttributionSummary map[string]int64 `json:"attribution_summary"`
	CitationRate       float64          `json:"citation_rate"`
	NoAnswerRate       float64          `json:"no_answer_rate"`
	FailureRate        float64          `json:"failure_rate"`
	SatisfactionRate   float64          `json:"satisfaction_rate"`
	// AvgTopSimilarity is the mean top retrieval similarity across completed
	// turns that produced at least one measurable reference (P2 observability).
	AvgTopSimilarity float64 `json:"avg_top_similarity"`
	// Operator levers (config.knowledge_ops): thresholds the data engineer can
	// tune. *RateWarn/Floor are echoed verbatim so the board renders the bar;
	// *AboveWarn/*BelowBaseline/*BelowFloor flag when the observed value crosses
	// the bar (ABS too high, citation rate too low, similarity too low).
	AbstainRateWarn       float64                       `json:"abstain_rate_warn"`
	CitationRateBaseline  float64                       `json:"citation_rate_baseline"`
	TopSimilarityFloor    float64                       `json:"top_similarity_floor"`
	AbstainAboveWarn      bool                          `json:"abstain_above_warn"`
	CitationBelowBaseline bool                          `json:"citation_below_baseline"`
	AvgTopSimBelowFloor   bool                          `json:"avg_top_sim_below_floor"`
	AvgLatencyMs          float64                       `json:"avg_latency_ms"`
	AvgResolutionHours    float64                       `json:"avg_resolution_hours"`
	CostAttribution       []KnowledgeOpsCostAttribution `json:"cost_attribution"`
}

// KnowledgeOpsCostAttribution is a read-only usage aggregate for the
// KnowledgeOps board. Empty dimensions are grouped as "" and never expose
// provider payloads.
type KnowledgeOpsCostAttribution struct {
	TenantID         string  `json:"tenant_id"`
	ProjectID        string  `json:"project_id"`
	DatasetID        string  `json:"dataset_id"`
	ProfileID        string  `json:"profile_id"`
	AssistantID      string  `json:"assistant_id"`
	RunID            string  `json:"run_id"`
	Requests         int64   `json:"requests"`
	TokensIn         int64   `json:"tokens_in"`
	TokensOut        int64   `json:"tokens_out"`
	EstimatedCost    float64 `json:"estimated_cost"`
	BudgetTokenLimit int64   `json:"budget_token_limit"`
	UsedTokens       int64   `json:"used_tokens"`
	Status           string  `json:"status"`
}

// KnowledgeOpsQueryRow is a normalized Top Query aggregate.
type KnowledgeOpsQueryRow struct {
	Question        string  `json:"question"`
	QuestionHash    string  `json:"question_hash"`
	Requests        int64   `json:"requests"`
	LastAskedAt     string  `json:"last_asked_at"`
	NoAnswerCount   int64   `json:"no_answer_count"`
	FailedCount     int64   `json:"failed_count"`
	CitationMissing int64   `json:"citation_missing_count"`
	AvgLatencyMs    float64 `json:"avg_latency_ms"`
	ContentRedacted bool    `gorm:"-" json:"content_redacted,omitempty"`
}

// KnowledgeParseTaskSummary aggregates the operator parse-task projection.
// The counts deliberately separate done, running and failed work so callers
// can compute readiness without conflating canceled with failed documents.
type KnowledgeParseTaskSummary struct {
	Total   int64 `json:"total"`
	Done    int64 `json:"done"`
	Running int64 `json:"running"`
	Queued  int64 `json:"queued"`
	Failed  int64 `json:"failed"`
	Stopped int64 `json:"stopped"`
}

// AnswerQualityCounts is one window's raw counts for the Q&A proxy board
// (doc/301 §5.9 QA-3 / T20). It holds counts only: every rate is derived in the
// service so that "no denominator" stays representable as `null` instead of 0.
//
// The two feedback counts come from a join on `request_id`, not from a turn-level
// flag, because feedback is per-user and arrives after the turn was recorded.
type AnswerQualityCounts struct {
	Turns            int64 `json:"turns"`
	Answered         int64 `json:"answered"`
	Abstained        int64 `json:"abstained"`
	CitationsMissing int64 `json:"citations_missing"`
	FeedbackAnswered int64 `json:"feedback_answered"`
	NegativeAnswered int64 `json:"negative_answered"`
}

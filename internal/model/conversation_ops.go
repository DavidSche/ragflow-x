package model

import "time"

// ConversationOpsFilter scopes the G4 conversation-operations metadata views.
// It intentionally has no question/answer search field: G4 never reads or
// returns conversation bodies.
type ConversationOpsFilter struct {
	DateFrom  string
	DateTo    string
	AppType   string
	AppID     string
	UserID    string
	Status    string
	DatasetID string
	Session   string
}

// ConversationOpsSummary is the metadata-only KPI block for the conversation
// operations dashboard. Conversation content is never part of this shape.
type ConversationOpsAttributionGaps struct {
	RetrievedComplete    int64 `json:"retrieved_complete"`
	RetrievedPartial     int64 `json:"retrieved_partial"`
	RetrievedUnknown     int64 `json:"retrieved_unknown"`
	CitedComplete        int64 `json:"cited_complete"`
	CitedPartial         int64 `json:"cited_partial"`
	CitedUnknown         int64 `json:"cited_unknown"`
	MissingDatasetEvents int64 `json:"missing_dataset_events"`
}

type ConversationOpsSummary struct {
	TotalTurns          int64   `json:"total_turns"`
	ActiveUsers         int64   `json:"active_users"`
	ActiveSessions      int64   `json:"active_sessions"`
	LegacyOwnerTurns    int64   `json:"legacy_owner_turns"`
	UnassignedTurns     int64   `json:"unassigned_turns"`
	Completed           int64   `json:"completed"`
	NoAnswer            int64   `json:"no_answer"`
	Failed              int64   `json:"failed"`
	WithCitations       int64   `json:"with_citations"`
	TokensIn            int64   `json:"tokens_in"`
	TokensOut           int64   `json:"tokens_out"`
	AvgDurationMs       float64 `json:"avg_duration_ms"`
	AttributionCoverage float64 `json:"attribution_coverage"`
	CitationRate        float64 `json:"citation_rate"`
	NoAnswerRate        float64 `json:"no_answer_rate"`
	FailureRate         float64 `json:"failure_rate"`
	// AttributionGaps reports retrieved/cited completeness buckets and events
	// without a usable dataset set. Partial/unknown rows stay gaps, never a
	// silently underestimated accurate value (DS-25 / G4-01).
	AttributionGaps ConversationOpsAttributionGaps `json:"attribution_gaps"`
}

// ConversationOpsTrendPoint is one UTC day in the conversation volume trend.
type ConversationOpsTrendPoint struct {
	Date           string `json:"date"`
	Turns          int64  `json:"turns"`
	ActiveUsers    int64  `json:"active_users"`
	ActiveSessions int64  `json:"active_sessions"`
	Completed      int64  `json:"completed"`
	NoAnswer       int64  `json:"no_answer"`
	Failed         int64  `json:"failed"`
	TokensIn       int64  `json:"tokens_in"`
	TokensOut      int64  `json:"tokens_out"`
}

// ConversationOpsTopDataset attributes cited turns back to a dataset using
// rgx_citation_reference (the only durable turn→dataset linkage).
type ConversationOpsTopDataset struct {
	TenantID      string    `json:"tenant_id,omitempty"`
	DatasetID     string    `json:"dataset_id"`
	DatasetName   string    `json:"dataset_name"`
	Turns         int64     `json:"turns"`
	Citations     int64     `json:"citations"`
	Documents     int64     `json:"documents"`
	LastCitedAt   time.Time `json:"last_cited_at"`
	DatasetExists bool      `json:"dataset_exists"`
}

// ConversationOpsUser is one actor-attributed user row of the metadata-only
// conversation operations board. Legacy owner rows are excluded entirely.
type ConversationOpsUser struct {
	UserID         string    `json:"user_id"`
	Turns          int64     `json:"turns"`
	ActiveSessions int64     `json:"active_sessions"`
	Completed      int64     `json:"completed"`
	NoAnswer       int64     `json:"no_answer"`
	Failed         int64     `json:"failed"`
	Citations      int64     `json:"citations"`
	TokensIn       int64     `json:"tokens_in"`
	TokensOut      int64     `json:"tokens_out"`
	AvgDurationMs  float64   `json:"avg_duration_ms"`
	LastAt         time.Time `json:"last_at"`
}

// ConversationOpsSession is the metadata-only list row for one conversation
// session. It never carries question or answer snippets.
type ConversationOpsSession struct {
	SessionID            string    `json:"session_id"`
	UserID               string    `json:"user_id"`
	AppType              string    `json:"app_type"`
	AppID                string    `json:"app_id"`
	FirstAt              time.Time `json:"first_at"`
	LastAt               time.Time `json:"last_at"`
	Turns                int64     `json:"turns"`
	Completed            int64     `json:"completed"`
	NoAnswer             int64     `json:"no_answer"`
	Failed               int64     `json:"failed"`
	LegacyOwnerTurns     int64     `json:"legacy_owner_turns"`
	Citations            int64     `json:"citations"`
	TokensIn             int64     `json:"tokens_in"`
	TokensOut            int64     `json:"tokens_out"`
	AvgDurationMs        float64   `json:"avg_duration_ms"`
	RetrievedComplete    int64     `json:"retrieved_complete"`
	RetrievedPartial     int64     `json:"retrieved_partial"`
	RetrievedUnknown     int64     `json:"retrieved_unknown"`
	CitedComplete        int64     `json:"cited_complete"`
	CitedPartial         int64     `json:"cited_partial"`
	CitedUnknown         int64     `json:"cited_unknown"`
	MissingDatasetEvents int64     `json:"missing_dataset_events"`
}

// ConversationOpsTurn is one metadata-only turn row in a session detail view.
type ConversationOpsTurn struct {
	ID                               string    `json:"id"`
	RequestID                        string    `json:"request_id"`
	UserID                           string    `json:"user_id"`
	AttributionSource                string    `json:"attribution_source"`
	AppType                          string    `json:"app_type"`
	AppID                            string    `json:"app_id"`
	Status                           string    `json:"status"`
	CitationsCount                   int       `json:"citations_count"`
	DurationMs                       int64     `json:"duration_ms"`
	TokensIn                         int64     `json:"tokens_in"`
	TokensOut                        int64     `json:"tokens_out"`
	FeedbackRating                   string    `json:"feedback_rating,omitempty"`
	CreatedAt                        time.Time `json:"created_at"`
	RetrievedAttributionCompleteness string    `json:"retrieved_attribution_completeness"`
	CitedAttributionCompleteness     string    `json:"cited_attribution_completeness"`
	HasRetrievedDatasetSet           bool      `json:"has_retrieved_dataset_set"`
}

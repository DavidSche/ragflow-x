package model

import "time"

// Quality operations phase two persistence (doc/develop/432, task TASK-e3-phase2).
// Every aggregate here is append-oriented: batches top up without duplicating a
// request, reports version up without resending a notification, and judge runs
// keep the per-case verdicts as an immutable snapshot of what the judge saw.

const (
	QualitySampleStatusPending = "pending"
	QualitySampleStatusPassed  = "passed"
	QualitySampleStatusIssue   = "issue"

	QualitySampleTierNegative  = "negative_feedback"
	QualitySampleTierAbnormal  = "abnormal_turn"
	QualitySampleTierSensitive = "sensitive_citation"
	QualitySampleTierRandom    = "random"

	SampleAttributionKnowledge  = "knowledge"
	SampleAttributionRetrieval  = "retrieval"
	SampleAttributionGeneration = "generation"

	JudgeRunQueued    = "queued"
	JudgeRunRunning   = "running"
	JudgeRunCompleted = "completed"
	JudgeRunDegraded  = "degraded"
	JudgeRunFailed    = "failed"

	JudgeVerdictPass         = "pass"
	JudgeVerdictFail         = "fail"
	JudgeVerdictUncertain    = "uncertain"
	JudgeVerdictUnverifiable = "unverifiable"

	// JudgeMethodLLMSemanticV1 is the built-in LLM semantic answer judge.
	JudgeMethodLLMSemanticV1 = "llm_semantic_v1"
)

// QualitySampleBatch is one tenant's weekly sampling batch. (tenant_id,
// period_start) is unique: a rerun tops the same batch up to its quota and never
// creates a second batch for the week.
type QualitySampleBatch struct {
	ID           string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID     string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_qsb_tenant_period,priority:1" json:"tenant_id"`
	PeriodStart  string    `gorm:"column:period_start;size:10;not null;uniqueIndex:uk_rgx_qsb_tenant_period,priority:2" json:"period_start"`
	PeriodEnd    string    `gorm:"column:period_end;size:10;not null" json:"period_end"`
	Quota        int       `gorm:"column:quota;not null" json:"quota"`
	SampledCount int       `gorm:"column:sampled_count;not null;default:0" json:"sampled_count"`
	TriggeredBy  string    `gorm:"column:triggered_by;size:32" json:"triggered_by"`
	CreatedBy    string    `gorm:"column:created_by;size:32" json:"created_by"`
	CreatedAt    time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (QualitySampleBatch) TableName() string { return "rgx_quality_sample_batch" }

// QualitySampleItem is one sampled turn. request_id is unique per tenant: a
// turn is never sampled twice, across batches or across reruns.
type QualitySampleItem struct {
	ID             string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID       string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_qsi_tenant_request,priority:1;index" json:"tenant_id"`
	BatchID        string     `gorm:"column:batch_id;size:32;not null;index" json:"batch_id"`
	PeriodStart    string     `gorm:"column:period_start;size:10;not null;index" json:"period_start"`
	RequestID      string     `gorm:"column:request_id;size:64;not null;uniqueIndex:uk_rgx_qsi_tenant_request,priority:2" json:"request_id"`
	EventID        string     `gorm:"column:event_id;size:32;not null" json:"event_id"`
	UserID         string     `gorm:"column:user_id;size:32" json:"user_id"`
	AppType        string     `gorm:"column:app_type;size:16" json:"app_type"`
	AppID          string     `gorm:"column:app_id;size:64" json:"app_id"`
	SessionID      string     `gorm:"column:session_id;size:64" json:"session_id"`
	Question       string     `gorm:"column:question;type:text" json:"question"`
	AnswerExcerpt  string     `gorm:"column:answer_excerpt;size:1024" json:"answer_excerpt"`
	TurnStatus     string     `gorm:"column:turn_status;size:16" json:"turn_status"`
	CitationsCount int        `gorm:"column:citations_count;not null;default:0" json:"citations_count"`
	Tier           string     `gorm:"column:tier;size:32;not null" json:"tier"`
	MaxSensitivity string     `gorm:"column:max_sensitivity;size:16" json:"max_sensitivity"`
	SnapshotID     string     `gorm:"column:snapshot_id;size:32" json:"snapshot_id"`
	AssignedTo     string     `gorm:"column:assigned_to;size:32;index" json:"assigned_to"`
	AssignedBy     string     `gorm:"column:assigned_by;size:32" json:"assigned_by"`
	AssignedAt     *time.Time `gorm:"column:assigned_at" json:"assigned_at"`
	ReviewStatus   string     `gorm:"column:review_status;size:16;not null;default:'pending';index" json:"review_status"`
	Attribution    string     `gorm:"column:attribution;size:16" json:"attribution"`
	ReviewNote     string     `gorm:"column:review_note;size:1024" json:"review_note"`
	ReviewedBy     string     `gorm:"column:reviewed_by;size:32" json:"reviewed_by"`
	ReviewedAt     *time.Time `gorm:"column:reviewed_at" json:"reviewed_at"`
	EvalSetID      string     `gorm:"column:eval_set_id;size:32" json:"eval_set_id"`
	EvalCaseID     string     `gorm:"column:eval_case_id;size:32" json:"eval_case_id"`
	CreatedAt      time.Time  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      time.Time  `gorm:"column:updated_at" json:"updated_at"`

	// ContentRedacted marks a response carrying a policy summary instead of the
	// full sampled question/answer body. It is computed per response and never stored.
	ContentRedacted bool `gorm:"-" json:"content_redacted,omitempty"`
}

func (QualitySampleItem) TableName() string { return "rgx_quality_sample_item" }

// WeeklyQualityReport is one tenant's report for one completed UTC ISO week.
// Content is a JSON document built from the same metrics the quality page
// reads; refreshing bumps Version and UpdatedAt without resending notifications.
type WeeklyQualityReport struct {
	ID          string    `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID    string    `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_qwr_tenant_week,priority:1;index" json:"tenant_id"`
	WeekStart   string    `gorm:"column:week_start;size:10;not null;uniqueIndex:uk_rgx_qwr_tenant_week,priority:2" json:"week_start"`
	WeekEnd     string    `gorm:"column:week_end;size:10;not null" json:"week_end"`
	Version     int       `gorm:"column:version;not null;default:1" json:"version"`
	ContentJSON string    `gorm:"column:content_json;type:text;not null" json:"content"`
	GeneratedBy string    `gorm:"column:generated_by;size:32" json:"generated_by"`
	Trigger     string    `gorm:"column:trigger_source;size:16;not null" json:"trigger"`
	GeneratedAt time.Time `gorm:"column:generated_at;not null" json:"generated_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (WeeklyQualityReport) TableName() string { return "rgx_weekly_quality_report" }

// AnswerJudgeRun is one execution of a calibrated judge protocol over an
// evaluation run's manual actual answers. ResultsJSON preserves every per-case
// verdict; the run is only ever moved from queued/running to a terminal status.
type AnswerJudgeRun struct {
	ID                 string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID           string     `gorm:"column:tenant_id;size:32;not null;uniqueIndex:uk_rgx_ajr_run_protocol_cal,priority:1;index" json:"tenant_id"`
	EvaluationRunID    string     `gorm:"column:evaluation_run_id;size:32;not null;uniqueIndex:uk_rgx_ajr_run_protocol_cal,priority:2;index" json:"evaluation_run_id"`
	ProtocolID         string     `gorm:"column:protocol_id;size:32;not null;uniqueIndex:uk_rgx_ajr_run_protocol_cal,priority:3" json:"protocol_id"`
	CalibrationID      string     `gorm:"column:calibration_id;size:32;not null;default:'';uniqueIndex:uk_rgx_ajr_run_protocol_cal,priority:4" json:"calibration_id"`
	ProtocolVersion    string     `gorm:"column:protocol_version;size:64" json:"protocol_version"`
	CalibrationVersion string     `gorm:"column:calibration_version;size:64" json:"calibration_set_version"`
	EvalSetID          string     `gorm:"column:eval_set_id;size:32" json:"eval_set_id"`
	JudgeMethod        string     `gorm:"column:judge_method;size:32" json:"judge_method"`
	ModelRoute         string     `gorm:"column:model_route;size:128" json:"model_route"`
	ModelVersion       string     `gorm:"column:model_version;size:64" json:"model_version"`
	PromptVersion      string     `gorm:"column:prompt_version;size:64" json:"prompt_version"`
	PromptHash         string     `gorm:"column:prompt_hash;size:64" json:"prompt_hash"`
	Status             string     `gorm:"column:status;size:16;not null;default:'queued';index" json:"status"`
	Total              int        `gorm:"column:total;not null;default:0" json:"total"`
	Passed             int        `gorm:"column:passed;not null;default:0" json:"passed"`
	Failed             int        `gorm:"column:failed;not null;default:0" json:"failed"`
	Uncertain          int        `gorm:"column:uncertain;not null;default:0" json:"uncertain"`
	Unverifiable       int        `gorm:"column:unverifiable;not null;default:0" json:"unverifiable"`
	Accuracy           *float64   `gorm:"column:accuracy" json:"accuracy"`
	Degraded           bool       `gorm:"column:degraded;not null;default:false" json:"degraded"`
	Reason             string     `gorm:"column:reason;size:512" json:"reason"`
	ResultsJSON        string     `gorm:"column:results_json;type:text" json:"results"`
	CreatedBy          string     `gorm:"column:created_by;size:32" json:"created_by"`
	CreatedAt          time.Time  `gorm:"column:created_at" json:"created_at"`
	StartedAt          *time.Time `gorm:"column:started_at" json:"started_at"`
	CompletedAt        *time.Time `gorm:"column:completed_at" json:"completed_at"`
	UpdatedAt          time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (AnswerJudgeRun) TableName() string { return "rgx_answer_judge_run" }

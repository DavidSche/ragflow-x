package model

import "time"

// E3 quality feedback loop persistence (doc/develop/431 §4.4, §6.1).
//
// Protocols are immutable rows: a model or prompt change is a new protocol
// version, never an edit. Calibrations bind one protocol to one human-labelled
// calibration set. A tenant policy selects the active calibration, its
// acceptance threshold and whether retrieval regression is advisory or enforcing.

const (
	BindingStatusBound   = "bound"
	BindingStatusPartial = "partial"
	BindingStatusUnbound = "unbound"

	RetrievalRegressionAdvisory = "advisory"
	RetrievalRegressionEnforce  = "enforce"

	JudgeProtocolActive  = "active"
	JudgeProtocolRetired = "retired"

	JudgeCalibrationValid = "valid"
	JudgeCalibrationStale = "stale"

	QualityCheckPassed    = "passed"
	QualityCheckAdvisory  = "advisory"
	QualityCheckBlocking  = "blocking"
	QualityCheckSkipped   = "skipped"
	QualityCheckWaitHuman = "needs_human"
)

// AnswerJudgeProtocol is one immutable answer-judge protocol version.
type AnswerJudgeProtocol struct {
	ID               string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID         string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	ProtocolVersion  string     `gorm:"column:protocol_version;size:64;not null" json:"protocol_version"`
	JudgeMethod      string     `gorm:"column:judge_method;size:32;not null" json:"judge_method"`
	ModelRoute       string     `gorm:"column:model_route;size:128" json:"model_route"`
	ModelVersion     string     `gorm:"column:model_version;size:64" json:"model_version"`
	PromptVersion    string     `gorm:"column:prompt_version;size:64" json:"prompt_version"`
	PromptHash       string     `gorm:"column:prompt_hash;size:64" json:"prompt_hash"`
	OutputSchemaJSON string     `gorm:"column:output_schema_json;type:text;not null" json:"output_schema_json"`
	AllowedTenantIDs string     `gorm:"column:allowed_tenant_ids;size:512" json:"allowed_tenant_ids"`
	EffectiveAt      time.Time  `gorm:"column:effective_at;not null" json:"effective_at"`
	ReviewDueAt      *time.Time `gorm:"column:review_due_at" json:"review_due_at"`
	ExpiresAt        *time.Time `gorm:"column:expires_at" json:"expires_at"`
	Status           string     `gorm:"column:status;size:16;not null;default:'active'" json:"status"`
	CreatedBy        string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	ApprovedBy       string     `gorm:"column:approved_by;size:32" json:"approved_by"`
	CreatedAt        time.Time  `gorm:"column:created_at" json:"created_at"`
}

func (AnswerJudgeProtocol) TableName() string { return "rgx_answer_judge_protocol" }

// AnswerJudgeCalibration is a human-labelled calibration artifact bound to one
// protocol version. It expires and becomes stale rather than being silently reused.
type AnswerJudgeCalibration struct {
	ID                    string     `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID              string     `gorm:"column:tenant_id;size:32;not null;index" json:"tenant_id"`
	ProtocolID            string     `gorm:"column:protocol_id;size:32;not null;index" json:"protocol_id"`
	CalibrationSetVersion string     `gorm:"column:calibration_set_version;size:64;not null" json:"calibration_set_version"`
	CalibrationSetHash    string     `gorm:"column:calibration_set_hash;size:64;not null" json:"calibration_set_hash"`
	SampleCount           int        `gorm:"column:sample_count;not null" json:"sample_count"`
	Annotators            string     `gorm:"column:annotators;size:512;not null" json:"annotators"`
	AgreementRate         float64    `gorm:"column:agreement_rate;not null" json:"agreement_rate"`
	ConfusionJSON         string     `gorm:"column:confusion_json;type:text;not null" json:"confusion_json"`
	DisagreementsJSON     string     `gorm:"column:disagreements_json;type:text" json:"disagreements_json"`
	CalibratedAt          time.Time  `gorm:"column:calibrated_at;not null" json:"calibrated_at"`
	ReviewDueAt           *time.Time `gorm:"column:review_due_at" json:"review_due_at"`
	Status                string     `gorm:"column:status;size:16;not null;default:'valid'" json:"status"`
	CreatedBy             string     `gorm:"column:created_by;size:32;not null" json:"created_by"`
	CreatedAt             time.Time  `gorm:"column:created_at" json:"created_at"`
}

func (AnswerJudgeCalibration) TableName() string { return "rgx_answer_judge_calibration" }

// TenantEvalJudgePolicy is the tenant's explicit gate configuration. Empty
// calibration id means no calibrated judge is enabled; blocking requires a
// non-empty calibration and an explicitly configured acceptance threshold.
type TenantEvalJudgePolicy struct {
	TenantID                 string    `gorm:"column:tenant_id;primaryKey;size:32" json:"tenant_id"`
	RetrievalRegressionMode  string    `gorm:"column:retrieval_regression_mode;size:16;not null;default:'advisory'" json:"retrieval_regression_mode"`
	AdvisoryAcceptRequired   bool      `gorm:"column:advisory_accept_required;not null;default:true" json:"advisory_accept_required"`
	AnswerJudgeCalibrationID string    `gorm:"column:answer_judge_calibration_id;size:32" json:"answer_judge_calibration_id"`
	AnswerJudgeThreshold     *float64  `gorm:"column:answer_judge_threshold" json:"answer_judge_threshold"`
	AnswerJudgeBlocking      bool      `gorm:"column:answer_judge_blocking;not null;default:false" json:"answer_judge_blocking"`
	UpdatedBy                string    `gorm:"column:updated_by;size:32" json:"updated_by"`
	UpdatedAt                time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (TenantEvalJudgePolicy) TableName() string { return "rgx_tenant_eval_judge_policy" }

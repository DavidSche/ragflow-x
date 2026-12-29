package config

import (
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the root application configuration.
type Config struct {
	Server              Server              `yaml:"server"`
	App                 App                 `yaml:"app"`
	Database            Database            `yaml:"database"`
	RAGFlow             RAGFlow             `yaml:"ragflow"`
	Logging             Logging             `yaml:"logging"`
	Setup               Setup               `yaml:"setup"`
	Gateway             Gateway             `yaml:"gateway"`
	Redis               Redis               `yaml:"redis"`
	Security            Security            `yaml:"security"`
	Observability       Observability       `yaml:"observability"`
	Usage               Usage               `yaml:"usage"`
	Alerting            Alerting            `yaml:"alerting"`
	AuditAnchor         AuditAnchor         `yaml:"audit_anchor"`
	DataScope           DataScope           `yaml:"data_scope"`
	Retention           Retention           `yaml:"retention"`
	Connector           Connector           `yaml:"connector"`
	Approval            Approval            `yaml:"approval"`
	Runtime             Runtime             `yaml:"runtime"`
	FactGuard           FactGuard           `yaml:"fact_guard"`
	KnowledgeOps        KnowledgeOps        `yaml:"knowledge_ops"`
	ConversationRouting ConversationRouting `yaml:"conversation_routing"`
	OIDC                OIDC                `yaml:"oidc"`
	IM                  IM                  `yaml:"im"`
	Docs                Docs                `yaml:"docs"`
}

type Docs struct {
	Enabled bool `yaml:"enabled"`
	// RequireAdmin gates the three doc resources behind a platform administrator.
	// doc/310 §13.1 puts it as a requirement, not an option: "生产环境：额外要求平台
	// 管理员认证与授权". The default is the safe side (true), and a development box
	// opts out explicitly — the plan forbids inferring the policy from the server
	// mode inside route registration, so the switch lives here and only here.
	RequireAdmin bool `yaml:"require_admin"`
}

// OIDC configures an enterprise authorization-code flow. Users are matched to
// accounts already provisioned in RAGFlow-X; identities are never silently
// created from an external claim.
type OIDC struct {
	Enabled              bool     `yaml:"enabled"`
	Issuer               string   `yaml:"issuer"`
	TenantID             string   `yaml:"tenant_id"`
	ClientID             string   `yaml:"client_id"`
	ClientSecret         string   `yaml:"client_secret"`
	RedirectURL          string   `yaml:"redirect_url"`
	AuthURL              string   `yaml:"auth_url"`
	TokenURL             string   `yaml:"token_url"`
	JWKSURL              string   `yaml:"jwks_url"`
	Scopes               []string `yaml:"scopes"`
	AllowedEmailDomains  []string `yaml:"allowed_email_domains"`
	RequireEmailVerified bool     `yaml:"require_email_verified"`
	PostLoginPath        string   `yaml:"post_login_path"`
	HTTPTimeoutSec       int      `yaml:"http_timeout_sec"`
}

// IM configures interactive instant-message channels. The first adapter is
// WeCom; its callback must map to an existing active local user and never
// provisions identities automatically. Feishu and DingTalk follow the same
// contract (doc/125 §2).
type IM struct {
	WeCom    WeCom    `yaml:"wecom"`
	Feishu   Feishu   `yaml:"feishu"`
	DingTalk DingTalk `yaml:"dingtalk"`
}

type WeCom struct {
	Enabled         bool   `yaml:"enabled"`
	CorpID          string `yaml:"corp_id"`
	AgentID         int64  `yaml:"agent_id"`
	Token           string `yaml:"token"`
	EncodingAESKey  string `yaml:"encoding_aes_key"`
	AppSecret       string `yaml:"app_secret"`
	TenantID        string `yaml:"tenant_id"`
	DefaultChatID   string `yaml:"default_chat_id"`
	IdentityIssuer  string `yaml:"identity_issuer"`
	HTTPTimeoutSec  int    `yaml:"http_timeout_sec"`
	MaxMessageRunes int    `yaml:"max_message_runes"`
	APIBaseURL      string `yaml:"api_base_url"`
}

// Feishu configures the Feishu (Lark) custom-app event subscription. The
// callback maps an already-provisioned OidcIdentity (issuer
// "feishu:app:<app_id>" by default) to a local user; identities are never
// provisioned from the channel.
type Feishu struct {
	Enabled           bool   `yaml:"enabled"`
	AppID             string `yaml:"app_id"`
	AppSecret         string `yaml:"app_secret"`
	VerificationToken string `yaml:"verification_token"`
	EncryptKey        string `yaml:"encrypt_key"`
	TenantID          string `yaml:"tenant_id"`
	DefaultChatID     string `yaml:"default_chat_id"`
	IdentityIssuer    string `yaml:"identity_issuer"`
	HTTPTimeoutSec    int    `yaml:"http_timeout_sec"`
	MaxMessageRunes   int    `yaml:"max_message_runes"`
	APIBaseURL        string `yaml:"api_base_url"`
}

// DingTalk configures the DingTalk enterprise-internal robot HTTP callback
// (timestamp + HMAC-SHA256 signature). Identity mapping follows the same
// fail-closed contract as WeCom and Feishu.
type DingTalk struct {
	Enabled         bool   `yaml:"enabled"`
	CorpID          string `yaml:"corp_id"`
	AppKey          string `yaml:"app_key"`
	AppSecret       string `yaml:"app_secret"`
	RobotCode       string `yaml:"robot_code"`
	TenantID        string `yaml:"tenant_id"`
	DefaultChatID   string `yaml:"default_chat_id"`
	IdentityIssuer  string `yaml:"identity_issuer"`
	HTTPTimeoutSec  int    `yaml:"http_timeout_sec"`
	MaxMessageRunes int    `yaml:"max_message_runes"`
	APIBaseURL      string `yaml:"api_base_url"`
}

// Runtime controls cross-instance configuration apply reporting. ReportToken
// authenticates the machine-to-machine report endpoint; HeartbeatTimeoutSec
// marks instances that have stopped reporting as stale.
type Runtime struct {
	ReportToken         string `yaml:"report_token"`
	HeartbeatTimeoutSec int    `yaml:"heartbeat_timeout_sec"`
}

// Logging holds structured logger rotation and retention settings.
//
// OutputPath names the sinks: "both" (default: console + rotating file),
// "stdout" (console only), "file" (rotating file only at FilePath), or a bare
// path (legacy file-only form kept for pre-0.6.1 configs).
type Logging struct {
	Level          string `yaml:"level"`
	Format         string `yaml:"format"`
	OutputPath     string `yaml:"output"`
	FilePath       string `yaml:"file"`
	RotateDaily    bool   `yaml:"rotate_daily"`
	RotationSizeMB int64  `yaml:"max_size_mb"`
	RotationCount  uint   `yaml:"max_backups"`
	RetentionDays  int    `yaml:"retention_days"`
}

// Setup holds first-run configuration persistence settings. Secrets are kept
// out of YAML/deployment config and are stored encrypted at rest by the
// bootstrap wizard.
type Setup struct {
	Enabled         bool   `yaml:"enabled"`
	SecretsFile     string `yaml:"secrets_file"`
	MasterKey       string `yaml:"master_key"`
	RSAKeyPath      string `yaml:"rsa_key_path"`
	AdminUser       string `yaml:"admin_user"`
	AdminPass       string `yaml:"admin_pass"`
	RateLimitPerMin int    `yaml:"rate_limit_per_min"`
	// ConfigFile records the YAML file the process actually read (empty when it
	// fell back to built-in defaults). It is not a configuration key: the setup
	// manager uses it to tell "operator configured nothing" apart from "operator
	// pinned these exact values in a file", which is what decides whether a
	// first boot probes the built-in placeholder database or opens the wizard.
	ConfigFile string `yaml:"-"`
}

// Gateway holds outbound LLM request timeouts. Streaming responses can be
// long-lived, so they use separate timeouts from completed (non-streaming)
// responses.
type Gateway struct {
	NonStreamTimeoutSec    int `yaml:"non_stream_timeout_sec"`
	StreamHeaderTimeoutSec int `yaml:"stream_header_timeout_sec"`
	StreamTimeoutSec       int `yaml:"stream_timeout_sec"`
	MaxConns               int `yaml:"max_conns"`
	RateLimitPerMin        int `yaml:"rate_limit_per_min"`
}

// Redis is an optional distributed rate-limit/cache backend. When disabled,
// the process falls back to in-memory limiting (single instance only).
type Redis struct {
	Enabled  bool   `yaml:"enabled"`
	Addr     string `yaml:"addr"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	PoolSize int    `yaml:"pool_size"`
}

// Server holds HTTP server settings.
type Server struct {
	Port         int    `yaml:"port"`
	Mode         string `yaml:"mode"`
	ReadTimeout  int    `yaml:"read_timeout"`
	WriteTimeout int    `yaml:"write_timeout"`
}

// Security holds CORS and HTTP security-header settings. By default CORS is
// disabled (same-origin only) and hardened response headers are applied.
type Security struct {
	// CORS. Empty AllowedOrigins disables cross-origin CORS entirely.
	AllowedOrigins   []string `yaml:"allowed_origins"`
	AllowedMethods   []string `yaml:"allowed_methods"`
	AllowedHeaders   []string `yaml:"allowed_headers"`
	AllowCredentials bool     `yaml:"allow_credentials"`
	MaxAgeSec        int      `yaml:"max_age_sec"`
	// Security headers.
	HSTSEnabled           bool   `yaml:"hsts_enabled"`
	HSTSMaxAgeSec         int    `yaml:"hsts_max_age_sec"`
	HSTSIncludeSubdomains bool   `yaml:"hsts_include_subdomains"`
	ContentSecurityPolicy string `yaml:"content_security_policy"`
	FrameOptions          string `yaml:"frame_options"`
	MaxRequestBytes       int64  `yaml:"max_request_bytes"`
	// MaxUploadBytes is the document upload ceiling. It is deliberately separate
	// from MaxRequestBytes: the request-body cap exists to keep JSON endpoints
	// cheap, and reusing it for uploads is what made a 30 MiB file answer
	// "file is required" (doc/350 §3). The body limit for the upload route is
	// this value plus multipart overhead; every other route keeps
	// MaxRequestBytes.
	MaxUploadBytes              int64 `yaml:"max_upload_bytes"`
	AllowPrivateProviderBaseURL bool  `yaml:"allow_private_provider_base_url"`
}

// Observability controls Prometheus metrics and OpenTelemetry tracing. Metrics
// are on by default; tracing is opt-in and requires an OTLP collector endpoint.
type Observability struct {
	MetricsEnabled    bool     `yaml:"metrics_enabled"`
	MetricsPath       string   `yaml:"metrics_path"`
	MetricsNamespace  string   `yaml:"metrics_namespace"`
	MetricsToken      string   `yaml:"metrics_token"`
	MetricsAllowCIDRs []string `yaml:"metrics_allow_cidrs"`
	// MetricsRefreshSec is how often the service re-reads the database to republish the
	// gauges it cannot know from memory: change-event queue depth, oldest waiting event,
	// and the three freshness dimensions (doc/306 P0a/P0b, doc/develop/347). Zero or
	// negative disables the refresher, and the gauges then simply never appear — which is
	// why the runbook's alerts are written against `absent()` as well as a threshold.
	MetricsRefreshSec int     `yaml:"metrics_refresh_sec"`
	TracingEnabled    bool    `yaml:"tracing_enabled"`
	OTLPEndpoint      string  `yaml:"otel_endpoint"`
	ServiceName       string  `yaml:"service_name"`
	SampleRatio       float64 `yaml:"sample_ratio"`
	// TraceUIURLTemplate is the deep-link template into the tracing UI
	// (Grafana Tempo / Jaeger, doc/104 §15). Placeholders {trace_id} and
	// {span_id} are substituted before the pointer is persisted; empty
	// disables link generation so evidence only carries raw ids.
	TraceUIURLTemplate string `yaml:"otel_trace_ui_url_template"`
}

// Usage controls usage-cost attribution. Estimated cost is derived from
// metered tokens at report time and is a governance metric, not financial
// settlement data.
type Usage struct {
	CostPer1KTokens float64 `yaml:"cost_per_1k_tokens"`
	Currency        string  `yaml:"currency"`
}

// Alerting configures outbound alert notifications (webhook for now).
type Alerting struct {
	Enabled                     bool      `yaml:"enabled"`
	Webhooks                    []Webhook `yaml:"webhooks"`
	Email                       Email     `yaml:"email"`
	ThrottleSec                 int       `yaml:"throttle_sec"`
	CompensationIntervalSec     int       `yaml:"compensation_interval_sec"`
	CompensationMaxAttempts     int       `yaml:"compensation_max_attempts"`
	CompensationInitialDelaySec int       `yaml:"compensation_initial_delay_sec"`
	CompensationMaxDelaySec     int       `yaml:"compensation_max_delay_sec"`
	CompensationLeaseSec        int       `yaml:"compensation_lease_sec"`
	CompensationJitterPercent   int       `yaml:"compensation_jitter_percent"`
}

const (
	DefaultWebhookTimeoutSec       = 5
	DefaultWebhookMaxAttempts      = 3
	DefaultWebhookBackoffInitialMs = 250
	DefaultWebhookBackoffMaxMs     = 2000
)

// Webhook is a single outbound alert endpoint (optionally HMAC-signed).
type Webhook struct {
	Name             string `yaml:"name"`
	Type             string `yaml:"type"`
	URL              string `yaml:"url"`
	Secret           string `yaml:"secret"`
	Enabled          bool   `yaml:"enabled"`
	TimeoutSec       int    `yaml:"timeout_sec"`
	MaxAttempts      int    `yaml:"max_attempts"`
	BackoffInitialMs int    `yaml:"backoff_initial_ms"`
	BackoffMaxMs     int    `yaml:"backoff_max_ms"`
}

// Email is the first SMTP channel for approval, alerting and governance
// events. The configured host must expose STARTTLS on the selected port.
type Email struct {
	Enabled          bool   `yaml:"enabled"`
	Host             string `yaml:"host"`
	Port             int    `yaml:"port"`
	Username         string `yaml:"username"`
	Password         string `yaml:"password"`
	From             string `yaml:"from"`
	To               string `yaml:"to"`
	TimeoutSec       int    `yaml:"timeout_sec"`
	MaxAttempts      int    `yaml:"max_attempts"`
	BackoffInitialMs int    `yaml:"backoff_initial_ms"`
	BackoffMaxMs     int    `yaml:"backoff_max_ms"`
}

// Retention configures the automatic expiry of operational data (A5 data
// retention policy; doc/07 §7 / doc/33 Sprint P1-2). Each class has its own
// TTL in days so operators can, for example, keep audit longer than usage
// detail. Disabled (default) performs no deletion, and toggling it off stops
// further purges ("配置启停可控"). Purging is ledged in the audit log with the
// per-class deleted counts, and the audit hash chain is re-anchored after an
// audit purge so the surviving chain stays verifiable.
type Retention struct {
	Enabled      bool `yaml:"enabled"`
	AuditDays    int  `yaml:"audit_days"`
	UsageDays    int  `yaml:"usage_days"`
	FeedbackDays int  `yaml:"feedback_days"`
	JobDays      int  `yaml:"job_days"`

	// IntervalSec is how often the retention janitor runs. Non-positive values
	// fall back to a 24h cadence.
	IntervalSec int `yaml:"interval_sec"`

	// Report-class TTLs (doc/288 §7.6 / D3). They are separated from the four
	// classes above because a compliance report and the evidence it cites must
	// outlive the operational ledgers: the report class has its own clock and
	// its own subject (rgx_report / evidence snapshot / downloadable artifact /
	// job event stream).
	//
	// The effective TTL of a row is frozen into that row's expires_at when the
	// row is created, so editing these values only affects rows created after
	// the change: the janitor never recomputes a TTL, never resurrects an
	// expired row, and a soft delete (cleanup_hold_until) never extends it.
	ReportDays int `yaml:"report_days"`
	// ReportEvidenceDays is the retention of the frozen evidence snapshot. The
	// value actually used is max(report_days, report_evidence_days): evidence
	// must never disappear before the report that cites it.
	ReportEvidenceDays int `yaml:"report_evidence_days"`
	// ReportArtifactDays is the retention of downloadable artifacts (files are
	// removed first; the export row and its download audit stay on the report
	// clock).
	ReportArtifactDays int `yaml:"report_artifact_days"`
	// ReportEventDays is the retention of the report job event stream
	// (rgx_report_job_event), the cheapest class to lose.
	ReportEventDays int `yaml:"report_event_days"`
	// ReportCleanupHoldDays is the recovery grace period after a soft delete.
	// It is not an extension of the TTL: the row's expires_at is untouched and
	// only cleanup_hold_until is written.
	ReportCleanupHoldDays int `yaml:"report_cleanup_hold_days"`
}

// EffectiveReportEvidenceTTL is the evidence-snapshot TTL the janitor uses.
// Evidence is cited by the report, so it may never expire earlier than the
// report itself (doc/288 §7.6); a shorter report_evidence_days is therefore
// widened to report_days instead of being silently honoured.
func (r Retention) EffectiveReportEvidenceTTL() int {
	if r.ReportEvidenceDays > r.ReportDays {
		return r.ReportEvidenceDays
	}
	return r.ReportDays
}

// Connector tunes the data-source connector runtime (doc/225 §6.2). Values are
// safe defaults for a single-node deployment; multi-replica deployments should
// keep max_concurrent small because the limiter is process-local.
type Connector struct {
	MaxConcurrent int `yaml:"max_concurrent"`
	RunTimeoutSec int `yaml:"run_timeout_sec"`
	RetentionDays int `yaml:"retention_days"`
	PreviewLimit  int `yaml:"preview_limit"`
	MaxObjectMB   int `yaml:"max_object_mb"`

	// SnapshotRetention* bound `rgx_source_snapshot` (doc/409 T26). The table keeps
	// one row per table per scan; without a prune it grows with the number of runs
	// forever, and the only reader ("was the last scan complete?") never looks past
	// the newest rows. Keep is per (binding, object) — see
	// model.ConnectorSnapshotRetentionDefaultKeep for why the binding alone is not
	// the right group.
	SnapshotRetentionDays int `yaml:"snapshot_retention_days"`
	SnapshotRetentionKeep int `yaml:"snapshot_retention_keep"`

	// Table-mapping probes (doc/410 §7.2, §8.8). Saving a mapping runs two probes
	// whose cost depends on the table: below `table_probe_full_scan_max_rows` the
	// whole table is read so uniqueness can be *proven*, above it a bounded sample
	// is read and the verdict says `sampled`. `table_probe_sample_rows` is that
	// bound, and `table_probe_timeout_ms` caps one table's probe — a timeout is
	// reported as `not_checked` rather than failing the save, because the run-time
	// guards (§7.5) still hold.
	TableProbeTimeoutMs       int `yaml:"table_probe_timeout_ms"`
	TableProbeFullScanMaxRows int `yaml:"table_probe_full_scan_max_rows"`
	TableProbeSampleRows      int `yaml:"table_probe_sample_rows"`

	// MaxDocsPerRun is one run's upload budget (doc/410 §5.6). It counts documents
	// this run actually published — a re-publish after a key change included — and
	// not the rows it read: a table of ten million rows that changed nothing costs
	// nothing, while a table whose every row is new costs its own size. When the
	// budget runs out the tables that did not start are marked `deferred` and the run
	// `partial`, so "we scanned a third of the database" is a reading rather than a
	// silence. One table is never cut in half: a run resumes at table boundaries.
	MaxDocsPerRun int `yaml:"max_docs_per_run"`

	// MaxParallelTables is how many tables of one connector a run scans at the same
	// time (doc/410 §5.7). The default is 1 — the serial behavior every release so
	// far has been verified with — because parallelism multiplies a connector's load
	// on the source pool and on the parse queue, and that is a decision about one
	// database, not a global default. Each table keeps its own provider instance, its
	// own completeness proof and its own cursor slice, so widening this changes how
	// fast a run reaches the end, not what a run is allowed to conclude.
	MaxParallelTables int `yaml:"max_parallel_tables"`

	// Change-event queue (doc/306 P0b, doc/340 S6). It lives here because the connector
	// scan is the only writer of change events today: the knobs tune how fast a scan's
	// outcome becomes a settled event, so an operator changing one is already in this
	// block. When P1a adds publishers that are not connectors, the block moves; splitting
	// it now would give every deployment two places to look for one pipeline.
	//
	// ChangeEventIntervalSec is the worker's cadence. ChangeEventLeaseSec is how long a
	// claim excludes other Workers — it must exceed the interval, or each pass would take
	// the event back from itself and burn the retry budget on a Worker that is fine.
	// ChangeEventReconcileSec is the read-only sweep's cadence; hours, not seconds,
	// because it answers a question about drift and drift is not an emergency.
	ChangeEventIntervalSec  int `yaml:"change_event_interval_sec"`
	ChangeEventLeaseSec     int `yaml:"change_event_lease_sec"`
	ChangeEventReconcileSec int `yaml:"change_event_reconcile_sec"`
}

type Approval struct {
	Enabled               bool             `yaml:"enabled"`
	DefaultExpireHours    int              `yaml:"default_expire_hours"`
	ExecutionMaxRetries   int              `yaml:"execution_max_retries"`
	ExpireScanIntervalSec int              `yaml:"expire_scan_interval_sec"`
	ReminderBeforeHours   int              `yaml:"reminder_before_hours"`
	RetentionDays         int              `yaml:"retention_days"`
	PolicyCacheTTLSec     int              `yaml:"policy_cache_ttl_sec"`
	NotifyWebhook         string           `yaml:"notify_webhook"`
	NotifyWebhookSecret   string           `yaml:"notify_webhook_secret"`
	Policies              []ApprovalPolicy `yaml:"policies"`
}

// AuditAnchor configures periodic immutable snapshots of each tenant's audit
// hash-chain tail. Anchors make deletion or tampering of local audit rows
// detectable even after retention purges.
type AuditAnchor struct {
	Enabled     bool `yaml:"enabled"`
	IntervalSec int  `yaml:"interval_sec"`
	// ExportDir is a local path backed by WORM/object storage. One immutable
	// JSON file is written per anchor; empty disables external copy.
	ExportDir string `yaml:"export_dir"`
}

// DataScope configures the DS-32 assistant-relation verification lifecycle and
// the DS-26/DS-31 expired-grant cleanup cadence. RelationMaxVerifySec caps how
// long live verification is trusted; the reconcile job re-reads upstream before
// that cap and fails closed when RAGFlow cannot be read or parsed. The fact
// cleanup job removes expired grant rows and writes one audit event per purge;
// evaluation already rejects expired grants before cleanup runs.
type DataScope struct {
	RelationReconcileEnabled     bool `yaml:"relation_reconcile_enabled"`
	RelationReconcileIntervalSec int  `yaml:"relation_reconcile_interval_sec"`
	RelationMaxVerifySec         int  `yaml:"relation_max_verify_sec"`
	FactCleanupEnabled           bool `yaml:"fact_cleanup_enabled"`
	FactCleanupIntervalSec       int  `yaml:"fact_cleanup_interval_sec"`
}

type ConversationRouting struct {
	Mode                string      `yaml:"mode"`
	ConfidenceThreshold float64     `yaml:"confidence_threshold"`
	ConfidenceMargin    float64     `yaml:"confidence_margin"`
	MinimumCandidates   int         `yaml:"minimum_candidates"`
	ReadinessThreshold  float64     `yaml:"readiness_threshold"`
	TotalTimeoutMs      int         `yaml:"total_timeout_ms"`
	CatalogTTLSec       int         `yaml:"catalog_ttl_sec"`
	CandidateLimit      int         `yaml:"candidate_limit"`
	ResponseTopK        int         `yaml:"response_top_k"`
	Rerank              RouteRerank `yaml:"rerank"`
	Gate                RouteGate   `yaml:"gate"`
}

type RouteGate struct {
	Pilot      RouteEvidenceThreshold `yaml:"pilot"`
	Production RouteEvidenceThreshold `yaml:"production"`
}

type RouteEvidenceThreshold struct {
	MinHighConfidence        int     `yaml:"min_high_confidence_samples"`
	MinWilsonLower           float64 `yaml:"min_wilson_95_lower_bound"`
	MaxECE                   float64 `yaml:"max_ece"`
	MinCandidateRecall       float64 `yaml:"min_candidate_recall"`
	MaxNoMatchRate           float64 `yaml:"max_no_match_rate"`
	MaxWrongRouteRate        float64 `yaml:"max_wrong_route_rate"`
	MaxAbstainRate           float64 `yaml:"max_abstain_rate"`
	MaxRouteP95Ms            int64   `yaml:"max_route_p95_ms"`
	MaxRouteCost             float64 `yaml:"max_route_cost"`
	MaxWrongExecutionCount   int     `yaml:"max_wrong_execution_count"`
	MaxAutoExecuteWrongCount int     `yaml:"max_auto_execute_wrong_count"`
}

type RouteRerank struct {
	Enabled               bool    `yaml:"enabled"`
	ProviderName          string  `yaml:"provider_name"`
	InstanceName          string  `yaml:"instance_name"`
	ModelName             string  `yaml:"model_name"`
	TimeoutMs             int     `yaml:"timeout_ms"`
	TopK                  int     `yaml:"top_k"`
	MinBaseScore          float64 `yaml:"min_base_score"`
	DistributionValidated bool    `yaml:"distribution_validated"`
}

type ApprovalPolicy struct {
	TenantID    string     `yaml:"tenant_id"`
	ObjectType  string     `yaml:"object_type"`
	Action      string     `yaml:"action"`
	Enabled     bool       `yaml:"enabled"`
	Priority    int        `yaml:"priority"`
	Conditions  string     `yaml:"conditions"`
	ExpireHours int        `yaml:"expire_hours"`
	Steps       []StepSpec `yaml:"steps"`
}

type StepSpec struct {
	StepNo            int            `yaml:"step_no"`
	Name              string         `yaml:"name"`
	ApproverType      string         `yaml:"approver_type"`
	ApproverValue     string         `yaml:"approver_value"`
	ExpireHours       int            `yaml:"expire_hours"`
	ApprovalMode      string         `yaml:"approval_mode"`
	Approvers         []ApproverSpec `yaml:"approvers"`
	RequiredApprovals int            `yaml:"required_approvals"`
}

type ApproverSpec struct {
	Type  string `yaml:"type"`
	Value string `yaml:"value"`
}

// App holds application-level settings.
type App struct {
	Name               string `yaml:"name"`
	Environment        string `yaml:"environment"`
	JWTSecret          string `yaml:"jwt_secret"`
	JWTExpireHours     int    `yaml:"jwt_expire_hours"`
	RefreshExpireHours int    `yaml:"refresh_expire_hours"`
	LogLevel           string `yaml:"log_level"`
	RequestIDHeader    string `yaml:"request_id_header"`
	EncryptionKey      string `yaml:"encryption_key"`
	DataDir            string `yaml:"data_dir"`
	// ScenarioPackSigningKey* sign exported scenario packs (doc/276 §8.7). An
	// empty key means exports are unsigned: the import path tolerates that, but a
	// present-and-invalid signature is always rejected as tampering.
	ScenarioPackSigningKeyID string `yaml:"scenario_pack_signing_key_id"`
	ScenarioPackSigningKey   string `yaml:"scenario_pack_signing_key"`
}

// FactGuard controls answer claim enforcement. Off is valid only for
// development or test deployments.
type FactGuard struct {
	Mode string `yaml:"mode"`
}

// KnowledgeOps tunes the honesty discipline (report §13.2 P0-B): a structured
// answerability claim per chat turn that flags evidence-starved or self-abstained
// answers without rewriting the engine's wording, plus citation convergence
// (same-document dedup and per-document cap). These are governance knobs, not
// retrieval thresholds - the engine's own similarity gate stays authoritative.
type KnowledgeOps struct {
	// AnswerabilityEnabled toggles claim evaluation for chat turns. Off is only
	// for development or test deployments; on by default.
	AnswerabilityEnabled bool `yaml:"answerability_enabled"`
	// NoEvidenceSimilarity is the top citation similarity below which an answer
	// is flagged low_similarity (evidence-weak) in its claim. It only annotates;
	// it never rewrites the engine answer (report §13.2.3 invitations stay out
	// of the generation path).
	NoEvidenceSimilarity float64 `yaml:"no_evidence_similarity"`
	// MaxCitationsPerDocument converges citations per evidence document. Claims
	// report distinct documents; the cap bounds how many chunks of the same
	// source ride into the same-document set (report §13.2 ② 引文按需收敛).
	MaxCitationsPerDocument int `yaml:"max_citations_per_document"`
	// AbstainRateWarn is the no-answer (ABS) rate above which the operations
	// board flags the window as unhealthy. 0 disables the flag (P2 ops levers).
	AbstainRateWarn float64 `yaml:"abstain_rate_warn"`
	// CitationRateBaseline is the citation-cover rate (with_citations / turns)
	// below which the board flags a thin-evidence window. 0 disables (P2).
	CitationRateBaseline float64 `yaml:"citation_rate_baseline"`
	// TopSimilarityFloor is the average top retrieval similarity below which
	// the board flags weak retrieval (evidence that never rises above noise).
	// 0 disables (P2 ops levers).
	TopSimilarityFloor float64 `yaml:"top_similarity_floor"`
}

// Database holds the operational store settings.
type Database struct {
	Driver             string `yaml:"driver"`
	Host               string `yaml:"host"`
	Port               int    `yaml:"port"`
	User               string `yaml:"user"`
	Password           string `yaml:"password"`
	Name               string `yaml:"name"`
	SSLMode            string `yaml:"sslmode"`
	DSN                string `yaml:"dsn"`
	MigrationUser      string `yaml:"migration_user"`
	MigrationPassword  string `yaml:"migration_password"`
	EnforcePrivileges  bool   `yaml:"enforce_runtime_privileges"`
	MaxOpenConns       int    `yaml:"max_open_conns"`
	MaxIdleConns       int    `yaml:"max_idle_conns"`
	ConnMaxLifetimeSec int    `yaml:"conn_max_lifetime_sec"`
	ConnMaxIdleTimeSec int    `yaml:"conn_max_idle_time_sec"`
}

// RAGFlow holds the engine integration settings.
type RAGFlow struct {
	Provider        string `yaml:"provider"`
	BaseURL         string `yaml:"base_url"`
	APIKey          string `yaml:"api_key"`
	Timeout         int    `yaml:"timeout"`
	MaxConns        int    `yaml:"max_conns"`
	AutoRegister    bool   `yaml:"auto_register"`
	TaskPollSeconds int    `yaml:"task_poll_seconds"`
	RetryMaxRetries int    `yaml:"retry_max_retries"`
	RetryBackoffMs  int    `yaml:"retry_backoff_ms"`
}

// Load reads configuration from a YAML file path and applies environment
// variable overrides. Returns a default config when no file path is given.
func Load(path string) (*Config, error) {
	cfg := defaults()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
	}
	applyEnv(cfg)
	return cfg, nil
}

// Defaults returns the shipped configuration before any file or env override. It
// exists so tests can assert the policy a deployment gets when it configures
// nothing, without reading a yaml file.
func Defaults() *Config { return defaults() }

func defaults() *Config {
	return &Config{
		// read_timeout is an absolute deadline for the whole request, body
		// included (doc/350 §3): at 30s it killed a 30 MiB upload over a normal
		// link, and the browser only saw a reset connection — the field log shows
		// the user being told to check the network. It is now long enough for a
		// 100 MiB upload on a slow link, and the header phase stays tight
		// (ReadHeaderTimeout in cmd/server) so raising it does not invite slowloris.
		Server: Server{Port: 9191, Mode: "debug", ReadTimeout: 600, WriteTimeout: 600},
		// No hardcoded encryption key: it must come from RGX_ENCRYPTION_KEY or
		// the first-run wizard, otherwise service.New falls back to an
		// ephemeral random key (stored API keys won't survive restart).
		App: App{Name: "ragflow-x", Environment: "development", JWTExpireHours: 1, RefreshExpireHours: 168, LogLevel: "info", RequestIDHeader: "X-Request-Id", EncryptionKey: "", DataDir: "./data"},
		Database: Database{
			Driver: "postgres", Host: "localhost", Port: 5432,
			User: "ragflow_x", Password: "change-me", Name: "ragflow_x", SSLMode: "disable",
			// No DSN by default. There used to be a sqlite file here, next to
			// driver: postgres — which is *why* the postgres branch never read the field:
			// a default that is wrong for the default driver can only be ignored. dsn.go
			// keeps accepting the old value, because config files on disk still carry it.
			DSN: "",
		},
		// The RAGFlow engine address is deployment-specific and must be provided
		// explicitly (config file or RGX_RAGFLOW_BASE_URL); defaulting to the
		// loopback placeholder keeps internal network topology out of the
		// committed source (doc/118 F-08).
		RAGFlow: RAGFlow{Provider: "http", BaseURL: "http://127.0.0.1:8001", Timeout: 30, MaxConns: 20, AutoRegister: true, TaskPollSeconds: 15, RetryMaxRetries: 3, RetryBackoffMs: 100},
		Logging: Logging{Level: "info", Format: "json", OutputPath: "both", FilePath: "./logs/ragflow-x.log", RotateDaily: true, RotationCount: 7},
		Setup:   Setup{Enabled: true, SecretsFile: "./config/runtime.secrets.json", RSAKeyPath: "./config/rsa_setup.pem", RateLimitPerMin: 10},
		Gateway: Gateway{NonStreamTimeoutSec: 120, StreamHeaderTimeoutSec: 30, StreamTimeoutSec: 0, MaxConns: 20, RateLimitPerMin: 120},
		Redis:   Redis{Addr: "localhost:6379", DB: 0, PoolSize: 10},
		Security: Security{
			AllowedMethods: []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"},
			// `Idempotency-Key` is a contract header, not a preference: the gateway
			// retry ledger reads it on all three routes, and a browser cannot send a
			// header the preflight does not allow (doc/301 §5.10 GW-1c). Keep this list
			// in sync with middleware.ContractHeaders — this default is what a fresh
			// install (and the settings snapshot) starts from.
			AllowedHeaders:        []string{"Content-Type", "Authorization", "X-Request-Id", "Idempotency-Key", "X-Agent-Run-ID"},
			AllowCredentials:      true,
			MaxAgeSec:             600,
			HSTSMaxAgeSec:         31536000,
			HSTSIncludeSubdomains: true,
			// Functional same-origin policy for the embedded SPA. The all-blocking
			// default-src 'none' makes the shipped web UI a blank page (it blocks the
			// app's own scripts/stylesheets/fonts). data:/blob: are required for
			// inline SVG icons and generated font/favicon payloads the UI loads.
			// style-src allows inline so CSS-in-JS (Radix/react-remove-scroll,
			// sonner, mermaid) can inject <style> tags at runtime; these carry no
			// code-execution risk and cannot be hashed (dynamic content) or nonced
			// (mermaid ignores nonces). script-src stays strict ('self', no
			// inline/eval) so script execution remains locked down.
			ContentSecurityPolicy:       "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'",
			FrameOptions:                "DENY",
			MaxRequestBytes:             25 << 20,
			MaxUploadBytes:              100 << 20,
			AllowPrivateProviderBaseURL: false,
		},
		Observability: Observability{
			MetricsEnabled:    true,
			MetricsPath:       "/metrics",
			MetricsNamespace:  "ragflow_x",
			MetricsRefreshSec: 300,
			ServiceName:       "ragflow-x",
			SampleRatio:       1.0,
		},
		Usage: Usage{
			CostPer1KTokens: 0.0002,
			Currency:        "CNY",
		},
		Alerting: Alerting{
			Enabled: true, ThrottleSec: 60,
			CompensationIntervalSec: 60, CompensationMaxAttempts: 12,
			CompensationInitialDelaySec: 30, CompensationMaxDelaySec: 3600,
			CompensationLeaseSec: 300, CompensationJitterPercent: 20,
		},
		AuditAnchor: AuditAnchor{
			Enabled:     false,
			IntervalSec: 3600,
			ExportDir:   "",
		},
		DataScope: DataScope{
			RelationReconcileEnabled:     true,
			RelationReconcileIntervalSec: 3600,
			RelationMaxVerifySec:         30 * 24 * 3600,
			FactCleanupEnabled:           true,
			FactCleanupIntervalSec:       3600,
		},
		Retention: Retention{
			Enabled: false, AuditDays: 365, UsageDays: 180, FeedbackDays: 180, JobDays: 90, IntervalSec: 86400,
			ReportDays: 90, ReportEvidenceDays: 90, ReportArtifactDays: 30, ReportEventDays: 7, ReportCleanupHoldDays: 7,
		},
		Connector: Connector{
			MaxConcurrent: 3, RunTimeoutSec: 1800, RetentionDays: 90, PreviewLimit: 20, MaxObjectMB: 25,
			SnapshotRetentionDays: 30, SnapshotRetentionKeep: 20,
			ChangeEventIntervalSec: 15, ChangeEventLeaseSec: 90, ChangeEventReconcileSec: 3600,
			TableProbeTimeoutMs: 5000, TableProbeFullScanMaxRows: 50000, TableProbeSampleRows: 50000,
			MaxDocsPerRun:     50000,
			MaxParallelTables: 1,
		},
		Approval:     Approval{DefaultExpireHours: 72, ExecutionMaxRetries: 3, ExpireScanIntervalSec: 3600, RetentionDays: 365, PolicyCacheTTLSec: 30},
		Runtime:      Runtime{ReportToken: "", HeartbeatTimeoutSec: 60},
		FactGuard:    FactGuard{Mode: "warn"},
		KnowledgeOps: KnowledgeOps{AnswerabilityEnabled: true, NoEvidenceSimilarity: 0.30, MaxCitationsPerDocument: 3, AbstainRateWarn: 0.24, CitationRateBaseline: 0.70, TopSimilarityFloor: 0.35},
		OIDC:         OIDC{RequireEmailVerified: true},
		Docs:         Docs{Enabled: false, RequireAdmin: true},
		IM:           IM{WeCom: WeCom{HTTPTimeoutSec: 10, MaxMessageRunes: 2000}, Feishu: Feishu{HTTPTimeoutSec: 10, MaxMessageRunes: 2000}, DingTalk: DingTalk{HTTPTimeoutSec: 10, MaxMessageRunes: 2000}},
		ConversationRouting: ConversationRouting{
			Mode: "recommend_only", ConfidenceThreshold: 0.86, ConfidenceMargin: 0.12,
			MinimumCandidates: 2, ReadinessThreshold: 0.80, TotalTimeoutMs: 1500, CatalogTTLSec: 300,
			CandidateLimit: 5, ResponseTopK: 3,
			Rerank: RouteRerank{TimeoutMs: 1200, TopK: 5, MinBaseScore: 0.05},
			Gate: RouteGate{
				Pilot: RouteEvidenceThreshold{
					MinHighConfidence: 24, MinWilsonLower: 0.85, MaxECE: 0.07,
					MinCandidateRecall: 0.90, MaxNoMatchRate: 0.10, MaxWrongRouteRate: 0.02,
					MaxAbstainRate: 0.20, MaxRouteP95Ms: 1500, MaxRouteCost: 0.01,
				},
				Production: RouteEvidenceThreshold{
					MinHighConfidence: 24, MinWilsonLower: 0.99, MaxECE: 0.05,
					MinCandidateRecall: 0.95, MaxNoMatchRate: 0.05, MaxWrongRouteRate: 0.01,
					MaxAbstainRate: 0.15, MaxRouteP95Ms: 1200, MaxRouteCost: 0.01,
				},
			},
		},
	}
}

func applyEnv(cfg *Config) {
	setInt(&cfg.Server.Port, "RGX_PORT")
	setStr(&cfg.Server.Mode, "RGX_MODE")
	setStr(&cfg.App.JWTSecret, "RGX_JWT_SECRET")
	setStr(&cfg.App.Environment, "RGX_ENVIRONMENT")
	setStr(&cfg.App.EncryptionKey, "RGX_ENCRYPTION_KEY")
	setStr(&cfg.App.ScenarioPackSigningKeyID, "RGX_SCENARIO_PACK_SIGNING_KEY_ID")
	setStr(&cfg.App.ScenarioPackSigningKey, "RGX_SCENARIO_PACK_SIGNING_KEY")
	setInt(&cfg.App.RefreshExpireHours, "RGX_REFRESH_EXPIRE_HOURS")
	setStr(&cfg.App.DataDir, "RGX_DATA_DIR")
	setStr(&cfg.Database.Driver, "RGX_DB_DRIVER")
	setStr(&cfg.Database.DSN, "RGX_DB_DSN")
	setStr(&cfg.Database.Host, "RGX_DB_HOST")
	setInt(&cfg.Database.Port, "RGX_DB_PORT")
	setStr(&cfg.Database.User, "RGX_DB_USER")
	setStr(&cfg.Database.Password, "RGX_DB_PASSWORD")
	setStr(&cfg.Database.Name, "RGX_DB_NAME")
	setStr(&cfg.Database.MigrationUser, "RGX_DB_MIGRATION_USER")
	setStr(&cfg.Database.MigrationPassword, "RGX_DB_MIGRATION_PASSWORD")
	setBool(&cfg.Database.EnforcePrivileges, "RGX_DB_ENFORCE_RUNTIME_PRIVILEGES")
	setInt(&cfg.Database.MaxOpenConns, "RGX_DB_MAX_OPEN_CONNS")
	setInt(&cfg.Database.MaxIdleConns, "RGX_DB_MAX_IDLE_CONNS")
	setInt(&cfg.Database.ConnMaxLifetimeSec, "RGX_DB_CONN_MAX_LIFETIME_SEC")
	setInt(&cfg.Database.ConnMaxIdleTimeSec, "RGX_DB_CONN_MAX_IDLE_TIME_SEC")
	setStr(&cfg.RAGFlow.Provider, "RGX_RAGFLOW_PROVIDER")
	setStr(&cfg.RAGFlow.BaseURL, "RGX_RAGFLOW_BASE_URL")
	setStr(&cfg.RAGFlow.APIKey, "RGX_RAGFLOW_API_KEY")
	setBool(&cfg.RAGFlow.AutoRegister, "RGX_RAGFLOW_AUTO_REGISTER")
	setInt(&cfg.RAGFlow.TaskPollSeconds, "RGX_RAGFLOW_TASK_POLL_SECONDS")
	setInt(&cfg.RAGFlow.Timeout, "RGX_RAGFLOW_TIMEOUT")
	setInt(&cfg.RAGFlow.MaxConns, "RGX_RAGFLOW_MAX_CONNS")
	setInt(&cfg.RAGFlow.RetryMaxRetries, "RGX_RAGFLOW_RETRY_MAX_RETRIES")
	setInt(&cfg.RAGFlow.RetryBackoffMs, "RGX_RAGFLOW_RETRY_BACKOFF_MS")
	setInt(&cfg.Gateway.NonStreamTimeoutSec, "RGX_GATEWAY_NON_STREAM_TIMEOUT")
	setInt(&cfg.Gateway.StreamHeaderTimeoutSec, "RGX_GATEWAY_STREAM_HEADER_TIMEOUT")
	setInt(&cfg.Gateway.StreamTimeoutSec, "RGX_GATEWAY_STREAM_TIMEOUT")
	setInt(&cfg.Gateway.MaxConns, "RGX_GATEWAY_MAX_CONNS")
	setInt(&cfg.Gateway.RateLimitPerMin, "RGX_GATEWAY_RATE_LIMIT")
	setBool(&cfg.Redis.Enabled, "RGX_REDIS_ENABLED")
	setStr(&cfg.Redis.Addr, "RGX_REDIS_ADDR")
	setStr(&cfg.Redis.Username, "RGX_REDIS_USERNAME")
	setStr(&cfg.Redis.Password, "RGX_REDIS_PASSWORD")
	setInt(&cfg.Redis.DB, "RGX_REDIS_DB")
	setInt(&cfg.Redis.PoolSize, "RGX_REDIS_POOL_SIZE")
	setStr(&cfg.Logging.Level, "RGX_LOG_LEVEL")
	setStr(&cfg.Logging.Format, "RGX_LOG_FORMAT")
	setStr(&cfg.Logging.OutputPath, "RGX_LOG_OUTPUT")
	setStr(&cfg.Logging.FilePath, "RGX_LOG_FILE")
	setBool(&cfg.Logging.RotateDaily, "RGX_LOG_ROTATE_DAILY")
	setInt64(&cfg.Logging.RotationSizeMB, "RGX_LOG_MAX_SIZE_MB")
	setUint(&cfg.Logging.RotationCount, "RGX_LOG_MAX_BACKUPS")
	setInt(&cfg.Logging.RetentionDays, "RGX_LOG_RETENTION_DAYS")
	setBool(&cfg.Setup.Enabled, "RGX_SETUP_ENABLED")
	setInt(&cfg.Setup.RateLimitPerMin, "RGX_SETUP_RATE_LIMIT")
	setStr(&cfg.Setup.SecretsFile, "RGX_SETUP_SECRETS_FILE")
	setStr(&cfg.Setup.MasterKey, "RGX_MASTER_KEY")
	setStr(&cfg.Setup.RSAKeyPath, "RGX_SETUP_RSA_KEY")
	setStr(&cfg.Setup.AdminUser, "RGX_ADMIN_USER")
	setStr(&cfg.Setup.AdminPass, "RGX_ADMIN_PASSWORD")
	setBool(&cfg.OIDC.Enabled, "RGX_OIDC_ENABLED")
	setStr(&cfg.OIDC.Issuer, "RGX_OIDC_ISSUER")
	setStr(&cfg.OIDC.TenantID, "RGX_OIDC_TENANT_ID")
	setStr(&cfg.OIDC.ClientID, "RGX_OIDC_CLIENT_ID")
	setStr(&cfg.OIDC.ClientSecret, "RGX_OIDC_CLIENT_SECRET")
	setStr(&cfg.OIDC.RedirectURL, "RGX_OIDC_REDIRECT_URL")
	setStr(&cfg.OIDC.AuthURL, "RGX_OIDC_AUTH_URL")
	setStr(&cfg.OIDC.TokenURL, "RGX_OIDC_TOKEN_URL")
	setStr(&cfg.OIDC.JWKSURL, "RGX_OIDC_JWKS_URL")
	setBool(&cfg.Docs.Enabled, "RGX_DOCS_ENABLED")
	setBool(&cfg.Docs.RequireAdmin, "RGX_DOCS_REQUIRE_ADMIN")
	setStrSlice(&cfg.OIDC.Scopes, "RGX_OIDC_SCOPES")
	setStrSlice(&cfg.OIDC.AllowedEmailDomains, "RGX_OIDC_ALLOWED_EMAIL_DOMAINS")
	setBool(&cfg.OIDC.RequireEmailVerified, "RGX_OIDC_REQUIRE_EMAIL_VERIFIED")
	setStr(&cfg.OIDC.PostLoginPath, "RGX_OIDC_POST_LOGIN_PATH")
	setInt(&cfg.OIDC.HTTPTimeoutSec, "RGX_OIDC_HTTP_TIMEOUT_SEC")
	setBool(&cfg.IM.WeCom.Enabled, "RGX_WECOM_ENABLED")
	setStr(&cfg.IM.WeCom.CorpID, "RGX_WECOM_CORP_ID")
	setInt64(&cfg.IM.WeCom.AgentID, "RGX_WECOM_AGENT_ID")
	setStr(&cfg.IM.WeCom.Token, "RGX_WECOM_TOKEN")
	setStr(&cfg.IM.WeCom.EncodingAESKey, "RGX_WECOM_ENCODING_AES_KEY")
	setStr(&cfg.IM.WeCom.AppSecret, "RGX_WECOM_APP_SECRET")
	setStr(&cfg.IM.WeCom.TenantID, "RGX_WECOM_TENANT_ID")
	setStr(&cfg.IM.WeCom.DefaultChatID, "RGX_WECOM_DEFAULT_CHAT_ID")
	setStr(&cfg.IM.WeCom.IdentityIssuer, "RGX_WECOM_IDENTITY_ISSUER")
	setInt(&cfg.IM.WeCom.HTTPTimeoutSec, "RGX_WECOM_HTTP_TIMEOUT_SEC")
	setInt(&cfg.IM.WeCom.MaxMessageRunes, "RGX_WECOM_MAX_MESSAGE_RUNES")
	setStr(&cfg.IM.WeCom.APIBaseURL, "RGX_WECOM_API_BASE_URL")
	setBool(&cfg.IM.Feishu.Enabled, "RGX_FEISHU_ENABLED")
	setStr(&cfg.IM.Feishu.AppID, "RGX_FEISHU_APP_ID")
	setStr(&cfg.IM.Feishu.AppSecret, "RGX_FEISHU_APP_SECRET")
	setStr(&cfg.IM.Feishu.VerificationToken, "RGX_FEISHU_VERIFICATION_TOKEN")
	setStr(&cfg.IM.Feishu.EncryptKey, "RGX_FEISHU_ENCRYPT_KEY")
	setStr(&cfg.IM.Feishu.TenantID, "RGX_FEISHU_TENANT_ID")
	setStr(&cfg.IM.Feishu.DefaultChatID, "RGX_FEISHU_DEFAULT_CHAT_ID")
	setStr(&cfg.IM.Feishu.IdentityIssuer, "RGX_FEISHU_IDENTITY_ISSUER")
	setInt(&cfg.IM.Feishu.HTTPTimeoutSec, "RGX_FEISHU_HTTP_TIMEOUT_SEC")
	setInt(&cfg.IM.Feishu.MaxMessageRunes, "RGX_FEISHU_MAX_MESSAGE_RUNES")
	setStr(&cfg.IM.Feishu.APIBaseURL, "RGX_FEISHU_API_BASE_URL")
	setBool(&cfg.IM.DingTalk.Enabled, "RGX_DINGTALK_ENABLED")
	setStr(&cfg.IM.DingTalk.CorpID, "RGX_DINGTALK_CORP_ID")
	setStr(&cfg.IM.DingTalk.AppKey, "RGX_DINGTALK_APP_KEY")
	setStr(&cfg.IM.DingTalk.AppSecret, "RGX_DINGTALK_APP_SECRET")
	setStr(&cfg.IM.DingTalk.RobotCode, "RGX_DINGTALK_ROBOT_CODE")
	setStr(&cfg.IM.DingTalk.TenantID, "RGX_DINGTALK_TENANT_ID")
	setStr(&cfg.IM.DingTalk.DefaultChatID, "RGX_DINGTALK_DEFAULT_CHAT_ID")
	setStr(&cfg.IM.DingTalk.IdentityIssuer, "RGX_DINGTALK_IDENTITY_ISSUER")
	setInt(&cfg.IM.DingTalk.HTTPTimeoutSec, "RGX_DINGTALK_HTTP_TIMEOUT_SEC")
	setInt(&cfg.IM.DingTalk.MaxMessageRunes, "RGX_DINGTALK_MAX_MESSAGE_RUNES")
	setStr(&cfg.IM.DingTalk.APIBaseURL, "RGX_DINGTALK_API_BASE_URL")
	setStrSlice(&cfg.Security.AllowedOrigins, "RGX_CORS_ALLOWED_ORIGINS")
	setBool(&cfg.Security.AllowCredentials, "RGX_SECURITY_ALLOW_CREDENTIALS")
	setInt64(&cfg.Security.MaxRequestBytes, "RGX_SECURITY_MAX_REQUEST_BYTES")
	setInt64(&cfg.Security.MaxUploadBytes, "RGX_SECURITY_MAX_UPLOAD_BYTES")
	setBool(&cfg.Security.AllowPrivateProviderBaseURL, "RGX_SECURITY_ALLOW_PRIVATE_PROVIDER_BASE_URL")
	setInt(&cfg.Security.MaxAgeSec, "RGX_SECURITY_CORS_MAX_AGE")
	setBool(&cfg.Security.HSTSEnabled, "RGX_SECURITY_HSTS_ENABLED")
	setInt(&cfg.Security.HSTSMaxAgeSec, "RGX_SECURITY_HSTS_MAX_AGE")
	setStr(&cfg.Security.ContentSecurityPolicy, "RGX_SECURITY_CSP")
	setStr(&cfg.Security.FrameOptions, "RGX_SECURITY_FRAME_OPTIONS")
	setBool(&cfg.Observability.MetricsEnabled, "RGX_METRICS_ENABLED")
	setStr(&cfg.Observability.MetricsPath, "RGX_METRICS_PATH")
	setStr(&cfg.Observability.MetricsNamespace, "RGX_METRICS_NAMESPACE")
	setStr(&cfg.Observability.MetricsToken, "RGX_METRICS_TOKEN")
	setStrSlice(&cfg.Observability.MetricsAllowCIDRs, "RGX_METRICS_ALLOW_CIDRS")
	setInt(&cfg.Observability.MetricsRefreshSec, "RGX_METRICS_REFRESH_SEC")
	setBool(&cfg.Observability.TracingEnabled, "RGX_TRACING_ENABLED")
	setStr(&cfg.Observability.OTLPEndpoint, "RGX_OTEL_ENDPOINT")
	setStr(&cfg.Observability.ServiceName, "RGX_OTEL_SERVICE_NAME")
	setStr(&cfg.Observability.TraceUIURLTemplate, "RGX_OTEL_TRACE_UI_URL_TEMPLATE")
	setFloat64(&cfg.Observability.SampleRatio, "RGX_OTEL_SAMPLE_RATIO")
	setFloat64(&cfg.Usage.CostPer1KTokens, "RGX_USAGE_COST_PER_1K")
	setStr(&cfg.Usage.Currency, "RGX_USAGE_CURRENCY")
	setBool(&cfg.Alerting.Enabled, "RGX_ALERTING_ENABLED")
	setInt(&cfg.Alerting.ThrottleSec, "RGX_ALERTING_THROTTLE")
	setInt(&cfg.Alerting.CompensationIntervalSec, "RGX_ALERTING_COMPENSATION_INTERVAL_SEC")
	setInt(&cfg.Alerting.CompensationMaxAttempts, "RGX_ALERTING_COMPENSATION_MAX_ATTEMPTS")
	setInt(&cfg.Alerting.CompensationInitialDelaySec, "RGX_ALERTING_COMPENSATION_INITIAL_DELAY_SEC")
	setInt(&cfg.Alerting.CompensationMaxDelaySec, "RGX_ALERTING_COMPENSATION_MAX_DELAY_SEC")
	setInt(&cfg.Alerting.CompensationLeaseSec, "RGX_ALERTING_COMPENSATION_LEASE_SEC")
	setInt(&cfg.Alerting.CompensationJitterPercent, "RGX_ALERTING_COMPENSATION_JITTER_PERCENT")
	setBool(&cfg.AuditAnchor.Enabled, "RGX_AUDIT_ANCHOR_ENABLED")
	setInt(&cfg.AuditAnchor.IntervalSec, "RGX_AUDIT_ANCHOR_INTERVAL_SEC")
	setStr(&cfg.AuditAnchor.ExportDir, "RGX_AUDIT_ANCHOR_EXPORT_DIR")
	setBool(&cfg.DataScope.RelationReconcileEnabled, "RGX_DATA_SCOPE_RELATION_RECONCILE_ENABLED")
	setInt(&cfg.DataScope.RelationReconcileIntervalSec, "RGX_DATA_SCOPE_RELATION_RECONCILE_INTERVAL_SEC")
	setInt(&cfg.DataScope.RelationMaxVerifySec, "RGX_DATA_SCOPE_RELATION_MAX_VERIFY_SEC")
	setBool(&cfg.DataScope.FactCleanupEnabled, "RGX_DATA_SCOPE_FACT_CLEANUP_ENABLED")
	setInt(&cfg.DataScope.FactCleanupIntervalSec, "RGX_DATA_SCOPE_FACT_CLEANUP_INTERVAL_SEC")
	setBool(&cfg.Retention.Enabled, "RGX_RETENTION_ENABLED")
	setInt(&cfg.Retention.AuditDays, "RGX_RETENTION_AUDIT_DAYS")
	setInt(&cfg.Retention.UsageDays, "RGX_RETENTION_USAGE_DAYS")
	setInt(&cfg.Retention.FeedbackDays, "RGX_RETENTION_FEEDBACK_DAYS")
	setInt(&cfg.Retention.JobDays, "RGX_RETENTION_JOB_DAYS")
	setInt(&cfg.Retention.IntervalSec, "RGX_RETENTION_INTERVAL_SEC")
	setInt(&cfg.Retention.ReportDays, "RGX_RETENTION_REPORT_DAYS")
	setInt(&cfg.Retention.ReportEvidenceDays, "RGX_RETENTION_REPORT_EVIDENCE_DAYS")
	setInt(&cfg.Retention.ReportArtifactDays, "RGX_RETENTION_REPORT_ARTIFACT_DAYS")
	setInt(&cfg.Retention.ReportEventDays, "RGX_RETENTION_REPORT_EVENT_DAYS")
	setInt(&cfg.Retention.ReportCleanupHoldDays, "RGX_RETENTION_REPORT_CLEANUP_HOLD_DAYS")
	setInt(&cfg.Connector.MaxConcurrent, "RGX_CONNECTOR_MAX_CONCURRENT")
	setInt(&cfg.Connector.RunTimeoutSec, "RGX_CONNECTOR_RUN_TIMEOUT_SEC")
	setInt(&cfg.Connector.RetentionDays, "RGX_CONNECTOR_RETENTION_DAYS")
	setInt(&cfg.Connector.SnapshotRetentionDays, "RGX_CONNECTOR_SNAPSHOT_RETENTION_DAYS")
	setInt(&cfg.Connector.SnapshotRetentionKeep, "RGX_CONNECTOR_SNAPSHOT_RETENTION_KEEP")
	setInt(&cfg.Connector.PreviewLimit, "RGX_CONNECTOR_PREVIEW_LIMIT")
	setInt(&cfg.Connector.MaxObjectMB, "RGX_CONNECTOR_MAX_OBJECT_MB")
	setInt(&cfg.Connector.TableProbeTimeoutMs, "RGX_CONNECTOR_TABLE_PROBE_TIMEOUT_MS")
	setInt(&cfg.Connector.TableProbeFullScanMaxRows, "RGX_CONNECTOR_TABLE_PROBE_FULL_SCAN_MAX_ROWS")
	setInt(&cfg.Connector.TableProbeSampleRows, "RGX_CONNECTOR_TABLE_PROBE_SAMPLE_ROWS")
	setInt(&cfg.Connector.MaxDocsPerRun, "RGX_CONNECTOR_MAX_DOCS_PER_RUN")
	setInt(&cfg.Connector.MaxParallelTables, "RGX_CONNECTOR_MAX_PARALLEL_TABLES")
	setInt(&cfg.Connector.ChangeEventIntervalSec, "RGX_CONNECTOR_CHANGE_EVENT_INTERVAL_SEC")
	setInt(&cfg.Connector.ChangeEventLeaseSec, "RGX_CONNECTOR_CHANGE_EVENT_LEASE_SEC")
	setInt(&cfg.Connector.ChangeEventReconcileSec, "RGX_CONNECTOR_CHANGE_EVENT_RECONCILE_SEC")
	setBool(&cfg.Approval.Enabled, "RGX_APPROVAL_ENABLED")
	setInt(&cfg.Approval.DefaultExpireHours, "RGX_APPROVAL_DEFAULT_EXPIRE_HOURS")
	setInt(&cfg.Approval.ExecutionMaxRetries, "RGX_APPROVAL_EXECUTION_MAX_RETRIES")
	setInt(&cfg.Approval.ExpireScanIntervalSec, "RGX_APPROVAL_EXPIRE_SCAN_INTERVAL_SEC")
	setInt(&cfg.Approval.ReminderBeforeHours, "RGX_APPROVAL_REMINDER_BEFORE_HOURS")
	setInt(&cfg.Approval.RetentionDays, "RGX_APPROVAL_RETENTION_DAYS")
	setInt(&cfg.Approval.PolicyCacheTTLSec, "RGX_APPROVAL_POLICY_CACHE_TTL_SEC")
	setStr(&cfg.Approval.NotifyWebhook, "RGX_APPROVAL_NOTIFY_WEBHOOK")
	setStr(&cfg.Approval.NotifyWebhookSecret, "RGX_APPROVAL_NOTIFY_WEBHOOK_SECRET")
	setStr(&cfg.Runtime.ReportToken, "RGX_RUNTIME_REPORT_TOKEN")
	setInt(&cfg.Runtime.HeartbeatTimeoutSec, "RGX_RUNTIME_HEARTBEAT_TIMEOUT_SEC")
	setStr(&cfg.FactGuard.Mode, "RGX_FACT_GUARD_MODE")
	setBool(&cfg.KnowledgeOps.AnswerabilityEnabled, "RGX_KNOWLEDGE_OPS_ANSWERABILITY")
	setFloat64(&cfg.KnowledgeOps.NoEvidenceSimilarity, "RGX_KNOWLEDGE_OPS_NO_EVIDENCE_SIMILARITY")
	setInt(&cfg.KnowledgeOps.MaxCitationsPerDocument, "RGX_KNOWLEDGE_OPS_MAX_CITATIONS_PER_DOC")
	setFloat64(&cfg.KnowledgeOps.AbstainRateWarn, "RGX_KNOWLEDGE_OPS_ABSTAIN_RATE_WARN")
	setFloat64(&cfg.KnowledgeOps.CitationRateBaseline, "RGX_KNOWLEDGE_OPS_CITATION_RATE_BASELINE")
	setFloat64(&cfg.KnowledgeOps.TopSimilarityFloor, "RGX_KNOWLEDGE_OPS_TOP_SIMILARITY_FLOOR")
	setStr(&cfg.ConversationRouting.Mode, "RGX_CONVERSATION_ROUTE_MODE")
	setFloat64(&cfg.ConversationRouting.ConfidenceThreshold, "RGX_CONVERSATION_ROUTE_CONFIDENCE")
	setFloat64(&cfg.ConversationRouting.ConfidenceMargin, "RGX_CONVERSATION_ROUTE_MARGIN")
	setInt(&cfg.ConversationRouting.MinimumCandidates, "RGX_CONVERSATION_ROUTE_MIN_CANDIDATES")
	setFloat64(&cfg.ConversationRouting.ReadinessThreshold, "RGX_CONVERSATION_ROUTE_READINESS")
	setInt(&cfg.ConversationRouting.TotalTimeoutMs, "RGX_CONVERSATION_ROUTE_TOTAL_TIMEOUT_MS")
	setInt(&cfg.ConversationRouting.CatalogTTLSec, "RGX_CONVERSATION_ROUTE_CATALOG_TTL_SEC")
	setInt(&cfg.ConversationRouting.CandidateLimit, "RGX_CONVERSATION_ROUTE_CANDIDATE_LIMIT")
	setInt(&cfg.ConversationRouting.ResponseTopK, "RGX_CONVERSATION_ROUTE_RESPONSE_TOP_K")
	setBool(&cfg.ConversationRouting.Rerank.Enabled, "RGX_CONVERSATION_ROUTE_RERANK_ENABLED")
	setStr(&cfg.ConversationRouting.Rerank.ProviderName, "RGX_CONVERSATION_ROUTE_RERANK_PROVIDER")
	setStr(&cfg.ConversationRouting.Rerank.InstanceName, "RGX_CONVERSATION_ROUTE_RERANK_INSTANCE")
	setStr(&cfg.ConversationRouting.Rerank.ModelName, "RGX_CONVERSATION_ROUTE_RERANK_MODEL")
	setInt(&cfg.ConversationRouting.Rerank.TimeoutMs, "RGX_CONVERSATION_ROUTE_RERANK_TIMEOUT_MS")
	setInt(&cfg.ConversationRouting.Rerank.TopK, "RGX_CONVERSATION_ROUTE_RERANK_TOP_K")
	setFloat64(&cfg.ConversationRouting.Rerank.MinBaseScore, "RGX_CONVERSATION_ROUTE_RERANK_MIN_BASE")
	setBool(&cfg.ConversationRouting.Rerank.DistributionValidated, "RGX_CONVERSATION_ROUTE_RERANK_VALIDATED")
	setInt(&cfg.ConversationRouting.Gate.Pilot.MinHighConfidence, "RGX_CONVERSATION_ROUTE_PILOT_MIN_SAMPLES")
	setFloat64(&cfg.ConversationRouting.Gate.Pilot.MinWilsonLower, "RGX_CONVERSATION_ROUTE_PILOT_MIN_WILSON")
	setFloat64(&cfg.ConversationRouting.Gate.Pilot.MaxECE, "RGX_CONVERSATION_ROUTE_PILOT_MAX_ECE")
	setInt(&cfg.ConversationRouting.Gate.Production.MinHighConfidence, "RGX_CONVERSATION_ROUTE_PRODUCTION_MIN_SAMPLES")
	setFloat64(&cfg.ConversationRouting.Gate.Production.MinWilsonLower, "RGX_CONVERSATION_ROUTE_PRODUCTION_MIN_WILSON")
	setFloat64(&cfg.ConversationRouting.Gate.Production.MaxECE, "RGX_CONVERSATION_ROUTE_PRODUCTION_MAX_ECE")
	if url := os.Getenv("RGX_ALERTING_WEBHOOK_URL"); url != "" && len(cfg.Alerting.Webhooks) == 0 {
		name := os.Getenv("RGX_ALERTING_WEBHOOK_NAME")
		if name == "" {
			name = "default"
		}
		cfg.Alerting.Webhooks = append(cfg.Alerting.Webhooks, Webhook{
			Name: name, URL: url, Secret: os.Getenv("RGX_ALERTING_WEBHOOK_SECRET"), Enabled: true,
			TimeoutSec:       envInt("RGX_ALERTING_WEBHOOK_TIMEOUT_SEC", DefaultWebhookTimeoutSec),
			MaxAttempts:      envInt("RGX_ALERTING_WEBHOOK_MAX_ATTEMPTS", DefaultWebhookMaxAttempts),
			BackoffInitialMs: envInt("RGX_ALERTING_WEBHOOK_BACKOFF_INITIAL_MS", DefaultWebhookBackoffInitialMs),
			BackoffMaxMs:     envInt("RGX_ALERTING_WEBHOOK_BACKOFF_MAX_MS", DefaultWebhookBackoffMaxMs),
		})
	}
	setBool(&cfg.Alerting.Email.Enabled, "RGX_ALERTING_EMAIL_ENABLED")
	setStr(&cfg.Alerting.Email.Host, "RGX_ALERTING_EMAIL_HOST")
	setInt(&cfg.Alerting.Email.Port, "RGX_ALERTING_EMAIL_PORT")
	setStr(&cfg.Alerting.Email.Username, "RGX_ALERTING_EMAIL_USERNAME")
	setStr(&cfg.Alerting.Email.Password, "RGX_ALERTING_EMAIL_PASSWORD")
	setStr(&cfg.Alerting.Email.From, "RGX_ALERTING_EMAIL_FROM")
	setStr(&cfg.Alerting.Email.To, "RGX_ALERTING_EMAIL_TO")
	setInt(&cfg.Alerting.Email.TimeoutSec, "RGX_ALERTING_EMAIL_TIMEOUT_SEC")
	setInt(&cfg.Alerting.Email.MaxAttempts, "RGX_ALERTING_EMAIL_MAX_ATTEMPTS")
	setInt(&cfg.Alerting.Email.BackoffInitialMs, "RGX_ALERTING_EMAIL_BACKOFF_INITIAL_MS")
	setInt(&cfg.Alerting.Email.BackoffMaxMs, "RGX_ALERTING_EMAIL_BACKOFF_MAX_MS")
}

func envInt(key string, fallback int) int {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			return parsed
		}
	}
	return fallback
}

func setStr(dst *string, key string) {
	if v := os.Getenv(key); v != "" {
		*dst = v
	}
}

func setStrSlice(dst *[]string, key string) {
	if v := os.Getenv(key); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		*dst = out
	}
}

func setInt(dst *int, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func setInt64(dst *int64, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			*dst = n
		}
	}
}

func setUint(dst *uint, key string) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			*dst = uint(n)
		}
	}
}

func setBool(dst *bool, key string) {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

func setFloat64(dst *float64, key string) {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			*dst = f
		}
	}
}

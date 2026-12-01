package config

import "testing"

// The shipped default writes to the console *and* a rotating file: an
// unpack-and-run operator sees the log stream and still keeps a file.
func TestDefaults_LoggingWritesConsoleAndFile(t *testing.T) {
	cfg := defaults()
	if cfg.Logging.OutputPath != "both" {
		t.Fatalf("default logging output must be both, got %q", cfg.Logging.OutputPath)
	}
	if cfg.Logging.FilePath != "./logs/ragflow-x.log" {
		t.Fatalf("default logging file must be ./logs/ragflow-x.log, got %q", cfg.Logging.FilePath)
	}
}

func TestDefaults_ServerPort(t *testing.T) {
	cfg := defaults()
	if cfg.Server.Port != 9191 {
		t.Fatalf("default server port must be 9191, got %d", cfg.Server.Port)
	}
}

func TestDefaults_OIDCRequiresVerifiedEmail(t *testing.T) {
	cfg := defaults()
	if !cfg.OIDC.RequireEmailVerified {
		t.Fatal("OIDC must require verified email claims by default")
	}
}

func TestDefaults_NoHardcodedEncryptionKey(t *testing.T) {
	cfg := defaults()
	if cfg.App.EncryptionKey != "" {
		t.Fatalf("default encryption key must be empty, got %q", cfg.App.EncryptionKey)
	}
}

// The OpenAPI surface is a security switch and the offline reference is the delivery
// channel (doc/310 §13.1, §22; gate rows s28/s29). Both halves need a reader: without this
// test, flipping the default to `true` would be a one-line diff nobody would question —
// and the spec covers 452 paths / 616 operations, i.e. an inventory of the attack surface.
func TestDefaults_DocsSurfaceClosedAndAdminGated(t *testing.T) {
	cfg := defaults()
	if cfg.Docs.Enabled {
		t.Fatal("the OpenAPI surface must be closed by default: the spec is an inventory of 452 paths")
	}
	if !cfg.Docs.RequireAdmin {
		t.Fatal("when enabled, the docs surface must still require a platform admin")
	}

	t.Setenv("RGX_DOCS_ENABLED", "true")
	applyEnv(cfg)
	if !cfg.Docs.Enabled {
		t.Fatal("RGX_DOCS_ENABLED=true must be able to open the surface explicitly")
	}
	if !cfg.Docs.RequireAdmin {
		t.Fatal("opening the surface must not silently drop the admin gate")
	}

	t.Setenv("RGX_DOCS_REQUIRE_ADMIN", "false")
	applyEnv(cfg)
	if cfg.Docs.RequireAdmin {
		t.Fatal("RGX_DOCS_REQUIRE_ADMIN=false must be honoured (and is the only way to make it public)")
	}
}

func TestDefaults_GatewayTimeouts(t *testing.T) {
	cfg := defaults()
	if cfg.Gateway.NonStreamTimeoutSec != 120 {
		t.Fatalf("expected non-stream timeout 120s, got %d", cfg.Gateway.NonStreamTimeoutSec)
	}
	if cfg.Gateway.StreamHeaderTimeoutSec != 30 {
		t.Fatalf("expected stream header timeout 30s, got %d", cfg.Gateway.StreamHeaderTimeoutSec)
	}
	if cfg.Gateway.StreamTimeoutSec != 0 {
		t.Fatalf("expected streaming overall timeout to be 0 (unlimited), got %d", cfg.Gateway.StreamTimeoutSec)
	}
}

func TestDefaults_Observability(t *testing.T) {
	cfg := defaults()
	if !cfg.Observability.MetricsEnabled {
		t.Fatal("metrics should be enabled by default")
	}
	if cfg.Observability.MetricsPath != "/metrics" {
		t.Fatalf("unexpected metrics path: %s", cfg.Observability.MetricsPath)
	}
	if cfg.Observability.TracingEnabled {
		t.Fatal("tracing should be opt-in")
	}
	// doc/develop/347: the DB-derived gauges are republished on this cadence. The default is
	// 300s because the readings are states (queue depth, source freshness), not events: five
	// minutes late is still true, and a tighter loop would put a GROUP BY on the event table
	// in the same minute as the settle pass it is meant to watch.
	if cfg.Observability.MetricsRefreshSec != 300 {
		t.Fatalf("unexpected metrics refresh interval: %d", cfg.Observability.MetricsRefreshSec)
	}
}

func TestEnv_MetricsRefreshInterval(t *testing.T) {
	cfg := defaults()
	// 0 is meaningful: it disables the refresher, and the alerts then see absent series
	// rather than stale ones. The knob has to be settable to it, not just to a positive
	// number.
	t.Setenv("RGX_METRICS_REFRESH_SEC", "0")
	applyEnv(cfg)
	if cfg.Observability.MetricsRefreshSec != 0 {
		t.Fatalf("RGX_METRICS_REFRESH_SEC=0 must be honoured, got %d", cfg.Observability.MetricsRefreshSec)
	}
	t.Setenv("RGX_METRICS_REFRESH_SEC", "45")
	applyEnv(cfg)
	if cfg.Observability.MetricsRefreshSec != 45 {
		t.Fatalf("RGX_METRICS_REFRESH_SEC=45 must be honoured, got %d", cfg.Observability.MetricsRefreshSec)
	}
}

func TestDefaults_Usage(t *testing.T) {
	cfg := defaults()
	if cfg.Usage.CostPer1KTokens <= 0 {
		t.Fatalf("expected a default estimated-cost rate, got %v", cfg.Usage.CostPer1KTokens)
	}
	if cfg.Usage.Currency == "" {
		t.Fatal("expected a default currency")
	}
}

func TestDefaults_RAGFlowRetry(t *testing.T) {
	cfg := defaults()
	if cfg.RAGFlow.RetryMaxRetries != 3 {
		t.Fatalf("expected default retry_max_retries 3, got %d", cfg.RAGFlow.RetryMaxRetries)
	}
	if cfg.RAGFlow.RetryBackoffMs != 100 {
		t.Fatalf("expected default retry_backoff_ms 100, got %d", cfg.RAGFlow.RetryBackoffMs)
	}
}

// The change-event worker's three clocks are part of the release's safety, not taste:
// a lease shorter than the interval lets a second Worker start the same event before the
// first pass could possibly have finished it, and a sweep faster than an hour would page
// people about an orphan they cannot clear any faster. Pinned here because the numbers are
// only ever read from config, so a zero would silently disable the whole consumer.
func TestDefaults_ChangeEventWorker(t *testing.T) {
	cfg := defaults()
	c := cfg.Connector
	if c.ChangeEventIntervalSec != 15 || c.ChangeEventLeaseSec != 90 || c.ChangeEventReconcileSec != 3600 {
		t.Fatalf("unexpected change-event defaults: %+v", c)
	}
	// The invariant, not the two numbers: the lease must outlive a whole pass.
	if c.ChangeEventLeaseSec < c.ChangeEventIntervalSec*2 {
		t.Fatalf("lease %ds is not comfortably longer than the %ds cadence",
			c.ChangeEventLeaseSec, c.ChangeEventIntervalSec)
	}
}

func TestDefaults_Retention(t *testing.T) {
	cfg := defaults()
	if cfg.Retention.Enabled {
		t.Fatal("data retention must default to disabled (no implicit deletion)")
	}
	if cfg.Retention.AuditDays <= 0 || cfg.Retention.UsageDays <= 0 ||
		cfg.Retention.FeedbackDays <= 0 || cfg.Retention.JobDays <= 0 {
		t.Fatalf("expected positive per-class TTLS, got %+v", cfg.Retention)
	}
	if cfg.Retention.IntervalSec <= 0 {
		t.Fatalf("expected a positive janitor interval, got %d", cfg.Retention.IntervalSec)
	}
}

// The report class has its own clock (doc/288 D3). Defaults are the numbers
// signed off in v2.6: report/evidence 90, artifacts 30, events 7, cleanup hold 7.
func TestDefaults_ReportRetention(t *testing.T) {
	cfg := defaults()
	r := cfg.Retention
	if r.ReportDays != 90 || r.ReportEvidenceDays != 90 || r.ReportArtifactDays != 30 ||
		r.ReportEventDays != 7 || r.ReportCleanupHoldDays != 7 {
		t.Fatalf("unexpected report retention defaults: %+v", r)
	}
	if r.EffectiveReportEvidenceTTL() != 90 {
		t.Fatalf("default effective evidence TTL = %d, want 90", r.EffectiveReportEvidenceTTL())
	}
}

func TestApplyEnv_ReportRetentionOverrides(t *testing.T) {
	cfg := defaults()
	t.Setenv("RGX_RETENTION_REPORT_DAYS", "120")
	t.Setenv("RGX_RETENTION_REPORT_EVIDENCE_DAYS", "60")
	t.Setenv("RGX_RETENTION_REPORT_ARTIFACT_DAYS", "14")
	t.Setenv("RGX_RETENTION_REPORT_EVENT_DAYS", "3")
	t.Setenv("RGX_RETENTION_REPORT_CLEANUP_HOLD_DAYS", "5")
	applyEnv(cfg)
	r := cfg.Retention
	if r.ReportDays != 120 || r.ReportEvidenceDays != 60 || r.ReportArtifactDays != 14 ||
		r.ReportEventDays != 3 || r.ReportCleanupHoldDays != 5 {
		t.Fatalf("unexpected report retention overrides: %+v", r)
	}
	// Evidence must not expire before the report that cites it.
	if r.EffectiveReportEvidenceTTL() != 120 {
		t.Fatalf("effective evidence TTL = %d, want 120", r.EffectiveReportEvidenceTTL())
	}
}

func TestApplyEnv_RetentionOverrides(t *testing.T) {
	cfg := defaults()
	t.Setenv("RGX_RETENTION_ENABLED", "true")
	t.Setenv("RGX_RETENTION_AUDIT_DAYS", "90")
	t.Setenv("RGX_RETENTION_USAGE_DAYS", "30")
	t.Setenv("RGX_RETENTION_FEEDBACK_DAYS", "45")
	t.Setenv("RGX_RETENTION_JOB_DAYS", "10")
	t.Setenv("RGX_RETENTION_INTERVAL_SEC", "3600")
	t.Setenv("RGX_RUNTIME_REPORT_TOKEN", "report-token")
	t.Setenv("RGX_RUNTIME_HEARTBEAT_TIMEOUT_SEC", "120")
	applyEnv(cfg)
	if !cfg.Retention.Enabled {
		t.Fatal("RGX_RETENTION_ENABLED=true must enable retention")
	}
	if cfg.Retention.AuditDays != 90 || cfg.Retention.UsageDays != 30 ||
		cfg.Retention.FeedbackDays != 45 || cfg.Retention.JobDays != 10 {
		t.Fatalf("unexpected TTL overrides: %+v", cfg.Retention)
	}
	if cfg.Retention.IntervalSec != 3600 {
		t.Fatalf("expected interval 3600, got %d", cfg.Retention.IntervalSec)
	}
	if cfg.Runtime.HeartbeatTimeoutSec != 120 || cfg.Runtime.ReportToken != "report-token" {
		t.Fatalf("unexpected runtime overrides: %+v", cfg.Runtime)
	}
}

func TestApplyEnv_RAGFlowConnectionOverrides(t *testing.T) {
	cfg := defaults()
	t.Setenv("RGX_RAGFLOW_TIMEOUT", "45")
	t.Setenv("RGX_RAGFLOW_MAX_CONNS", "50")
	t.Setenv("RGX_RAGFLOW_RETRY_MAX_RETRIES", "5")
	t.Setenv("RGX_RAGFLOW_RETRY_BACKOFF_MS", "250")
	applyEnv(cfg)
	if cfg.RAGFlow.Timeout != 45 {
		t.Fatalf("expected timeout 45, got %d", cfg.RAGFlow.Timeout)
	}
	if cfg.RAGFlow.MaxConns != 50 {
		t.Fatalf("expected max_conns 50, got %d", cfg.RAGFlow.MaxConns)
	}
	if cfg.RAGFlow.RetryMaxRetries != 5 {
		t.Fatalf("expected retry_max_retries 5, got %d", cfg.RAGFlow.RetryMaxRetries)
	}
	if cfg.RAGFlow.RetryBackoffMs != 250 {
		t.Fatalf("expected retry_backoff_ms 250, got %d", cfg.RAGFlow.RetryBackoffMs)
	}
}

func TestApplyEnv_DatabasePrivilegeSeparation(t *testing.T) {
	cfg := defaults()
	t.Setenv("RGX_DB_MIGRATION_USER", "ragflow_x_migration")
	t.Setenv("RGX_DB_MIGRATION_PASSWORD", "migration-secret")
	t.Setenv("RGX_DB_ENFORCE_RUNTIME_PRIVILEGES", "true")
	applyEnv(cfg)
	if cfg.Database.MigrationUser != "ragflow_x_migration" {
		t.Fatalf("unexpected migration user: %q", cfg.Database.MigrationUser)
	}
	if cfg.Database.MigrationPassword != "migration-secret" {
		t.Fatal("migration password override was not applied")
	}
	if !cfg.Database.EnforcePrivileges {
		t.Fatal("runtime privilege enforcement override was not applied")
	}
}

func TestApplyEnv_OIDCOverrides(t *testing.T) {
	cfg := defaults()
	t.Setenv("RGX_OIDC_ENABLED", "true")
	t.Setenv("RGX_OIDC_ISSUER", "https://sso.example.internal/realms/enterprise")
	t.Setenv("RGX_OIDC_TENANT_ID", "tenant-1")
	t.Setenv("RGX_OIDC_CLIENT_ID", "ragflow-x")
	t.Setenv("RGX_OIDC_CLIENT_SECRET", "sso-secret")
	t.Setenv("RGX_OIDC_REDIRECT_URL", "https://app.example.com/api/v1/auth/oidc/callback")
	t.Setenv("RGX_OIDC_ALLOWED_EMAIL_DOMAINS", "example.com,partner.example.com")
	t.Setenv("RGX_OIDC_REQUIRE_EMAIL_VERIFIED", "false")
	t.Setenv("RGX_OIDC_POST_LOGIN_PATH", "/workbench")
	t.Setenv("RGX_OIDC_HTTP_TIMEOUT_SEC", "15")
	applyEnv(cfg)
	if !cfg.OIDC.Enabled || cfg.OIDC.Issuer == "" || cfg.OIDC.TenantID != "tenant-1" ||
		cfg.OIDC.ClientID != "ragflow-x" || cfg.OIDC.ClientSecret != "sso-secret" {
		t.Fatalf("OIDC connection overrides were not applied: %+v", cfg.OIDC)
	}
	if len(cfg.OIDC.AllowedEmailDomains) != 2 || cfg.OIDC.PostLoginPath != "/workbench" ||
		cfg.OIDC.RequireEmailVerified || cfg.OIDC.HTTPTimeoutSec != 15 {
		t.Fatalf("unexpected OIDC policy overrides: %+v", cfg.OIDC)
	}
}

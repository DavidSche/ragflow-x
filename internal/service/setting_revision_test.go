package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func TestSystemSettingsRuntimeApplyAndImmutableBaseline(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	cfg := config.Config{}
	if err := svc.InitializeSystemSettingsFromConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	initial, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil || initial == nil || initial.Revision != 1 {
		t.Fatalf("initial revision missing: %+v err=%v", initial, err)
	}
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: initial.Revision,
		Changes:          map[string]interface{}{"server.port": 9999},
	}); err == nil {
		t.Fatal("startup configuration must reject database override")
	}
	revision, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: initial.Revision,
		Changes:          map[string]interface{}{"gateway.max_conns": 40},
	})
	if err != nil {
		t.Fatal(err)
	}
	if revision.Revision != 2 {
		t.Fatalf("revision must be monotonic: %d", revision.Revision)
	}
	states, err := svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil || len(states) != 1 {
		t.Fatalf("runtime states: %+v err=%v", states, err)
	}
	if states[0].RuntimeRevisionID != revision.ID || states[0].ApplyStatus != model.RuntimeApplyApplied {
		t.Fatalf("runtime was not applied: %+v", states[0])
	}
	if svc.RoutePolicy.Mode != "recommend_only" {
		t.Fatalf("unexpected normalized route mode: %s", svc.RoutePolicy.Mode)
	}
}

func TestEditableNumericSystemSettingsHaveRangesAndRejectBoundaryViolations(t *testing.T) {
	for key, policy := range settingKeyPolicies {
		if !policy.Editable {
			continue
		}
		metadata, ok := settingKeyValidators[key]
		if !ok {
			t.Fatalf("editable setting %s has no validation metadata", key)
		}
		if metadata.Group == "" || metadata.Field == "" {
			t.Fatalf("editable setting %s has incomplete metadata: %+v", key, metadata)
		}
		if key != metadata.Group+"."+metadata.Field {
			t.Fatalf("setting %s has mismatched metadata key %s.%s", key, metadata.Group, metadata.Field)
		}
	}

	defaultSnapshot := defaultSystemSettingsSnapshot()
	groups := defaultSnapshot["groups"].(map[string]interface{})
	for key, metadata := range settingKeyValidators {
		if metadata.Type != "number" {
			continue
		}
		if metadata.Min > metadata.Max {
			t.Fatalf("setting %s has invalid range [%v, %v]", key, metadata.Min, metadata.Max)
		}
		groupKey, _, _ := strings.Cut(key, ".")
		defaultGroup, ok := groups[groupKey].(map[string]interface{})
		if !ok {
			t.Fatalf("setting %s references missing default group %s", key, groupKey)
		}
		defaultValue, err := toFloat64(defaultGroup[metadata.Field])
		if err != nil {
			t.Fatalf("setting %s has non-numeric default %v", key, defaultGroup[metadata.Field])
		}
		if defaultValue < metadata.Min || defaultValue > metadata.Max {
			t.Fatalf("setting %s default %v is outside [%v, %v]", key, defaultValue, metadata.Min, metadata.Max)
		}
		if err := validateSettingChange(key, metadata.Min-1); err == nil {
			t.Fatalf("setting %s accepted value below minimum", key)
		}
		if err := validateSettingChange(key, metadata.Max+1); err == nil {
			t.Fatalf("setting %s accepted value above maximum", key)
		}
		if err := validateSettingChange(key, metadata.Min); err != nil {
			t.Fatalf("setting %s rejected minimum: %v", key, err)
		}
		if err := validateSettingChange(key, metadata.Max); err != nil {
			t.Fatalf("setting %s rejected maximum: %v", key, err)
		}
	}
}

func TestSettingSecretVersionRollbackKeepsReferenceAndNoPlaintext(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	first, err := svc.UpdateSystemSettingSecret(ctx, "admin", "observability.metrics_token", "first-secret", "rotate metrics token", true)
	if err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.SecretReferences) != 1 || !strings.Contains(first.SnapshotJSON, "secret_refs") {
		t.Fatalf("secret reference missing: %+v", view.SecretReferences)
	}
	if strings.Contains(first.SnapshotJSON, "first-secret") || strings.Contains(view.SecretReferences["observability.metrics_token"]["id"].(string), "first-secret") {
		t.Fatal("plaintext must not enter revision or reference")
	}
	latest, err := svc.Store.GetLatestSettingSecretVersion(ctx, "observability.metrics_token")
	if err != nil || latest == nil || latest.Ciphertext == "" || latest.Fingerprint == "" {
		t.Fatalf("secret version missing: %+v err=%v", latest, err)
	}
	if strings.Contains(latest.Ciphertext, "first-secret") {
		t.Fatal("secret ciphertext must not contain plaintext")
	}
	second, err := svc.UpdateSystemSettingSecret(ctx, "admin", "observability.metrics_token", "second-secret", "rotate metrics token again", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RollbackSystemSettings(ctx, "admin", first.ID, "", true); err == nil {
		t.Fatal("rollback without an operation note must be rejected")
	}
	rolled, err := svc.RollbackSystemSettings(ctx, "admin", first.ID, "restore approved metrics token", true)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		SecretRefs map[string]map[string]interface{} `json:"secret_refs"`
	}
	if err := json.Unmarshal([]byte(rolled.SnapshotJSON), &snapshot); err != nil {
		t.Fatal(err)
	}
	reference := snapshot.SecretRefs["observability.metrics_token"]
	if reference == nil || reference["id"] == nil || reference["version"] != float64(1) {
		t.Fatalf("rollback must restore immutable secret reference: %+v", reference)
	}
	if second.Revision != first.Revision+1 || rolled.Revision != second.Revision+1 {
		t.Fatalf("rollback must create a new revision: first=%d second=%d rolled=%d", first.Revision, second.Revision, rolled.Revision)
	}
	if rolled.Note != "restore approved metrics token" {
		t.Fatalf("rollback must preserve the operator note: %q", rolled.Note)
	}
}

func TestAlertingWebhookSecretRotationEnforcesGuardsAndKeepsHistory(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	expectHTTP := func(err error, status, code int) {
		t.Helper()
		var he *httperr.Error
		if !errors.As(err, &he) || he.Status != status || he.Code != code {
			t.Fatalf("error = %#v, want HTTP %d / code %d", err, status, code)
		}
	}

	// Guards run before any mutation: uninitialized settings first.
	_, err := svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.webhook_secret", "first-secret", "rotate alert webhook secret", true)
	expectHTTP(err, 409, 40901)
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.webhook_secret", "first-secret", "rotate alert webhook secret", false)
	expectHTTP(err, 409, 40902)
	_, err = svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.webhook_secret", "first-secret", "short", true)
	expectHTTP(err, 400, 40098)
	_, err = svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.not_a_secret", "first-secret", "rotate alert webhook secret", true)
	expectHTTP(err, 400, 40098)
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil || current == nil || current.Revision != 1 {
		t.Fatalf("rejected rotations must not create a revision: current=%+v err=%v", current, err)
	}
	if latest, err := svc.Store.GetLatestSettingSecretVersion(ctx, "alerting.webhook_secret"); err != nil || latest != nil {
		t.Fatalf("rejected rotations must not create a secret version: latest=%+v err=%v", latest, err)
	}

	firstPlain, secondPlain := "alert-webhook-secret-v1", "alert-webhook-secret-v2"
	first, err := svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.webhook_secret", firstPlain, "rotate alert webhook secret v1", true)
	if err != nil {
		t.Fatal(err)
	}
	rawProvider, ok := svc.Store.(repository.RawDBProvider)
	if !ok {
		t.Fatal("store does not expose raw db")
	}
	loadRows := func() []struct {
		Version     int64
		Ciphertext  string
		Fingerprint string
	} {
		t.Helper()
		rows, err := rawProvider.RawDB().QueryContext(ctx,
			"SELECT version, ciphertext, fingerprint FROM rgx_setting_secret_version WHERE secret_key = ? ORDER BY version",
			"alerting.webhook_secret")
		if err != nil {
			t.Fatal(err)
		}
		var out []struct {
			Version     int64
			Ciphertext  string
			Fingerprint string
		}
		for rows.Next() {
			var row struct {
				Version     int64
				Ciphertext  string
				Fingerprint string
			}
			if err := rows.Scan(&row.Version, &row.Ciphertext, &row.Fingerprint); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	firstRows := loadRows()
	if len(firstRows) != 1 || firstRows[0].Version != 1 || firstRows[0].Ciphertext == "" || firstRows[0].Fingerprint == "" {
		t.Fatalf("first secret version not persisted correctly: %+v", firstRows)
	}
	if strings.Contains(first.SnapshotJSON, firstPlain) || strings.Contains(firstRows[0].Ciphertext, firstPlain) {
		t.Fatal("plaintext must not enter the revision snapshot or ciphertext")
	}
	var firstSnapshot struct {
		SecretRefs map[string]map[string]interface{} `json:"secret_refs"`
		Groups     map[string]map[string]interface{} `json:"groups"`
	}
	if err := json.Unmarshal([]byte(first.SnapshotJSON), &firstSnapshot); err != nil {
		t.Fatal(err)
	}
	firstRef := firstSnapshot.SecretRefs["alerting.webhook_secret"]
	if firstRef == nil || firstRef["version"] != float64(1) {
		t.Fatalf("first alerting secret reference missing: %+v", firstRef)
	}
	for _, webhook := range firstSnapshot.Groups["alerting"]["webhooks"].([]interface{}) {
		if _, hasSecret := webhook.(map[string]interface{})["secret"]; hasSecret {
			t.Fatal("alerting webhook snapshot must never carry a secret field")
		}
	}

	second, err := svc.UpdateSystemSettingSecret(ctx, "admin", "alerting.webhook_secret", secondPlain, "rotate alert webhook secret v2", true)
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision != first.Revision+1 {
		t.Fatalf("rotation must append one revision: first=%d second=%d", first.Revision, second.Revision)
	}
	if strings.Contains(second.SnapshotJSON, secondPlain) || strings.Contains(second.SnapshotJSON, firstPlain) {
		t.Fatal("rotated snapshot must not contain any plaintext secret")
	}
	var secondSnapshot struct {
		SecretRefs map[string]map[string]interface{} `json:"secret_refs"`
	}
	if err := json.Unmarshal([]byte(second.SnapshotJSON), &secondSnapshot); err != nil {
		t.Fatal(err)
	}
	secondRef := secondSnapshot.SecretRefs["alerting.webhook_secret"]
	if secondRef == nil || secondRef["version"] != float64(2) || secondRef["id"] == firstRef["id"] {
		t.Fatalf("second reference must point at a new version: first=%+v second=%+v", firstRef, secondRef)
	}

	secondRows := loadRows()
	if len(secondRows) != 2 || secondRows[0] != firstRows[0] {
		t.Fatalf("rotation must preserve version 1 byte-for-byte and append version 2: %+v", secondRows)
	}
	if secondRows[1].Version != 2 || secondRows[1].Ciphertext == secondRows[0].Ciphertext || secondRows[1].Fingerprint == secondRows[0].Fingerprint {
		t.Fatalf("version 2 must carry distinct ciphertext and fingerprint: %+v", secondRows)
	}
	for _, row := range secondRows {
		if strings.Contains(row.Ciphertext, firstPlain) || strings.Contains(row.Ciphertext, secondPlain) || strings.Contains(row.Fingerprint, secondPlain) {
			t.Fatal("persisted version must not contain plaintext")
		}
	}
	if got, err := svc.SettingSecretValue(ctx, "alerting.webhook_secret"); err != nil || got != secondPlain {
		t.Fatalf("effective alerting secret = %q err=%v, want rotated value", got, err)
	}
	latest, err := svc.Store.GetLatestSettingSecretVersion(ctx, "alerting.webhook_secret")
	if err != nil || latest == nil || latest.Version != 2 {
		t.Fatalf("latest secret version = %+v err=%v", latest, err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	viewRef := view.SecretReferences["alerting.webhook_secret"]
	if viewRef == nil || viewRef["version"] != float64(2) {
		t.Fatalf("settings view must expose version 2 only by reference: %+v", viewRef)
	}
	viewJSON, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(viewJSON), firstPlain) || strings.Contains(string(viewJSON), secondPlain) {
		t.Fatal("settings view must not leak plaintext")
	}
}

func TestSystemSettingsCoversSecurityObservabilityApprovalAndAlerting(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	cfg := config.Config{}
	cfg.Security = config.Security{
		AllowedOrigins:        []string{"https://console.example.com"},
		AllowedMethods:        []string{"GET", "POST"},
		AllowedHeaders:        []string{"Content-Type", "Authorization"},
		AllowCredentials:      true,
		MaxAgeSec:             600,
		HSTSEnabled:           true,
		HSTSMaxAgeSec:         31536000,
		HSTSIncludeSubdomains: true,
		ContentSecurityPolicy: "default-src 'none'",
		FrameOptions:          "DENY",
		MaxRequestBytes:       26214400,
	}
	cfg.Observability = config.Observability{
		MetricsEnabled:    true,
		MetricsPath:       "/metrics",
		MetricsNamespace:  "ragflow_x",
		MetricsToken:      "initial-metrics-secret",
		MetricsAllowCIDRs: []string{"10.0.0.0/8"},
		OTLPEndpoint:      "http://otel.example.com",
		ServiceName:       "ragflow-x",
		SampleRatio:       0.5,
	}
	cfg.Approval = config.Approval{
		Enabled:               true,
		DefaultExpireHours:    72,
		ExecutionMaxRetries:   3,
		ExpireScanIntervalSec: 3600,
		ReminderBeforeHours:   24,
		RetentionDays:         365,
		PolicyCacheTTLSec:     30,
		NotifyWebhook:         "https://approval.example.com/hook",
		NotifyWebhookSecret:   "initial-approval-secret",
	}
	cfg.Alerting = config.Alerting{
		Enabled:     true,
		ThrottleSec: 60,
		Webhooks:    []config.Webhook{{Name: "ops", URL: "https://alerts.example.com/hook", Secret: "initial-alerting-secret", Enabled: true}},
	}
	svc.SetSecurityConfig(cfg.Security)
	svc.SetObservabilityConfig(cfg.Observability)
	svc.SetAlertingConfig(cfg.Alerting)
	svc.SetApprovalConfig(cfg.Approval)
	if err := svc.InitializeSystemSettingsFromConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expectedKeys := []string{
		"security.allowed_origins", "security.allow_credentials", "security.max_request_bytes",
		"security.max_upload_bytes",
		"security.allow_private_provider_base_url", "observability.metrics_enabled",
		"observability.metrics_allow_cidrs", "observability.tracing_enabled", "observability.sample_ratio",
		"approval.enabled", "approval.notify_webhook", "approval.expire_scan_interval_sec",
		"alerting.enabled", "alerting.throttle_sec", "alerting.webhooks",
	}
	for _, key := range expectedKeys {
		parts := strings.SplitN(key, ".", 2)
		if _, ok := view.Groups[parts[0]][parts[1]]; !ok {
			t.Fatalf("system setting missing: %s", key)
		}
	}
	for _, secretKey := range []string{"observability.metrics_token", "approval.notify_webhook_secret", "alerting.webhook_secret"} {
		if _, ok := view.SecretReferences[secretKey]; !ok {
			t.Fatalf("secret reference missing: %s", secretKey)
		}
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil || current == nil {
		t.Fatalf("current revision missing: %+v err=%v", current, err)
	}
	for _, secret := range []string{"initial-metrics-secret", "initial-approval-secret", "initial-alerting-secret"} {
		if strings.Contains(current.SnapshotJSON, secret) {
			t.Fatalf("plaintext secret leaked into snapshot: %s", secret)
		}
	}
	if svc.CurrentObservabilityConfig().MetricsToken != "initial-metrics-secret" ||
		svc.ApprovalConfig().NotifyWebhookSecret != "initial-approval-secret" {
		t.Fatalf("secrets were not applied to runtime: metrics=%v approval=%v",
			svc.CurrentObservabilityConfig().MetricsToken, svc.ApprovalConfig().NotifyWebhookSecret)
	}
	if svc.CurrentSecurityConfig().ContentSecurityPolicy != "default-src 'none'" ||
		!svc.CurrentAlertingConfig().Enabled {
		t.Fatalf("configuration groups were not applied to runtime")
	}

	revision, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision,
		Changes: map[string]interface{}{
			"security.allowed_origins": []interface{}{"https://new.example.com"},
			"approval.enabled":         false,
			"alerting.webhooks": []interface{}{
				map[string]interface{}{"name": "ops", "type": "dingtalk", "url": "https://new.example.com/hook", "enabled": true},
				map[string]interface{}{"name": "am", "type": "alertmanager", "url": "http://alertmanager.internal:9093/api/v2/alerts", "enabled": true},
			},
		},
		Confirmed: true,
		Note:      "apply reviewed security, approval and alerting changes",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.CurrentSecurityConfig().AllowedOrigins) != 1 ||
		svc.CurrentSecurityConfig().AllowedOrigins[0] != "https://new.example.com" ||
		svc.ApprovalConfig().Enabled ||
		len(svc.CurrentAlertingConfig().Webhooks) != 2 ||
		svc.CurrentAlertingConfig().Webhooks[0].URL != "https://new.example.com/hook" ||
		svc.CurrentAlertingConfig().Webhooks[0].Type != "dingtalk" ||
		svc.CurrentAlertingConfig().Webhooks[1].Type != "alertmanager" {
		t.Fatalf("runtime settings were not hot reloaded: %+v %+v %+v",
			svc.CurrentSecurityConfig(), svc.ApprovalConfig(), svc.CurrentAlertingConfig())
	}
	if revision.Revision <= current.Revision {
		t.Fatalf("revision must increase: current=%d revision=%d", current.Revision, revision.Revision)
	}
}

// ScenarioID: SC-SETTING-001
func TestP0_SETTING_001_SystemSettingsValidatesHighRiskValues(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key   string
		value interface{}
	}{
		{"security.allowed_origins", []interface{}{"*"}},
		{"security.frame_options", "NEVER"},
		{"observability.metrics_allow_cidrs", []interface{}{"not-cidr"}},
		{"observability.sample_ratio", 1.2},
		{"alerting.webhooks", []interface{}{map[string]interface{}{"name": "ops", "url": "http://bad url", "enabled": true}}},
		{"alerting.webhooks", []interface{}{map[string]interface{}{"name": "ops", "type": "slack", "url": "https://new.example.com/hook", "enabled": true}}},
	}
	for _, item := range cases {
		if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
			ExpectedRevision: view.Revision,
			Changes:          map[string]interface{}{item.key: item.value},
		}); err == nil {
			t.Fatalf("expected invalid value to be rejected: %s=%v", item.key, item.value)
		}
	}
}

// ScenarioID: SC-SETTING-001
func TestP0_SETTING_001_SystemSettingsRequiresHighRiskConfirmation(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change := map[string]interface{}{"routing.default_mode": "auto_low_risk"}
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision, Changes: change, Note: "enable low-risk auto routing", Confirmed: false,
	}); err == nil {
		t.Fatal("high-risk settings require explicit confirmation")
	}
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision, Changes: change, Note: "short", Confirmed: true,
	}); err == nil {
		t.Fatal("high-risk settings require an operation note")
	}
	revision, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision, Changes: change,
		Note: "enable low-risk auto routing for approved assistants", Confirmed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if revision.Revision != view.Revision+1 || svc.RoutePolicy.Mode != "auto_low_risk" {
		t.Fatalf("confirmed high-risk settings were not applied: %+v", revision)
	}
}

// ScenarioID: SC-SETTING-001
// The trace UI deep-link template (doc/104 §15) is deployment-controlled:
// GET /system/settings must expose it read-only and PATCH must reject edits.
func TestSystemSettingsExposesTraceUITemplateReadOnly(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	cfg := config.Config{}
	cfg.Observability = config.Observability{
		TracingEnabled:     true,
		OTLPEndpoint:       "http://collector:4318",
		TraceUIURLTemplate: "https://grafana.example.com/trace/{trace_id}?span={span_id}",
		ServiceName:        "ragflow-x",
	}
	svc.SetObservabilityConfig(cfg.Observability)
	if err := svc.InitializeSystemSettingsFromConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	itemValue, ok := view.Groups["observability"]["otel_trace_ui_url_template"]
	if !ok {
		t.Fatal("otel_trace_ui_url_template missing from system settings view")
	}
	item, ok := itemValue.(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected setting item shape: %+v", itemValue)
	}
	if item["effective"] != "https://grafana.example.com/trace/{trace_id}?span={span_id}" {
		t.Fatalf("unexpected effective template: %+v", item["effective"])
	}
	if editable, _ := item["editable"].(bool); editable {
		t.Fatalf("trace ui template must be read-only: %+v", item)
	}
	if item["source"] != "yaml_env" {
		t.Fatalf("trace ui template source must be yaml_env: %+v", item["source"])
	}

	// PATCH must reject the read-only key (40098 unsupported/forbidden).
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision,
		Changes:          map[string]interface{}{"observability.otel_trace_ui_url_template": "https://evil.example.com/{trace_id}"},
		Note:             "attempt to override deployment-controlled trace ui template",
		Confirmed:        true,
	}); err == nil {
		t.Fatal("trace ui template must not be editable via the settings API")
	}
	if got := svc.CurrentObservabilityConfig().TraceUIURLTemplate; got != "https://grafana.example.com/trace/{trace_id}?span={span_id}" {
		t.Fatalf("runtime template changed through settings API: %q", got)
	}
}

// An empty database snapshot must never clobber a configured template: the
// template comes from yaml/env and stays stable across revisions.
func TestSystemSettingsKeepsTraceUITemplateAcrossRevisions(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	cfg := config.Config{}
	cfg.Observability = config.Observability{
		TraceUIURLTemplate: "https://jaeger.example.com/trace/{trace_id}?uiFind={span_id}",
	}
	svc.SetObservabilityConfig(cfg.Observability)
	if err := svc.InitializeSystemSettingsFromConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: view.Revision,
		Changes:          map[string]interface{}{"alerting.throttle_sec": int64(90)},
		Note:             "unrelated change keeps trace ui template",
	}); err != nil {
		t.Fatal(err)
	}
	if got := svc.CurrentObservabilityConfig().TraceUIURLTemplate; got != "https://jaeger.example.com/trace/{trace_id}?uiFind={span_id}" {
		t.Fatalf("template lost across revisions: %q", got)
	}
}

// TestDeploymentStateKeepsApplyAndHeartbeatApart is the N-03 guard (doc/339 §4).
//
// The shipped defect was one word, `degraded`, for two unrelated failures: a process that
// never applied the revision, and a process that applied it and then went quiet. The host
// that exposed it had been "degraded" for five days while every instance reported the desired
// revision applied — the reading was not wrong so much as unreadable, and it invited the
// conclusion "the settings are broken" for a host that had simply not re-reported.
//
// So the test asserts three things per case: the rollup, the two facts separately, and that
// the basis carries the numbers (a verdict without a reading is what made this field hard to
// trust in the first place).
func TestDeploymentStateKeepsApplyAndHeartbeatApart(t *testing.T) {
	desired := &model.SettingRevision{ID: "rev-7"}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const timeout = 90

	old := func(id string) model.RuntimeSettingInstanceState {
		return model.RuntimeSettingInstanceState{
			RuntimeInstanceID: id, RuntimeRevisionID: desired.ID,
			ApplyStatus: model.RuntimeApplyApplied, LastSeenAt: now.Add(-5 * time.Second),
		}
	}
	// Stale but inside the retention window (20 x 90 s = 30 min): quiet, not gone. The
	// expired case is covered separately in TestExpiredInstancesDoNotVoteOnTheDeploymentReading.
	staleApplied := old("quiet")
	staleApplied.LastSeenAt = now.Add(-5 * time.Minute)
	notApplied := model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "behind", RuntimeRevisionID: "rev-6",
		ApplyStatus: model.RuntimeApplyApplied, LastSeenAt: now.Add(-5 * time.Second),
	}
	pending := model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "half", RuntimeRevisionID: desired.ID,
		ApplyStatus: model.RuntimeApplyPending, LastSeenAt: now.Add(-5 * time.Second),
	}

	cases := []struct {
		name          string
		desired       *model.SettingRevision
		states        []model.RuntimeSettingInstanceState
		wantRollup    string
		wantApply     string
		wantHeartbeat string
	}{
		{"no revision written", nil, nil, DeploymentRollupNotInitialized, DeploymentApplyNone, DeploymentHeartbeatNone},
		{"nothing reported", desired, nil, DeploymentRollupNoInstances, DeploymentApplyNone, DeploymentHeartbeatNone},
		{"applied and fresh", desired, []model.RuntimeSettingInstanceState{old("a"), old("b")}, DeploymentRollupAppliedFresh, DeploymentApplyApplied, DeploymentHeartbeatFresh},
		// The N-03 case: applied, but nothing has confirmed it lately. It must NOT read as
		// "not applied", and it must NOT read as in effect either.
		{"applied but quiet", desired, []model.RuntimeSettingInstanceState{staleApplied}, DeploymentRollupAppliedStale, DeploymentApplyApplied, DeploymentHeartbeatStale},
		// Requiring *every* retained row to be fresh made a healthy host read `stale` for 20
		// minutes after every rollout (the replaced container's row is retained as evidence).
		// `heartbeat` now answers "is anybody still confirming?", and the distribution is
		// carried as numbers: one quiet instance must show up in Fresh/Instances, not kill
		// the word.
		{"one quiet instance is a count, not a dead fleet", desired, []model.RuntimeSettingInstanceState{old("a"), staleApplied}, DeploymentRollupAppliedFresh, DeploymentApplyApplied, DeploymentHeartbeatFresh},
		{"an instance on the previous revision", desired, []model.RuntimeSettingInstanceState{old("a"), notApplied}, DeploymentRollupPartial, DeploymentApplyPartial, DeploymentHeartbeatFresh},
		{"nobody applied it", desired, []model.RuntimeSettingInstanceState{notApplied}, DeploymentRollupNotApplied, DeploymentApplyNotApplied, DeploymentHeartbeatFresh},
		{"apply reported but pending", desired, []model.RuntimeSettingInstanceState{pending}, DeploymentRollupNotApplied, DeploymentApplyNotApplied, DeploymentHeartbeatFresh},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deploymentState(tc.desired, tc.states, timeout, now)
			if got.Rollup != tc.wantRollup {
				t.Errorf("rollup = %q, want %q", got.Rollup, tc.wantRollup)
			}
			if got.View.Apply != tc.wantApply {
				t.Errorf("apply = %q, want %q", got.View.Apply, tc.wantApply)
			}
			if got.View.Heartbeat != tc.wantHeartbeat {
				t.Errorf("heartbeat = %q, want %q", got.View.Heartbeat, tc.wantHeartbeat)
			}
			if got.View.Instances != len(tc.states) && tc.desired != nil {
				t.Errorf("instances = %d, want %d", got.View.Instances, len(tc.states))
			}
			if got.View.Fresh > got.View.Instances || got.View.Applied > got.View.Instances {
				t.Errorf("nonsense distribution: %+v", got.View)
			}
			// The numbers the UI localizes. `timeout_sec` and `revision_id` must always be
			// filled; `newest_age_sec` must be nil — never 0 — when nobody reported.
			if got.View.TimeoutSec != timeout {
				t.Errorf("timeout_sec = %d, want %d", got.View.TimeoutSec, timeout)
			}
			if len(tc.states) == 0 {
				if got.View.NewestAgeSec != nil {
					t.Errorf("newest_age_sec = %d with no reports, want null", *got.View.NewestAgeSec)
				}
			} else if got.View.NewestAgeSec == nil {
				t.Error("newest_age_sec is null although instances reported")
			}
			if strings.TrimSpace(got.View.Basis) == "" {
				t.Error("basis is empty — a verdict without a reading is the defect this field had")
			}
			if tc.states != nil && !strings.Contains(got.View.Basis, "instance(s)") {
				t.Errorf("basis does not carry the instance count: %q", got.View.Basis)
			}
			// The word that merged the two facts must not come back.
			if got.Rollup == "degraded" || got.Rollup == "consistent" {
				t.Errorf("rollup reused the collapsed vocabulary %q", got.Rollup)
			}
		})
	}

	t.Run("the quiet host keeps its applied reading and says how long", func(t *testing.T) {
		got := deploymentState(desired, []model.RuntimeSettingInstanceState{staleApplied}, timeout, now)
		if !strings.Contains(got.View.Basis, "5m0s ago") {
			t.Errorf("basis must carry the heartbeat age, got %q", got.View.Basis)
		}
		if !strings.Contains(got.View.Basis, "1/1 instance(s)") {
			t.Errorf("basis must carry the applied count, got %q", got.View.Basis)
		}
	})

	t.Run("a mixed rollout names every revision it saw", func(t *testing.T) {
		got := deploymentState(desired, []model.RuntimeSettingInstanceState{old("a"), notApplied}, timeout, now)
		if !strings.Contains(got.View.Basis, "rev-6") || !strings.Contains(got.View.Basis, desired.ID) {
			t.Errorf("basis must name the revisions in the rollout, got %q", got.View.Basis)
		}
	})
}

// TestExpiredInstancesDoNotVoteOnTheDeploymentReading is the second half of N-03.
//
// Making the field honest was not enough: the rollup was computed over every row ever
// written, and every container restart writes a new row (the default instance id is derived
// from the hostname). The test host carried seven rows, six of them containers that had been
// gone for days, so `applied_fresh` was arithmetically unreachable — a reading that can never
// be green is a broken reading, not a strict one.
//
// The rule under test: a row silent for more than RuntimeInstanceRetentionFactor timeouts is
// kept as evidence but stops voting, `ignored` counts it, and `basis` says so out loud.
func TestExpiredInstancesDoNotVoteOnTheDeploymentReading(t *testing.T) {
	desired := &model.SettingRevision{ID: "rev-9"}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const timeout = 60
	retention := time.Duration(timeout*RuntimeInstanceRetentionFactor) * time.Second

	live := model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "current", RuntimeRevisionID: desired.ID,
		ApplyStatus: model.RuntimeApplyApplied, LastSeenAt: now.Add(-2 * time.Second),
	}
	dead := model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "gone", RuntimeRevisionID: "rev-8",
		ApplyStatus: model.RuntimeApplyApplied, LastSeenAt: now.Add(-99 * time.Hour),
	}
	quiet := model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "quiet", RuntimeRevisionID: desired.ID,
		ApplyStatus: model.RuntimeApplyApplied, LastSeenAt: now.Add(-5 * time.Minute),
	}

	t.Run("a dead sibling no longer blocks a green reading", func(t *testing.T) {
		got := deploymentState(desired, []model.RuntimeSettingInstanceState{live, dead}, timeout, now)
		if got.Rollup != DeploymentRollupAppliedFresh {
			t.Fatalf("rollup = %s, want %s (basis %q)", got.Rollup, DeploymentRollupAppliedFresh, got.View.Basis)
		}
		if got.View.Ignored != 1 {
			t.Fatalf("ignored = %d, want 1", got.View.Ignored)
		}
		if !strings.Contains(got.View.Basis, "1 instance(s) silent beyond") {
			t.Fatalf("basis must name the omission: %q", got.View.Basis)
		}
		// The denominator is the retained set, not the raw row count: "1/1 instance(s)".
		if !strings.Contains(got.View.Basis, "1/1 instance(s)") {
			t.Fatalf("basis counts expired rows in the denominator: %q", got.View.Basis)
		}
	})

	t.Run("quiet is stale, dead is expired", func(t *testing.T) {
		if state := runtimeInstanceState(quiet, timeout, now); state != DeploymentHeartbeatStale {
			t.Fatalf("5m-silent instance = %s, want stale", state)
		}
		if state := runtimeInstanceState(dead, timeout, now); state != DeploymentHeartbeatExpired {
			t.Fatalf("99h-silent instance = %s, want expired", state)
		}
	})

	t.Run("the boundary is exactly the retention window", func(t *testing.T) {
		inside := live
		inside.LastSeenAt = now.Add(-retention + time.Second)
		if state := runtimeInstanceState(inside, timeout, now); state != DeploymentHeartbeatStale {
			t.Fatalf("just inside retention = %s, want stale", state)
		}
		outside := live
		outside.LastSeenAt = now.Add(-retention - time.Second)
		if state := runtimeInstanceState(outside, timeout, now); state != DeploymentHeartbeatExpired {
			t.Fatalf("just outside retention = %s, want expired", state)
		}
	})

	t.Run("nothing left to count is no_instances, not green", func(t *testing.T) {
		got := deploymentState(desired, []model.RuntimeSettingInstanceState{dead}, timeout, now)
		if got.Rollup != DeploymentRollupNoInstances {
			t.Fatalf("rollup = %s, want %s", got.Rollup, DeploymentRollupNoInstances)
		}
		if got.View.Apply != DeploymentApplyNone || got.View.Heartbeat != DeploymentHeartbeatNone {
			t.Fatalf("expired-only must not claim facts: %+v", got.View)
		}
		if !strings.Contains(got.View.Basis, "silent beyond") {
			t.Fatalf("basis must say why nothing counts: %q", got.View.Basis)
		}
		// "nobody is alive, and the last sign of life was 99 hours ago" is a different page
		// from "nobody has ever reported": the age survives even when the row stops voting.
		if got.View.NewestAgeSec == nil {
			t.Fatal("newest_age_sec is null although a (dead) instance had reported")
		}
		if age := *got.View.NewestAgeSec; age < 99*3600 {
			t.Fatalf("newest_age_sec = %d, want ~99h from the dead row", age)
		}
	})

	t.Run("a zero timeout keeps the old behaviour instead of expiring everything", func(t *testing.T) {
		// timeout=0 means "do not judge liveness" (the shipped default for setups that
		// never configured a heartbeat). Nothing may be dropped in that mode.
		got := deploymentState(desired, []model.RuntimeSettingInstanceState{quiet}, 0, now)
		if got.Rollup != DeploymentRollupAppliedFresh || got.View.Ignored != 0 {
			t.Fatalf("timeout=0 rollup = %s ignored = %d, want applied_fresh/0", got.Rollup, got.View.Ignored)
		}
	})
}

// TestBootingOntoAnExistingRevisionRegistersTheProcess is the defect that made the reading
// above meaningless: only the settings-change path ever wrote "I am here". A container that
// restarted onto revision 29 applied the snapshot and then told nobody — the 151 host had no
// row at all for the process that was serving the request.
func TestBootingOntoAnExistingRevisionRegistersTheProcess(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil || current == nil {
		t.Fatalf("no current revision: %v", err)
	}
	instanceID, identity := svc.runtimeInstanceID()

	// Simulate the row of a previous boot on the same host: older revision, old heartbeat.
	stale := time.Now().UTC().Add(-72 * time.Hour)
	if err := svc.Store.UpsertRuntimeSettingInstanceState(ctx, &model.RuntimeSettingInstanceState{
		RuntimeInstanceID: instanceID, InstanceIdentity: identity,
		RuntimeRevisionID: "older-revision", ApplyStatus: model.RuntimeApplyApplied,
		LastSeenAt: stale, CreatedAt: stale, UpdatedAt: stale,
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	states, err := svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, state := range states {
		if state.RuntimeInstanceID != instanceID {
			continue
		}
		found = true
		if state.RuntimeRevisionID != current.ID {
			t.Fatalf("boot registered revision %s, want %s", state.RuntimeRevisionID, current.ID)
		}
		if state.ApplyStatus != model.RuntimeApplyApplied {
			t.Fatalf("boot apply status = %s, want applied", state.ApplyStatus)
		}
		if time.Since(state.LastSeenAt) > time.Minute {
			t.Fatalf("boot did not refresh last_seen_at: %s", state.LastSeenAt)
		}
	}
	if !found {
		t.Fatalf("boot left no row for %s: %+v", instanceID, states)
	}

	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A freshly booted process is inside the heartbeat window, so the reading is green —
	// unless the snapshot asked for a restart, which is its own honest answer.
	if view.DeploymentEffectiveState == DeploymentRollupNoInstances ||
		view.DeploymentEffectiveState == DeploymentRollupNotApplied {
		t.Fatalf("freshly booted process rolled up as %s (basis %q)", view.DeploymentEffectiveState, view.DeploymentState.Basis)
	}
}

// TestRefreshRuntimeHeartbeatKeepsTheProcessFresh guards the loop in cmd/server: without it
// the row goes stale one timeout after boot and no reading can ever be fresh again.
func TestRefreshRuntimeHeartbeatKeepsTheProcessFresh(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	svc.SetRuntimeConfig(config.Runtime{HeartbeatTimeoutSec: 60})
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	instanceID, identity := svc.runtimeInstanceID()
	// Ten minutes of silence: stale but not expired, exactly the state a server without a
	// heartbeat loop reaches one minute after boot.
	silent := time.Now().UTC().Add(-10 * time.Minute)
	if err := svc.Store.UpsertRuntimeSettingInstanceState(ctx, &model.RuntimeSettingInstanceState{
		RuntimeInstanceID: instanceID, InstanceIdentity: identity,
		RuntimeRevisionID: "whatever", ApplyStatus: model.RuntimeApplyApplied,
		LastSeenAt: silent, CreatedAt: silent, UpdatedAt: silent,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RefreshRuntimeHeartbeat(ctx); err != nil {
		t.Fatalf("refresh must be a no-op before the process asserts anything, got %v", err)
	}
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RefreshRuntimeHeartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	states, err := svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states {
		if state.RuntimeInstanceID != instanceID {
			continue
		}
		if time.Since(state.LastSeenAt) > 30*time.Second {
			t.Fatalf("heartbeat did not refresh last_seen_at: %s", state.LastSeenAt)
		}
		// A heartbeat is not a status report: it must not re-assert apply status, and it
		// must not rewrite created_at (a `Save` of the whole row would, which is why the
		// repository got a dedicated touch-only update).
		if state.ApplyStatus != model.RuntimeApplyApplied {
			t.Fatalf("heartbeat changed apply status to %s", state.ApplyStatus)
		}
		if state.CreatedAt.After(state.UpdatedAt) {
			t.Fatalf("touch rewrote created_at (%s) past updated_at (%s)", state.CreatedAt, state.UpdatedAt)
		}
		return
	}
	t.Fatalf("no row for %s after boot: %+v", instanceID, states)
}

// The wire contract for a missing heartbeat: JSON `null`, not 0 and not an omitted key.
// A client that reads `newest_age_sec ?? 0` would print "0s ago" for a deployment that has
// never phoned home, which is the one thing this field exists to prevent.
func TestDeploymentStateWireKeepsMissingHeartbeatNull(t *testing.T) {
	payload, err := json.Marshal(DeploymentStateView{
		Apply:      DeploymentApplyNone,
		Heartbeat:  DeploymentHeartbeatNone,
		TimeoutSec: 90,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	value, present := decoded["newest_age_sec"]
	if !present {
		t.Fatalf("newest_age_sec disappeared from the payload: %s", payload)
	}
	if value != nil {
		t.Fatalf("newest_age_sec = %v, want null for \"never reported\": %s", value, payload)
	}

	age := 17
	payload, err = json.Marshal(DeploymentStateView{NewestAgeSec: &age})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(payload), `"newest_age_sec":17`) {
		t.Fatalf("newest_age_sec is not the plain number of seconds: %s", payload)
	}
}

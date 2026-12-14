package obs

// ScenarioID: SC-OBS-001

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ragflow-x/ragflow-x/internal/engdocs"
)

type prometheusRuleFile struct {
	Groups []prometheusRuleGroup `yaml:"groups"`
}

type prometheusRuleGroup struct {
	Name     string                `yaml:"name"`
	Interval string                `yaml:"interval"`
	Rules    []prometheusAlertRule `yaml:"rules"`
}

type prometheusAlertRule struct {
	Alert       string            `yaml:"alert"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

func TestOBS_003_PrometheusAlertRulesMatchOperationalThresholds(t *testing.T) {
	path := "../../config/observability/prometheus-alerts.yml"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Prometheus alert rules: %v", err)
	}
	var file prometheusRuleFile
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decode Prometheus alert rules: %v", err)
	}
	if len(file.Groups) != 1 || file.Groups[0].Name != "ragflow-x-operational-contracts" || file.Groups[0].Interval != "30s" {
		t.Fatalf("unexpected Prometheus rule groups: %+v", file.Groups)
	}

	rules := make(map[string]prometheusAlertRule, len(file.Groups[0].Rules))
	engineeringDocs := engdocs.PresentFromWorkingDirectory()
	if !engineeringDocs {
		t.Logf("runbook existence not verified: %s", engdocs.SkipReason)
	}
	for _, rule := range file.Groups[0].Rules {
		if rule.Alert == "" || strings.TrimSpace(rule.Expr) == "" {
			t.Fatalf("incomplete Prometheus rule: %+v", rule)
		}
		if rules[rule.Alert].Alert != "" {
			t.Fatalf("duplicate Prometheus alert %q", rule.Alert)
		}
		if rule.Labels["service"] != "ragflow-x" {
			t.Fatalf("alert %q missing service label: %+v", rule.Alert, rule.Labels)
		}
		if rule.Annotations["summary"] == "" || rule.Annotations["description"] == "" {
			t.Fatalf("alert %q missing operator guidance: %+v", rule.Alert, rule.Annotations)
		}
		runbook := rule.Annotations["runbook"]
		if runbook == "" || strings.Contains(runbook, "..") {
			t.Fatalf("alert %q has unexpected runbook %q", rule.Alert, rule.Annotations["runbook"])
		}
		// The runbook targets are engineering docs (doc/develop, doc/operations/runbooks),
		// which are intentionally not shipped: only doc/user/** is published. The
		// path shape above is still enforced everywhere; existence is only
		// verifiable in a checkout that has the engineering doc tree.
		if engineeringDocs {
			if _, err := os.Stat(filepath.Join("..", "..", runbook)); err != nil {
				t.Fatalf("alert %q runbook %q is missing: %v", rule.Alert, runbook, err)
			}
		}
		rules[rule.Alert] = rule
	}

	expected := map[string]struct {
		expression string
		pendingFor string
		severity   string
	}{
		"AlertDeliveryCompensationSkippedHigh": {
			expression: "increase(ragflow_x_alert_delivery_compensation_skipped_total[15m]) > 50",
			pendingFor: "5m", severity: "warning",
		},
		"AlertDeliveryAbandoned": {
			expression: "increase(ragflow_x_alert_delivery_compensation_abandoned_total[15m]) > 0",
			pendingFor: "0m", severity: "critical",
		},
		"AlertDeliveryFencedResult": {
			expression: "increase(ragflow_x_alert_delivery_compensation_fenced_total[5m]) > 0",
			pendingFor: "0m", severity: "critical",
		},
		"CompilationUpstreamStalled": {
			expression: "max by (tenant_id, kind) (ragflow_x_compilation_upstream_stall_seconds) > 86400",
			pendingFor: "10m", severity: "critical",
		},
		"CompilationUnknownAgeWarning": {
			expression: "max by (tenant_id, kind) (ragflow_x_compilation_unknown_age_seconds) > 86400",
			pendingFor: "10m", severity: "warning",
		},
		"CompilationUnknownAgeCritical": {
			expression: "max by (tenant_id, kind) (ragflow_x_compilation_unknown_age_seconds) > 259200",
			pendingFor: "10m", severity: "critical",
		},
		"EnhancementBudgetRejected": {
			expression: "increase(ragflow_x_enhancement_budget_rejected_total[15m]) > 0",
			pendingFor: "0m", severity: "warning",
		},
		"ResourceSyncItemsFailedHigh": {
			expression: `increase(ragflow_x_resource_sync_items_total{status="failed"}[15m]) > 5`,
			pendingFor: "10m", severity: "warning",
		},
		"ResourceSyncStaleRunRecovered": {
			expression: "increase(ragflow_x_resource_sync_stale_runs_total[15m]) > 0",
			pendingFor: "0m", severity: "critical",
		},
		"ResourceSyncProgressStalled": {
			expression: `ragflow_x_resource_sync_run_progress{kind="total"} > 0 and on(source_id) sum by (source_id) (increase(ragflow_x_resource_sync_items_total[30m])) == 0`,
			pendingFor: "10m", severity: "critical",
		},
		// 137 §11.1 Security/Permission Gate alerts (M211).
		"MemorySearchUnauthorizedFilter": {
			expression: `increase(ragflow_x_memory_search_authorized_filter_total{result="unauthorized"}[15m]) > 0`,
			pendingFor: "0m", severity: "critical",
		},
		"ContextPreModelAuthError": {
			expression: `increase(ragflow_x_context_pre_model_auth_total{result="error"}[15m]) > 0`,
			pendingFor: "5m", severity: "warning",
		},
		"MemoryPrincipalMappingFailure": {
			expression: `increase(ragflow_x_memory_dispatch_principal_mapping_total{result="failure"}[15m]) > 0`,
			pendingFor: "5m", severity: "warning",
		},
		"MemoryUnauthorizedExternalDispatch": {
			expression: "increase(ragflow_x_memory_dispatch_unauthorized_external_dispatch_total[15m]) > 0",
			pendingFor: "0m", severity: "critical",
		},
		"MemoryRevocationInvalidationAnomaly": {
			expression: `increase(ragflow_x_memory_dispatch_pending_invalidated_total{reason_class="user_action"}[30m]) > 0 and increase(ragflow_x_memory_dispatch_revocation_event_total[30m]) == 0`,
			pendingFor: "10m", severity: "critical",
		},
		// 137 §11.1 Operational Alert additions (M211).
		"CompilationRunFailedDetected": {
			expression: `increase(ragflow_x_compilation_run_terminal_total{result="failed"}[30m]) > 0`,
			pendingFor: "5m", severity: "warning",
		},
		"CompilationRunUnknownDetected": {
			expression: `increase(ragflow_x_compilation_run_terminal_total{result="unknown"}[30m]) > 0`,
			pendingFor: "5m", severity: "warning",
		},
		"CompilationReadyRatioLow": {
			expression: `sum by (tenant_id) (increase(ragflow_x_compilation_ready_eval_total{result="ready"}[1h])) / clamp_min(sum by (tenant_id) (increase(ragflow_x_compilation_ready_eval_total[1h])), 1) < 1 and sum by (tenant_id) (increase(ragflow_x_compilation_ready_eval_total[1h])) >= 5`,
			pendingFor: "15m", severity: "warning",
		},
		"CompilationArtifactBindingIncomplete": {
			expression: `increase(ragflow_x_compilation_artifact_binding_total{result="incomplete"}[30m]) > 0`,
			pendingFor: "10m", severity: "warning",
		},
		"CompilationQueueBacklogHigh": {
			expression: `max(ragflow_x_compilation_queue_depth{dimension="backlog"}) > 0`,
			pendingFor: "15m", severity: "warning",
		},
		"RetrievalRawFallbackRatioHigh": {
			expression: `sum(increase(ragflow_x_retrieval_mode_total{result="raw_fallback"}[30m])) / clamp_min(sum(increase(ragflow_x_retrieval_mode_total{mode="compiled_first"}[30m])), 1) > 0.25 and sum(increase(ragflow_x_retrieval_mode_total{mode="compiled_first"}[30m])) >= 5`,
			pendingFor: "10m", severity: "warning",
		},
		"MemoryWriteSuccessRatioLow": {
			expression: `sum(increase(ragflow_x_memory_dispatch_external_result_total{result="executed"}[30m])) / clamp_min(sum(increase(ragflow_x_memory_dispatch_external_result_total[30m])), 1) < 0.95 and sum(increase(ragflow_x_memory_dispatch_external_result_total[30m])) >= 5`,
			pendingFor: "10m", severity: "warning",
		},
		"MemoryUnknownResultAll": {
			expression: `sum(increase(ragflow_x_memory_dispatch_external_result_total{result="unknown"}[20m])) / clamp_min(sum(increase(ragflow_x_memory_dispatch_external_result_total[20m])), 1) == 1 and sum(increase(ragflow_x_memory_dispatch_external_result_total[20m])) >= 5`,
			pendingFor: "0m", severity: "critical",
		},
		"MemoryPendingInvalidatedSystemMismatch": {
			expression: `increase(ragflow_x_memory_dispatch_pending_invalidated_total{reason_class="system_mismatch"}[30m]) > 0`,
			pendingFor: "5m", severity: "warning",
		},
		"CompilationProjectionStaleDetected": {
			expression: "increase(ragflow_x_compilation_projection_stale_total[30m]) > 0",
			pendingFor: "10m", severity: "warning",
		},
		"MemoryTombstoneVerificationFailed": {
			expression: `increase(ragflow_x_memory_tombstone_verification_total{result="failed"}[15m]) > 0`,
			pendingFor: "0m", severity: "critical",
		},
		"MemoryPrivacyGateBlockedRatioHigh": {
			expression: `sum(increase(ragflow_x_memory_privacy_gate_decision_total{decision="block"}[30m])) / clamp_min(sum(increase(ragflow_x_memory_privacy_gate_decision_total[30m])), 1) > 0.05 and sum(increase(ragflow_x_memory_privacy_gate_decision_total[30m])) >= 5`,
			pendingFor: "15m", severity: "warning",
		},
		"ContextDecisionLatencyHigh": {
			expression: `histogram_quantile(0.95, sum by (le, request_kind) (increase(ragflow_x_context_decision_duration_seconds_bucket{request_kind=~"chat|preview"}[15m]))) > 0.3`,
			pendingFor: "10m", severity: "warning",
		},
		"ContextDecisionSearchLatencyHigh": {
			expression: `histogram_quantile(0.95, sum by (le) (increase(ragflow_x_context_decision_duration_seconds_bucket{request_kind="search"}[15m]))) > 0.5`,
			pendingFor: "10m", severity: "warning",
		},
		// doc/225 §10 data-source connector alerts.
		"ConnectorSyncFailureRateHigh": {
			expression: `sum(increase(ragflow_x_connector_runs_total{status="failed"}[1h])) / clamp_min(sum(increase(ragflow_x_connector_runs_total[1h])), 1) > 0.3 and sum(increase(ragflow_x_connector_runs_total[1h])) >= 3`,
			pendingFor: "10m", severity: "warning",
		},
		"ConnectorCredentialFailure": {
			expression: "increase(ragflow_x_connector_credential_failure_total[30m]) >= 2",
			pendingFor: "0m", severity: "critical",
		},
		// doc/301 §7.4 report assurance alerts. Five, one per way a review stops
		// being an assurance. The pinning matters: an expression that silently loses
		// its `budget_exhausted` selector would still parse, and would then fire on
		// every run rather than on the exhausted ones.
		"AssuranceFailureRateHigh": {
			expression: `sum(increase(ragflow_x_report_assurance_runs_total{status="failed"}[1h])) / clamp_min(sum(increase(ragflow_x_report_assurance_runs_total[1h])), 1) > 0.2 and sum(increase(ragflow_x_report_assurance_runs_total[1h])) >= 3`,
			pendingFor: "15m", severity: "warning",
		},
		"AssuranceBudgetExhausted": {
			expression: `sum(increase(ragflow_x_report_assurance_runs_total{budget_exhausted="true"}[6h])) >= 3`,
			pendingFor: "0m", severity: "warning",
		},
		"AssuranceQuotaDriftHigh": {
			expression: "ragflow_x_assurance_quota_drift_ratio > 1.05",
			pendingFor: "30m", severity: "critical",
		},
		// T25: the two-ledger reconciliation. Deliberately a *second* series with a
		// much tighter threshold: 1% is an accounting disagreement, not a budget
		// overrun, and it fires long before the allowance gauge above moves.
		"AssuranceSettlementDriftHigh": {
			expression: "ragflow_x_assurance_settlement_drift_ratio > 0.01",
			pendingFor: "1h", severity: "warning",
		},
		"AssuranceOpenHighFindings": {
			expression: `ragflow_x_report_assurance_findings_open{severity="high"} > 0`,
			pendingFor: "24h", severity: "warning",
		},
		"AssuranceQuoteNotFound": {
			expression: `sum(increase(ragflow_x_report_assurance_claim_quote_status_total{quote_status="not_found"}[6h])) >= 3`,
			pendingFor: "0m", severity: "warning",
		},
		// doc/319 R-01: the expired-share alert. The quorum clause is part of the
		// pinned expression, not a detail: drop it and one expired citation in a quiet
		// six hours is 100 percent.
		"AssuranceEvidenceExpiredShare": {
			expression: `sum(increase(ragflow_x_report_assurance_claim_quote_status_total{quote_status="evidence_expired"}[6h])) >= 3 and sum(increase(ragflow_x_report_assurance_claim_quote_status_total{quote_status="evidence_expired"}[6h])) / clamp_min(sum(increase(ragflow_x_report_assurance_claim_quote_status_total[6h])), 1) > 0.2`,
			pendingFor: "30m", severity: "warning",
		},
		// doc/301 §5.10 GW-3 / T21 gateway billing reconciliation. Two alerts, pinned
		// separately because they answer different questions, and because losing the
		// `checked_total` quorum clause would still parse while turning a single
		// disagreement on two looked-at rows into the same page as a rare bug.
		"GatewayBillingReconcileMismatch": {
			expression: `sum by (tenant_id) (increase(ragflow_x_gateway_billing_reconcile_findings_total[25h])) > 0 and sum by (tenant_id) (increase(ragflow_x_gateway_billing_reconcile_checked_total[25h])) >= 3`,
			pendingFor: "0m", severity: "critical",
		},
		"GatewayBillingReconcileFailed": {
			expression: `sum by (tenant_id) (increase(ragflow_x_gateway_billing_reconcile_runs_total{status="failed"}[25h])) >= 1`,
			pendingFor: "5m", severity: "warning",
		},
		// doc/304 §4 E147 gateway metering integrity. Three readings, pinned
		// separately because each is a different question: an event (a write failed
		// after its retry), a state (intents still owed), and the liveness of the
		// repair path (the sweep ran). Losing the sweep clause would let
		// `unsettled_intents == 0` mean "nothing owed" when it means "not looked at".
		"GatewayMeteringWriteFailed": {
			expression: `sum by (tenant_id, ledger) (increase(ragflow_x_gateway_metering_write_failure_total{ledger=~"aggregate|detail"}[1h])) >= 1`,
			pendingFor: "5m", severity: "warning",
		},
		"GatewayMeteringUnsettled": {
			expression: `sum by (tenant_id) (ragflow_x_gateway_metering_unsettled_intents) > 0`,
			pendingFor: "30m", severity: "critical",
		},
		"GatewayMeteringRecoveryStalled": {
			expression: `time() - ragflow_x_gateway_metering_sweep_last_success_timestamp_seconds > 900 or absent(ragflow_x_gateway_metering_sweep_last_success_timestamp_seconds)`,
			pendingFor: "5m", severity: "warning",
		},
		// doc/301 §5.10 GW-2 / T14 gateway route latency. The threshold is the same
		// 2s the baseline probe judges non-stream cells against; the label is `route`
		// (gin FullPath, internal/obs/obs.go Middleware) and deliberately not `tenant`.
		"GatewayRouteLatencyHigh": {
			expression: `histogram_quantile(0.95, sum by (le, route) (increase(ragflow_x_http_request_duration_seconds_bucket{route=~"/v1/.*"}[15m]))) > 2`,
			pendingFor: "15m", severity: "warning",
		},
		// doc/306 P0a/P0b observation closure (doc/develop/347). Six, pinned
		// individually because each is a different question and three of them would
		// still parse after losing the clause that makes them true:
		//
		//   - dropping `status="failed"` from the first turns "a person owes an action"
		//     into "the queue is not empty", which is the normal state of a working queue;
		//   - dropping `or absent(...)` from the two liveness alerts makes a series that
		//     never appeared silent, i.e. the missing-refresher case reads green;
		//   - dropping the `> 0` denominator guard from coverage pages every tenant that
		//     has nothing to scan.
		"ChangeEventDeadLettersWaiting": {
			expression: `max by (tenant_id) (ragflow_x_change_event_queue_depth{status="failed"}) > 0`,
			pendingFor: "30m", severity: "warning",
		},
		"ChangeEventOldestWaiting": {
			expression: `max by (tenant_id) (ragflow_x_change_event_oldest_waiting_seconds) > 3600`,
			pendingFor: "10m", severity: "warning",
		},
		"ChangeEventWorkerStalled": {
			expression: `time() - max(ragflow_x_change_event_worker_last_success_timestamp_seconds) > 900 or absent(ragflow_x_change_event_worker_last_success_timestamp_seconds)`,
			pendingFor: "10m", severity: "critical",
		},
		"ChangeEventReconcileStalled": {
			expression: `time() - max(ragflow_x_change_event_reconcile_last_success_timestamp_seconds) > 93600 or absent(ragflow_x_change_event_reconcile_last_success_timestamp_seconds)`,
			pendingFor: "30m", severity: "warning",
		},
		"FreshnessCoverageLow": {
			expression: `max by (tenant_id, dimension) (ragflow_x_freshness_coverage_ratio) < 0.5 and on (tenant_id, dimension) sum by (tenant_id, dimension) (ragflow_x_freshness_sources) > 0`,
			pendingFor: "6h", severity: "warning",
		},
		"FreshnessOverviewTruncated": {
			expression: `max(ragflow_x_freshness_overview_truncated{scope="datasets"}) > 0`,
			pendingFor: "30m", severity: "warning",
		},
		// doc/409 T12: the age of a binding's completeness proof, measured against that
		// binding's own cadence, and the case where no proof has ever existed.
		"SourceSnapshotLagHigh": {
			expression: `max by (tenant_id, binding_id, schedule) (ragflow_x_source_snapshot_lag_ratio) > 2`,
			pendingFor: "30m", severity: "warning",
		},
		"SourceSnapshotNeverComplete": {
			expression: `max by (tenant_id, binding_id, schedule) (ragflow_x_source_snapshot_never_complete) == 1`,
			pendingFor: "1h", severity: "critical",
		},
		// doc/409 T25: the only number that says a converge pass stopped returning. The
		// queue depth cannot (it is 1 either way) and the processed counter cannot (it
		// only counts finishes).
		"AsyncJobRunningTooLong": {
			expression: `max by (kind) (ragflow_x_worker_job_running_seconds) > 900`,
			pendingFor: "15m", severity: "warning",
		},
	}
	expectedRunbook := map[string]string{
		"CompilationUpstreamStalled":      "doc/operations/runbooks/CompilationUpstreamRecoveryRunbook.md",
		"CompilationUnknownAgeWarning":    "doc/operations/runbooks/CompilationUpstreamRecoveryRunbook.md",
		"CompilationUnknownAgeCritical":   "doc/operations/runbooks/CompilationUpstreamRecoveryRunbook.md",
		"AssuranceFailureRateHigh":        "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceBudgetExhausted":        "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceQuotaDriftHigh":         "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceSettlementDriftHigh":    "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceOpenHighFindings":       "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceQuoteNotFound":          "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"AssuranceEvidenceExpiredShare":   "doc/operations/runbooks/ReportAssuranceRunbook.md",
		"GatewayBillingReconcileMismatch": "doc/operations/runbooks/GatewayBillingReconcileRunbook.md",
		"GatewayBillingReconcileFailed":   "doc/operations/runbooks/GatewayBillingReconcileRunbook.md",
		"GatewayRouteLatencyHigh":         "doc/operations/runbooks/GatewayPerformanceRunbook.md",
		"GatewayMeteringWriteFailed":      "doc/operations/runbooks/GatewayBillingReconcileRunbook.md",
		"GatewayMeteringUnsettled":        "doc/operations/runbooks/GatewayBillingReconcileRunbook.md",
		"GatewayMeteringRecoveryStalled":  "doc/operations/runbooks/GatewayBillingReconcileRunbook.md",
		// The one runbook in this family that is actually in the index: the queue and
		// freshness procedures are operator-facing, so they went into the shipped
		// operations SOP rather than into `doc/operations/runbooks/` (which is below
		// `.gitignore`'s `/doc/*` and frozen debt in `alert_runbook_baseline.json`).
		// Adding a *new* dangling target would have had to be frozen, and a baseline
		// that grows with each slice stops being a baseline (SC-DOC-003).
		"ChangeEventDeadLettersWaiting": "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		"ChangeEventOldestWaiting":      "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		"ChangeEventWorkerStalled":      "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		"ChangeEventReconcileStalled":   "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		"FreshnessCoverageLow":          "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		"FreshnessOverviewTruncated":    "doc/user/en/operations-runbook-and-failure-drill-sop.md",
		// The pass' stuck case is an operator procedure, so it shares the shipped SOP
		// rather than adding a second dangling runbook target (SC-DOC-003).
		"AsyncJobRunningTooLong": "doc/user/en/operations-runbook-and-failure-drill-sop.md",
	}
	for alert, wantRunbook := range expectedRunbook {
		rule, exists := rules[alert]
		if !exists {
			t.Fatalf("compilation alert %q is missing", alert)
		}
		if rule.Annotations["runbook"] != wantRunbook {
			t.Fatalf("alert %q runbook = %q, want %q", alert, rule.Annotations["runbook"], wantRunbook)
		}
		// The tenant/kind guard is the compilation alerts' shape, not every runbook's:
		// the assurance alerts are instance-wide health signals, and requiring a tenant
		// dimension would either add a label the plan does not define or fail the test
		// for the wrong reason.
		//
		// The gateway billing alerts keep `tenant_id` (a reconciliation is per
		// tenant-day, and one tenant's clean day must not dilute another's broken one)
		// but deliberately sum across `kind`: the operator's first question is "whose
		// books disagree", and the kind breakdown lives in the run's findings, which the
		// runbook tells them to filter on the API. An alert grouped by kind would page
		// seven times for one root cause.
		// Each family declares the dimension its question is about; there is no single
		// right answer, and a blanket "must contain tenant_id and kind" would only
		// teach the next person to add a label nobody aggregates on.
		switch {
		case strings.HasPrefix(alert, "Assurance"):
			// Instance-wide health signals (see above).
			continue
		case strings.HasPrefix(alert, "GatewayBilling"):
			if !strings.Contains(rule.Expr, "tenant_id") {
				t.Fatalf("alert %q must retain the tenant dimension: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "GatewayMetering"):
			// Two of the three are per-tenant — whose books are missing, whose gap is
			// still open — because one tenant's recovered hour must not mask another's
			// failed one. The liveness alert is instance-wide by definition: a stopped
			// sweep is not a tenant's problem, and its metric carries no tenant label.
			if alert == "GatewayMeteringRecoveryStalled" {
				if !strings.Contains(rule.Expr, "sweep_last_success") {
					t.Fatalf("alert %q must read the sweep's liveness series: %s", alert, rule.Expr)
				}
				continue
			}
			if !strings.Contains(rule.Expr, "tenant_id") {
				t.Fatalf("alert %q must retain the tenant dimension: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "ChangeEvent"):
			// The queue readings are per tenant because the operator's first question is
			// "whose pipeline is stuck" — one tenant's draining burst must not dilute
			// another's dead letter. The two liveness alerts are instance-wide by
			// definition: a stopped worker is not a tenant's problem, and their series
			// carry no tenant label.
			if strings.Contains(alert, "Stalled") {
				if !strings.Contains(rule.Expr, "absent(") {
					t.Fatalf("alert %q must treat a missing series as a problem: %s", alert, rule.Expr)
				}
				continue
			}
			if !strings.Contains(rule.Expr, "tenant_id") {
				t.Fatalf("alert %q must retain the tenant dimension: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "AsyncJob"):
			// The gauge carries `kind` on purpose: "a pass of this kind is stuck" is the
			// operational fact, and the tenant label would fan out one series per
			// customer. Which tenant is a console question (`POST /tasks/sync` now
			// answers with `running_since`), so an expression that grew `tenant_id`
			// here would be a different alert than the one the plan wrote.
			if !strings.Contains(rule.Expr, "kind") {
				t.Fatalf("alert %q must read the kind dimension: %s", alert, rule.Expr)
			}
			if strings.Contains(rule.Expr, "tenant_id") {
				t.Fatalf("alert %q must not grow a tenant label the metric does not carry: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "SourceSnapshot"):
			// The reading is a binding's own proof, so the operator needs to know which
			// binding: a tenant-wide "some source is stale" would send them through every
			// connector in the workspace. `schedule` is kept because it is the yardstick
			// the ratio was measured against, and reading a ratio without it is how a
			// 48h-old daily source and a 3-minute-old interval source look alike.
			if !strings.Contains(rule.Expr, "tenant_id") || !strings.Contains(rule.Expr, "binding_id") {
				t.Fatalf("alert %q must retain the tenant and binding dimensions: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "Freshness"):
			// Freshness is per (tenant, dimension) and has no `kind`: the three
			// dimensions are the taxonomy, and averaging them is the defect doc/306
			// section 5.4 forbids. The truncation alert is instance-wide on purpose —
			// the cap is one shared limit, not a per-tenant story.
			if alert == "FreshnessOverviewTruncated" {
				if !strings.Contains(rule.Expr, "scope=") {
					t.Fatalf("alert %q must read the flagged scope: %s", alert, rule.Expr)
				}
				continue
			}
			if !strings.Contains(rule.Expr, "tenant_id") || !strings.Contains(rule.Expr, "dimension") {
				t.Fatalf("alert %q must retain tenant and dimension: %s", alert, rule.Expr)
			}
			continue
		case strings.HasPrefix(alert, "GatewayRoute"):
			// Latency is a property of a route; the histogram carries no tenant label,
			// and inventing one here would be aggregating on a dimension the metric
			// does not have.
			if !strings.Contains(rule.Expr, "route") {
				t.Fatalf("alert %q must retain the route dimension: %s", alert, rule.Expr)
			}
			continue
		}
		if !strings.Contains(rule.Expr, "tenant_id") || !strings.Contains(rule.Expr, "kind") {
			t.Fatalf("alert %q must retain tenant and kind dimensions: %s", alert, rule.Expr)
		}
	}
	if len(rules) != len(expected) {
		t.Fatalf("Prometheus alert count = %d, want %d: %+v", len(rules), len(expected), rules)
	}
	for alert, want := range expected {
		rule, exists := rules[alert]
		if !exists {
			t.Fatalf("Prometheus alert %q is missing", alert)
		}
		if rule.Expr != want.expression {
			t.Fatalf("alert %q expr = %q, want %q", alert, rule.Expr, want.expression)
		}
		if rule.For != want.pendingFor || rule.Labels["severity"] != want.severity {
			t.Fatalf("alert %q pending/severity = %q/%q, want %q/%q", alert, rule.For, rule.Labels["severity"], want.pendingFor, want.severity)
		}
	}
}

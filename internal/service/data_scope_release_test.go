package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ScenarioID: SC-DS-27
func TestDataScopeReleaseAcceptanceRequiresDisclosureAndFiniteWindow(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	deadline := now.Add(48 * time.Hour)
	inputs := []DataScopeReleaseTenantInput{
		{TenantID: "t-restricted", Name: "Restricted Co", Status: model.TenantStatusActive, Activated: true, Mode: model.DataScopeModeRestricted, PolicyVersion: 4, Restricted: true},
		{TenantID: "t-enforcing", Name: "Enforcing Co", Status: model.TenantStatusActive, Activated: true, Mode: model.DataScopeModeEnforcing, PolicyVersion: 3},
		{TenantID: "t-pre", Name: "Pre Co", Status: model.TenantStatusActive, Activated: false},
	}

	// An unactivated tenant may not be listed without a named owner and a finite
	// deadline: otherwise the compatibility window has no accountable closure.
	if _, err := EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{Now: now}); err == nil {
		t.Fatal("unactivated tenant without owner/deadline must be rejected")
	}
	if _, err := EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "release-owner@example.com",
	}); err == nil {
		t.Fatal("unactivated tenant without deadline must be rejected")
	}

	report, err := EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "release-owner@example.com", PreActivationDeadline: &deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready || report.Verdict != "blocked" {
		t.Fatalf("unactivated/restricted tenants must block release: %+v", report)
	}
	if report.TenantCount != 3 || report.UnactivatedCount != 1 || report.RestrictedCount != 1 || report.OverdueCount != 0 {
		t.Fatalf("counts = %+v", report)
	}
	// Both the disclosed pre-activation window and the restricted tenant must
	// appear, sorted deterministically, so release acceptance cannot miss either.
	if len(report.Findings) != 2 || report.Findings[0].TenantID != "t-pre" || report.Findings[0].Finding != "pre_activation" || report.Findings[0].Overdue {
		t.Fatalf("findings = %+v", report.Findings)
	}
	if report.Findings[1].TenantID != "t-restricted" || report.Findings[1].Finding != "restricted" {
		t.Fatalf("restricted finding = %+v", report.Findings[1])
	}
	rendered := RenderDataScopeReleaseAcceptance(report)
	for _, want := range []string{
		"verdict: **blocked**", "pre-activation owner: release-owner@example.com",
		"t-pre", "t-restricted", "pre_activation", "restricted",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered report missing %q:\n%s", want, rendered)
		}
	}
	encoded, _ := json.Marshal(report)
	if strings.Contains(string(encoded), "business-content") {
		t.Fatalf("release report must not contain business content: %s", encoded)
	}
}

// ScenarioID: SC-DS-27
func TestDataScopeReleaseAcceptanceOverdueAndReadyStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Minute)
	inputs := []DataScopeReleaseTenantInput{
		{TenantID: "t-pre", Name: "Pre Co", Status: model.TenantStatusActive, Activated: false},
	}
	report, err := EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "owner", PreActivationDeadline: &expired,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.OverdueCount != 1 || !report.Findings[0].Overdue || report.Findings[0].Finding != "pre_activation_overdue" || report.Ready {
		t.Fatalf("expired pre-activation window must be a blocking overdue finding: %+v", report)
	}
	if !strings.Contains(RenderDataScopeReleaseAcceptance(report), "overdue=true") {
		t.Fatal("rendered report must mark the overdue window")
	}

	// With every active workspace tenant activated and none restricted, the
	// checklist passes and needs no pre-activation window statement.
	healthy, err := EvaluateDataScopeReleaseAcceptance([]DataScopeReleaseTenantInput{
		{TenantID: "t-a", Name: "A", Status: model.TenantStatusActive, Activated: true, PolicyVersion: 1},
		{TenantID: "t-b", Name: "B", Status: model.TenantStatusActive, Activated: true, Mode: model.DataScopeModeEnforcing, PolicyVersion: 2},
	}, DataScopeReleaseAcceptanceOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !healthy.Ready || healthy.Verdict != "pass" || len(healthy.Findings) != 0 || healthy.Tenants[0].Mode != model.DataScopeModeEnforcing {
		t.Fatalf("healthy release = %+v", healthy)
	}

	if _, err := EvaluateDataScopeReleaseAcceptance(nil, DataScopeReleaseAcceptanceOptions{Now: now}); !errors.Is(err, ErrDataScopeReleaseNoTenants) {
		t.Fatalf("empty tenant set = %v, want ErrDataScopeReleaseNoTenants", err)
	}
}

// ScenarioID: SC-DS-27
func TestDataScopeReleaseAcceptancePersistedPreActivationWindow(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	future := now.Add(72 * time.Hour)
	past := now.Add(-time.Hour)
	inputs := []DataScopeReleaseTenantInput{{
		TenantID: "t-pre", Name: "Pre Co", Status: model.TenantStatusActive, Activated: false,
		PreActivationOwner: "e4-owner", PreActivationDeadline: &future, PreActivationApprovalID: "approval-window-1",
	}}

	// A persisted, approved window satisfies the owner/deadline requirement
	// without falling back to CLI flags.
	report, err := EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if report.Ready || report.Verdict != "blocked" || len(report.Findings) != 1 {
		t.Fatalf("persisted pre-activation finding = %+v", report)
	}
	f := report.Findings[0]
	if f.Finding != "pre_activation" || f.Overdue || f.Owner != "e4-owner" || f.ApprovalID != "approval-window-1" ||
		f.Deadline == nil || !f.Deadline.Equal(future) {
		t.Fatalf("persisted finding fields = %+v", f)
	}
	rendered := RenderDataScopeReleaseAcceptance(report)
	for _, want := range []string{"owner=e4-owner", "deadline=2026-12-31T10:00:00Z", "approval_id=approval-window-1", "overdue=false"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered persisted window missing %q:\n%s", want, rendered)
		}
	}

	// The persisted window takes precedence over fallback flags: an expired
	// flag must not override a still-valid approved window.
	globalExpired := now.Add(-time.Minute)
	report, err = EvaluateDataScopeReleaseAcceptance(inputs, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "flag-owner", PreActivationDeadline: &globalExpired,
	})
	if err != nil || report.OverdueCount != 0 || report.Findings[0].Owner != "e4-owner" {
		t.Fatalf("persisted precedence = %+v, %v", report, err)
	}

	// An expired persisted window is still a blocking overdue finding.
	overdueInput := inputs
	overdueInput[0].PreActivationDeadline = &past
	report, err = EvaluateDataScopeReleaseAcceptance(overdueInput, DataScopeReleaseAcceptanceOptions{Now: now})
	if err != nil || report.OverdueCount != 1 || !report.Findings[0].Overdue || report.Findings[0].Finding != "pre_activation_overdue" {
		t.Fatalf("persisted overdue = %+v, %v", report, err)
	}

	// A partial persisted window is rejected instead of silently mixing a
	// stored owner with a CLI deadline.
	partial := []DataScopeReleaseTenantInput{{
		TenantID: "t-pre", Name: "Pre Co", Status: model.TenantStatusActive, Activated: false,
		PreActivationOwner: "e4-owner",
	}}
	if _, err := EvaluateDataScopeReleaseAcceptance(partial, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "flag-owner", PreActivationDeadline: &future,
	}); err == nil || !strings.Contains(err.Error(), "owner, deadline and approval id") {
		t.Fatalf("partial persisted window = %v, want explicit rejection", err)
	}
	partial[0].PreActivationDeadline = &future
	if _, err := EvaluateDataScopeReleaseAcceptance(partial, DataScopeReleaseAcceptanceOptions{
		Now: now, PreActivationOwner: "flag-owner", PreActivationDeadline: &future,
	}); err == nil || !strings.Contains(err.Error(), "owner, deadline and approval id") {
		t.Fatalf("persisted window without approval id = %v, want explicit rejection", err)
	}
}

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestRuntimeSettingStateReportIsPerInstanceAndRevisionBound(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.ReportRuntimeSettingState(ctx, RuntimeSettingStateReport{
		RuntimeRevisionID: current.ID,
		RuntimeInstanceID: "runtime-a",
		InstanceIdentity:  "node-a",
		ApplyStatus:       model.RuntimeApplyApplied,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.ReportRuntimeSettingState(ctx, RuntimeSettingStateReport{
		RuntimeRevisionID: current.ID,
		RuntimeInstanceID: "runtime-b",
		InstanceIdentity:  "node-b",
		ApplyStatus:       model.RuntimeApplyFailed,
		ApplyError:        "gateway reload failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	states, err := svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reported := map[string]model.RuntimeSettingInstanceState{}
	for _, state := range states {
		if state.RuntimeInstanceID == first.RuntimeInstanceID || state.RuntimeInstanceID == second.RuntimeInstanceID {
			reported[state.RuntimeInstanceID] = state
		}
	}
	if len(reported) != 2 {
		t.Fatalf("runtime states: %+v", states)
	}
	if reported[first.RuntimeInstanceID].ApplyStatus != model.RuntimeApplyApplied ||
		reported[second.RuntimeInstanceID].ApplyStatus != model.RuntimeApplyFailed {
		t.Fatalf("unexpected statuses: %+v", reported)
	}
	retry, err := svc.ReportRuntimeSettingState(ctx, RuntimeSettingStateReport{
		RuntimeRevisionID: current.ID,
		RuntimeInstanceID: "runtime-b",
		InstanceIdentity:  "node-b",
		ApplyStatus:       model.RuntimeApplyApplied,
	})
	if err != nil {
		t.Fatal(err)
	}
	states, err = svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reported = map[string]model.RuntimeSettingInstanceState{}
	for _, state := range states {
		if state.RuntimeInstanceID == first.RuntimeInstanceID || state.RuntimeInstanceID == second.RuntimeInstanceID {
			reported[state.RuntimeInstanceID] = state
		}
	}
	if len(reported) != 2 {
		t.Fatalf("runtime report must upsert by instance: %+v", states)
	}
	for _, state := range states {
		if state.RuntimeInstanceID == retry.RuntimeInstanceID && state.ApplyStatus != model.RuntimeApplyApplied {
			t.Fatalf("latest report was not applied: %+v", state)
		}
	}
}

func TestRuntimeReportTokenImportAndHotReload(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{
		Runtime: config.Runtime{ReportToken: "bootstrap-token", HeartbeatTimeoutSec: 30},
	}); err != nil {
		t.Fatal(err)
	}
	if got := svc.CurrentRuntimeReportToken(); got != "bootstrap-token" {
		t.Fatalf("bootstrap report token: %q", got)
	}
	svc.SetRuntimeConfig(config.Runtime{})
	if _, err := svc.EffectiveSystemSettingsConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	if got := svc.CurrentRuntimeReportToken(); got != "bootstrap-token" {
		t.Fatalf("startup must load report token from Secret Store: %q", got)
	}
	if got := svc.CurrentRuntimeConfig().HeartbeatTimeoutSec; got != 30 {
		t.Fatalf("heartbeat timeout: %d", got)
	}
	if _, err := svc.UpdateSystemSettingSecret(ctx, "admin", "runtime.report_token", "rotated-token", "rotate runtime identity", true); err != nil {
		t.Fatal(err)
	}
	if got := svc.CurrentRuntimeReportToken(); got != "rotated-token" {
		t.Fatalf("rotated report token: %q", got)
	}
}

// TestRuntimeHeartbeatStaleStateIsNotAnApplyFailure used to assert `degraded` — the very
// collapse N-03 is about (doc/339 §4). A host that applied the desired revision and then went
// quiet is `applied_stale`: the apply fact and the heartbeat fact have different owners, and
// one word for both is what let a quiet host read as a broken deployment for five days.
func TestRuntimeHeartbeatStaleStateIsNotAnApplyFailure(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{
		Runtime: config.Runtime{ReportToken: "report-token", HeartbeatTimeoutSec: 10},
	}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Initialization registers this process's own instance against the revision it booted
	// with, so bring every pre-existing instance onto the current revision first: the case
	// under test is "everything applied, one process went quiet", not "one process is behind".
	//
	// They are also parked outside the heartbeat window and beyond the retention window, so
	// the quiet instance is the only one still voting. `heartbeat` answers "is anybody still
	// confirming?" — with a healthy process in the set the answer is yes, and this case would
	// not be exercised at all.
	existing, err := svc.Store.ListRuntimeSettingInstanceStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range existing {
		state.RuntimeRevisionID = current.ID
		state.ApplyStatus = model.RuntimeApplyApplied
		state.LastSeenAt = now.Add(-48 * time.Hour)
		state.UpdatedAt = now
		if err := svc.Store.UpsertRuntimeSettingInstanceState(ctx, &state); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Store.UpsertRuntimeSettingInstanceState(ctx, &model.RuntimeSettingInstanceState{
		RuntimeInstanceID: "runtime-stale", InstanceIdentity: "node-stale",
		RuntimeRevisionID: current.ID, ApplyStatus: model.RuntimeApplyApplied,
		LastSeenAt: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSystemSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale := false
	for _, state := range view.RuntimeInstances {
		if state.RuntimeInstanceID == "runtime-stale" && state.HeartbeatState == "stale" {
			stale = true
		}
	}
	if !stale {
		t.Fatalf("stale heartbeat not exposed: %+v", view.RuntimeInstances)
	}
	if view.DeploymentEffectiveState != DeploymentRollupAppliedStale {
		t.Fatalf("stale heartbeat rollup = %s, want %s (apply=%s heartbeat=%s basis=%s)",
			view.DeploymentEffectiveState, DeploymentRollupAppliedStale,
			view.DeploymentState.Apply, view.DeploymentState.Heartbeat, view.DeploymentState.Basis)
	}
	// The two facts are reported apart, so "the code applied" survives the stale heartbeat.
	if view.DeploymentState.Apply != DeploymentApplyApplied {
		t.Fatalf("apply = %s, want %s", view.DeploymentState.Apply, DeploymentApplyApplied)
	}
	if view.DeploymentState.Heartbeat != DeploymentHeartbeatStale {
		t.Fatalf("heartbeat = %s, want %s", view.DeploymentState.Heartbeat, DeploymentHeartbeatStale)
	}
	if !strings.Contains(view.DeploymentState.Basis, "heartbeat(s) within 10s") {
		t.Fatalf("basis does not carry the timeout reading: %q", view.DeploymentState.Basis)
	}
}

func TestRuntimeSettingStateReportRejectsStaleRevisionAndInvalidStatus(t *testing.T) {
	svc := newAuthzSvc(t)
	ctx := context.Background()
	if err := svc.InitializeSystemSettingsFromConfig(ctx, config.Config{}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.Store.GetCurrentSettingRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := svc.UpdateSystemSettings(ctx, "admin", SystemSettingsPatchRequest{
		ExpectedRevision: current.Revision,
		Changes:          map[string]interface{}{"gateway.max_conns": 35},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReportRuntimeSettingState(ctx, RuntimeSettingStateReport{
		RuntimeRevisionID: current.ID,
		RuntimeInstanceID: "runtime-a",
		InstanceIdentity:  "node-a",
		ApplyStatus:       model.RuntimeApplyApplied,
	}); err == nil {
		t.Fatal("stale revision must be rejected")
	}
	if _, err := svc.ReportRuntimeSettingState(ctx, RuntimeSettingStateReport{
		RuntimeRevisionID: latest.ID,
		RuntimeInstanceID: "runtime-a",
		InstanceIdentity:  "node-a",
		ApplyStatus:       model.RuntimeApplyPending,
	}); err == nil {
		t.Fatal("local-only pending state must not be reported")
	}
}

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// scheduleFailureStore fails CountActiveJobsExcept for selected job kinds while
// delegating everything else, so one SetupWorkerChecked call can observe both
// a healthy schedule and a failing one in the same joined error.
type scheduleFailureStore struct {
	repository.Store
	failKinds map[string]error
}

func (s *scheduleFailureStore) CountActiveJobsExcept(ctx context.Context, kind, tenantID, excludeJobID string) (int64, error) {
	if err, ok := s.failKinds[kind]; ok {
		return 0, err
	}
	return s.Store.CountActiveJobsExcept(ctx, kind, tenantID, excludeJobID)
}

// TestSetupWorkerCheckedArmsEveryPeriodicSchedule pins the table-driven setup:
// every schedule whose prerequisite is met arms exactly one queued job.
func TestSetupWorkerCheckedArmsEveryPeriodicSchedule(t *testing.T) {
	svc, ctx, _, _ := createIncrementalFixture(t)
	cfg := fastWorkerConfig()
	cfg.HeartbeatInterval = 0
	cfg.RequeueInterval = time.Hour
	runner, err := svc.SetupWorkerChecked(cfg)
	if err != nil {
		t.Fatalf("SetupWorkerChecked: %v", err)
	}
	if runner == nil || svc.Runner != runner {
		t.Fatal("SetupWorkerChecked must install the runner on the service")
	}
	// chat_citation_audit is off by default (the toggle is the whitelist), so
	// it is intentionally absent from the armed set.
	wantKinds := []string{
		model.JobKindOutboxDispatch,
		model.JobKindMemoryCompensation,
		model.JobKindVersionPublishReconcile,
		model.JobKindReportFinalizeReconcile,
		model.JobKindReportScheduleTick,
		model.JobKindReportAssuranceReconcile,
		model.JobKindMeteringRecovery,
		model.JobKindGatewayBillingReconcile,
		model.JobKindConnectorRetention,
	}
	for _, kind := range wantKinds {
		jobs, total, jerr := svc.Store.ListJobs(ctx, SystemTenantID, kind, "", 1, 10)
		if jerr != nil {
			t.Fatalf("list %s jobs: %v", kind, jerr)
		}
		if total != 1 || len(jobs) != 1 || jobs[0].Status != model.JobStatusQueued {
			t.Fatalf("%s jobs = total:%d jobs:%+v, want one queued", kind, total, jobs)
		}
	}
}

// TestSetupWorkerCheckedAggregatesScheduleErrors pins the refusal contract: all
// failing schedules are named in one joined error rather than the first one
// hiding the rest, and the runner is still returned so callers can shut down.
func TestSetupWorkerCheckedAggregatesScheduleErrors(t *testing.T) {
	svc, _, _, _ := createIncrementalFixture(t)
	outboxErr := errors.New("outbox count unavailable")
	retentionErr := errors.New("retention count unavailable")
	svc.Store = &scheduleFailureStore{
		Store: svc.Store,
		failKinds: map[string]error{
			model.JobKindOutboxDispatch:     outboxErr,
			model.JobKindConnectorRetention: retentionErr,
		},
	}
	cfg := fastWorkerConfig()
	cfg.HeartbeatInterval = 0
	cfg.RequeueInterval = time.Hour

	runner, err := svc.SetupWorkerChecked(cfg)
	if err == nil {
		t.Fatal("SetupWorkerChecked must return the scheduling errors")
	}
	if runner == nil {
		t.Fatal("the runner must still be returned alongside the error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "outbox_dispatch: "+outboxErr.Error()) {
		t.Fatalf("joined error is missing outbox_dispatch: %q", msg)
	}
	if !strings.Contains(msg, "connector_retention: "+retentionErr.Error()) {
		t.Fatalf("joined error is missing connector_retention: %q", msg)
	}
	if !errors.Is(err, outboxErr) || !errors.Is(err, retentionErr) {
		t.Fatalf("joined error must wrap both causes: %v", err)
	}
}

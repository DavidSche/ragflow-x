package service

// The reconciler has to come back.
//
// `rgx_job.key` is unique across the whole table, so a scheduled job whose key never
// changes is a job that runs once per tenant and then loses every later insert to
// `ON CONFLICT DO NOTHING`. That is what happened here: on 151 the platform tenant's only
// resource-reconciliation job was created on 2026-11-10, and on 2026-12-08 a repointed
// deployment left 33 dataset links pointing at an engine that had never heard of them —
// plus the change events of datasets that were gone — for the rest of the day, because
// nothing ever asked again. The event rows are what an operator reads first, and every
// per-dataset read for them answers 404.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// TestResourceReconciliationRunsAgainOnTheNextTick pins the row-level effect rather than
// the key format: two scheduling rounds a minute apart are two enqueued jobs, and the
// second one is not swallowed by the first one's key.
func TestResourceReconciliationRunsAgainOnTheNextTick(t *testing.T) {
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "reconciliation-schedule.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "reconciliation-schedule-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	svc.Runner = NewRunner(svc.Store, DefaultWorkerConfig())
	ctx := context.Background()
	const tenantID = "tenant-reconcile-schedule"

	first := time.Date(2026, 12, 8, 10, 30, 5, 0, time.UTC)
	if inserted, err := svc.enqueueResourceReconciliationAt(ctx, tenantID, first); err != nil || !inserted {
		t.Fatalf("first round: inserted=%v err=%v, want a queued job", inserted, err)
	}
	// Same minute, worker between ticks: `CountActiveJobs` is the guard, and it must say
	// "one is already waiting" instead of queueing a duplicate.
	if inserted, err := svc.enqueueResourceReconciliationAt(ctx, tenantID, first.Add(20*time.Second)); err != nil || inserted {
		t.Fatalf("same-minute retry: inserted=%v err=%v, want the active job to absorb it", inserted, err)
	}

	// The tick's job finishes. Without the minute bucket the next round would collide on
	// the key and be dropped forever; with it, the tenant gets looked at again.
	if err := gdb.Model(&model.Job{}).
		Where("tenant_id = ? AND kind = ?", tenantID, model.JobKindResourceReconciliation).
		Update("status", model.JobStatusSucceeded).Error; err != nil {
		t.Fatalf("settle first job: %v", err)
	}
	if inserted, err := svc.enqueueResourceReconciliationAt(ctx, tenantID, first.Add(5*time.Minute)); err != nil || !inserted {
		t.Fatalf("next round: inserted=%v err=%v, want a second job (the reconcile must be able to come back)", inserted, err)
	}
}

package service

// doc/409 T25: the second `POST /tasks/sync` used to answer `{"enqueued": false}`
// and nothing else, which an operator can only read as "nothing happened" — so
// the button looks broken exactly when the pass is doing work. The refusal now
// names the pass in front of the caller and how long it has been running. These
// tests pin what that number may and may not be:
//
//   - it is the *claim* time (`rgx_job.started_at`), never the enqueue time — the
//     difference is a retry's backoff, and reporting the enqueue time would say a
//     pass had been running for minutes it spent waiting;
//   - a pass that is queued (fresh, or waiting out a backoff) reports no running
//     time at all rather than a fabricated one;
//   - a row claimed before the start column existed reports the best bound it
//     has, and says so by being the enqueue time.

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/jwt"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// newDocumentSyncEnqueueFixture builds a service over a migrated sqlite store and
// hands back the gorm handle: these tests need job rows with an exact history
// (enqueued then, claimed then), which only a direct write can express.
func newDocumentSyncEnqueueFixture(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "document-sync-enqueue.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), jwt.NewManager("secret", 24), "key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc, gdb
}

// documentSyncJob writes the job row a pass would have, with the two timestamps
// under test set explicitly. The runner is a bare value on purpose: the refusal
// path never reaches `Runner.Enqueue`, and a started worker would race the row.
func documentSyncJob(t *testing.T, svc *Service, gdb *gorm.DB, tenantID, status string, createdAt time.Time, startedAt *time.Time) *model.Job {
	t.Helper()
	svc.Runner = &Runner{}
	job := &model.Job{
		ID: id.New(), Kind: model.JobKindDocumentSync, Key: "document_sync:" + tenantID + ":test",
		TenantID: tenantID, Status: status, RunAfter: createdAt,
		LastHeartbeat: createdAt, CreatedAt: createdAt, UpdatedAt: createdAt,
		StartedAt: startedAt,
	}
	if err := gdb.Create(job).Error; err != nil {
		t.Fatalf("write job row: %v", err)
	}
	return job
}

func TestEnqueueDocumentSyncRefusalReportsTheClaimTimeNotTheEnqueueTime(t *testing.T) {
	svc, gdb := newDocumentSyncEnqueueFixture(t)
	const tenantID = "tenant-converge-refusal"
	now := time.Now().UTC()
	// Enqueued five minutes ago, claimed ninety seconds ago: a retry's backoff is
	// what separates the two, and it is the reason `created_at` would lie.
	claimed := now.Add(-90 * time.Second)
	documentSyncJob(t, svc, gdb, tenantID, model.JobStatusRunning, now.Add(-5*time.Minute), &claimed)

	out, err := svc.EnqueueDocumentSync(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Enqueued {
		t.Fatal("a pass is already in flight: this call must not enqueue a second one")
	}
	if out.RunningSince == nil {
		t.Fatal("the refusal must say when the pass in front of the caller started")
	}
	if !out.RunningSince.Equal(claimed) {
		t.Fatalf("running_since = %v, want the claim time %v (not the enqueue time %v)",
			*out.RunningSince, claimed, now.Add(-5*time.Minute))
	}
	if out.RunningForSeconds == nil {
		t.Fatal("running_for_seconds must be reported alongside running_since")
	}
	if got := *out.RunningForSeconds; got < 88 || got > 95 {
		t.Fatalf("running_for_seconds = %d, want about 90", got)
	}
}

func TestEnqueueDocumentSyncRefusalForAQueuedPassReportsNoRunningTime(t *testing.T) {
	svc, gdb := newDocumentSyncEnqueueFixture(t)
	const tenantID = "tenant-converge-queued"
	// Queued means "not started": either it has not been claimed yet, or it is
	// waiting out a retry's backoff — which is where `started_at` was cleared.
	documentSyncJob(t, svc, gdb, tenantID, model.JobStatusQueued, time.Now().UTC().Add(-3*time.Minute), nil)

	out, err := svc.EnqueueDocumentSync(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Enqueued {
		t.Fatal("a queued pass already holds the slot")
	}
	if out.RunningSince != nil || out.RunningForSeconds != nil {
		t.Fatalf("a pass that has not started reported a running time: since=%v for=%v",
			out.RunningSince, out.RunningForSeconds)
	}
}

func TestEnqueueDocumentSyncFallsBackToCreatedAtForAPreMigrationRow(t *testing.T) {
	svc, gdb := newDocumentSyncEnqueueFixture(t)
	const tenantID = "tenant-converge-legacy"
	created := time.Now().UTC().Add(-2 * time.Minute)
	documentSyncJob(t, svc, gdb, tenantID, model.JobStatusRunning, created, nil)

	out, err := svc.EnqueueDocumentSync(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if out.RunningSince == nil || !out.RunningSince.Equal(created) {
		t.Fatalf("running_since = %v, want created_at %v when no start was recorded", out.RunningSince, created)
	}
	if out.RunningForSeconds == nil || *out.RunningForSeconds < 118 || *out.RunningForSeconds > 125 {
		t.Fatalf("running_for_seconds = %v, want about 120", out.RunningForSeconds)
	}
}

func TestEnqueueDocumentSyncSuccessReportsNoRunningTime(t *testing.T) {
	svc, _ := newDocumentSyncEnqueueFixture(t)
	const tenantID = "tenant-converge-fresh"
	runner := svc.SetupWorker(fastWorkerConfig())
	defer func() { _ = runner.Stop(context.Background()) }()
	out, err := svc.EnqueueDocumentSync(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Enqueued {
		t.Fatal("no pass was in flight: this call must enqueue")
	}
	if out.RunningSince != nil || out.RunningForSeconds != nil {
		t.Fatalf("a fresh enqueue has no running pass to describe: since=%v for=%v",
			out.RunningSince, out.RunningForSeconds)
	}
}

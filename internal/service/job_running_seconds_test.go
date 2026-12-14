package service

// doc/409 T25's reading, at the level where the claim age is computed. The gauge itself is
// pinned in internal/obs; what matters here is *which* number is handed to it:
//
//   - the claim time (`rgx_job.started_at`), not the enqueue time — a retry's backoff sits
//     between the two, and an enqueue-anchored age would report minutes a pass spent waiting
//     as minutes it spent working;
//   - the longest-running job per kind, so one stuck pass among many fast ones still reaches
//     the threshold;
//   - a row claimed before the start column existed falls back to `created_at`, which is an
//     upper bound on the age: the safe direction for "has this been running too long";
//   - a failed read publishes nothing at all, keeping the previous picture. Replacement would
//     delete every series, and "no series" reads as "nothing is running" — the worst possible
//     meaning for a broken read.

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func newJobRunningFixture(t *testing.T) (*Service, *gorm.DB) {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: testSQLiteDSN(t, "job-running-seconds.db")})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	svc := New(repository.NewStore(gdb), ragflow.NewMock(), nil, "job-running-seconds-key")
	t.Cleanup(func() { _ = svc.Store.Close() })
	return svc, gdb
}

// job writes one job row with the two timestamps that decide the reading: `enqueued` is when
// the row appeared, `claimed` when a worker took it (nil = never claimed, or a row written
// before the column existed).
func job(t *testing.T, gdb *gorm.DB, kind, status string, enqueued time.Time, claimed *time.Time) {
	t.Helper()
	row := &model.Job{
		ID: id.New(), Kind: kind, Key: kind + ":" + id.New(), TenantID: "tenant-a",
		Status: status, RunAfter: enqueued, LastHeartbeat: enqueued,
		CreatedAt: enqueued, UpdatedAt: enqueued, StartedAt: claimed,
	}
	if err := gdb.Create(row).Error; err != nil {
		t.Fatalf("write %s job: %v", kind, err)
	}
}

func TestRefreshRunningSecondsMeasuresFromTheClaimNotTheEnqueue(t *testing.T) {
	instance := withTestMetrics(t)
	svc, gdb := newJobRunningFixture(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// Enqueued an hour ago, claimed a minute ago: an enqueue-anchored age would say 3600s
	// and page someone about a pass that has been working for sixty seconds.
	claimed := now.Add(-time.Minute)
	job(t, gdb, model.JobKindDocumentSync, model.JobStatusRunning, now.Add(-time.Hour), &claimed)
	// A second pass of the same kind, claimed longer ago: the gauge reports the worst one.
	worse := now.Add(-20 * time.Minute)
	job(t, gdb, model.JobKindDocumentSync, model.JobStatusRunning, now.Add(-2*time.Hour), &worse)
	// A pre-214 row: running, no start recorded. `created_at` is the only bound it has.
	job(t, gdb, model.JobKindResourceReconciliation, model.JobStatusRunning, now.Add(-90*time.Minute), nil)
	// Queued: not running, so not part of the reading at all.
	job(t, gdb, model.JobKindConnectorSnapshotRetention, model.JobStatusQueued, now.Add(-3*time.Hour), nil)

	NewRunner(svc.Store, WorkerConfig{}).refreshRunningSecondsAt(context.Background(), now)

	body := scrapeMetrics(t, instance)
	for _, want := range []string{
		`testsvc347_worker_job_running_seconds{kind="document_sync"} 1200`,
		`testsvc347_worker_job_running_seconds{kind="resource_reconciliation"} 5400`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing series %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `kind="connector_snapshot_retention"`) {
		t.Fatalf("a queued job has no running age and must not publish one:\n%s", body)
	}
}

func TestRefreshRunningSecondsDeletesAKindThatStoppedRunning(t *testing.T) {
	instance := withTestMetrics(t)
	svc, gdb := newJobRunningFixture(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	runner := NewRunner(svc.Store, WorkerConfig{})

	claimed := now.Add(-5 * time.Minute)
	job(t, gdb, model.JobKindDocumentSync, model.JobStatusRunning, now.Add(-time.Hour), &claimed)
	runner.refreshRunningSecondsAt(context.Background(), now)
	if body := scrapeMetrics(t, instance); !strings.Contains(body, `kind="document_sync"} 300`) {
		t.Fatalf("the running pass was not published:\n%s", body)
	}

	// The pass settled. A kept series would keep the alert firing for a pass that finished.
	if err := gdb.Model(&model.Job{}).Where("kind = ?", model.JobKindDocumentSync).
		Update("status", model.JobStatusSucceeded).Error; err != nil {
		t.Fatalf("settle job: %v", err)
	}
	runner.refreshRunningSecondsAt(context.Background(), now.Add(time.Minute))
	if body := scrapeMetrics(t, instance); strings.Contains(body, `kind="document_sync"`) {
		t.Fatalf("a finished pass kept its running-seconds series:\n%s", body)
	}
}

func TestRefreshRunningSecondsKeepsTheLastPictureWhenTheReadFails(t *testing.T) {
	instance := withTestMetrics(t)
	svc, gdb := newJobRunningFixture(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	runner := NewRunner(svc.Store, WorkerConfig{})

	claimed := now.Add(-7 * time.Minute)
	job(t, gdb, model.JobKindDocumentSync, model.JobStatusRunning, now.Add(-time.Hour), &claimed)
	runner.refreshRunningSecondsAt(context.Background(), now)

	if err := gdb.Exec("DROP TABLE rgx_job").Error; err != nil {
		t.Fatalf("drop job table: %v", err)
	}
	runner.refreshRunningSecondsAt(context.Background(), now.Add(time.Minute))

	// Not an error path with a visible exit: the contract is that a broken read leaves the
	// previous reading standing rather than publishing "nothing is running".
	if body := scrapeMetrics(t, instance); !strings.Contains(body, `kind="document_sync"} 420`) {
		t.Fatalf("a failed read emptied the family instead of keeping the last picture:\n%s", body)
	}
}

package repository

// doc/409 T25: `POST /tasks/sync` has to be able to say "the previous pass
// started at T and has been going for N seconds". The job row is the only place
// that can answer it, and `created_at` / `updated_at` cannot: the first is the
// enqueue time (wrong by a whole backoff after a retry) and the second is the
// heartbeat while the job runs. These tests pin the three writings that make
// `started_at` mean exactly one thing:
//
//	 1. Claim stamps it — the attempt that is running now began then;
//	 2. Retry clears it — the upcoming attempt has not started, and the backoff
//	    wait must not read as running time;
//	 3. crash recovery clears it — same reason, for an attempt that died;
//	 4. FindActiveJob reads the same set CountActiveJobs counts, oldest first,
//	    because "nothing is in flight" and "your enqueue was refused" must agree.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestClaimStampsStartedAtAndRetryClearsIt(t *testing.T) {
	s := newJobStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mustEnqueue(t, s, "stamped", now.Add(-time.Minute), 3)

	before := findJob(t, s, "t1", "stamped")
	if before.StartedAt != nil {
		t.Fatalf("a queued job already carries a start: %v", before.StartedAt)
	}

	claimed, err := s.ClaimJobs(ctx, 10, now)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: err=%v n=%d", err, len(claimed))
	}
	if claimed[0].StartedAt == nil {
		t.Fatal("a claimed job must record when its attempt started")
	}
	if delta := claimed[0].StartedAt.Sub(now); delta < -time.Second || delta > time.Second {
		t.Fatalf("started_at = %v, want the claim time %v", claimed[0].StartedAt, now)
	}

	if err := s.RetryJob(ctx, claimed[0].ID, 1, "boom", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	retried := findJob(t, s, "t1", "stamped")
	if retried.StartedAt != nil {
		t.Fatalf("a re-queued job must not keep its failed attempt's start, got %v", retried.StartedAt)
	}
	if retried.Status != model.JobStatusQueued {
		t.Fatalf("status = %s, want queued", retried.Status)
	}

	// The second claim answers for the second attempt, not the first.
	reclaimed, err := s.ClaimJobs(ctx, 10, now.Add(2*time.Second))
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("re-claim: err=%v n=%d", err, len(reclaimed))
	}
	if reclaimed[0].StartedAt == nil || !reclaimed[0].StartedAt.After(*claimed[0].StartedAt) {
		t.Fatalf("second attempt start = %v, want after the first", reclaimed[0].StartedAt)
	}
}

func TestRequeueStaleJobsClearsStartedAt(t *testing.T) {
	s := newJobStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mustEnqueue(t, s, "crashed", now.Add(-time.Hour), 3)
	claimed, err := s.ClaimJobs(ctx, 10, now.Add(-time.Hour))
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: err=%v n=%d", err, len(claimed))
	}
	// Heartbeat expired: the process that owned this attempt is gone.
	n, err := s.RequeueStaleJobs(ctx, now.Add(-time.Minute), now, nil)
	if err != nil || n != 1 {
		t.Fatalf("requeue: n=%d err=%v", n, err)
	}
	recovered := findJob(t, s, "t1", "crashed")
	if recovered.Status != model.JobStatusQueued {
		t.Fatalf("status = %s, want queued", recovered.Status)
	}
	if recovered.StartedAt != nil {
		t.Fatalf("a recovered job must not keep the dead attempt's start, got %v", recovered.StartedAt)
	}
}

func TestFindActiveJobMirrorsCountActiveJobs(t *testing.T) {
	s := newJobStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	job, err := s.FindActiveJob(ctx, model.JobKindDocumentSync, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if job != nil {
		t.Fatalf("no job yet, got %+v", job)
	}

	// Two active rows of the same kind is not what the enqueue path produces,
	// but the reader must still be deterministic: it reports the row ClaimJobs
	// would pick first (earliest run_after), which is the one holding the next
	// enqueue back.
	mustEnqueue(t, s, "older", now.Add(-2*time.Minute), 1)
	mustEnqueue(t, s, "newer", now.Add(-time.Minute), 1)
	// A different kind must not be mistaken for this one.
	if _, err := s.EnqueueJob(ctx, &model.Job{
		Kind: model.JobKindConnectorSnapshotRetention, Key: "other-kind", TenantID: "t1",
	}); err != nil {
		t.Fatal(err)
	}

	active, err := s.FindActiveJob(ctx, model.JobKindDocumentSync, "t1")
	if err != nil || active == nil {
		t.Fatalf("find: job=%v err=%v", active, err)
	}
	if active.Key != "older" {
		t.Fatalf("active job = %s, want the one that became due first (older)", active.Key)
	}
	activeCount, err := s.CountActiveJobs(ctx, model.JobKindDocumentSync, "t1")
	if err != nil || activeCount != 2 {
		t.Fatalf("CountActiveJobs = %d err=%v, want 2", activeCount, err)
	}
	// Another tenant with no jobs of this kind stays nil.
	other, err := s.FindActiveJob(ctx, model.JobKindDocumentSync, "t2")
	if err != nil || other != nil {
		t.Fatalf("tenant t2: job=%v err=%v, want nil", other, err)
	}

	// A terminal job is not active: the reader must fall through to nothing.
	if _, err := s.ClaimJobs(ctx, 10, now); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteJob(ctx, active.ID, 1, "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteJob(ctx, findJob(t, s, "t1", "newer").ID, 1, "done"); err != nil {
		t.Fatal(err)
	}
	if job, err := s.FindActiveJob(ctx, model.JobKindDocumentSync, "t1"); err != nil || job != nil {
		t.Fatalf("after completion: job=%v err=%v, want nil", job, err)
	}
	if n, err := s.CountActiveJobs(ctx, model.JobKindDocumentSync, "t1"); err != nil || n != 0 {
		t.Fatalf("CountActiveJobs after completion = %d err=%v", n, err)
	}
}

func TestListRunningJobsReturnsOnlyRunningRows(t *testing.T) {
	s := newJobStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mustEnqueue(t, s, "running", now, 1)
	mustEnqueue(t, s, "queued", now.Add(time.Hour), 1)
	claimed, err := s.ClaimJobs(ctx, 1, now)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: err=%v n=%d", err, len(claimed))
	}
	running, err := s.ListRunningJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(running) != 1 || running[0].Key != "running" {
		t.Fatalf("running = %+v, want only the claimed row", running)
	}
	if running[0].StartedAt == nil {
		t.Fatal("the gauge reads started_at off this row; it must be stamped")
	}
}

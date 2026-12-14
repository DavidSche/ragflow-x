package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func snapshotRow(tenantID, bindingID, object string, started time.Time) *model.SourceSnapshot {
	return &model.SourceSnapshot{
		ID:                 fmt.Sprintf("%s-%s-%s", bindingID, object, started.Format("20060102T150405")),
		TenantID:           tenantID,
		BindingID:          bindingID,
		DatasetID:          "ds-" + bindingID,
		ObjectName:         object,
		Mode:               model.SnapshotModeFull,
		Status:             model.SnapshotStatusComplete,
		StartedAt:          started,
		ScopeHash:          "scope-" + object,
		DeletionCandidates: 0,
	}
}

// TestSourceSnapshotPruning is doc/409 T26's acceptance test: after the purge the
// table still answers "was the last scan complete" for every table, its size stops
// growing with the number of runs, and nothing outside the evidence table moved.
func TestSourceSnapshotPruning(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	// A live published document must be untouched by a purge of scan evidence.
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same")); err != nil {
		t.Fatalf("upload: %v", err)
	}

	svc.connectorMu.Lock()
	svc.connectorConfig = config.Connector{
		MaxConcurrent:         3,
		SnapshotRetentionDays: 30,
		SnapshotRetentionKeep: 2,
	}
	svc.connectorMu.Unlock()

	now := time.Now().UTC()
	old := now.AddDate(0, 0, -90)
	binding := "binding-daily"
	for i := 0; i < 5; i++ {
		if err := svc.Store.CreateSourceSnapshot(ctx, snapshotRow(tenant.ID, binding, "orders", old.Add(time.Duration(i)*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	// A table this binding has not scanned for longer than the window: its last
	// proof is the only answer to "why did the last run stop deleting it".
	if err := svc.Store.CreateSourceSnapshot(ctx, snapshotRow(tenant.ID, binding, "users", old)); err != nil {
		t.Fatal(err)
	}

	// Arming: one durable daily job, and a second arm on the same day is a no-op.
	if svc.SetupWorker(DefaultWorkerConfig()); svc.Runner == nil {
		t.Fatal("worker runner not initialized")
	}
	armed, err := svc.ScheduleConnectorSnapshotRetention(ctx, "")
	if err != nil {
		t.Fatalf("arm snapshot retention: %v", err)
	}
	if !armed {
		t.Fatal("first arm must enqueue the retention job")
	}
	again, err := svc.ScheduleConnectorSnapshotRetention(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Fatal("a second arm on the same day must not stack a second purge")
	}
	active, err := svc.Store.CountActiveJobsExcept(ctx, model.JobKindConnectorSnapshotRetention, SystemTenantID, "")
	if err != nil || active != 1 {
		t.Fatalf("active retention jobs = %d err=%v, want 1", active, err)
	}

	jobs, _, err := svc.Store.ListJobs(ctx, SystemTenantID, model.JobKindConnectorSnapshotRetention, "", 1, 10)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("retention job: %v", err)
	}
	job := &jobs[0]
	w := &connectorSnapshotRetentionWorker{svc: svc}
	if err := w.Run(ctx, job); err != nil {
		t.Fatalf("run retention worker: %v", err)
	}

	// The stale proof of every table survives; the extra history does not.
	latest, err := svc.Store.LatestSourceSnapshot(ctx, tenant.ID, binding)
	if err != nil || latest == nil {
		t.Fatalf("latest snapshot after purge: %v", err)
	}
	if !latest.StartedAt.Equal(old.Add(4 * time.Hour)) {
		t.Fatalf("LatestSourceSnapshot = %s, want the newest orders row %s", latest.StartedAt, old.Add(4*time.Hour))
	}
	if !model.SnapshotAllowsDeletion(latest.Status) {
		t.Fatalf("newest row lost its status: %q", latest.Status)
	}

	// Audit: the purge answers "who lost how many rows, under which policy".
	audits, err := svc.Store.ListAuditsAll(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	var prune *model.AuditLog
	for i := range audits {
		if audits[i].Action == "source_snapshot.prune" {
			prune = &audits[i]
			break
		}
	}
	if prune == nil {
		t.Fatal("snapshot purge wrote no audit record")
	}
	detail := prune.DetailJSON
	for _, want := range []string{`"deleted":3`, `"keep":2`, `"days":30`} {
		if !strings.Contains(detail, want) {
			t.Fatalf("audit detail %s missing %s", detail, want)
		}
	}

	// Live documents are outside this purge's blast radius.
	docs, err := svc.ListDocuments(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 {
		t.Fatalf("documents after purge = %d, want the published one", len(docs))
	}

	// Running the purge must not stack a second cycle: the daily cycle is keyed, so
	// re-arming for a day that is already queued is a no-op (the arming test above
	// proves the first arm inserts, this proves the run does not double it).
	total, err := svc.Store.CountActiveJobsExcept(ctx, model.JobKindConnectorSnapshotRetention, SystemTenantID, "")
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("active retention jobs after a run = %d, want the single queued cycle", total)
	}
	if got, want := snapshotRetentionJobKey(time.Date(2026, 12, 14, 23, 59, 0, 0, time.UTC)),
		"connector_snapshot_retention:20261215"; got != want {
		t.Fatalf("job key = %q, want %q (the key names the day the run is for)", got, want)
	}

	// Idempotent: a second pass over the same window finds nothing and writes no
	// second audit record (a purge that reports work it did not do is a lie).
	if err := w.Run(ctx, job); err != nil {
		t.Fatalf("second run: %v", err)
	}
	after, err := svc.Store.ListAuditsAll(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	prunes := 0
	for i := range after {
		if after[i].Action == "source_snapshot.prune" {
			prunes++
		}
	}
	if prunes != 1 {
		t.Fatalf("audit records after a no-op purge = %d, want 1", prunes)
	}
}

// TestSourceSnapshotPruningDefaultsComeFromConfig guards the wiring the worker
// reads: a zero-valued connector config must fall back to 30 days / 20 rows rather
// than prune with a zero window.
func TestSourceSnapshotPruningDefaultsComeFromConfig(t *testing.T) {
	if model.ConnectorSnapshotRetentionDefaultDays != 30 || model.ConnectorSnapshotRetentionDefaultKeep != 20 {
		t.Fatalf("defaults = %d/%d, want 30/20",
			model.ConnectorSnapshotRetentionDefaultDays, model.ConnectorSnapshotRetentionDefaultKeep)
	}
	// The shipped zero-value config must already carry the policy, so a deployment
	// that never sets the knob still gets a bounded evidence table.
	cfg := config.Defaults()
	if cfg.Connector.SnapshotRetentionDays != model.ConnectorSnapshotRetentionDefaultDays ||
		cfg.Connector.SnapshotRetentionKeep != model.ConnectorSnapshotRetentionDefaultKeep {
		t.Fatalf("config defaults = %d/%d, want %d/%d",
			cfg.Connector.SnapshotRetentionDays, cfg.Connector.SnapshotRetentionKeep,
			model.ConnectorSnapshotRetentionDefaultDays, model.ConnectorSnapshotRetentionDefaultKeep)
	}
}

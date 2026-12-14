package repository

// doc/409 T25: the converge pass narrows to `ListUnsettledDatasetIDs`. The one
// property that must not slip is that the union is *complete*: a dataset missing
// from this answer is skipped until the next full sweep, so a signal the writers
// produce but this query forgets silently delays that tenant's publication. The
// test therefore inserts one row per signal (including the two shapes that are
// easy to forget: `failed` change events, which are open by design, and a
// re-parse task that never touches the ledger, and a quarantined revision in
// `needs_review`, which only a later pass can clear) plus a fully settled dataset
// that must stay out.

import (
	"context"
	"testing"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestListUnsettledDatasetIDsUnionsTheThreeSignals(t *testing.T) {
	s := newJobStore(t)
	ctx := context.Background()
	const tenant, other = "tenant-scope", "tenant-scope-2"

	task := func(tenantID, datasetID, status string) {
		t.Helper()
		row := &model.Task{
			ID: "task-" + tenantID + "-" + datasetID + "-" + status, TenantID: tenantID, DatasetID: datasetID,
			TaskType: model.TaskTypeParse, Status: status,
		}
		if err := s.WithContext(ctx).Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ledger := func(tenantID, datasetID, state string) {
		t.Helper()
		row := &model.IncrementalLedger{
			ID: "ledger-" + tenantID + "-" + datasetID, TenantID: tenantID, DatasetID: datasetID,
			SourceKey: "src:" + datasetID, Revision: 1, State: state,
			Name: "doc.md", ContentSHA256: "abc", ParserPolicyHash: "hash",
		}
		if err := s.WithContext(ctx).Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	event := func(tenantID, datasetID, status string) {
		t.Helper()
		row := &model.ChangeEvent{
			ID: "event-" + tenantID + "-" + datasetID + "-" + status, TenantID: tenantID, DatasetID: datasetID,
			BindingID: "src:v1:" + datasetID, Status: status, Op: "update",
		}
		if err := s.WithContext(ctx).Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	// One dataset per signal, so the assertion can name which one came from where.
	task(tenant, "ds-open-task", model.TaskStatusRunning)
	task(tenant, "ds-queued-task", model.TaskStatusQueued)
	ledger(tenant, "ds-parsing-ledger", model.IncrementalStateParsing)
	ledger(tenant, "ds-review-ledger", model.IncrementalStateNeedsReview)
	event(tenant, "ds-pending-event", model.ChangeEventPending)
	event(tenant, "ds-staged-event", model.ChangeEventStaged)
	event(tenant, "ds-failed-event", model.ChangeEventFailed)

	// Settled everywhere: a finished task, an active revision, a closed event.
	task(tenant, "ds-settled", model.TaskStatusDone)
	ledger(tenant, "ds-settled", model.IncrementalStateActive)
	event(tenant, "ds-settled", model.ChangeEventPublished)
	// The same three shapes, but a different tenant: the pass is per tenant.
	task(other, "ds-other-tenant", model.TaskStatusRunning)
	// A ledger row and event whose dataset pointer was never filled in is not a
	// dataset the pass can walk; it must not turn into a "" id.
	ledger(tenant, "", model.IncrementalStateParsing)
	event(tenant, "", model.ChangeEventPending)

	got, err := s.ListUnsettledDatasetIDs(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ds-failed-event",
		"ds-open-task",
		"ds-parsing-ledger",
		"ds-pending-event",
		"ds-queued-task",
		"ds-review-ledger",
		"ds-staged-event",
	}
	if len(got) != len(want) {
		t.Fatalf("unsettled = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("unsettled = %v, want %v (sorted, deduped)", got, want)
		}
	}

	// One dataset reachable through two signals appears once — a duplicated id
	// would make the caller list that dataset's documents twice in one pass.
	if err := s.WithContext(ctx).Create(&model.ChangeEvent{
		ID: "event-dup", TenantID: tenant, DatasetID: "ds-open-task",
		BindingID: "src:v1:dup", Status: model.ChangeEventPending, Op: "update",
	}).Error; err != nil {
		t.Fatal(err)
	}
	got, err = s.ListUnsettledDatasetIDs(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("after a second signal for one dataset: %v, want %v", got, want)
	}
}

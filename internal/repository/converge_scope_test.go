package repository

// doc/409 T25: the converge pass narrows to `ListUnsettledDatasetIDs`. The one
// property that must not slip is that the union is *complete*: a dataset missing
// from this answer is skipped until the next full sweep, so a signal the writers
// produce but this query forgets silently delays that tenant's publication. The
// test therefore inserts one row per signal (including the shapes that are easy to
// forget: `failed` change events, which are open by design, a re-parse task that
// never touches the ledger, a quarantined revision in `needs_review` which only a
// later pass can clear, and — doc/develop/419 row 20 — a *settled* active revision
// whose names were never reconciled, which no row state could otherwise reveal)
// plus a fully settled dataset that must stay out.

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestListUnsettledDatasetIDsUnionsTheFourSignals(t *testing.T) {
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
	// `nameChecked` is the stamp the converge pass leaves once it has reconciled a
	// source's revision names. A row written by it is therefore stamped; a row that
	// never met the pass keeps the column NULL, which is the name-debt signal.
	ledger := func(tenantID, datasetID, state string, nameChecked bool) {
		t.Helper()
		row := &model.IncrementalLedger{
			ID: "ledger-" + tenantID + "-" + datasetID, TenantID: tenantID, DatasetID: datasetID,
			SourceKey: "src:" + datasetID, Revision: 1, State: state,
			Name: "doc.md", ContentSHA256: "abc", ParserPolicyHash: "hash",
		}
		if nameChecked {
			stamp := time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)
			row.NameCheckedAt = &stamp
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
	ledger(tenant, "ds-parsing-ledger", model.IncrementalStateParsing, true)
	ledger(tenant, "ds-review-ledger", model.IncrementalStateNeedsReview, true)
	// Settled, and yet unsettled in the one way no state records: the pass has never
	// looked at this source's names (doc/develop/419 row 20).
	ledger(tenant, "ds-name-debt", model.IncrementalStateActive, false)
	event(tenant, "ds-pending-event", model.ChangeEventPending)
	event(tenant, "ds-staged-event", model.ChangeEventStaged)
	event(tenant, "ds-failed-event", model.ChangeEventFailed)

	// Settled everywhere: a finished task, an active revision, a closed event.
	task(tenant, "ds-settled", model.TaskStatusDone)
	ledger(tenant, "ds-settled", model.IncrementalStateActive, true)
	event(tenant, "ds-settled", model.ChangeEventPublished)
	// The same three shapes, but a different tenant: the pass is per tenant.
	task(other, "ds-other-tenant", model.TaskStatusRunning)
	// A ledger row and event whose dataset pointer was never filled in is not a
	// dataset the pass can walk; it must not turn into a "" id.
	ledger(tenant, "", model.IncrementalStateParsing, true)
	event(tenant, "", model.ChangeEventPending)

	got, err := s.ListUnsettledDatasetIDs(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ds-failed-event",
		"ds-name-debt",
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

	// The stamp is what makes the name signal a cadence and not a prize: once the
	// pass has reconciled that source's names, the dataset leaves the narrowed scope
	// again. Without this, "the next narrowed pass fixes a broken name" would mean
	// "every dataset we ever fixed is listed on every pass", which is the full sweep
	// wearing the narrowed one's name (doc/develop/419 row 20).
	stamp := time.Date(2026, 12, 16, 22, 30, 0, 0, time.UTC)
	if err := s.TouchIncrementalLedgerNameChecked(ctx, "ledger-"+tenant+"-ds-name-debt", stamp); err != nil {
		t.Fatal(err)
	}
	var touched model.IncrementalLedger
	if err := s.WithContext(ctx).Where("id = ?", "ledger-"+tenant+"-ds-name-debt").First(&touched).Error; err != nil {
		t.Fatal(err)
	}
	if touched.NameCheckedAt == nil || !touched.NameCheckedAt.UTC().Equal(stamp) {
		t.Fatalf("name_checked_at = %v, want %v", touched.NameCheckedAt, stamp)
	}
	if touched.Version != 0 {
		// A cosmetic stamp must not bump the optimistic-lock version: a concurrent
		// settle's Update would then fail with ErrIncrementalLedgerConflict for a
		// reason that has nothing to do with what it was writing.
		t.Fatalf("touch bumped version to %d, want 0", touched.Version)
	}
	got, err = s.ListUnsettledDatasetIDs(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range got {
		if id == "ds-name-debt" {
			t.Fatalf("a stamped source is still in the scope: %v", got)
		}
	}
}

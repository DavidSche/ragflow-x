package service

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// taskRow reads one queue row by id. Every assertion below is about what an
// operator would see in the queue, so it goes through the same read the queue API
// uses instead of keeping the struct that was written.
func taskRow(t *testing.T, svc *Service, ctx context.Context, tenantID, taskID string) model.Task {
	t.Helper()
	if taskID == "" {
		t.Fatal("no task id: the row this test is about was never created")
	}
	tasks, err := svc.Store.ListTasksByIDs(ctx, tenantID, []string{taskID})
	if err != nil {
		t.Fatalf("read task %s: %v", taskID, err)
	}
	if len(tasks) != 1 {
		t.Fatalf("read task %s: got %d rows, want 1", taskID, len(tasks))
	}
	return tasks[0]
}

// TestProjectParseTaskDerivesOneVerdictPerQueueRow is the table of the only place
// that decides what a queue row says (doc/369 §2). Each case is one branch, and
// the branches that print a sentence assert the sentence: a closed set is only
// closed if a test can name every member.
func TestProjectParseTaskDerivesOneVerdictPerQueueRow(t *testing.T) {
	parsed := parseTaskFacts{Present: true, Status: model.TaskStatusDone, Progress: 100, Detail: "layout done"}
	halfway := parseTaskFacts{Present: true, Status: model.TaskStatusRunning, Progress: 42, Detail: "chunking"}
	gone := parseTaskFacts{}
	ledger := func(state, reason string) *model.IncrementalLedger {
		return &model.IncrementalLedger{State: state, FailureReason: reason}
	}

	cases := []struct {
		name     string
		facts    parseTaskFacts
		ledger   *model.IncrementalLedger
		status   string
		progress int
		detail   string
	}{
		{
			name:  "a parse that finished in a source the ledger calls active is done",
			facts: parsed, ledger: ledger(model.IncrementalStateActive, ""),
			status: model.TaskStatusDone, progress: 100, detail: "layout done",
		},
		{
			name:  "the engine may still be working on an active source: the engine is newer",
			facts: halfway, ledger: ledger(model.IncrementalStateActive, ""),
			status: model.TaskStatusRunning, progress: 42, detail: "chunking",
		},
		{
			name:  "a source waiting for a human must not read done",
			facts: parsed, ledger: ledger(model.IncrementalStateNeedsReview, "chunk_count is 0 but sample lookup returned no chunks"),
			status: model.TaskStatusFailed, progress: 100, detail: "needs_review: chunk_count is 0 but sample lookup returned no chunks",
		},
		{
			name:  "a review with no reason still refuses to read done",
			facts: parsed, ledger: ledger(model.IncrementalStateNeedsReview, ""),
			status: model.TaskStatusFailed, progress: 100, detail: parseTaskDetailNeedsReviewUnattributed,
		},
		{
			name:  "a failed source reports the rule that refused it",
			facts: parsed, ledger: ledger(model.IncrementalStateFailed, "embedding reference changed after parse"),
			status: model.TaskStatusFailed, progress: 100, detail: "embedding reference changed after parse",
		},
		{
			name:   "a failed source with no reason falls back to the engine's last word",
			facts:  parseTaskFacts{Present: true, Status: model.TaskStatusFailed, Progress: 61, Detail: "error: page 4"},
			ledger: ledger(model.IncrementalStateFailed, ""),
			status: model.TaskStatusFailed, progress: 61, detail: "error: page 4",
		},
		{
			name:   "a failed source with nothing to quote claims nothing",
			facts:  parseTaskFacts{Present: true, Status: model.TaskStatusFailed, Progress: 61},
			ledger: ledger(model.IncrementalStateFailed, ""),
			status: model.TaskStatusFailed, progress: 61, detail: parseTaskDetailFailedUnattributed,
		},
		{
			name:  "a superseded revision is not served any more",
			facts: parsed, ledger: ledger(model.IncrementalStateReplaced, ""),
			status: model.TaskStatusStopped, progress: 100, detail: parseTaskDetailRetiredReplaced,
		},
		{
			name:  "a tombstoned source is not served any more",
			facts: parsed, ledger: ledger(model.IncrementalStateTombstone, ""),
			status: model.TaskStatusStopped, progress: 100, detail: parseTaskDetailRetiredTombstoned,
		},
		{
			name:  "a deleted source is not served any more",
			facts: parsed, ledger: ledger(model.IncrementalStateDeleted, ""),
			status: model.TaskStatusStopped, progress: 100, detail: parseTaskDetailRetiredDeleted,
		},
		{
			name:  "a document the listing no longer contains stops",
			facts: gone, ledger: nil,
			status: model.TaskStatusStopped, progress: 0, detail: parseTaskDetailDocumentMissing,
		},
		{
			name:  "a document that vanished keeps the ledger's reason for retiring it",
			facts: gone, ledger: ledger(model.IncrementalStateDeleted, ""),
			status: model.TaskStatusStopped, progress: 0, detail: parseTaskDetailRetiredDeleted,
		},
		{
			name:  "a document that vanished while its source was merely active is described as missing",
			facts: gone, ledger: ledger(model.IncrementalStateActive, ""),
			status: model.TaskStatusStopped, progress: 0, detail: parseTaskDetailDocumentMissing,
		},
		{
			name:  "an ungoverned document is the engine's word, because no verdict exists",
			facts: parsed, ledger: nil,
			status: model.TaskStatusDone, progress: 100, detail: "layout done",
		},
		{
			name:  "a ledger state this release does not know is not described by invention",
			facts: parsed, ledger: ledger("quarantined_by_a_newer_release", "why"),
			status: model.TaskStatusDone, progress: 100, detail: "layout done",
		},
	}

	retiredSentences := map[string]struct{}{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := projectParseTask(tc.facts, tc.ledger)
			if got.Status != tc.status || got.Progress != tc.progress || got.Detail != tc.detail {
				t.Fatalf("projection = %+v, want status=%q progress=%d detail=%q", got, tc.status, tc.progress, tc.detail)
			}
			if got.Status == model.TaskStatusStopped && got.Detail != parseTaskDetailDocumentMissing {
				retiredSentences[got.Detail] = struct{}{}
			}
		})
	}
	// Three retirements, three sentences: if two of them collapsed into one, the
	// row would stop naming *why* the source is no longer served, and the set above
	// would still look complete.
	if len(retiredSentences) != 3 {
		t.Fatalf("retirement sentences = %d (%v), want 3 distinct", len(retiredSentences), retiredSentences)
	}
}

// TestSyncTaskProgressStopsQueueRowsOfRetiredSources is the defect doc/365 §9
// recorded, end to end: the engine still lists the document as parsed, the ledger
// says the revision is no longer served, and the queue used to believe the engine.
//
// The `unlinked` subtest is the second defect in the same row: the ledger writer
// used to return early when the ledger row carried no parse_task_id, which is
// exactly the shape an upload leaves behind when a scan runs before the upload
// writes its link. Clearing the link must not change the answer.
func TestSyncTaskProgressStopsQueueRowsOfRetiredSources(t *testing.T) {
	for _, linkState := range []string{"linked", "unlinked"} {
		t.Run(linkState, func(t *testing.T) {
			svc, ctx, tenant, dataset := createIncrementalFixture(t)
			uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same"))
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("read ledger: rows=%d err=%v", len(rows), err)
			}
			row := rows[0]
			if linkState == "unlinked" {
				row.ParseTaskID = ""
			}
			tombstonedAt := time.Now().UTC()
			purgeAfter := tombstonedAt.Add(model.IncrementalTombstoneObservation)
			row.State = model.IncrementalStateTombstone
			row.TombstonedAt = &tombstonedAt
			row.PurgeAfterAt = &purgeAfter
			if err := svc.Store.UpdateIncrementalLedger(ctx, &row); err != nil {
				t.Fatalf("tombstone the ledger row: %v", err)
			}
			// The engine still holds the document and still calls the parse done:
			// nothing about the engine has changed, only what it means.
			if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
				t.Fatalf("sync: %v", err)
			}
			got := taskRow(t, svc, ctx, tenant.ID, uploaded.ParseTaskID)
			if got.Status != model.TaskStatusStopped {
				t.Fatalf("a retired source reads %q (detail %q) in the queue; the ledger says the revision is not served", got.Status, got.Detail)
			}
			if got.Detail != parseTaskDetailRetiredTombstoned {
				t.Fatalf("detail = %q, want %q", got.Detail, parseTaskDetailRetiredTombstoned)
			}
		})
	}
}

// TestSyncTaskProgressStopsQueueRowsWhoseDocumentIsGone covers the third defect:
// a row whose document left the engine listing had no writer at all. The scan only
// ever walked documents it found, so the row kept saying `running` forever.
func TestSyncTaskProgressStopsQueueRowsWhoseDocumentIsGone(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	mock := svc.RAGFlow.(*ragflow.Mock)
	if err := mock.DeleteDocuments(ctx, dataset.RAGFlowDatasetID, []string{uploaded.ID}); err != nil {
		t.Fatalf("delete the engine document: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	got := taskRow(t, svc, ctx, tenant.ID, uploaded.ParseTaskID)
	if got.Status != model.TaskStatusStopped || got.Detail != parseTaskDetailDocumentMissing {
		t.Fatalf("row = %q/%q, want %q/%q", got.Status, got.Detail, model.TaskStatusStopped, parseTaskDetailDocumentMissing)
	}
}

// TestSyncTaskProgressDoesNotRewriteAVerdict pins the open-set rule from the other
// side: a terminal row is somebody's verdict (an older release's, a human's), and
// the projection may only write rows that can still move.
func TestSyncTaskProgressDoesNotRewriteAVerdict(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	verdict := &model.Task{
		ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID, DocID: uploaded.ID,
		DocName: uploaded.Name, TaskType: model.TaskTypeParse,
		Status: model.TaskStatusFailed, Progress: 7, Detail: "an older release's verdict",
	}
	if err := svc.CreateTask(ctx, verdict); err != nil {
		t.Fatalf("seed the terminal row: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	kept := taskRow(t, svc, ctx, tenant.ID, verdict.ID)
	if kept.Status != model.TaskStatusFailed || kept.Progress != 7 || kept.Detail != "an older release's verdict" {
		t.Fatalf("terminal row was rewritten to %q/%d/%q", kept.Status, kept.Progress, kept.Detail)
	}
	// The open row for the same document did converge, so the test is not passing
	// because the projection stopped writing altogether.
	open := taskRow(t, svc, ctx, tenant.ID, uploaded.ParseTaskID)
	if open.Status != model.TaskStatusDone || open.Progress != 100 {
		t.Fatalf("open row = %q/%d, want done/100", open.Status, open.Progress)
	}
}

// TestSyncTaskProgressRewritesTheQueueOnlyWhenTheVerdictMoved protects the one
// signal an operator has that a row is alive: updated_at. The row here stays open
// across both scans (its document is still pending in the engine), which is the only
// case where "same verdict, same evidence" is observable at all: a row that reaches
// a terminal status leaves the open set and is never written again by definition.
//
// The repair step first proves that a write *does* move the stamp, so the equality
// at the end means "nothing was written" and not "nothing ever writes it". The
// sleeps are longer than the timer granularity under which two writes can land on
// the same instant (observed at ~100us on Windows).
func TestSyncTaskProgressRewritesTheQueueOnlyWhenTheVerdictMoved(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	document, err := mock.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "pending.md"})
	if err != nil {
		t.Fatalf("create engine document: %v", err)
	}
	task := &model.Task{
		ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID, DocID: document.ID,
		DocName: "pending.md", TaskType: model.TaskTypeParse,
		Status: model.TaskStatusRunning, Progress: 3, Detail: "stale",
	}
	if err := svc.CreateTask(ctx, task); err != nil {
		t.Fatalf("seed open row: %v", err)
	}
	stale := taskRow(t, svc, ctx, tenant.ID, task.ID)

	time.Sleep(5 * time.Millisecond)
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	repaired := taskRow(t, svc, ctx, tenant.ID, task.ID)
	if repaired.Status != model.TaskStatusQueued || repaired.Detail != "" || repaired.Progress != 0 {
		t.Fatalf("a wrong row was not repaired: %q/%d/%q", repaired.Status, repaired.Progress, repaired.Detail)
	}
	if !repaired.UpdatedAt.After(stale.UpdatedAt) {
		t.Fatalf("the repair did not move updated_at (%s -> %s), so this test cannot tell a rewrite from a skip",
			stale.UpdatedAt, repaired.UpdatedAt)
	}

	// Same verdict, same evidence: the second sync must leave the stamp alone.
	time.Sleep(5 * time.Millisecond)
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	idle := taskRow(t, svc, ctx, tenant.ID, task.ID)
	if !idle.UpdatedAt.Equal(repaired.UpdatedAt) {
		t.Fatalf("an unchanged verdict was rewritten: updated_at %s -> %s", repaired.UpdatedAt, idle.UpdatedAt)
	}
}

// TestSyncTaskProgressStopsOnlyRowsOfLinksThatAreGone pins the tenant-scoped link
// sweep: with the links of this scan in hand, a row is orphaned only when its
// dataset is not one of them.
func TestSyncTaskProgressStopsOnlyRowsOfLinksThatAreGone(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	uploaded, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", "connector:policy:1", []byte("same"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	orphan := &model.Task{
		ID: id.New(), TenantID: tenant.ID, DatasetID: "dataset-link-that-is-gone", DocID: "doc-orphan",
		TaskType: model.TaskTypeParse, Status: model.TaskStatusRunning,
	}
	if err := svc.CreateTask(ctx, orphan); err != nil {
		t.Fatalf("seed orphan row: %v", err)
	}
	// An orphan whose row already reached a verdict: the sweep stops rows, it does
	// not overrule them, so a failed row of a removed link must stay failed.
	swept := &model.Task{
		ID: id.New(), TenantID: tenant.ID, DatasetID: "dataset-link-that-is-gone", DocID: "doc-orphan",
		TaskType: model.TaskTypeParse, Status: model.TaskStatusFailed, Progress: 12, Detail: "engine parse did not complete",
	}
	if err := svc.CreateTask(ctx, swept); err != nil {
		t.Fatalf("seed terminal orphan row: %v", err)
	}
	other, err := svc.CreateTenant(ctx, "Other")
	if err != nil {
		t.Fatalf("second tenant: %v", err)
	}
	foreign := &model.Task{
		ID: id.New(), TenantID: other.ID, DatasetID: "foreign-dataset", DocID: "doc-foreign",
		TaskType: model.TaskTypeParse, Status: model.TaskStatusRunning,
	}
	if err := svc.CreateTask(ctx, foreign); err != nil {
		t.Fatalf("seed foreign row: %v", err)
	}

	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	orphaned := taskRow(t, svc, ctx, tenant.ID, orphan.ID)
	if orphaned.Status != model.TaskStatusStopped || orphaned.Detail != "dataset link removed" {
		t.Fatalf("orphan row = %q/%q, want stopped/dataset link removed", orphaned.Status, orphaned.Detail)
	}
	keptVerdict := taskRow(t, svc, ctx, tenant.ID, swept.ID)
	if keptVerdict.Status != model.TaskStatusFailed || keptVerdict.Detail != "engine parse did not complete" {
		t.Fatalf("a terminal orphan was rewritten to %q/%q", keptVerdict.Status, keptVerdict.Detail)
	}
	// The sweep must not take the rows whose link it was handed.
	kept := taskRow(t, svc, ctx, tenant.ID, uploaded.ParseTaskID)
	if kept.Status != model.TaskStatusDone {
		t.Fatalf("row of an existing link reads %q, want done", kept.Status)
	}
	// And it is a per-tenant question: another workspace's queue is not this scan's.
	untouched := taskRow(t, svc, ctx, other.ID, foreign.ID)
	if untouched.Status != model.TaskStatusRunning {
		t.Fatalf("another tenant's row was swept: %q", untouched.Status)
	}
}

// TestSyncTaskProgressKeepsUngovernedDocumentsConverging is the boundary of the
// projection: a document with no ledger row is not governed by the publication
// path, so the engine's word is the only evidence there is. Without this the
// convergence would strand every document that predates the ledger.
func TestSyncTaskProgressKeepsUngovernedDocumentsConverging(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	mock := svc.RAGFlow.(*ragflow.Mock)
	document, err := mock.CreateDocument(ctx, dataset.RAGFlowDatasetID, &ragflow.DocumentUpload{Name: "legacy.md"})
	if err != nil {
		t.Fatalf("create engine document: %v", err)
	}
	if err := svc.ParseDocuments(ctx, tenant.ID, dataset.ID, []string{document.ID}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	tasks, _, err := svc.Store.ListTasksByDataset(ctx, tenant.ID, dataset.ID, 1, 10)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("read queue: rows=%d err=%v", len(tasks), err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	got := taskRow(t, svc, ctx, tenant.ID, tasks[0].ID)
	if got.Status != model.TaskStatusDone || got.Progress != 100 {
		t.Fatalf("ungoverned document = %q/%d, want the engine's done/100", got.Status, got.Progress)
	}
}

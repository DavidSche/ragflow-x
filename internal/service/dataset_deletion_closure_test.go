package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// bindRevisionForRemovalLoop puts the revision behind one engine document into `status`
// (draft or active) and returns it. The removal loop identifies a revision by its engine
// document, so this is the minimum object the loop can act on.
//
// It moves the row ingestion registered (doc/419 row 26) rather than minting a second one:
// `GetDocumentVersionByRAGFlowDocument` returns one row per engine document, so a fixture
// that added another would make every reader's answer depend on row order — which is how
// the tombstone tests started passing for the wrong row.
func bindRevisionForRemovalLoop(
	t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, engineDocID, name, status string,
) *model.DocumentVersion {
	t.Helper()
	logical, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, engineDocID)
	if err != nil {
		t.Fatalf("read the registered revision: %v", err)
	}
	if logical == nil {
		t.Fatalf("%s must have been registered for the upload", name)
	}
	version := logical
	if status != version.Status {
		// The fixture moves the row directly: a real publish would also switch the engine
		// and commit, and what these tests are about is the state the row is in.
		if changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenantID, version.ID, version.Status, status); err != nil || !changed {
			t.Fatalf("move the revision to %s: changed=%t err=%v", status, changed, err)
		}
		version.Status = status
	}
	return version
}

// TestTombstoningARemovedSourceRetiresItsRevision pins the other half of the
// tombstone. A removed source leaves two rows behind that each answer "is it
// online?", and writing only one of them leaves the product with two answers: the
// ledger says the source is gone while the revision is still `active` and its
// engine document is disabled, so every state projection built on the revision
// keeps offering a document that retrieval no longer returns.
func TestTombstoningARemovedSourceRetiresItsRevision(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify upload: %v", err)
	}
	version := bindRevisionForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, document.ID, "Policy", model.DocumentVersionActive)

	if _, err := svc.TombstoneIncrementalSource(ctx, tenant.ID, dataset.ID, sourceKey, "the source no longer lists this file"); err != nil {
		t.Fatalf("tombstone: %v", err)
	}

	reloaded, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if reloaded.Status != model.DocumentVersionSuperseded {
		t.Fatalf("a tombstoned source must retire its revision, got %q", reloaded.Status)
	}
	if reloaded.SupersededAt == nil {
		t.Fatalf("the retirement must be dated: %+v", reloaded)
	}
	// The projection readers use, and not just the raw status: this is where the
	// "published while gone" answer would come from.
	if got := reloaded.ProjectProductStatus(false); got != model.ProductStatusSuperseded {
		t.Fatalf("product status after tombstone = %q", got)
	}

	audits, err := svc.Store.ListAuditsAll(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	var sawRetirement bool
	for _, audit := range audits {
		if audit.Action == "dataset.document.incremental.removed" && strings.Contains(audit.DetailJSON, `"revision_retired":true`) {
			sawRetirement = true
		}
	}
	if !sawRetirement {
		t.Fatalf("the tombstone audit must say whether the revision was retired: %+v", audits)
	}
}

// TestTombstoningLeavesANonActiveRevisionAlone is the other direction of the same
// rule: a revision that is already offline is not touched. Rewriting a draft into
// `superseded` would invent a transfer that never happened, and the record of what
// was published is the one thing this loop must not improvise.
func TestTombstoningLeavesANonActiveRevisionAlone(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify upload: %v", err)
	}
	version := bindRevisionForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, document.ID, "Policy", model.DocumentVersionDraft)

	if _, err := svc.TombstoneIncrementalSource(ctx, tenant.ID, dataset.ID, sourceKey, "removed"); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	reloaded, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if reloaded.Status != model.DocumentVersionDraft || reloaded.SupersededAt != nil {
		t.Fatalf("a draft must stay a draft, got %+v", reloaded)
	}
}

// TestRestoreIncrementalSourceRepublishesInsideTheWindow runs the closed loop once:
// upload → tombstone → restore. The three writes have to come back in the reverse
// order and each has to be visible somewhere a reader looks, which is why the test
// checks the ledger, the revision and the engine flag separately.
func TestRestoreIncrementalSourceRepublishesInsideTheWindow(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify upload: %v", err)
	}
	version := bindRevisionForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, document.ID, "Policy", model.DocumentVersionActive)

	// Only now swap in the recorder: the upload path is the in-memory engine, and the
	// two engine status calls being measured are the tombstone's and the restore's.
	recorder := &documentStatusRecorder{
		Client: svc.RAGFlow, disabled: map[string]bool{},
		chunks: []ragflow.Chunk{{ID: "chunk-1", DocumentID: document.ID, Content: "Retention is thirty days.", Available: true}},
	}
	svc.RAGFlow = recorder
	// The upload itself has already asked the engine for one status: a staged
	// revision is created disabled (doc/306 §8.2) and the scan that publishes it
	// turns it on. The two calls this test is about are the ones after that, so the
	// boundary is taken here rather than counting from the beginning of time.
	beforeRetirement := len(recorder.calls)

	if _, err := svc.TombstoneIncrementalSource(ctx, tenant.ID, dataset.ID, sourceKey, "removed"); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	if !recorder.disabled[document.ID] {
		t.Fatalf("a tombstone must disable the engine document, calls=%v", recorder.calls)
	}
	// Make the restore's precondition explicit: a revision retired by a tombstone
	// leaves no active revision behind, which is what the old restore refused.
	if _, err := svc.Store.GetActiveDocumentVersion(ctx, tenant.ID, version.LogicalDocumentID); err != nil {
		t.Fatalf("read active revision: %v", err)
	}

	result, err := svc.RestoreIncrementalSource(ctx, tenant.ID, dataset.ID, "admin", sourceKey, "the file is back in the source")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !result.RevisionRestored || result.PublishedVersion != 1 {
		t.Fatalf("restore must republish the retired revision: %+v", result)
	}
	if recorder.disabled[document.ID] {
		t.Fatalf("a restore must re-enable the engine document, calls=%v", recorder.calls)
	}
	// One disable on retirement, and the switch back on. The count is not pinned to
	// two: the republish path asks twice (the publication gate turns the target on, and
	// a retry-safe re-enable follows it), and both calls are idempotent. What matters is
	// the order — nothing may enable before the tombstone disabled, and nothing may
	// disable after the restore enabled — which is what this loop checks.
	retirement := recorder.calls[beforeRetirement:]
	if len(retirement) < 2 || !strings.HasPrefix(retirement[0], "disable:") {
		t.Fatalf("expected a disable then at least one enable, got %v (all calls %v)", retirement, recorder.calls)
	}
	for _, call := range retirement[1:] {
		if !strings.HasPrefix(call, "enable:") {
			t.Fatalf("a restore must only enable after the disable, got %v", retirement)
		}
	}

	ledger, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || ledger == nil {
		t.Fatalf("reload ledger: %+v err=%v", ledger, err)
	}
	if ledger.State != model.IncrementalStateActive || ledger.TombstonedAt != nil || ledger.PurgeAfterAt != nil {
		t.Fatalf("restored ledger must be a live row with no tombstone: %+v", ledger)
	}
	if ledger.RAGFlowDocumentID != document.ID {
		t.Fatalf("restore must not re-parse; the row still points at %s, got %s", document.ID, ledger.RAGFlowDocumentID)
	}
	reloaded, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if reloaded.Status != model.DocumentVersionActive || reloaded.SupersededAt != nil {
		t.Fatalf("restored revision = %+v", reloaded)
	}

	audits, err := svc.Store.ListAuditsAll(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("list audits: %v", err)
	}
	var restored *model.AuditLog
	for index := range audits {
		if audits[index].Action == "dataset.document.incremental.restored" {
			restored = &audits[index]
		}
	}
	if restored == nil || !strings.Contains(restored.DetailJSON, `"published_version":1`) {
		t.Fatalf("the restore must be audited with what it switched on: %+v", restored)
	}
}

// TestRestoreIncrementalSourceRefusesTheThreeClosableDoors covers the refusal set.
// Each value exists so a client can render a sentence that tells the operator what
// to do instead, and all three must leave the row untouched.
func TestRestoreIncrementalSourceRefusesTheThreeClosableDoors(t *testing.T) {
	past := time.Now().UTC().Add(-time.Minute)
	future := time.Now().UTC().Add(time.Hour)
	cases := []struct {
		name    string
		mutate  func(row *model.IncrementalLedger)
		code    int
		message string
		// dropRevision removes the registered revision, which is what a source tracked
		// before ingestion registered one per ingest looks like (doc/419 row 26). It is a
		// fixture, not a product path: without a row of its own the case would be
		// unreachable, because every upload now leaves one behind.
		dropRevision bool
	}{
		{
			name:    "window closed",
			mutate:  func(row *model.IncrementalLedger) { row.PurgeAfterAt = &past },
			code:    41174,
			message: "observation window",
		},
		{
			name:    "already purged",
			mutate:  func(row *model.IncrementalLedger) { row.State = model.IncrementalStateDeleted },
			code:    41174,
			message: "already deleted",
		},
		{
			name: "never removed",
			mutate: func(row *model.IncrementalLedger) {
				row.State = model.IncrementalStateActive
				row.TombstonedAt = nil
				row.PurgeAfterAt = nil
			},
			code:    41176,
			message: "only a removed source",
		},
		{
			name:         "inside the window but with no revision left",
			mutate:       func(row *model.IncrementalLedger) { row.PurgeAfterAt = &future },
			code:         41176,
			message:      "no document revision",
			dropRevision: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, ctx, tenant, dataset := createIncrementalFixture(t)
			sourceKey := "connector:policy:1"
			document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
				t.Fatalf("verify upload: %v", err)
			}
			if _, err := svc.TombstoneIncrementalSource(ctx, tenant.ID, dataset.ID, sourceKey, "removed"); err != nil {
				t.Fatalf("tombstone: %v", err)
			}
			if tc.dropRevision {
				revision, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenant.ID, document.ID)
				if err != nil || revision == nil {
					t.Fatalf("read the registered revision: %+v err=%v", revision, err)
				}
				if _, err := svc.Store.DeleteLogicalDocumentWithVersions(ctx, tenant.ID, revision.LogicalDocumentID); err != nil {
					t.Fatalf("drop the registered revision: %v", err)
				}
			}
			row, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
			if err != nil || row == nil {
				t.Fatalf("read ledger: %+v err=%v", row, err)
			}
			tc.mutate(row)
			if err := svc.Store.UpdateIncrementalLedger(ctx, row); err != nil {
				t.Fatalf("write ledger: %v", err)
			}

			_, err = svc.RestoreIncrementalSource(ctx, tenant.ID, dataset.ID, "admin", sourceKey, "back again")
			typed, ok := err.(*httperr.Error)
			if !ok || typed.Code != tc.code || !strings.Contains(typed.Message, tc.message) {
				t.Fatalf("restore error = %v, want %d mentioning %q", err, tc.code, tc.message)
			}
			after, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
			if err != nil {
				t.Fatalf("reload ledger: %v", err)
			}
			if after.State != row.State || after.PurgeAfterAt != nil && row.PurgeAfterAt == nil {
				t.Fatalf("a refused restore must not write the row: %+v", after)
			}
		})
	}
}

// TestRestoreIncrementalSourceCompletesAHalfFinishedSwitch is the retry path. The
// previous attempt republished the revision and then failed before the engine flag
// or the row changed, so the revision is already active. Calling restore again must
// finish the switch instead of answering `already active` — the operator did
// nothing wrong, and the alternative is editing the database.
func TestRestoreIncrementalSourceCompletesAHalfFinishedSwitch(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify upload: %v", err)
	}
	bindRevisionForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, document.ID, "Policy", model.DocumentVersionActive)
	recorder := &documentStatusRecorder{Client: svc.RAGFlow, disabled: map[string]bool{document.ID: true}}
	svc.RAGFlow = recorder

	// The row still says tombstone (the write that never happened) while the revision
	// is already back online (the write that did).
	row, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || row == nil {
		t.Fatalf("read ledger: %+v err=%v", row, err)
	}
	purge := time.Now().UTC().Add(24 * time.Hour)
	row.State = model.IncrementalStateTombstone
	row.TombstonedAt = &purge
	row.PurgeAfterAt = &purge
	if err := svc.Store.UpdateIncrementalLedger(ctx, row); err != nil {
		t.Fatalf("write ledger: %v", err)
	}

	result, err := svc.RestoreIncrementalSource(ctx, tenant.ID, dataset.ID, "admin", sourceKey, "finish the interrupted restore")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if result.RevisionRestored || result.PublishedVersion != 0 {
		t.Fatalf("a repair must not claim a publish: %+v", result)
	}
	if recorder.disabled[document.ID] {
		t.Fatalf("the repair must re-enable the engine document, calls=%v", recorder.calls)
	}
	after, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	if after.State != model.IncrementalStateActive || after.PurgeAfterAt != nil {
		t.Fatalf("the repair must clear the tombstone: %+v", after)
	}
}

// TestMassRemovalIsRefusedBeforeAnythingIsWritten is the §8.6 guard: an empty scan
// result looks exactly like a source that was re-pointed at the wrong directory, so
// a batch that would retire more than a fifth of the live library stops and says
// why. The refusal must come before the first write, otherwise the operator is left
// with half a batch and no way to tell which half.
func TestMassRemovalIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	keys := []string{"connector:policy:1", "connector:policy:2", "connector:policy:3", "connector:policy:4", "connector:policy:5"}
	for _, key := range keys {
		if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", key, []byte("body "+key)); err != nil {
			t.Fatalf("upload %s: %v", key, err)
		}
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify uploads: %v", err)
	}

	// Five live sources and a snapshot that keeps none of them: far past the 20%
	// threshold, so no confirmation means no writes at all.
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil,
		IncrementalBatchOptions{Snapshot: true}); err == nil {
		t.Fatal("retiring every live source without confirmation must be refused")
	} else if typed, ok := err.(*httperr.Error); !ok || typed.Code != 41173 {
		t.Fatalf("refusal error = %v, want 41173", err)
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if len(rows) != len(keys) {
		t.Fatalf("a refused batch must not add rows: %+v", rows)
	}
	for _, row := range rows {
		if row.State != model.IncrementalStateActive {
			t.Fatalf("a refused batch wrote a state change: %+v", row)
		}
	}

	// The same batch, now confirmed: the guard is a confirmation, not a prohibition.
	result, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil,
		IncrementalBatchOptions{Snapshot: true, MassRemovalApproved: true})
	if err != nil {
		t.Fatalf("confirmed batch: %v", err)
	}
	if result.Removed != len(keys) {
		t.Fatalf("confirmed batch removals = %+v", result)
	}
}

// TestMassRemovalThresholdKeepsSmallLibrariesUsable pins the floor: 20% of two live
// sources rounds to zero, and a guard that refused every deletion in a small
// dataset would make the ordinary "one file was deleted" case impossible.
func TestMassRemovalThresholdKeepsSmallLibrariesUsable(t *testing.T) {
	if err := guardIncrementalMassRemoval(1, 2, false); err != nil {
		t.Fatalf("one removal out of two live sources must pass without confirmation: %v", err)
	}
	if err := guardIncrementalMassRemoval(2, 2, false); err == nil {
		t.Fatal("retiring both live sources must require confirmation")
	}
	// Above the floor the percentage decides: 100 of 600 is a sixth of the library.
	if err := guardIncrementalMassRemoval(100, 600, false); err != nil {
		t.Fatalf("100 of 600 live sources is under 20%%: %v", err)
	}
	if err := guardIncrementalMassRemoval(121, 600, false); err == nil {
		t.Fatal("121 of 600 live sources is over 20% and must be refused")
	}
	// A large library is the reason the absolute ceiling exists: 100 of 10,000 is
	// 1%, but it is still a hundred documents and a scan that lost a directory.
	if err := guardIncrementalMassRemoval(100, 10000, false); err != nil {
		t.Fatalf("the absolute ceiling applies above the percentage, not beside it: %v", err)
	}
	if err := guardIncrementalMassRemoval(101, 10000, false); err == nil {
		t.Fatal("101 removals must require confirmation even in a huge library")
	}
	if err := guardIncrementalMassRemoval(101, 10000, true); err != nil {
		t.Fatalf("a confirmed batch must pass: %v", err)
	}
}

// TestPurgeArchivesTheRevisionInsteadOfDeletingIt closes the loop's last edge: once
// the engine document is physically gone, the revision row stays as the record of
// what used to be online, and it is moved to `archived` — through `superseded`,
// because a revision that went offline does not jump straight to a retention state.
func TestPurgeArchivesTheRevisionInsteadOfDeletingIt(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	sourceKey := "connector:policy:1"
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify upload: %v", err)
	}
	version := bindRevisionForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, document.ID, "Policy", model.DocumentVersionActive)
	if _, err := svc.TombstoneIncrementalSource(ctx, tenant.ID, dataset.ID, sourceKey, "removed"); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	row, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey)
	if err != nil || row == nil {
		t.Fatalf("read ledger: %+v err=%v", row, err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	row.PurgeAfterAt = &past
	if err := svc.Store.UpdateIncrementalLedger(ctx, row); err != nil {
		t.Fatalf("expire the window: %v", err)
	}

	result, err := svc.PurgeExpiredTombstones(ctx, tenant.ID, dataset.ID, "admin", []string{document.ID}, false, "window closed")
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if len(result.Purged) != 1 || result.Archived != 1 {
		t.Fatalf("purge result = %+v", result)
	}
	archived, err := svc.Store.GetDocumentVersion(ctx, tenant.ID, version.ID)
	if err != nil {
		t.Fatalf("reload version: %v", err)
	}
	if archived.Status != model.DocumentVersionArchived {
		t.Fatalf("a purged document's revision must be archived, got %q", archived.Status)
	}
	// The row is still there: purge removes the source, never the record.
	if again, err := svc.Store.GetIncrementalLedger(ctx, tenant.ID, dataset.ID, sourceKey); err != nil || again == nil {
		t.Fatalf("purge must keep the ledger row as the audit trail: %+v err=%v", again, err)
	} else if again.State != model.IncrementalStateDeleted {
		t.Fatalf("purged ledger state = %q", again.State)
	}
}

// TestMassRemovalCountsOnlyLiveSources is the other side of the guard's counting
// rule. A snapshot that stops mentioning a source whose replacement is already
// online retires nothing: the old key is a historical row (`replaced`), and
// counting history would make every re-uploaded file look like a mass removal.
func TestMassRemovalCountsOnlyLiveSources(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	for index := 0; index < 5; index++ {
		if err := svc.Store.CreateIncrementalLedger(ctx, &model.IncrementalLedger{
			ID: id.New(), TenantID: tenant.ID, DatasetID: dataset.ID,
			SourceKey: "connector:policy:" + string(rune('a'+index)), Revision: 1, Name: "policy.md",
			ContentSHA256: "sha", ParserPolicyHash: "policy", EmbeddingRef: "embedding",
			RAGFlowDocumentID: id.New(), State: model.IncrementalStateReplaced,
		}); err != nil {
			t.Fatalf("seed replaced row: %v", err)
		}
	}
	// Both shapes of the same removal: a snapshot that omits them, and explicit removal
	// events that name them. Neither retires a live source, so neither is a mass removal —
	// rewriting a historical row is a different act from losing a source, and only the
	// second one is what this guard is about.
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", nil,
		IncrementalBatchOptions{Snapshot: true}); err != nil {
		t.Fatalf("removing keys that are no longer live must not need confirmation: %v", err)
	}
	events := make([]IncrementalSourceEvent, 0, 5)
	for index := 0; index < 5; index++ {
		events = append(events, IncrementalSourceEvent{
			Operation: "removed", SourceKey: "connector:policy:" + string(rune('a'+index)),
		})
	}
	if _, err := svc.ApplyIncrementalSourceBatch(ctx, tenant.ID, dataset.ID, "admin", events,
		IncrementalBatchOptions{Snapshot: false}); err != nil {
		t.Fatalf("explicit removal events for historical keys must not need confirmation: %v", err)
	}
}

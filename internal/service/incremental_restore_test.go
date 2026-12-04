package service

// Guards for B-2 (doc/371 §2): the list that says *why* a removed source cannot come back.
//
// The interesting failure here is not "the panel shows the wrong word" — it is the panel and the
// write endpoint disagreeing. `planIncrementalRestore` exists so that cannot happen, and
// `TestRemovedSourceListAgreesWithTheRestoreEndpoint` is the test that holds it: it takes the
// verdict the list printed and asks the write endpoint for the same row, so an implementation that
// derived `can_restore` from `state == "tombstone"` fails on the fixture whose revision is gone.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

func ledgerFor(state string, purgeAfter *time.Time) *model.IncrementalLedger {
	return &model.IncrementalLedger{SourceKey: "k", State: state, Revision: 3, PurgeAfterAt: purgeAfter}
}

func versionFor(status string, version int64) *model.DocumentVersion {
	return &model.DocumentVersion{
		LogicalDocumentID: "logical-1",
		RAGFlowDocumentID: "doc-1",
		Status:            status,
		Version:           version,
	}
}

// TestPlanIncrementalRestoreNamesTheOneRepairOrTheOneRefusal is the closed-set test: every state a
// ledger row and a revision can be in lands in exactly one of `canRestore` / a refusal, and the two
// repairs are distinguished (`republish` publishes something, `reenable` publishes nothing).
func TestPlanIncrementalRestoreNamesTheOneRepairOrTheOneRefusal(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	closed := now.Add(-time.Minute)
	open := now.Add(time.Hour)

	cases := []struct {
		name        string
		ledger      *model.IncrementalLedger
		revision    *model.DocumentVersion
		wantRefusal string
		wantAction  string
		wantVersion int64
		wantDetail  string
	}{
		{
			// The window is still open and the revision can be published again: the only case
			// where a restore runs the whole publish gate.
			name:        "superseded revision inside the window",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    versionFor(model.DocumentVersionSuperseded, 11),
			wantAction:  RestoreActionRepublish,
			wantVersion: 11,
		},
		{
			// The previous attempt published and then failed before flipping the engine switch:
			// nothing to publish, so the action must not claim it will publish revision 11.
			name:       "active revision only needs the switch",
			ledger:     ledgerFor(model.IncrementalStateTombstone, &open),
			revision:   versionFor(model.DocumentVersionActive, 11),
			wantAction: RestoreActionReenable,
		},
		{
			// A tombstone with no deadline is restorable by construction: no purge can select it.
			name:        "tombstone without a deadline",
			ledger:      ledgerFor(model.IncrementalStateTombstone, nil),
			revision:    versionFor(model.DocumentVersionSuperseded, 11),
			wantAction:  RestoreActionRepublish,
			wantVersion: 11,
		},
		{
			name:        "window closed",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &closed),
			revision:    versionFor(model.DocumentVersionSuperseded, 11),
			wantRefusal: model.IncrementalRestoreBlockedWindowClosed,
			wantDetail:  "observation window",
		},
		{
			name:        "already purged",
			ledger:      ledgerFor(model.IncrementalStateDeleted, nil),
			revision:    versionFor(model.DocumentVersionArchived, 11),
			wantRefusal: model.IncrementalRestoreBlockedPurged,
			wantDetail:  "already deleted",
		},
		{
			// Not a removal at all: the state itself is the refusal, and the sentence names it.
			name:        "still live",
			ledger:      ledgerFor(model.IncrementalStateActive, nil),
			revision:    versionFor(model.DocumentVersionActive, 11),
			wantRefusal: model.IncrementalRestoreBlockedNotTombstone,
			wantDetail:  "state active",
		},
		{
			// The half only the revision row can answer: a legacy/public document has no revision,
			// and the repair is a re-scan, not this endpoint.
			name:        "no revision at all",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    nil,
			wantRefusal: IncrementalRestoreNoRevision,
			wantDetail:  "re-scan",
		},
		{
			// Four statuses, one answer — and the detail names the revision and the status, because
			// "cannot go online" without the number is a sentence about nothing.
			name:        "draft revision",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    versionFor(model.DocumentVersionDraft, 11),
			wantRefusal: IncrementalRestoreRevisionUnrestorable,
			wantDetail:  "revision 11 is draft",
		},
		{
			name:        "publishing revision",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    versionFor(model.DocumentVersionPublishing, 11),
			wantRefusal: IncrementalRestoreRevisionUnrestorable,
			wantDetail:  "revision 11 is publishing",
		},
		{
			name:        "failed revision",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    versionFor(model.DocumentVersionFailed, 11),
			wantRefusal: IncrementalRestoreRevisionUnrestorable,
			wantDetail:  "revision 11 is failed",
		},
		{
			name:        "archived revision",
			ledger:      ledgerFor(model.IncrementalStateTombstone, &open),
			revision:    versionFor(model.DocumentVersionArchived, 11),
			wantRefusal: IncrementalRestoreRevisionUnrestorable,
			wantDetail:  "revision 11 is archived",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			plan := planIncrementalRestore(testCase.ledger, testCase.revision, now)
			if plan.refusal != testCase.wantRefusal {
				t.Fatalf("refusal = %q, want %q (detail %q)", plan.refusal, testCase.wantRefusal, plan.detail)
			}
			if plan.action != testCase.wantAction {
				t.Fatalf("action = %q, want %q", plan.action, testCase.wantAction)
			}
			if plan.restorableVersion() != testCase.wantVersion {
				t.Fatalf("restorable version = %d, want %d", plan.restorableVersion(), testCase.wantVersion)
			}
			if plan.canRestore() != (testCase.wantRefusal == "") {
				t.Fatalf("canRestore = %t with refusal %q", plan.canRestore(), plan.refusal)
			}
			// A plan is either actionable or explained; it is never both, and never neither.
			if testCase.wantRefusal == "" && plan.detail != "" {
				t.Fatalf("a restorable plan must not carry a refusal sentence: %q", plan.detail)
			}
			if testCase.wantRefusal != "" {
				if plan.detail == "" {
					t.Fatalf("a refusal must come with a sentence")
				}
				if !strings.Contains(plan.detail, testCase.wantDetail) {
					t.Fatalf("detail %q does not contain %q", plan.detail, testCase.wantDetail)
				}
			}
		})
	}
}

// TestRestoreRefusalErrorKeepsTwoCodesApart pins the mapping the client branches on: a closed
// window is 41174 (re-scan is the only door) while "not this row / not this revision" is 41176.
// Collapsing them would send an operator to re-scan a source that is still perfectly present.
func TestRestoreRefusalErrorKeepsTwoCodesApart(t *testing.T) {
	cases := map[string]int{
		model.IncrementalRestoreBlockedWindowClosed: 41174,
		model.IncrementalRestoreBlockedPurged:       41174,
		model.IncrementalRestoreBlockedNotTombstone: 41176,
		IncrementalRestoreNoRevision:                41176,
		IncrementalRestoreRevisionUnrestorable:      41176,
	}
	for refusal, wantCode := range cases {
		err := restoreRefusalError(incrementalRestorePlan{refusal: refusal, detail: "d"})
		httpError, ok := err.(*httperr.Error)
		if !ok {
			t.Fatalf("%s: not an httperr: %T", refusal, err)
		}
		if httpError.Status != 409 {
			t.Fatalf("%s: status = %d, want 409", refusal, httpError.Status)
		}
		if httpError.Code != wantCode {
			t.Fatalf("%s: code = %d, want %d", refusal, httpError.Code, wantCode)
		}
		// The code is declared, so the console can translate it (B-2, codes.go). Before B-2 these
		// were raw literals the client's table had never heard of.
		declared := false
		for _, declaration := range httperr.Declared {
			if declaration.Code == httpError.Code {
				declared = true
			}
		}
		if !declared {
			t.Fatalf("code %d is not registered in Declared(): the client cannot translate it", httpError.Code)
		}
	}
}

// tombstoneForRemovalLoop prepares one removed source and returns its ledger row, so a test can
// then write the two deadlines the list reads (when it was removed, when the window closes).
func tombstoneForRemovalLoop(
	t *testing.T, svc *Service, ctx context.Context, tenantID, datasetID, name, sourceKey string,
) *model.IncrementalLedger {
	t.Helper()
	document, err := svc.UploadDocumentWithSourceKey(ctx, tenantID, datasetID, "admin", name, sourceKey, []byte(name+" body"))
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	if err := svc.SyncTaskProgress(ctx, tenantID); err != nil {
		t.Fatalf("verify %s: %v", name, err)
	}
	if document.ParseTaskID == "" {
		t.Fatalf("%s must get a parse task: %+v", name, document)
	}
	// A revision bound to the engine document: without it the row is a legacy/public source, and
	// the only honest verdict is "no revision, re-scan" (which is a different test).
	sum := sha256.Sum256([]byte(sourceKey))
	bindRevisionForRemovalLoop(t, svc, ctx, tenantID, datasetID, document.ID, name, hex.EncodeToString(sum[:]), model.DocumentVersionActive)
	if _, err := svc.TombstoneIncrementalSource(ctx, tenantID, datasetID, sourceKey, "removed by the scan"); err != nil {
		t.Fatalf("tombstone %s: %v", name, err)
	}
	ledger, err := svc.Store.GetIncrementalLedger(ctx, tenantID, datasetID, sourceKey)
	if err != nil || ledger == nil {
		t.Fatalf("reload ledger %s: %+v err=%v", sourceKey, ledger, err)
	}
	if ledger.State != model.IncrementalStateTombstone {
		t.Fatalf("%s must be a tombstone, got %s", sourceKey, ledger.State)
	}
	return ledger
}

// TestRemovedSourceListReportsTheDatasetsTotalsAndTheServersVerdict runs the read side over the
// three states that matter: a live source (not listed), a restorable removal, and a removal whose
// window has closed. The totals are the dataset's, and `expired` is the number that answers "why is
// there no button on any of these".
func TestRemovedSourceListReportsTheDatasetsTotalsAndTheServersVerdict(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	now := time.Now().UTC()

	// A live source: same table, and the list must not offer to restore it.
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "live.md", "connector:live:1", []byte("live")); err != nil {
		t.Fatalf("upload live: %v", err)
	}
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("verify live: %v", err)
	}

	restorable := tombstoneForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, "removed.md", "connector:removed:1")
	expired := tombstoneForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, "stale.md", "connector:stale:1")

	// The two deadlines are the only difference between the two removals, so a test that did not
	// set them would be asserting on `time.Now()` twice.
	restorable.TombstonedAt = ptrTime(now.Add(-2 * time.Hour))
	restorable.PurgeAfterAt = ptrTime(now.Add(6 * 24 * time.Hour))
	expired.TombstonedAt = ptrTime(now.Add(-8 * 24 * time.Hour))
	expired.PurgeAfterAt = ptrTime(now.Add(-time.Minute))
	for _, ledger := range []*model.IncrementalLedger{restorable, expired} {
		if err := svc.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
			t.Fatalf("write deadlines for %s: %v", ledger.SourceKey, err)
		}
	}

	list, err := svc.ListRemovedIncrementalSources(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list removed sources: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("only removals are listed, got %d rows: %+v", len(list.Items), list.Items)
	}
	if list.Totals.Removed != 2 || list.Totals.Restorable != 1 || list.Totals.Expired != 1 {
		t.Fatalf("totals = %+v, want 2/1/1", list.Totals)
	}
	// Newest removal first: the row an operator is looking for is the one that just vanished.
	if list.Items[0].SourceKey != "connector:removed:1" {
		t.Fatalf("order = %s first, want the newest removal", list.Items[0].SourceKey)
	}

	// The restorable row: a superseded revision, so the repair is a re-publication of that number.
	first := list.Items[0]
	if !first.CanRestore || first.RestoreRefusal != "" || first.RestoreDetail != "" {
		t.Fatalf("restorable row = %+v", first)
	}
	if first.RestoreAction != RestoreActionRepublish {
		t.Fatalf("action = %q, want %q", first.RestoreAction, RestoreActionRepublish)
	}
	if first.RestorableVersion != first.Revision || first.RestorableVersion == 0 {
		t.Fatalf("restorable version = %d, ledger revision = %d", first.RestorableVersion, first.Revision)
	}

	// The expired row: the same state, a closed window, and a sentence that names the remedy.
	second := list.Items[1]
	if second.CanRestore || second.RestoreRefusal != model.IncrementalRestoreBlockedWindowClosed {
		t.Fatalf("expired row = %+v", second)
	}
	if second.RestoreAction != "" || second.RestorableVersion != 0 {
		t.Fatalf("an expired row has no action to perform: %+v", second)
	}
	if !strings.Contains(second.RestoreDetail, "observation window") {
		t.Fatalf("expired detail = %q", second.RestoreDetail)
	}
}

// TestRemovedSourceListIgnoresSourcesThatOnlyMovedForward is the other direction of the same
// filter: `replaced` is the source moving forward (its row still describes live content), so
// listing it would offer a restore for something that is already serving.
func TestRemovedSourceListIgnoresSourcesThatOnlyMovedForward(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	ledger := tombstoneForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, "moved.md", "connector:moved:1")
	ledger.State = model.IncrementalStateReplaced
	ledger.TombstonedAt = ptrTime(time.Now().UTC())
	if err := svc.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
		t.Fatalf("mark replaced: %v", err)
	}

	list, err := svc.ListRemovedIncrementalSources(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list removed sources: %v", err)
	}
	if len(list.Items) != 0 || list.Totals.Removed != 0 {
		t.Fatalf("a replaced source is not a removal: %+v", list)
	}
}

// TestRemovedSourceListAgreesWithTheRestoreEndpoint is the test B-2 exists for. The list prints a
// verdict; the write endpoint acts on the same row. Anything the list calls restorable must work,
// and anything it explains must be refused with the code the panel translated — otherwise the
// console has a button whose only output is a 409, or withholds a door that is in fact open.
func TestRemovedSourceListAgreesWithTheRestoreEndpoint(t *testing.T) {
	svc, ctx, tenant, dataset := createIncrementalFixture(t)
	now := time.Now().UTC()
	restorable := tombstoneForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, "back.md", "connector:back:1")
	expired := tombstoneForRemovalLoop(t, svc, ctx, tenant.ID, dataset.ID, "gone.md", "connector:gone:1")
	restorable.TombstonedAt = ptrTime(now.Add(-time.Hour))
	restorable.PurgeAfterAt = ptrTime(now.Add(6 * 24 * time.Hour))
	expired.TombstonedAt = ptrTime(now.Add(-8 * 24 * time.Hour))
	expired.PurgeAfterAt = ptrTime(now.Add(-time.Minute))
	for _, ledger := range []*model.IncrementalLedger{restorable, expired} {
		if err := svc.Store.UpdateIncrementalLedger(ctx, ledger); err != nil {
			t.Fatalf("write deadlines for %s: %v", ledger.SourceKey, err)
		}
	}

	list, err := svc.ListRemovedIncrementalSources(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, item := range list.Items {
		_, err := svc.RestoreIncrementalSource(ctx, tenant.ID, dataset.ID, "admin", item.SourceKey, "the source came back")
		if item.CanRestore && err != nil {
			t.Fatalf("the list offered %s but the endpoint refused it: %v", item.SourceKey, err)
		}
		if !item.CanRestore {
			if err == nil {
				t.Fatalf("the list refused %s but the endpoint accepted it: the panel withholds a door that is open", item.SourceKey)
			}
			httpError, ok := err.(*httperr.Error)
			if !ok || httpError.Code != 41174 {
				t.Fatalf("refusal for %s = %v, want 41174", item.SourceKey, err)
			}
		}
	}
	// And the successful one really did come back: the agreement above is not two readers both
	// refusing.
	after, err := svc.ListRemovedIncrementalSources(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("relist: %v", err)
	}
	if after.Totals.Removed != 1 || after.Items[0].SourceKey != "connector:gone:1" {
		t.Fatalf("restored source must leave the list: %+v", after)
	}
	if after.Totals.Expired != 1 || after.Totals.Restorable != 0 {
		t.Fatalf("totals after restore = %+v", after.Totals)
	}
}

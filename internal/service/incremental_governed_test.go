package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// D2-a: the incremental debt sweep may only settle an engine document the release
// table has retired (doc/366).
//
// The sweep's question used to be "is this row older than the newest ledger row for
// the same source key?", and that is a different question: a governed publish can put
// an older revision online (restore, or two revisions created out of order), and then
// the newest ledger row is a candidate while the engine document the control plane
// calls `active` is its sibling. The sweep would take the live document offline and
// label it `replaced` — the §8.5 zero-result window, written by the background job.

func TestSweepSettlesOnlyWhatTheReleaseTableHasRetired(t *testing.T) {
	cases := []struct {
		name        string
		liveStatus  string
		wantSettled bool
		why         string
	}{
		{
			name: "an active revision keeps its engine document", liveStatus: model.DocumentVersionActive,
			wantSettled: false, why: "taking the live revision offline is the zero-result window",
		},
		{
			name: "a publish in flight owns its document", liveStatus: model.DocumentVersionPublishing,
			wantSettled: false, why: "the publisher decides that document's flag until it commits or rolls back",
		},
		{
			name: "a draft is still a candidate", liveStatus: model.DocumentVersionDraft,
			wantSettled: false, why: "the ledger has no state for 'disabled but still a candidate'",
		},
		{
			name: "a superseded revision is retired", liveStatus: model.DocumentVersionSuperseded,
			wantSettled: true, why: "nothing points at this revision any more",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, ctx, tenant, dataset, recorder, engineDocument := governedLedgerPair(t, tc.liveStatus)
			if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
				t.Fatalf("scan: %v", err)
			}
			if got := recorder.disabled[engineDocument]; got != tc.wantSettled {
				t.Fatalf("engine document disabled = %t, want %t (%s)", got, tc.wantSettled, tc.why)
			}
			rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
			if err != nil {
				t.Fatalf("list ledger: %v", err)
			}
			var settled bool
			for _, row := range rows {
				if row.RAGFlowDocumentID == engineDocument && row.State == model.IncrementalStateReplaced {
					settled = true
				}
			}
			if settled != tc.wantSettled {
				t.Fatalf("ledger row marked replaced = %t, want %t; rows=%+v", settled, tc.wantSettled, rows)
			}
			if !tc.wantSettled {
				// The disable debt is not the only half that must not happen: the row must
				// still be the source's own word about what the engine holds.
				for _, row := range rows {
					if row.RAGFlowDocumentID == engineDocument && row.State == "" {
						t.Fatalf("the sweep blanked the ledger row: %+v", row)
					}
				}
			}
		})
	}
}

// governedLedgerPair builds the shape the sweep gets wrong: two ledger revisions for one
// source key, and one governed revision whose status the test chooses. The returned
// engine document is the one the ledger considers *older* — the document the sweep wants
// to settle.
func governedLedgerPair(t *testing.T, liveStatus string) (*Service, context.Context, *model.Tenant, *DatasetSummary, *documentStatusRecorder, string) {
	t.Helper()
	svc, ctx, tenant, _ := createIncrementalFixture(t)
	baseMock := ragflow.NewMock()
	recorder := &documentStatusRecorder{
		Client: baseMock, disabled: map[string]bool{}, failDisable: map[string]bool{},
	}
	svc.RAGFlow = recorder
	dataset, err := svc.CreateDataset(ctx, tenant.ID, "Governed Sweep Docs")
	if err != nil {
		t.Fatal(err)
	}
	sourceKey := "connector:policy:governed-sweep"
	older, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("old"))
	if err != nil {
		t.Fatalf("upload the older revision: %v", err)
	}
	// The first revision has to settle before the source accepts a second upload; that
	// scan is what a real deployment does between two pushes, and it is also the scan
	// that must *not* be the one under test here.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err != nil {
		t.Fatalf("settle the first revision: %v", err)
	}
	if _, err := svc.UploadDocumentWithSourceKey(ctx, tenant.ID, dataset.ID, "admin", "policy.md", sourceKey, []byte("new")); err != nil {
		t.Fatalf("upload the newer revision: %v", err)
	}

	logical, err := svc.CreateLogicalDocument(ctx, tenant.ID, "admin", LogicalDocumentInput{
		DatasetID: dataset.ID, Name: "Governed Policy", SourceURI: sourceKey,
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	version, _, err := svc.CreateDocumentVersion(ctx, tenant.ID, logical.ID, "admin", documentVersionInput(
		"7777777777777777777777777777777777777777777777777777777777777777",
		time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), nil,
	))
	if err != nil {
		t.Fatalf("create version: %v", err)
	}
	version.RAGFlowDocumentID = older.ID
	if err := svc.Store.UpdateDocumentVersion(ctx, version); err != nil {
		t.Fatalf("bind the governed revision to the older document: %v", err)
	}
	if liveStatus == model.DocumentVersionActive || liveStatus == model.DocumentVersionSuperseded {
		if err := svc.TransitionDocumentVersion(ctx, tenant.ID, "admin", version.ID, model.DocumentVersionPublishing, "hold it"); err != nil {
			t.Fatalf("prepare revision: %v", err)
		}
		if changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant.ID, version.ID, model.DocumentVersionPublishing, model.DocumentVersionActive); err != nil || !changed {
			t.Fatalf("activate revision: changed=%t err=%v", changed, err)
		}
		if liveStatus == model.DocumentVersionSuperseded {
			if changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant.ID, version.ID, model.DocumentVersionActive, model.DocumentVersionSuperseded); err != nil || !changed {
				t.Fatalf("retire revision: changed=%t err=%v", changed, err)
			}
		}
	}
	if liveStatus == model.DocumentVersionPublishing {
		if err := svc.TransitionDocumentVersion(ctx, tenant.ID, "admin", version.ID, model.DocumentVersionPublishing, "publishing now"); err != nil {
			t.Fatalf("start publishing: %v", err)
		}
	}
	return svc, ctx, tenant, dataset, recorder, older.ID
}

// governedReadFailureStore is a release table that cannot be read. The sweep must carry
// that failure instead of reading it as "nothing here is governed".
type governedReadFailureStore struct {
	repository.Store
}

func (s *governedReadFailureStore) ListDocumentVersionsByRAGFlowDocuments(ctx context.Context, tenantID string, documentIDs []string) ([]model.DocumentVersion, error) {
	return nil, errors.New("release table unavailable")
}

func TestSweepReportsAnUnreadableReleaseTableAndSettlesNothing(t *testing.T) {
	svc, ctx, tenant, dataset, recorder, engineDocument := governedLedgerPair(t, model.DocumentVersionActive)
	svc.Store = &governedReadFailureStore{Store: svc.Store}

	// The scan still finishes: losing the debt sweep must not throw away the dataset's
	// projection, so the failure travels as a return value, not as an abort.
	if err := svc.SyncTaskProgress(ctx, tenant.ID); err == nil {
		t.Fatal("a scan that could not read the release table reported success")
	}
	if recorder.disabled[engineDocument] {
		t.Fatal("the sweep disabled a document it could not prove retired")
	}
	rows, err := svc.Store.ListIncrementalLedger(ctx, tenant.ID, dataset.ID)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	for _, row := range rows {
		if row.State == model.IncrementalStateReplaced {
			t.Fatalf("the sweep settled row %+v without the release table", row)
		}
	}
}

func TestSweepStopsInsteadOfSettlingBlindWhenTheReleaseTableIsUnreadable(t *testing.T) {
	// An unreadable release table is not a table that says "nothing is governed": the
	// sweep carries the read failure instead of an empty map, and refuses every row.
	governed := governedReleases{byDocument: map[string]*model.DocumentVersion{}, readable: false}
	if allowed, reason := governed.allowsSettle("doc-1"); allowed || reason == "" {
		t.Fatalf("unreadable table allowed a settle (%t) with reason %q", allowed, reason)
	}
	// A readable table with nothing governed still settles: legacy datasets have no
	// revision rows at all and must keep working.
	legacy := governedReleases{byDocument: map[string]*model.DocumentVersion{}, readable: true}
	if allowed, reason := legacy.allowsSettle("doc-1"); !allowed || reason != "" {
		t.Fatalf("legacy row was refused (%t, %q)", allowed, reason)
	}
	// And the retired set is exactly the two statuses that mean "nobody points here".
	for _, status := range []string{
		model.DocumentVersionActive, model.DocumentVersionPublishing,
		model.DocumentVersionDraft, model.DocumentVersionFailed,
	} {
		if governedRevisionRetired(&model.DocumentVersion{Status: status}) {
			t.Fatalf("status %q must not count as retired", status)
		}
	}
	for _, status := range []string{model.DocumentVersionSuperseded, model.DocumentVersionArchived} {
		if !governedRevisionRetired(&model.DocumentVersion{Status: status}) {
			t.Fatalf("status %q must count as retired", status)
		}
	}
	if !governedRevisionRetired(nil) {
		t.Fatal("no revision at all is retired by absence: the ledger is the only word there")
	}
}

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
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

	logical, err := svc.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenant.ID, older.ID)
	if err != nil {
		t.Fatalf("read the revision ingestion registered: %v", err)
	}
	if logical == nil {
		// Ingestion registers one revision per ingested revision (doc/419 row 26), so the
		// proof that the release table can speak about this engine document is a fact about
		// the upload, not something this fixture may mint a second time: two rows behind one
		// engine document would make every reader's answer depend on row order.
		t.Fatalf("no revision was registered for the older engine document")
	}
	version := logical
	// The status is written straight to the row, because that is the state the test is
	// about. Where the case means "a person published this", the attempt row the publish
	// path leaves behind is seeded as well: the scan reads its presence to tell a revision
	// it activated from one a decision put online (see `activateIngestedRevision`).
	if liveStatus != version.Status {
		if changed, err := svc.Store.UpdateDocumentVersionStatus(ctx, tenant.ID, version.ID, version.Status, liveStatus); err != nil || !changed {
			t.Fatalf("move the registered revision to %s: changed=%t err=%v", liveStatus, changed, err)
		}
		version.Status = liveStatus
	}
	if liveStatus == model.DocumentVersionActive || liveStatus == model.DocumentVersionPublishing {
		now := time.Now().UTC()
		attemptState := model.VersionPublishCommitted
		if liveStatus == model.DocumentVersionPublishing {
			attemptState = model.VersionPublishPreparing
		}
		if err := svc.Store.CreateVersionPublishAttempt(ctx, &model.VersionPublishAttempt{
			ID: id.New(), TenantID: tenant.ID, LogicalDocumentID: version.LogicalDocumentID,
			NewVersionID: version.ID, State: attemptState, SourceStatus: model.DocumentVersionDraft,
			Attempts: 1, CreatedAt: now, UpdatedAt: now, Kind: "publish",
		}); err != nil {
			t.Fatalf("seed the publish attempt: %v", err)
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

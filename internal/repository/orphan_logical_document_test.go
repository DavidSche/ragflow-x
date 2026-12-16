package repository

// doc/419 row 17: the report that has to come before any cleanup.
//
// The cascade (dataset_delete_cascade_test.go in `service`) stops new orphans; it
// cannot remove the ones already on 151. Those are counted here and cleaned up only
// when a human names them, so this test pins the gate itself: what counts as an
// orphan (no link in its own tenant) and what must never be counted (a document of a
// live dataset, a document of another tenant's dataset, a revision of a live one).

import (
	"context"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/config"
	"github.com/ragflow-x/ragflow-x/internal/db"
	"github.com/ragflow-x/ragflow-x/internal/db/dbtest"
	"github.com/ragflow-x/ragflow-x/internal/model"
)

func newOrphanReportStore(t *testing.T) *store {
	t.Helper()
	gdb, err := db.Open(config.Database{Driver: "sqlite", DSN: dbtest.SQLiteDSN(t, "orphan-logical-documents.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(gdb); err != nil {
		t.Fatal(err)
	}
	s := &store{DB: gdb}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type orphanFixture struct {
	tenantID       string
	liveDatasetID  string
	goneDatasetID  string
	otherTenantID  string
	otherGoneID    string
	liveDocumentID string
	goneDocumentID string
}

// seedOrphans builds the three shapes the report must separate: a live dataset, a
// dataset whose link is gone, and a second tenant with an orphan of its own.
func seedOrphans(t *testing.T, s *store) orphanFixture {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	f := orphanFixture{
		tenantID: "tenant-a", liveDatasetID: "ds-live", goneDatasetID: "ds-gone",
		otherTenantID: "tenant-b", otherGoneID: "ds-b-gone",
		liveDocumentID: "doc-live", goneDocumentID: "doc-gone",
	}
	links := []model.DatasetLink{
		{ID: f.liveDatasetID, TenantID: f.tenantID, RAGFlowDatasetID: "engine-live", Name: "live"},
	}
	if err := s.WithContext(ctx).Create(&links).Error; err != nil {
		t.Fatal(err)
	}
	documents := []model.LogicalDocument{
		{ID: f.liveDocumentID, TenantID: f.tenantID, DatasetID: f.liveDatasetID, Name: "live.md", CreatedAt: now, UpdatedAt: now},
		{ID: f.goneDocumentID, TenantID: f.tenantID, DatasetID: f.goneDatasetID, Name: "gone.md", CreatedAt: now, UpdatedAt: now},
		{ID: "doc-b-gone", TenantID: f.otherTenantID, DatasetID: f.otherGoneID, Name: "b-gone.md", CreatedAt: now, UpdatedAt: now},
	}
	if err := s.WithContext(ctx).Create(&documents).Error; err != nil {
		t.Fatal(err)
	}
	versions := []model.DocumentVersion{
		{ID: "ver-live", TenantID: f.tenantID, LogicalDocumentID: f.liveDocumentID, RAGFlowDocumentID: "engine-live", Version: 1, Status: model.DocumentVersionActive, EffectiveFrom: now, ContentHash: "hash-live", CreatedAt: now, UpdatedAt: now},
		{ID: "ver-gone", TenantID: f.tenantID, LogicalDocumentID: f.goneDocumentID, RAGFlowDocumentID: "engine-gone", Version: 1, Status: model.DocumentVersionArchived, EffectiveFrom: now, ContentHash: "hash-gone", CreatedAt: now, UpdatedAt: now},
	}
	if err := s.WithContext(ctx).Create(&versions).Error; err != nil {
		t.Fatal(err)
	}
	attempts := []model.VersionPublishAttempt{
		{ID: "attempt-gone", TenantID: f.tenantID, LogicalDocumentID: f.goneDocumentID, NewVersionID: "ver-gone", State: model.VersionPublishBlocked, CreatedAt: now, UpdatedAt: now},
	}
	if err := s.WithContext(ctx).Create(&attempts).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

func TestListOrphanLogicalDocumentGroupsSeparatesTenantsAndLiveDatasets(t *testing.T) {
	s := newOrphanReportStore(t)
	f := seedOrphans(t, s)
	ctx := context.Background()

	groups, err := s.ListOrphanLogicalDocumentGroups(ctx, f.tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 {
		t.Fatalf("tenant A groups = %+v, want exactly the one gone dataset", groups)
	}
	if groups[0].DatasetID != f.goneDatasetID || groups[0].Documents != 1 {
		t.Fatalf("group = %+v, want {%s 1}", groups[0], f.goneDatasetID)
	}

	all, err := s.ListOrphanLogicalDocumentGroups(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("all-tenant groups = %+v, want both tenants' orphans", all)
	}
	for _, group := range all {
		if group.DatasetID == f.liveDatasetID {
			t.Fatalf("a live dataset was reported as an orphan: %+v", group)
		}
	}
}

func TestCountOrphanLogicalDocumentRevisionsIgnoresLiveDocuments(t *testing.T) {
	s := newOrphanReportStore(t)
	seedOrphans(t, s)
	ctx := context.Background()

	versions, attempts, err := s.CountOrphanLogicalDocumentRevisions(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if versions != 1 {
		t.Fatalf("orphan revisions = %d, want 1 (the live document's revision is not orphaned)", versions)
	}
	if attempts != 1 {
		t.Fatalf("orphan publish attempts = %d, want 1", attempts)
	}
}

// The cascade repository method is also the cleanup the operator runs by hand once
// the report is confirmed, so it must delete exactly one named dataset's family and
// leave every other row alone.
func TestDeleteLogicalDocumentsByDatasetStopsAtThatDataset(t *testing.T) {
	s := newOrphanReportStore(t)
	f := seedOrphans(t, s)
	ctx := context.Background()

	documents, versions, attempts, err := s.DeleteLogicalDocumentsByDataset(ctx, f.tenantID, f.goneDatasetID)
	if err != nil {
		t.Fatal(err)
	}
	if documents != 1 || versions != 1 || attempts != 1 {
		t.Fatalf("counts = %d/%d/%d, want 1/1/1", documents, versions, attempts)
	}
	if groups, err := s.ListOrphanLogicalDocumentGroups(ctx, f.tenantID); err != nil {
		t.Fatal(err)
	} else if len(groups) != 0 {
		t.Fatalf("tenant A still reports orphans after cleanup: %+v", groups)
	}
	if all, err := s.ListOrphanLogicalDocumentGroups(ctx, ""); err != nil {
		t.Fatal(err)
	} else if len(all) != 1 || all[0].TenantID != f.otherTenantID {
		t.Fatalf("cleanup touched another tenant: %+v", all)
	}
	// Repeating it is a no-op, not an error: the operator may rerun after a timeout.
	if documents, _, _, err := s.DeleteLogicalDocumentsByDataset(ctx, f.tenantID, f.goneDatasetID); err != nil || documents != 0 {
		t.Fatalf("second cleanup = %d, %v, want 0, nil", documents, err)
	}
}

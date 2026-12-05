package service

// ScenarioID: SC-306-P1C
//
// doc/381: the row plane's writer and the two gate rows that read it.
//
// The three defects these tests exist for, each of which looks fine from one side:
//
//  1. the update hides the step in the 4th row and the layout only has three
//     columns after this release; then "1 of 900 chunks changed" is the only evidence
//     an approver gets for an edit that rewrote a single table row;
//  2. the writer runs after the revision decision, so a first upload records nothing
//     and every table is permanently `not_tabular`;
//  3. a CSV that fails to parse refuses the upload, turning an evidence problem into
//     an ingestion outage.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func uploadTable(t *testing.T, svc *Service, tenantID, datasetID, name, sourceKey, body string) string {
	t.Helper()
	if _, err := svc.UploadDocumentWithSourceKey(t.Context(), tenantID, datasetID, "admin", name, sourceKey, []byte(body)); err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return sha256HexOf(body)
}

func TestUploadingATableRecordsItsRowPlane(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	body := "id,price,currency\n1,10,EUR\n2,20,EUR\n3,30,EUR\n"
	hash := uploadTable(t, svc, tenantID, datasetID, "prices.csv", "connector:prices:1", body)

	row, err := svc.Store.GetDocumentRowSnapshotByContentHash(t.Context(), tenantID, hash)
	if err != nil {
		t.Fatalf("read row snapshot: %v", err)
	}
	if row == nil {
		t.Fatal("a CSV upload must leave a row plane: without it every table is permanently `not_tabular`")
	}
	plane, err := model.DecodeDocumentRowSnapshot(row)
	if err != nil {
		t.Fatalf("decode row snapshot: %v", err)
	}
	if plane.Rows != 3 || len(plane.Columns) != 3 || plane.Columns[0] != "id" {
		t.Fatalf("plane = %d rows, columns %v", plane.Rows, plane.Columns)
	}
	if plane.Ragged != 0 || plane.DuplicateRows != 0 {
		t.Fatalf("clean table reported defects: %+v", plane)
	}
}

func TestATablePlaneIsWrittenBeforeTheRevisionDecision(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	body := "id\n1\n2\n"
	hash := uploadTable(t, svc, tenantID, datasetID, "keys.csv", "connector:keys:1", body)
	// The same bytes again: no new revision, but the plane must already be there from
	// the first upload (the writer sits beside the snapshot writer, before the
	// `isUnchangedRevision` early return).
	settleParse(t, svc, tenantID)
	uploadTable(t, svc, tenantID, datasetID, "keys.csv", "connector:keys:1", body)
	row, err := svc.Store.GetDocumentRowSnapshotByContentHash(t.Context(), tenantID, hash)
	if err != nil || row == nil {
		t.Fatalf("row plane missing after an unchanged re-upload: row=%v err=%v", row, err)
	}
}

func TestANonTableUploadRecordsNoRowPlane(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	hash := uploadTable(t, svc, tenantID, datasetID, "handbook.pdf", "connector:handbook:1", "not really a pdf")
	row, err := svc.Store.GetDocumentRowSnapshotByContentHash(t.Context(), tenantID, hash)
	if err != nil {
		t.Fatalf("read row snapshot: %v", err)
	}
	if row != nil {
		t.Fatal("a PDF must not get a row plane: reporting rows for a format with no rows is an invented structure")
	}
}

func TestATableThatDoesNotParseDoesNotRefuseTheUpload(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	// An unterminated quote. The upload must still succeed: row evidence is for a later
	// investigation, and a broken export is not a reason to stop ingestion.
	hash := uploadTable(t, svc, tenantID, datasetID, "broken.csv", "connector:broken:1", "a,b\n\"oops,2\n")
	row, err := svc.Store.GetDocumentRowSnapshotByContentHash(t.Context(), tenantID, hash)
	if err != nil {
		t.Fatalf("read row snapshot: %v", err)
	}
	if row != nil {
		t.Fatal("a half-read table must not be stored: its counts would describe text the source never had")
	}
}

func TestTheDiffCarriesTheRowAndSchemaLayers(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	previousBody := "id,price,currency\n1,10,EUR\n2,20,EUR\n3,30,EUR\n"
	currentBody := "id,price,unit\n1,10,EUR\n2,25,EUR\n4,40,EUR\n"
	previousHash := uploadTable(t, svc, tenantID, datasetID, "prices.csv", "connector:prices:1", previousBody)
	settleParse(t, svc, tenantID)
	currentHash := uploadTable(t, svc, tenantID, datasetID, "prices.csv", "connector:prices:1", currentBody)

	logical, err := svc.CreateLogicalDocument(t.Context(), tenantID, "admin", LogicalDocumentInput{
		DatasetID: datasetID, Name: "prices.csv",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	previous := createRevisionWithHash(t, svc, tenantID, logical.ID, previousHash, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	current := createRevisionWithHash(t, svc, tenantID, logical.ID, currentHash, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))

	summary := svc.buildDocumentDiffSummary(t.Context(), datasetID, previous, current, time.Now().UTC())
	if summary.Status != model.DocumentDiffComputed {
		t.Fatalf("status = %q (%s)", summary.Status, summary.Reason)
	}
	if summary.Rows == nil || summary.Schema == nil {
		t.Fatalf("the diff lost its row layer: rows=%v schema=%v", summary.Rows, summary.Schema)
	}
	if summary.Rows.Status != model.DocumentRowsComputed {
		t.Fatalf("rows status = %q (%s)", summary.Rows.Status, summary.Rows.Reason)
	}
	// One unchanged row (1,10,EUR), one edited (20→25), one removed (3,30), one added
	// (4,40): under content identity an edit is a removal plus an addition.
	if summary.Rows.Unchanged != 1 || summary.Rows.Added != 2 || summary.Rows.Removed != 2 {
		t.Fatalf("row counts unchanged=%d added=%d removed=%d, want 1/2/2",
			summary.Rows.Unchanged, summary.Rows.Added, summary.Rows.Removed)
	}
	if summary.Rows.Previous != 3 || summary.Rows.Current != 3 {
		t.Fatalf("row totals previous=%d current=%d, want 3/3", summary.Rows.Previous, summary.Rows.Current)
	}
	if strings.Join(summary.Schema.Removed, ",") != "currency" || strings.Join(summary.Schema.Added, ",") != "unit" {
		t.Fatalf("schema removed=%v added=%v", summary.Schema.Removed, summary.Schema.Added)
	}
}

func TestTheStoredGateReadsTheStoredRowLayer(t *testing.T) {
	svc, tenantID, datasetID := snapshotFixture(t)
	// Row 2 has two fields where the header has three: chunk assembly reads cells by
	// position, so this is a wrong answer that reads like a right one.
	body := "id,price,currency\n1,10,EUR\n2,20\n3,30,EUR\n"
	hash := uploadTable(t, svc, tenantID, datasetID, "prices.csv", "connector:prices:1", body)
	logical, err := svc.CreateLogicalDocument(t.Context(), tenantID, "admin", LogicalDocumentInput{
		DatasetID: datasetID, Name: "prices.csv",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	version := createRevisionWithHash(t, svc, tenantID, logical.ID, hash, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	summary, err := svc.refreshDocumentDiff(t.Context(), datasetID, nil, version, time.Now().UTC())
	if err != nil {
		t.Fatalf("refresh diff: %v", err)
	}
	// Read it back from the row, not from the returned value: the queue row is built
	// from what was stored, and a summary that only exists in memory would leave the
	// queue reporting the pre-slice shape.
	stored, err := svc.Store.GetDocumentVersion(t.Context(), tenantID, version.ID)
	if err != nil || stored == nil {
		t.Fatalf("read version: %v", err)
	}
	parsed, err := model.ParseDocumentDiffSummary(stored.DiffSummaryJSON)
	if err != nil {
		t.Fatalf("parse stored summary: %v", err)
	}
	if parsed == nil || parsed.Rows == nil {
		t.Fatal("the stored summary lost its row layer")
	}
	report := model.DocumentGateFromDiff(parsed)
	structured, ok := report.Check(model.DocumentGateStructuredInteg)
	if !ok {
		t.Fatal("no structured_integrity row")
	}
	if structured.Status != model.DocumentGatePassed && structured.Status != model.DocumentGateBlocking {
		t.Fatalf("structured_integrity = %q (%s): a stored row layer must be judged, not skipped", structured.Status, structured.Detail)
	}
	if structured.Status != model.DocumentGateBlocking {
		t.Fatalf("a ragged row must block, got %q (%s)", structured.Status, structured.Detail)
	}
	if !strings.Contains(structured.Detail, "row 2") {
		t.Fatalf("detail = %q: the unlock is the row number", structured.Detail)
	}
	schema, _ := report.Check(model.DocumentGateSchemaCompat)
	if schema.Status != model.DocumentGateSkipped || !strings.Contains(schema.Detail, "first revision") {
		t.Fatalf("schema_compat = %q (%s), want skipped on a first revision", schema.Status, schema.Detail)
	}
	if summary.Rows == nil || summary.Rows.Ragged != 1 {
		t.Fatalf("returned summary rows = %+v", summary.Rows)
	}
}

func TestAnUnreadableRowPlaneIsUnavailableNotEmpty(t *testing.T) {
	// A store whose row read fails: the diff must say `unavailable` for both layers so
	// the gate skips them with a reason about the reader, not about the format. "This is
	// not a table" and "the database did not answer" lead to different operator moves.
	svc, tenantID, datasetID := snapshotFixture(t)
	body := "id\n1\n"
	hash := uploadTable(t, svc, tenantID, datasetID, "keys.csv", "connector:keys:1", body)
	logical, err := svc.CreateLogicalDocument(t.Context(), tenantID, "admin", LogicalDocumentInput{
		DatasetID: datasetID, Name: "keys.csv",
	})
	if err != nil {
		t.Fatalf("create logical document: %v", err)
	}
	version := createRevisionWithHash(t, svc, tenantID, logical.ID, hash, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	original := svc.Store
	svc.Store = failingRowStore{Store: original}
	summary := svc.buildDocumentDiffSummary(t.Context(), datasetID, nil, version, time.Now().UTC())
	svc.Store = original
	if summary.Rows == nil || summary.Rows.Status != model.DocumentRowsUnavailable {
		t.Fatalf("rows = %+v, want unavailable", summary.Rows)
	}
	report := model.DocumentGateFromDiff(summary)
	structured, _ := report.Check(model.DocumentGateStructuredInteg)
	if structured.Status != model.DocumentGateSkipped {
		t.Fatalf("structured_integrity = %q, want skipped", structured.Status)
	}
	if !strings.Contains(structured.Detail, "could not be read") {
		t.Fatalf("detail = %q: the sentence must be about the reader", structured.Detail)
	}
}

// failingRowStore answers every read of the row plane with an error, and delegates
// everything else — the shape of a store that is up but whose table is not.
type failingRowStore struct {
	repository.Store
}

func (s failingRowStore) GetDocumentRowSnapshotByContentHash(ctx context.Context, tenantID, contentHash string) (*model.DocumentRowSnapshot, error) {
	return nil, errors.New("simulated row snapshot read failure")
}

// settleParse finishes the parse projection of the uploads above, which is what lets a
// second upload of the same source key mint a new revision instead of being refused
// while the first one is still `parsing`.
func settleParse(t *testing.T, svc *Service, tenantID string) {
	t.Helper()
	if err := svc.SyncTaskProgress(t.Context(), tenantID); err != nil {
		t.Fatalf("sync parse progress: %v", err)
	}
}

func createRevisionWithHash(t *testing.T, svc *Service, tenantID, logicalID, contentHash string, from time.Time) *model.DocumentVersion {
	t.Helper()
	version, created, err := svc.CreateDocumentVersion(t.Context(), tenantID, logicalID, "admin", DocumentVersionInput{
		RAGFlowDocumentID: "doc-" + contentHash[:8],
		ContentHash:       contentHash,
		EffectiveFrom:     from,
	})
	if err != nil {
		t.Fatalf("create document version: %v", err)
	}
	if !created {
		t.Fatal("expected a new revision")
	}
	return version
}

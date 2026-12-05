package service

// The row plane's writer and reader glue (doc/381).
//
// `internal/model/document_rows.go` decides what a table is and how two tables differ;
// this file is the two things it cannot do on its own: read the upload's bytes at the
// one moment they exist (upload, doc/376), and load a stored plane back by content
// hash when a diff is computed.
//
// Two policies are copied verbatim from the content snapshot, because they are the same
// policies about the same bytes:
//
//   - **a failure to record is logged, never a reason to refuse the upload.** Row
//     evidence is for a later investigation; a full disk or an unparseable table must not
//     stop ingestion. The read side then reports the absence as `not_tabular` (nothing
//     was read) rather than as "0 rows", which is the honest sentence for both a CSV that
//     failed to parse and a PDF.
//   - **the writer is idempotent by identity, not by checking first.** Same bytes, same
//     row id, conflict-do-nothing. Two uploads of a table race without a lock and
//     without a duplicate plane.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// saveDocumentRowSnapshot reads a tabular upload into a row plane and stores it.
//
// It is called before anything decides whether the upload is a new revision, for the
// same reason the snapshot is: the bytes are here now, and the revision row does not
// exist yet. Nothing about the outcome is echoed back to the uploader — the panel reads
// the counts out of the diff, which is computed from what was actually stored.
func (s *Service) saveDocumentRowSnapshot(ctx context.Context, tenantID, name, contentHash string, upload documentUpload) error {
	format := model.DocumentRowFormatForName(name)
	if format == "" {
		// Not a table this build can read: no plane, and the absence is the answer
		// (`not_tabular`), not a gap that somebody forgot to fill.
		return nil
	}
	size := upload.size
	if size <= 0 && upload.path != "" {
		if info, err := os.Stat(upload.path); err == nil {
			size = info.Size()
		}
	}
	if size <= 0 {
		return fmt.Errorf("refusing to read a row snapshot out of an upload with no known size")
	}
	if size > model.DocumentRowsMaxBytes {
		// A 200 MiB export is a batch job. Parsing it inside an upload request would
		// add a latency the uploader never asked for, and storing 2000 of its rows
		// while claiming to describe the file would be a window presented as a census.
		return fmt.Errorf("source is %d bytes, above the %d-byte row-snapshot limit", size, model.DocumentRowsMaxBytes)
	}
	reader, closeReader, err := documentUploadReader(upload)
	if err != nil {
		return err
	}
	defer closeReader()
	parsed, err := model.ParseDocumentRowSnapshot(format, reader)
	if err != nil {
		// A file whose quoting does not parse has no row plane. Storing the partial
		// read would publish structural counts about text the source never had.
		return fmt.Errorf("read %s rows: %w", format, err)
	}
	row, err := model.EncodeDocumentRowSnapshot(tenantID, contentHash, parsed, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := s.Store.CreateDocumentRowSnapshot(ctx, row); err != nil {
		return fmt.Errorf("store row snapshot: %w", err)
	}
	return nil
}

// documentUploadReader opens the upload as a stream, for the one caller that needs to
// read the bytes rather than hash them out. The two shapes are the two upload entry
// points: bytes in memory, or a file whose size the handler already knows.
func documentUploadReader(upload documentUpload) (io.Reader, func(), error) {
	if upload.path == "" {
		return bytes.NewReader(upload.content), func() {}, nil
	}
	file, err := os.Open(upload.path)
	if err != nil {
		return nil, func() {}, err
	}
	return file, func() {
		if err := file.Close(); err != nil {
			logger.Warn("failed to close an uploaded file after reading its row snapshot", "error", err)
		}
	}, nil
}

// documentRowPlanes loads both sides for a diff. A missing plane is `nil` (the source is
// not a table); a *failed read* is reported as an error so the diff can say
// `unavailable` instead of `not_tabular`. The two are different sentences and only one
// of them is true when the database is unreachable.
func (s *Service) documentRowPlanes(
	ctx context.Context,
	previous, version *model.DocumentVersion,
) (previousPlane, currentPlane *model.DocumentRowSnapshots, err error) {
	load := func(tenantID, contentHash string) (*model.DocumentRowSnapshots, error) {
		if contentHash == "" {
			return nil, nil
		}
		row, err := s.Store.GetDocumentRowSnapshotByContentHash(ctx, tenantID, contentHash)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, nil
		}
		return model.DecodeDocumentRowSnapshot(row)
	}
	if previous != nil {
		previousPlane, err = load(previous.TenantID, previous.ContentHash)
		if err != nil {
			return nil, nil, err
		}
	}
	currentPlane, err = load(version.TenantID, version.ContentHash)
	if err != nil {
		return nil, nil, err
	}
	return previousPlane, currentPlane, nil
}

// documentDiffRowLayers attaches the row and schema layers to a summary. It runs on both
// diff statuses on purpose: `structured_integrity` reads the *current* plane, so a first
// revision with ragged rows is measurable even though `schema_compat` is not (there is no
// earlier column set to be incompatible with). Leaving the first revision without a row
// layer would make the check green by omission on exactly the revision where nothing has
// been reviewed yet.
func (s *Service) documentDiffRowLayers(
	ctx context.Context,
	summary *model.DocumentDiffSummary,
	previous, version *model.DocumentVersion,
) {
	previousPlane, currentPlane, err := s.documentRowPlanes(ctx, previous, version)
	if err != nil {
		reason := fmt.Sprintf("could not read the row snapshot: %v", err)
		if len(reason) > model.DocumentRowsReasonLimit {
			reason = reason[:model.DocumentRowsReasonLimit]
		}
		summary.Rows = &model.DocumentRowDiff{Status: model.DocumentRowsUnavailable, Reason: reason}
		summary.Schema = &model.DocumentSchemaDiff{Status: model.DocumentRowsUnavailable, Reason: reason}
		return
	}
	rows := model.ComputeDocumentRowDiff(previousPlane, currentPlane)
	schema := model.ComputeDocumentSchemaDiff(previousPlane, currentPlane)
	summary.Rows = &rows
	summary.Schema = &schema
}

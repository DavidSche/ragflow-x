package model

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// P1c slice 4: the row plane (doc/306 §8.3 third layer, §8.4 「结构化完整性」 and
// 「schema 兼容」).
//
// Until this file, both of those §8.4 rows were `skipped`: "every source in this
// build is a file the engine parses into chunks, so there is no primary key and no
// row count to check". That sentence was true for PDFs and wrong for the one kind of
// source where row identity actually exists — a CSV/TSV upload. For a table, "how
// many rows, and which of them changed" is the *most* useful question an approver
// can ask, and it was the one question the diff could not answer: 42 rows of price
// data whose third row changed look exactly like "0 added, 0 removed" at the chunk
// layer, because the chunk holding that row was re-wrapped.
//
// Three decisions carry this file, and each of them is a limit stated out loud
// rather than a capability claimed:
//
//  1. **Rows are content-addressed, like the snapshot bytes.** A row plane belongs
//     to a *byte sequence*, not to a revision row: the writer runs at upload (the
//     only moment the bytes exist in this process, doc/376) and the revision row is
//     created later by the engine's parse. Keying by `content_hash` is what lets the
//     two ends meet without inventing a version id that does not exist yet, and it
//     gets dedup for free — same bytes, same rows, one record.
//
//  2. **The identity of a row is its content, and the type says so.** There is no
//     declared primary key anywhere in this build: `DocumentVersion` has no schema
//     plane, the upload request carries no mapping, and inferring "the unique column"
//     from the data would be a guess in an audit path. So the row diff aligns on the
//     full row content and can report added / removed / unchanged — **never
//     "modified"**. A changed row is one removal plus one addition, which is the
//     truth under that identity, and `DocumentRowDiff.Identity` carries the sentence
//     so no panel has to guess it from a zero.
//
//  3. **Structural defects are counted where they are read.** Ragged rows (fewer or
//     more fields than the header), all-empty rows, repeated rows and repeated
//     column names are counted at parse time and stored with the snapshot. Counting
//     them later, at gate time, would mean re-parsing a file whose content hash has
//     not changed — and re-parsing is how two readers of one revision start to
//     disagree.

// Tabular formats this build can read rows out of. The list is deliberately a
// closed set of *unambiguous* formats: both are one record per line with a header
// row, which is what makes "column set" and "row count" well-defined. JSON and
// Excel are absent on purpose — a JSON array has no header, a nested JSON object has
// no columns, and an `.xlsx` needs a zip reader plus a shared-string table. Claiming
// rows for those formats would mean reporting a structure that was inferred rather
// than read.
const (
	DocumentRowsFormatCSV = "csv"
	DocumentRowsFormatTSV = "tsv"
)

// DocumentRowFormats is the closed set the writer validates against.
func DocumentRowFormats() []string {
	return []string{DocumentRowsFormatCSV, DocumentRowsFormatTSV}
}

// DocumentRowFormatForName maps an uploaded file name to a row format, or "" when
// this build cannot read rows out of it. The extension is the whole rule: sniffing
// content would let a PDF named `.csv` claim a row plane it does not have, and the
// caller already knows the name.
func DocumentRowFormatForName(name string) string {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(name))) {
	case ".csv":
		return DocumentRowsFormatCSV
	case ".tsv", ".tab":
		return DocumentRowsFormatTSV
	}
	return ""
}

// Limits. Both are states of the world that the gate reports, not silent
// truncations: `Truncated` and `Skipped` say which part of the source was looked at.
const (
	// DocumentRowsMaxRows bounds one row plane. Counts beyond it are reported as a
	// window (`Truncated`), because storing a million row hashes to answer "how many
	// rows changed" turns a queue row into a megabyte of JSON.
	DocumentRowsMaxRows = 2000
	// DocumentRowsMaxBytes bounds what will be parsed at all. A 200 MiB export is a
	// batch job, not an interactive publish, and re-parsing it inside an upload
	// request would be a latency the uploader never asked for.
	DocumentRowsMaxBytes = 16 << 20
	// DocumentRowsReasonLimit keeps a stored reason to one line (same discipline as
	// the chunk diff's reason).
	DocumentRowsReasonLimit = 300
)

// documentRowFieldSeparator joins cells for hashing. It is a unit separator (0x1f),
// a byte that cannot appear in well-formed CSV text after parsing and therefore
// cannot make two different rows hash alike: `["a,b"]` and `["a","b"]` are two cells
// and one cell, and joining with a printable delimiter would collapse them.
const documentRowFieldSeparator = "\x1f"

// Row-plane statuses. `not_tabular` is a fourth word rather than a flavour of
// `unavailable`: "this revision is a PDF" is a fact about the source, while
// `unavailable` is a fact about the reader, and the gate turns them into different
// sentences (a skipped check with a reason about the format, versus one about a
// failed read).
const (
	DocumentRowsComputed    = "computed"
	DocumentRowsNoPrevious  = "no_previous"
	DocumentRowsUnavailable = "unavailable"
	DocumentRowsNotTabular  = "not_tabular"
)

// DocumentRowsStatuses is the closed set a stored summary may carry.
func DocumentRowsStatuses() []string {
	return []string{DocumentRowsComputed, DocumentRowsNoPrevious, DocumentRowsUnavailable, DocumentRowsNotTabular}
}

// DocumentRowSnapshot is one content-addressed row plane: the header, the row
// hashes, and the structural defects counted while reading them.
//
// Everything here is a *reading of the bytes*, not a judgement about them. The
// judgements live in `ComputeDocumentRowDiff`, `ComputeDocumentSchemaDiff` and the
// gate, so a stored snapshot can be re-judged by a later release without re-reading
// the file.
type DocumentRowSnapshot struct {
	ID          string `gorm:"column:id;primaryKey;size:32" json:"id"`
	TenantID    string `gorm:"column:tenant_id;index;size:32;not null" json:"tenant_id"`
	ContentHash string `gorm:"column:content_hash;size:64;not null" json:"content_hash"`
	Format      string `gorm:"column:format;size:8;not null" json:"format"`
	// Columns is the header, in file order, with each name trimmed. Order is kept
	// because a positional mapping (which is what chunk assembly is) reads by
	// position: two revisions with the same names in a different order are not the
	// same schema.
	Columns string `gorm:"column:columns_json;type:text" json:"-"`
	// Rows is how many hashes are stored; SourceRows is how many rows the file has.
	// They differ exactly when Truncated is true, and both are stored so the panel
	// can print the window instead of pretending it read everything.
	Rows       int  `gorm:"column:rows;not null" json:"rows"`
	SourceRows int  `gorm:"column:source_rows;not null" json:"source_rows"`
	Truncated  bool `gorm:"column:truncated;not null" json:"truncated"`
	// Structural defects, counted at parse time (see the file comment).
	Ragged int `gorm:"column:ragged;not null" json:"ragged"`
	// RaggedFirst is the 1-based source row number of the first row whose cell count
	// differs from the header, 0 when every row matched. The number is the difference
	// between "somewhere in this table" and "go look at row 17".
	RaggedFirst      int `gorm:"column:ragged_first;not null" json:"ragged_first"`
	EmptyRows        int `gorm:"column:empty_rows;not null" json:"empty_rows"`
	DuplicateRows    int `gorm:"column:duplicate_rows;not null" json:"duplicate_rows"`
	DuplicateColumns int `gorm:"column:duplicate_columns;not null" json:"duplicate_columns"`
	// Hashes is the row plane itself: one hash per row, in file order, capped at
	// DocumentRowsMaxRows.
	Hashes string `gorm:"column:hashes_json;type:text" json:"-"`
	// Digest is a hash over the stored hashes. Equal digests mean the two row planes
	// are the same *window* of the same rows, which is what lets a diff answer
	// "nothing moved" without walking both lists.
	Digest    string    `gorm:"column:digest;size:64" json:"digest"`
	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
}

func (DocumentRowSnapshot) TableName() string { return "rgx_document_row_snapshot" }

// DocumentRowSnapshots is the in-memory form the parser and the diff exchange: no
// gorm tags, no JSON columns — the persisted row keeps those as text so a schema
// change in this value type never needs a migration.
type DocumentRowSnapshots struct {
	Format           string
	Columns          []string
	Hashes           []string
	Rows             int
	SourceRows       int
	Truncated        bool
	Ragged           int
	RaggedFirst      int
	EmptyRows        int
	DuplicateRows    int
	DuplicateColumns int
	Digest           string
}

// ParseDocumentRowSnapshot reads a tabular upload into a row plane.
//
// Failure is an *answer*: a file whose quoting does not parse has no row plane, and
// the caller stores nothing. That keeps `structured_integrity` skipped for it with a
// reason that names the parse error, instead of reporting structural counts derived
// from a half-read file.
func ParseDocumentRowSnapshot(format string, source io.Reader) (*DocumentRowSnapshots, error) {
	delimiter := ','
	switch format {
	case DocumentRowsFormatCSV:
	case DocumentRowsFormatTSV:
		delimiter = '\t'
	default:
		return nil, fmt.Errorf("unsupported row format %q", format)
	}
	reader := csv.NewReader(source)
	reader.Comma = delimiter
	// The header establishes the width; every later record is compared to it rather
	// than validated against it, because "this row has four cells where the header
	// has six" is the defect being counted, not an input error.
	reader.FieldsPerRecord = -1
	// Quoting is *not* lenient: `LazyQuotes` turns a truncated export into a set of
	// rows with a quote character inside a cell, and then the hash plane describes
	// text the source never had.
	reader.LazyQuotes = false

	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty: there is no header row")
		}
		return nil, err
	}
	columns := make([]string, len(header))
	for index, name := range header {
		columns[index] = strings.TrimSpace(trimByteOrderMark(name))
	}
	snapshot := &DocumentRowSnapshots{Format: format, Columns: columns}
	seenColumn := make(map[string]bool, len(columns))
	for _, name := range columns {
		if name == "" {
			// An unnamed column is a column no mapping can name. It is counted with
			// the duplicates because the consequence is the same: the header cannot
			// identify its own cells.
			snapshot.DuplicateColumns++
			continue
		}
		if seenColumn[name] {
			snapshot.DuplicateColumns++
			continue
		}
		seenColumn[name] = true
	}

	seenRow := make(map[string]bool, DocumentRowsMaxRows)
	hashes := make([]string, 0, 64)
	total := 0
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		total++
		cells := make([]string, len(record))
		empty := true
		for index, cell := range record {
			cells[index] = strings.TrimSpace(cell)
			if cells[index] != "" {
				empty = false
			}
		}
		if len(record) != len(columns) {
			snapshot.Ragged++
			if snapshot.RaggedFirst == 0 {
				snapshot.RaggedFirst = total
			}
		}
		if empty {
			snapshot.EmptyRows++
		}
		hash := documentRowHash(cells)
		if seenRow[hash] {
			snapshot.DuplicateRows++
		} else {
			seenRow[hash] = true
		}
		if len(hashes) < DocumentRowsMaxRows {
			hashes = append(hashes, hash)
		}
	}
	snapshot.Hashes = hashes
	snapshot.Rows = len(hashes)
	snapshot.SourceRows = total
	snapshot.Truncated = total > len(hashes)
	snapshot.Digest = documentRowsDigest(hashes)
	return snapshot, nil
}

// trimByteOrderMark removes a UTF-8 BOM from the first header cell. Excel writes one
// and no human types it, so a header that differs only by a BOM is the same header;
// leaving it in would make every revision of an Excel-exported CSV look like it
// renamed its first column.
func trimByteOrderMark(value string) string {
	return strings.TrimPrefix(value, "\ufeff")
}

// documentRowHash is the identity of one row. Cells are trimmed (the parser does it)
// and joined by a separator no parsed cell can contain, so `["a,b"]` and `["a","b"]`
// stay different rows.
func documentRowHash(cells []string) string {
	sum := sha256.New()
	for index, cell := range cells {
		if index > 0 {
			_, _ = sum.Write([]byte(documentRowFieldSeparator))
		}
		_, _ = sum.Write([]byte(cell))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// documentRowsDigest is a hash over the stored window. It answers "are these the
// same rows in the same order" without comparing two lists, and it is order
// sensitive on purpose: a re-ordered table is a different table for a positional
// consumer.
func documentRowsDigest(hashes []string) string {
	sum := sha256.New()
	for _, hash := range hashes {
		_, _ = sum.Write([]byte(hash))
		_, _ = sum.Write([]byte("\n"))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// EncodeDocumentRowSnapshot turns the in-memory plane into the persisted row. The
// two JSON columns are the only encoding point, so a reader never has to know how a
// list is stored.
func EncodeDocumentRowSnapshot(tenantID, contentHash string, snapshot *DocumentRowSnapshots, now time.Time) (*DocumentRowSnapshot, error) {
	if snapshot == nil {
		return nil, errors.New("no row snapshot to encode")
	}
	// json.Marshal of a []string cannot fail; a panic here would be a lie about the
	// impossible, so the error is wrapped and surfaced instead.
	columns, err := json.Marshal(snapshot.Columns)
	if err != nil {
		return nil, fmt.Errorf("encode row snapshot columns: %w", err)
	}
	hashes, err := json.Marshal(snapshot.Hashes)
	if err != nil {
		return nil, fmt.Errorf("encode row snapshot hashes: %w", err)
	}
	return &DocumentRowSnapshot{
		ID:               newRowSnapshotID(tenantID, contentHash),
		TenantID:         tenantID,
		ContentHash:      contentHash,
		Format:           snapshot.Format,
		Columns:          string(columns),
		Rows:             snapshot.Rows,
		SourceRows:       snapshot.SourceRows,
		Truncated:        snapshot.Truncated,
		Ragged:           snapshot.Ragged,
		RaggedFirst:      snapshot.RaggedFirst,
		EmptyRows:        snapshot.EmptyRows,
		DuplicateRows:    snapshot.DuplicateRows,
		DuplicateColumns: snapshot.DuplicateColumns,
		Hashes:           string(hashes),
		Digest:           snapshot.Digest,
		CreatedAt:        now.UTC(),
	}, nil
}

// DecodeDocumentRowSnapshot turns a persisted row back into the in-memory plane. A
// column that does not parse is an error rather than an empty plane: an empty row
// plane would say "this table has no rows", which is a claim, not a failure.
func DecodeDocumentRowSnapshot(row *DocumentRowSnapshot) (*DocumentRowSnapshots, error) {
	if row == nil {
		return nil, nil
	}
	var columns, hashes []string
	if row.Columns != "" {
		if err := json.Unmarshal([]byte(row.Columns), &columns); err != nil {
			return nil, fmt.Errorf("decode row snapshot columns: %w", err)
		}
	}
	if row.Hashes != "" {
		if err := json.Unmarshal([]byte(row.Hashes), &hashes); err != nil {
			return nil, fmt.Errorf("decode row snapshot hashes: %w", err)
		}
	}
	return &DocumentRowSnapshots{
		Format:           row.Format,
		Columns:          columns,
		Hashes:           hashes,
		Rows:             row.Rows,
		SourceRows:       row.SourceRows,
		Truncated:        row.Truncated,
		Ragged:           row.Ragged,
		RaggedFirst:      row.RaggedFirst,
		EmptyRows:        row.EmptyRows,
		DuplicateRows:    row.DuplicateRows,
		DuplicateColumns: row.DuplicateColumns,
		Digest:           row.Digest,
	}, nil
}

// DocumentRowDiff is the row layer of the stored diff.
//
// The three counts plus `Unchanged` are a multiset comparison of the two row planes.
// `Identity` is not decoration: it is the one word that stops a reader from reading
// a zero `Modified` as "no row was edited". Without a declared key, an edited row is
// a removal plus an addition, and the panel prints that sentence beside the numbers.
type DocumentRowDiff struct {
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Previous  int    `json:"previous,omitempty"`
	Current   int    `json:"current,omitempty"`
	Added     int    `json:"added,omitempty"`
	Removed   int    `json:"removed,omitempty"`
	Unchanged int    `json:"unchanged,omitempty"`
	// Truncated says at least one side is a window (DocumentRowsMaxRows). Every
	// count above is then about that window, not about the source.
	Truncated bool `json:"truncated,omitempty"`
	// The current side's structural reading, copied from the snapshot so the gate can
	// judge a *stored* summary without re-reading a file (doc/380 §4: the report is
	// derived, never stored, and its only inputs are things the same pass already
	// computed). Format and Width are here for the sentences, `RaggedFirst` for the
	// unlock: "row 17 has 4 fields where the header has 6" is a place to look.
	Format string `json:"format,omitempty"`
	// SourceRows is the file's row count, `Current` the stored window. They differ
	// exactly when Truncated is set, and the gate prints both so "0 of 2000 ragged" is
	// never mistaken for "0 of 12000".
	SourceRows    int `json:"source_rows,omitempty"`
	Width         int `json:"width,omitempty"`
	Ragged        int `json:"ragged,omitempty"`
	RaggedFirst   int `json:"ragged_first,omitempty"`
	EmptyRows     int `json:"empty_rows,omitempty"`
	DuplicateRows int `json:"duplicate_rows,omitempty"`
	// Identity names what the counts are aligned on. It is a closed set with one
	// member today (`content`), and it exists so a later release that learns a
	// declared primary key can add `primary_key` without silently changing what an
	// old stored summary meant.
	Identity string `json:"identity,omitempty"`
}

// DocumentRowIdentityContent is the only identity this build can prove: the whole
// row's content.
const DocumentRowIdentityContent = "content"

// ComputeDocumentRowDiff aligns two row planes.
//
// `previous == nil`/`current == nil` are three different sentences:
//
//   - neither side has a plane: the source is not a table (a PDF, or a release
//     before this writer existed) → `not_tabular`;
//   - only the current side has one: a first revision → `no_previous` with the
//     current row count, which is what makes `structured_integrity` measurable on a
//     first revision (it reads the current plane, not the comparison);
//   - only the previous side has one: the revision's source stopped being a table →
//     `not_tabular` with a reason that says so, because that is a statement about
//     *this* revision and the operator's next move differs from "a read failed".
func ComputeDocumentRowDiff(previous, current *DocumentRowSnapshots) DocumentRowDiff {
	switch {
	case previous == nil && current == nil:
		return DocumentRowDiff{Status: DocumentRowsNotTabular,
			Reason: "neither side carries a row snapshot: the source is not a table this build can read rows out of"}
	case current == nil:
		return DocumentRowDiff{Status: DocumentRowsNotTabular,
			Reason: fmt.Sprintf("this revision carries no row snapshot while the previous one had %d rows: the source stopped being a table this build can read", previous.Rows)}
	case previous == nil:
		diff := documentRowReading(current)
		diff.Status = DocumentRowsNoPrevious
		diff.Identity = DocumentRowIdentityContent
		return diff
	}
	diff := documentRowReading(current)
	diff.Status = DocumentRowsComputed
	diff.Previous = previous.Rows
	diff.Truncated = previous.Truncated || current.Truncated
	diff.Identity = DocumentRowIdentityContent
	remaining := make(map[string]int, len(previous.Hashes))
	for _, hash := range previous.Hashes {
		remaining[hash]++
	}
	for _, hash := range current.Hashes {
		if remaining[hash] > 0 {
			remaining[hash]--
			diff.Unchanged++
			continue
		}
		diff.Added++
	}
	for _, count := range remaining {
		diff.Removed += count
	}
	return diff
}

// documentRowReading copies the current side's structural counts into the diff. It is
// the only place those numbers travel from the reader to the judge, so a release that
// changes one of them cannot leave the other behind.
func documentRowReading(current *DocumentRowSnapshots) DocumentRowDiff {
	return DocumentRowDiff{
		Current:       current.Rows,
		SourceRows:    current.SourceRows,
		Truncated:     current.Truncated,
		Format:        current.Format,
		Width:         len(current.Columns),
		Ragged:        current.Ragged,
		RaggedFirst:   current.RaggedFirst,
		EmptyRows:     current.EmptyRows,
		DuplicateRows: current.DuplicateRows,
	}
}

// DocumentSchemaDiff is the schema layer: what happened to the column set between
// the two revisions.
type DocumentSchemaDiff struct {
	Status          string   `json:"status"`
	Reason          string   `json:"reason,omitempty"`
	PreviousColumns []string `json:"previous_columns,omitempty"`
	CurrentColumns  []string `json:"current_columns,omitempty"`
	Added           []string `json:"added,omitempty"`
	Removed         []string `json:"removed,omitempty"`
	// Reordered says the same column set arrived in a different order. It is a
	// separate word because the *consequence* is separate: a positional mapping now
	// reads the same names off different data.
	Reordered bool `json:"reordered,omitempty"`
	// DuplicateColumns counts header cells that are empty or repeat an earlier name.
	DuplicateColumns int `json:"duplicate_columns,omitempty"`
	// TypesDeclared is false in this build (a CSV has no types) and is carried so the
	// check's own sentence can say which half of §8.4's schema compatibility it did
	// **not** look at. A judgement that silently covers half a requirement is the
	// defect this whole section keeps finding.
	TypesDeclared bool `json:"types_declared"`
}

// ComputeDocumentSchemaDiff compares the column sets. `previous == nil` is
// `no_previous` — a first revision cannot be incompatible with itself — while a
// missing *current* plane is `not_tabular` (see ComputeDocumentRowDiff).
func ComputeDocumentSchemaDiff(previous, current *DocumentRowSnapshots) DocumentSchemaDiff {
	switch {
	case previous == nil && current == nil:
		return DocumentSchemaDiff{Status: DocumentRowsNotTabular,
			Reason: "neither side carries a row snapshot, so no column set was recorded"}
	case current == nil:
		return DocumentSchemaDiff{Status: DocumentRowsNotTabular,
			Reason: "this revision carries no column set: the source stopped being a table this build can read columns out of"}
	case previous == nil:
		return DocumentSchemaDiff{
			Status:           DocumentRowsNoPrevious,
			CurrentColumns:   append([]string(nil), current.Columns...),
			DuplicateColumns: current.DuplicateColumns,
		}
	}
	diff := DocumentSchemaDiff{
		Status:           DocumentRowsComputed,
		PreviousColumns:  append([]string(nil), previous.Columns...),
		CurrentColumns:   append([]string(nil), current.Columns...),
		DuplicateColumns: current.DuplicateColumns,
	}
	previousSet := make(map[string]bool, len(previous.Columns))
	for _, name := range previous.Columns {
		previousSet[name] = true
	}
	currentSet := make(map[string]bool, len(current.Columns))
	for _, name := range current.Columns {
		currentSet[name] = true
	}
	for _, name := range current.Columns {
		if !previousSet[name] {
			diff.Added = append(diff.Added, name)
		}
	}
	for _, name := range previous.Columns {
		if !currentSet[name] {
			diff.Removed = append(diff.Removed, name)
		}
	}
	// Reordering is only meaningful while the set is unchanged: with an addition and
	// a removal, "the order changed" is a claim nobody can act on.
	diff.Reordered = len(diff.Added) == 0 && len(diff.Removed) == 0 &&
		len(previous.Columns) == len(current.Columns) && !sameStringSequence(previous.Columns, current.Columns)
	return diff
}

// sameStringSequence compares two lists position by position.
func sameStringSequence(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

// SortedColumnNames returns the names in sorted order. The gate builds its detail
// sentences from this so two revisions that differ in the same way always print the
// same words — the panel diff is deterministic for the same reason (doc/380 §5).
func SortedColumnNames(names []string) []string {
	out := append([]string(nil), names...)
	sort.Strings(out)
	return out
}

// newRowSnapshotID derives a stable id from the identity of the plane. Actionable
// consequence: the writer is idempotent without a read-before-write. Two uploads of
// the same bytes compute the same row id, so the second insert is a no-op on the
// primary key instead of a duplicate plane that a later reader would have to
// de-duplicate.
func newRowSnapshotID(tenantID, contentHash string) string {
	sum := sha256.Sum256([]byte("row-snapshot\x1f" + tenantID + "\x1f" + strings.ToLower(strings.TrimSpace(contentHash))))
	return hex.EncodeToString(sum[:16])
}

package model

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// doc/381: the row plane. Every test here is about a sentence the gate or the panel is
// allowed to print, so each one names the wrong sentence it prevents.

func rowSnapshotFixture(t *testing.T, format, body string) *DocumentRowSnapshots {
	t.Helper()
	snapshot, err := ParseDocumentRowSnapshot(format, strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse row snapshot: %v", err)
	}
	return snapshot
}

func TestRowFormatIsDecidedByExtensionOnly(t *testing.T) {
	cases := map[string]string{
		"prices.csv":     DocumentRowsFormatCSV,
		"PRICES.CSV":     DocumentRowsFormatCSV,
		" export.tsv ":   DocumentRowsFormatTSV,
		"table.tab":      DocumentRowsFormatTSV,
		"handbook.pdf":   "",
		"data.json":      "",
		"no-extension":   "",
		"avatar.csv.png": "",
	}
	for name, want := range cases {
		if got := DocumentRowFormatForName(name); got != want {
			t.Fatalf("DocumentRowFormatForName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestRowSnapshotCountsWhatTheHeaderCannotHold(t *testing.T) {
	// A header with a repeated name and an unnamed column, one ragged row, one repeated
	// row, one all-empty row.
	body := "id,price,price,\n" +
		"1,10,10,a\n" +
		"2,20,20,b\n" +
		"3,30\n" +
		"1,10,10,a\n" +
		",,,\n"
	snapshot := rowSnapshotFixture(t, DocumentRowsFormatCSV, body)
	if got := strings.Join(snapshot.Columns, "|"); got != "id|price|price|" {
		t.Fatalf("columns = %q", got)
	}
	if snapshot.DuplicateColumns != 2 {
		// One repeated name and one empty name. Both are "a header cell that cannot
		// identify its own column", which is the sentence the gate prints.
		t.Fatalf("duplicate columns = %d, want 2", snapshot.DuplicateColumns)
	}
	if snapshot.Ragged != 1 || snapshot.RaggedFirst != 3 {
		// Row 3 has two cells where the header has four. The *row number* is the unlock:
		// "somewhere in this file" is not a place anyone can look.
		t.Fatalf("ragged = %d first = %d, want 1 and 3", snapshot.Ragged, snapshot.RaggedFirst)
	}
	if snapshot.DuplicateRows != 1 {
		t.Fatalf("duplicate rows = %d, want 1", snapshot.DuplicateRows)
	}
	if snapshot.EmptyRows != 1 {
		t.Fatalf("empty rows = %d, want 1", snapshot.EmptyRows)
	}
	if snapshot.SourceRows != 5 || snapshot.Rows != 5 {
		t.Fatalf("rows %d/%d, want 5/5", snapshot.Rows, snapshot.SourceRows)
	}
}

func TestRowSnapshotKeepsQuotedCommasAndStripsTheBom(t *testing.T) {
	body := "\ufeffname,note\r\n" +
		"\"Smith, John\",\"said \"\"hi\"\"\"\r\n"
	snapshot := rowSnapshotFixture(t, DocumentRowsFormatCSV, body)
	if snapshot.Columns[0] != "name" {
		// A BOM that survives would make every revision of an Excel-exported CSV look
		// like it renamed its first column.
		t.Fatalf("first column = %q, want name", snapshot.Columns[0])
	}
	if snapshot.Ragged != 0 {
		t.Fatalf("ragged = %d: a quoted comma is one cell, not two", snapshot.Ragged)
	}
	// Two cells in one row: the field separator has to keep `Smith, John` and `note`
	// apart while keeping the comma inside the first cell.
	oneCell := rowSnapshotFixture(t, DocumentRowsFormatCSV, "name,note\n\"Smith, John\",x\n")
	twoCells := rowSnapshotFixture(t, DocumentRowsFormatCSV, "name,note\n\"Smith\",\"John\"\n")
	if oneCell.Hashes[0] == twoCells.Hashes[0] {
		t.Fatal("a row of [\"Smith, John\"] and a row of [\"Smith\",\"John\"] must not share a hash")
	}
}

func TestRowSnapshotTabIsNotAComma(t *testing.T) {
	snapshot := rowSnapshotFixture(t, DocumentRowsFormatTSV, "a\tb\n1\t2\n")
	if len(snapshot.Columns) != 2 {
		t.Fatalf("columns = %d, want 2", len(snapshot.Columns))
	}
	if snapshot.Ragged != 0 {
		t.Fatalf("ragged = %d", snapshot.Ragged)
	}
}

func TestRowSnapshotRefusesAFileThatDoesNotParse(t *testing.T) {
	if _, err := ParseDocumentRowSnapshot(DocumentRowsFormatCSV, strings.NewReader("a,b\n\"unterminated,2\n")); err == nil {
		t.Fatal("a broken quote must be an error: storing a partial read would publish counts about text the source never had")
	}
	if _, err := ParseDocumentRowSnapshot(DocumentRowsFormatCSV, strings.NewReader("")); err == nil {
		t.Fatal("an empty file has no header row, which is not the same as a table with no rows")
	}
	if _, err := ParseDocumentRowSnapshot("json", strings.NewReader("{}\n")); err == nil {
		t.Fatal("an unsupported format must be refused rather than parsed as CSV")
	}
}

func TestRowSnapshotWindowIsStatedNotHidden(t *testing.T) {
	var body strings.Builder
	body.WriteString("id\n")
	for index := 0; index < DocumentRowsMaxRows+5; index++ {
		body.WriteString("row-" + strconv.Itoa(index) + "\n")
	}
	snapshot := rowSnapshotFixture(t, DocumentRowsFormatCSV, body.String())
	if !snapshot.Truncated {
		t.Fatal("a file larger than the window must say so")
	}
	if snapshot.Rows != DocumentRowsMaxRows || snapshot.SourceRows != DocumentRowsMaxRows+5 {
		t.Fatalf("rows %d of %d, want %d of %d", snapshot.Rows, snapshot.SourceRows, DocumentRowsMaxRows, DocumentRowsMaxRows+5)
	}
}

func TestRowDiffIdentifiesRowsByContentNotPosition(t *testing.T) {
	previous := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n2,20\n3,30\n")
	current := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n2,25\n4,40\n")
	diff := ComputeDocumentRowDiff(previous, current)
	if diff.Status != DocumentRowsComputed {
		t.Fatalf("status = %q", diff.Status)
	}
	if diff.Unchanged != 1 || diff.Added != 2 || diff.Removed != 2 {
		// Row 2 was edited: without a declared key that is one removal plus one addition,
		// never a "modified". The counts are the truth under that identity.
		t.Fatalf("unchanged=%d added=%d removed=%d, want 1/2/2", diff.Unchanged, diff.Added, diff.Removed)
	}
	if diff.Identity != DocumentRowIdentityContent {
		t.Fatalf("identity = %q: the panel prints this word so a reader cannot read 0 modified as \"nothing was edited\"", diff.Identity)
	}
}

func TestRowDiffKeepsDuplicatesAsMultiset(t *testing.T) {
	previous := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id\n1\n1\n")
	current := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id\n1\n")
	diff := ComputeDocumentRowDiff(previous, current)
	if diff.Unchanged != 1 || diff.Removed != 1 || diff.Added != 0 {
		t.Fatalf("unchanged=%d removed=%d added=%d, want 1/1/0", diff.Unchanged, diff.Removed, diff.Added)
	}
}

func TestRowDiffSaysWhichAbsenceItIs(t *testing.T) {
	table := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id\n1\n")
	cases := []struct {
		name              string
		previous, current *DocumentRowSnapshots
		status            string
		wantCurrent       int
	}{
		{"neither side", nil, nil, DocumentRowsNotTabular, 0},
		{"first revision", nil, table, DocumentRowsNoPrevious, 1},
		{"source stopped being a table", table, nil, DocumentRowsNotTabular, 0},
	}
	for _, testCase := range cases {
		diff := ComputeDocumentRowDiff(testCase.previous, testCase.current)
		if diff.Status != testCase.status {
			t.Fatalf("%s: status = %q, want %q", testCase.name, diff.Status, testCase.status)
		}
		if diff.Current != testCase.wantCurrent {
			t.Fatalf("%s: current = %d, want %d", testCase.name, diff.Current, testCase.wantCurrent)
		}
	}
	if diff := ComputeDocumentRowDiff(table, nil); !strings.Contains(diff.Reason, "stopped being a table") {
		// "This revision is not a table" and "a read failed" lead to different operator
		// moves; only one of them is true here.
		t.Fatalf("reason = %q", diff.Reason)
	}
}

func TestSchemaDiffNamesRemovalAdditionAndReorder(t *testing.T) {
	previous := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price,currency\n1,10,EUR\n")
	renamed := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price,unit\n1,10,EUR\n")
	diff := ComputeDocumentSchemaDiff(previous, renamed)
	if diff.Status != DocumentRowsComputed {
		t.Fatalf("status = %q", diff.Status)
	}
	if strings.Join(diff.Removed, ",") != "currency" || strings.Join(diff.Added, ",") != "unit" {
		t.Fatalf("removed=%v added=%v", diff.Removed, diff.Added)
	}
	if diff.Reordered {
		t.Fatal("an addition plus a removal is not a reorder: nobody can act on that claim")
	}

	reordered := rowSnapshotFixture(t, DocumentRowsFormatCSV, "price,id,currency\n10,1,EUR\n")
	reorderDiff := ComputeDocumentSchemaDiff(previous, reordered)
	if !reorderDiff.Reordered || len(reorderDiff.Added) != 0 || len(reorderDiff.Removed) != 0 {
		t.Fatalf("reorder: %+v", reorderDiff)
	}
	if reorderDiff.TypesDeclared {
		t.Fatal("a CSV declares no types, so the passing sentence must say the retype half was not looked at")
	}
}

func TestSchemaDiffOnAFirstRevisionIsNoPreviousNotEmpty(t *testing.T) {
	table := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id\n1\n")
	diff := ComputeDocumentSchemaDiff(nil, table)
	if diff.Status != DocumentRowsNoPrevious {
		t.Fatalf("status = %q", diff.Status)
	}
	if len(diff.CurrentColumns) != 1 || diff.CurrentColumns[0] != "id" {
		t.Fatalf("current columns = %v", diff.CurrentColumns)
	}
}

func TestRowSnapshotRoundTripsThroughItsStoredShape(t *testing.T) {
	parsed := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n,,\n")
	row, err := EncodeDocumentRowSnapshot("tenant-1", strings.Repeat("a", 64), parsed, time.Now().UTC())
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := DecodeDocumentRowSnapshot(row)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Join(decoded.Columns, ",") != "id,price" || decoded.Rows != 2 || decoded.SourceRows != 2 {
		t.Fatalf("decoded = %+v", decoded)
	}
	if len(decoded.Hashes) != 2 || decoded.Digest != parsed.Digest {
		t.Fatalf("hashes/digest did not survive the round trip")
	}
	if decoded.EmptyRows != 1 {
		t.Fatalf("empty rows = %d, want 1", decoded.EmptyRows)
	}
}

func TestRowSnapshotIdentityIsStableAcrossTenantsAndRepeats(t *testing.T) {
	hash := strings.Repeat("b", 64)
	first := newRowSnapshotID("tenant-1", hash)
	if first != newRowSnapshotID("tenant-1", strings.ToUpper(hash)+" ") {
		// The writer is idempotent by identity; a hash that differs only in case would
		// otherwise create a second plane for the same bytes.
		t.Fatal("the row id must not depend on the casing of the content hash")
	}
	if first == newRowSnapshotID("tenant-2", hash) {
		t.Fatal("two tenants uploading identical bytes must not share one row")
	}
	if len(first) != 32 {
		t.Fatalf("id length = %d, want 32 (the primary key column is size:32)", len(first))
	}
}

func TestStructuredIntegrityIsMeasurableOnAFirstRevision(t *testing.T) {
	// The gate reads the *current* plane; a first revision can have ragged rows even
	// though schema_compat has nothing to compare against.
	previous := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id\n1\n")
	_ = previous
	current := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n2\n")
	summary := &DocumentDiffSummary{Status: DocumentDiffNoPrevious, NewVersionID: "v1"}
	rows := ComputeDocumentRowDiff(nil, current)
	schema := ComputeDocumentSchemaDiff(nil, current)
	summary.Rows = &rows
	summary.Schema = &schema
	report := DocumentGateFromDiff(summary)
	check := mustGateCheck(t, report, DocumentGateStructuredInteg)
	if check.Status != DocumentGateBlocking {
		t.Fatalf("structured_integrity = %q (%s), want blocking", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "row 2") {
		t.Fatalf("detail = %q: a ragged row must name the row to look at", check.Detail)
	}
	schemaCheck := mustGateCheck(t, report, DocumentGateSchemaCompat)
	if schemaCheck.Status != DocumentGateSkipped {
		t.Fatalf("schema_compat = %q, want skipped on a first revision", schemaCheck.Status)
	}
	if !strings.Contains(schemaCheck.Detail, "first revision") {
		t.Fatalf("detail = %q", schemaCheck.Detail)
	}
}

// The three sentences the structural check is allowed to print beyond "blocking", and the
// reason each is a different status: a window is a caveat on a true count, a repeated row is
// a retrieval consequence a human weighs, and a clean full read is the only shape that earns
// `passed`. A check with one threshold that printed all four the same way would be a check
// nobody could act on.
func TestStructuredCheckDistinguishesWindowDuplicatesAndACleanRead(t *testing.T) {
	clean := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n2,20\n")
	rows := ComputeDocumentRowDiff(nil, clean)
	report := DocumentGateFromDiff(&DocumentDiffSummary{Status: DocumentDiffNoPrevious, Rows: &rows})
	check := mustGateCheck(t, report, DocumentGateStructuredInteg)
	if check.Status != DocumentGatePassed {
		t.Fatalf("structured_integrity = %q (%s), want passed", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "2 rows read against a 2-column csv header") {
		t.Fatalf("detail = %q: a passing sentence must name what it read", check.Detail)
	}

	// The same clean table, but the snapshot only covers a window: every count is true about
	// the rows that were read and none of them is a census of the file.
	windowed := *clean
	windowed.Truncated = true
	windowed.SourceRows = 12000
	windowedRows := ComputeDocumentRowDiff(nil, &windowed)
	windowedCheck := mustGateCheck(t, DocumentGateFromDiff(&DocumentDiffSummary{Status: DocumentDiffNoPrevious, Rows: &windowedRows}), DocumentGateStructuredInteg)
	if windowedCheck.Status != DocumentGateAdvisory {
		t.Fatalf("a truncated window = %q (%s), want advisory: 0 ragged rows about the first 2000 is not 0 ragged rows", windowedCheck.Status, windowedCheck.Detail)
	}
	if !strings.Contains(windowedCheck.Detail, "first 2 of 12000 rows") {
		t.Fatalf("detail = %q: the window must be in the sentence", windowedCheck.Detail)
	}

	duplicated := rowSnapshotFixture(t, DocumentRowsFormatCSV, "id,price\n1,10\n1,10\n")
	duplicatedRows := ComputeDocumentRowDiff(nil, duplicated)
	duplicatedCheck := mustGateCheck(t, DocumentGateFromDiff(&DocumentDiffSummary{Status: DocumentDiffNoPrevious, Rows: &duplicatedRows}), DocumentGateStructuredInteg)
	if duplicatedCheck.Status != DocumentGateAdvisory {
		t.Fatalf("a repeated row = %q (%s), want advisory", duplicatedCheck.Status, duplicatedCheck.Detail)
	}
	if !strings.Contains(duplicatedCheck.Detail, "repeat the content of an earlier row") {
		t.Fatalf("detail = %q", duplicatedCheck.Detail)
	}
}

// §8.4 「schema 兼容」 has two halves and this build can only see one of them. The passing
// sentence therefore has to say so; a `passed` that reads as "the schema is compatible" is a
// claim about a retype nobody looked at.
func TestSchemaCompatibilityPrintsTheHalfItCannotSee(t *testing.T) {
	previous := rowSnapshotFixture(t, DocumentRowsFormatCSV, "sku,currency,amount\n1,usd,10\n")
	same := rowSnapshotFixture(t, DocumentRowsFormatCSV, "sku,currency,amount\n1,usd,12\n")
	rows := ComputeDocumentRowDiff(previous, same)
	schema := ComputeDocumentSchemaDiff(previous, same)
	report := DocumentGateFromDiff(&DocumentDiffSummary{Status: DocumentDiffComputed, Rows: &rows, Schema: &schema})
	check := mustGateCheck(t, report, DocumentGateSchemaCompat)
	if check.Status != DocumentGatePassed {
		t.Fatalf("schema_compat = %q (%s), want passed", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "declares no types") {
		t.Fatalf("detail = %q: a passing schema sentence must admit the retype half was not examined", check.Detail)
	}

	dropped := rowSnapshotFixture(t, DocumentRowsFormatCSV, "sku,amount\n1,12\n")
	droppedSchema := ComputeDocumentSchemaDiff(previous, dropped)
	droppedCheck := mustGateCheck(t, DocumentGateFromDiff(&DocumentDiffSummary{Status: DocumentDiffComputed, Schema: &droppedSchema}), DocumentGateSchemaCompat)
	if droppedCheck.Status != DocumentGateAdvisory {
		t.Fatalf("a dropped column = %q (%s), want advisory: whether it was a mistake is a person's call", droppedCheck.Status, droppedCheck.Detail)
	}
	if !strings.Contains(droppedCheck.Detail, "currency") {
		t.Fatalf("detail = %q: the advisory must name the column that vanished", droppedCheck.Detail)
	}
}

// The separator between cells is the row's identity. Without it `["a,b"]` and `["a","b"]`
// hash the same and two different tables share a digest — which would make a real edit
// invisible in the counts.
func TestRowHashKeepsCellBoundaries(t *testing.T) {
	// Both rows concatenate to the same characters, so only the separator keeps them apart:
	// two cells `a,b` + `c` versus one cell `a,bc`.
	quoted := rowSnapshotFixture(t, DocumentRowsFormatCSV, "x,y\n\"a,b\",c\n")
	single := rowSnapshotFixture(t, DocumentRowsFormatCSV, "x\n\"a,bc\"\n")
	if len(quoted.Hashes) != 1 || len(single.Hashes) != 1 {
		t.Fatalf("hashes = %v / %v", quoted.Hashes, single.Hashes)
	}
	if quoted.Hashes[0] == single.Hashes[0] {
		t.Fatal("two cells that concatenate to one cell's text must not share a row hash")
	}
}

// A window on either side makes every count a count about a window. Reading only the
// previous side's flag means a truncated *current* plane reports a census it never took.
func TestRowDiffDeclaresAWindowOnEitherSide(t *testing.T) {
	previous := &DocumentRowSnapshots{Format: DocumentRowsFormatCSV, Columns: []string{"id"}, Rows: 2, SourceRows: 2, Hashes: []string{"h1", "h2"}}
	truncated := &DocumentRowSnapshots{Format: DocumentRowsFormatCSV, Columns: []string{"id"}, Rows: 2, SourceRows: 900, Truncated: true, Hashes: []string{"h1", "h2"}}
	diff := ComputeDocumentRowDiff(previous, truncated)
	if diff.Status != DocumentRowsComputed {
		t.Fatalf("status = %q", diff.Status)
	}
	if !diff.Truncated {
		t.Fatal("the current side is a window of 900 rows: the diff must say so")
	}
	if diff.SourceRows != 900 {
		t.Fatalf("source rows = %d, want 900 (the panel prints it beside the window sentence)", diff.SourceRows)
	}
}

// A plane that cannot be decoded is `unavailable`, not an empty table: decoding garbage into
// zero columns and zero rows would let the gate pass on a snapshot nobody could read.
func TestDecodingACorruptPlaneIsAnError(t *testing.T) {
	if _, err := DecodeDocumentRowSnapshot(&DocumentRowSnapshot{Columns: "{not json", Hashes: "[]"}); err == nil {
		t.Fatal("a corrupt columns blob must be an error, not an empty plane")
	}
	if _, err := DecodeDocumentRowSnapshot(&DocumentRowSnapshot{Columns: "[]", Hashes: "{not json"}); err == nil {
		t.Fatal("a corrupt hashes blob must be an error, not an empty plane")
	}
}

func mustGateCheck(t *testing.T, report DocumentGateReport, key string) DocumentGateCheck {
	t.Helper()
	check, ok := report.Check(key)
	if !ok {
		t.Fatalf("gate has no %q row", key)
	}
	return check
}

package model

// doc/386: the wait summary — the same three words as doc/385, counted.
//
// doc/385 taught each skipped row to name its blocker and the panel to count them for
// the row on screen. That is a reading, not a filter: "only show me the rows I can
// unblock today" has to run where paging runs, or the operator filters the fifty rows
// that happen to be loaded and is told the queue holds three.
//
// The tests below pin the four ways this summary could be useless:
//
//  1. a zero line (a list of three counts that are mostly 0 makes "one row waits" and
//     "three kinds of waiting" look the same);
//  2. an order the filter and the panel disagree about (two renderings of one closed
//     set, and the operator counts the lines in a different order);
//  3. a fourth word admitted from a typo, which no filter accepts and no label exists
//     for;
//  4. a summary that does not add up to the number of skipped rows it summarizes —
//     the one invariant a caller can check without reading the checks.

import (
	"strings"
	"testing"
)

func waitCounts(t *testing.T, report DocumentGateReport) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, wait := range report.Waits() {
		if wait.Count <= 0 {
			t.Fatalf("the summary carries a zero line for %q: %+v", wait.WaitOn, report.Waits())
		}
		if _, seen := counts[wait.WaitOn]; seen {
			t.Fatalf("the summary carries %q twice: %+v", wait.WaitOn, report.Waits())
		}
		counts[wait.WaitOn] = wait.Count
	}
	return counts
}

// The queue's bundle measures everything but the three build-level rows, so its
// summary is one line — and the two zeros are absent rather than printed. This is the
// `measured 9 of 12` row from doc/385, now answerable without parsing twelve checks.
func TestTheQueueSummaryIsOneLineAndNotThree(t *testing.T) {
	report := DocumentGateFromEvidence(gateQueueEvidence())
	waits := report.Waits()
	if len(waits) != 1 {
		t.Fatalf("the queue's summary = %+v, want one line (three build rows, nothing else)", waits)
	}
	if waits[0].WaitOn != DocumentGateWaitBuild || waits[0].Count != 3 {
		t.Fatalf("summary line = %+v, want {%s 3}", waits[0], DocumentGateWaitBuild)
	}
	if report.WaitsOn(DocumentGateWaitDataset) || report.WaitsOn(DocumentGateWaitPass) {
		t.Fatalf("the queue waits on nobody at the dataset or pass level: %+v", waits)
	}
	// A classification is the one dataset-level skip a populated bundle still produces.
	unclassified := gateQueueEvidence()
	unclassified.Sensitivity = &DocumentGateSensitivityEvidence{Level: "internal"}
	mixed := DocumentGateFromEvidence(unclassified)
	counts := waitCounts(t, mixed)
	if counts[DocumentGateWaitDataset] != 1 || counts[DocumentGateWaitBuild] != 3 {
		t.Fatalf("summary = %+v, want one dataset row and three build rows", mixed.Waits())
	}
	// Order is the closed set's, which is the order an operator can act on: the line
	// whose next move is on this screen comes first, the one that needs a release last.
	if waits := mixed.Waits(); waits[0].WaitOn != DocumentGateWaitDataset || waits[1].WaitOn != DocumentGateWaitBuild {
		t.Fatalf("summary order = %+v, want dataset before build", waits)
	}
}

// The invariant a caller can check without reading the checks: the lines add up to the
// skipped rows. A summary that dropped an unknown blocker would break it, which is why
// the unknown blocker is dropped *and* the closed set is the only thing that can be
// counted — the two are the same statement only while `skipOn` refuses free strings
// (doc/385, TestSkippedHasOneWriter).
func TestTheSummaryAddsUpToTheRowsItSummarizes(t *testing.T) {
	firstRevision := gateDiff(DocumentDiffComputed, 4, 5, 0)
	firstRevision.Chunks.Locatable = 5
	firstRevision.Status = DocumentDiffNoPrevious
	firstRevision.Rows = gateRowPlane(DocumentRowsNoPrevious)
	firstRevision.Schema = gateSchemaPlane(DocumentRowsNoPrevious)
	notTabular := gateDiff(DocumentDiffComputed, 4, 5, 0)
	notTabular.Chunks.Locatable = 5
	notTabular.Rows = gateRowPlane(DocumentRowsNotTabular)
	notTabular.Rows.Reason = "no row plane for this format"
	notTabular.Schema = gateSchemaPlane(DocumentRowsNotTabular)

	shapes := map[string]DocumentGateEvidence{
		"no evidence at all":     {},
		"the queue's own bundle": gateQueueEvidence(),
		"a first revision":       {Diff: firstRevision, ACL: &DocumentGateACLVerdict{Read: true}},
		"a non-tabular source":   {Diff: notTabular, ACL: &DocumentGateACLVerdict{Read: true}},
		"an unreadable engine":   {Diff: &DocumentDiffSummary{Status: DocumentDiffUnavailable}},
	}
	for name, evidence := range shapes {
		report := DocumentGateFromEvidence(evidence)
		sum := 0
		for _, wait := range report.Waits() {
			sum += wait.Count
		}
		if sum != report.Skipped() {
			t.Fatalf("%s: the summary counts %d rows but %d are skipped (doc/386): %+v",
				name, sum, report.Skipped(), report.Waits())
		}
	}
}

// A word outside the closed set is not counted and not filterable: a typo would
// otherwise teach the operator a blocker that no filter accepts, and the filter would
// answer an empty page that reads as an empty queue.
func TestAFourthWordIsNeitherCountedNorFilterable(t *testing.T) {
	report := DocumentGateReport{Checks: []DocumentGateCheck{
		{Key: DocumentGateVectorIntegrity, Status: DocumentGateSkipped, WaitOn: DocumentGateWaitBuild, Detail: "reindex"},
		{Key: DocumentGateAnswerRegress, Status: DocumentGateSkipped, WaitOn: "soon", Detail: "somebody will fix it"},
	}}
	waits := report.Waits()
	if len(waits) != 1 || waits[0].WaitOn != DocumentGateWaitBuild {
		t.Fatalf("summary = %+v, want only the closed-set line", waits)
	}
	// WaitsOn still answers honestly about the row — the value is in the data, and a
	// helper that lied about it would be the wrong place to enforce the vocabulary. The
	// enforcement is the handler's, which is the only caller that can ask with a value
	// the closed set does not contain.
	if !report.WaitsOn("soon") {
		t.Fatalf("WaitsOn must read the row it was given, not the vocabulary")
	}
	for _, wait := range DocumentGateWaits() {
		if !IsDocumentGateWait(wait) {
			t.Fatalf("%q is in the closed set but IsDocumentGateWait says no", wait)
		}
	}
	for _, rejected := range []string{"", "soon", "Dataset", "DATASET", "release"} {
		if IsDocumentGateWait(rejected) {
			t.Fatalf("%q must not be a filter value: the filter and the label set must be the same set", rejected)
		}
	}
	if strings.Join(DocumentGateWaits(), ",") != "dataset,build,pass" {
		t.Fatalf("closed set order = %v, want dataset,build,pass (the order an operator can act on)",
			DocumentGateWaits())
	}
}

package model

// doc/385: `wait_on` — the word that says *who unblocks this row*.
//
// doc/380 taught every skipped row to say, in a sentence, what would unblock it. A
// sentence is readable by a person and invisible to a screen: the panel prints
// "9 of 12 measured" and then nothing about the three, and the three are not the same
// kind of thing. Two of them are waiting for this dataset to produce evidence (a run,
// a second run, a classification, a second revision) and one is waiting for a release.
// An operator who cannot tell those apart waits for the wrong one.
//
// The tests below pin the four ways the new field could be useless:
//
//  1. a skipped row with no `wait_on` (the field is optional, so nothing but a test
//     stops it from being forgotten);
//  2. a `wait_on` outside the closed set (a free string is a vocabulary nobody can
//     count, and the panel counts it);
//  3. `dataset` folded into `build`, which would tell an operator to wait for a release
//     when the next move is theirs;
//  4. a second writer of the `skipped` status, which is how the two would drift apart.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func gateRowPlane(status string) *DocumentRowDiff {
	return &DocumentRowDiff{
		Status:     status,
		Format:     "csv",
		Width:      3,
		Current:    2,
		SourceRows: 2,
		Identity:   DocumentRowIdentityContent,
	}
}

func gateSchemaPlane(status string) *DocumentSchemaDiff {
	return &DocumentSchemaDiff{Status: status, CurrentColumns: []string{"a", "b", "c"}}
}

// gateQueueEvidence is the shape the publish queue produces: everything the pass can
// read, it reads. No row may be skipped for `pass` there — "this caller did not load
// it" is a fact about a *different* caller, and printing it in the queue would be the
// screen blaming itself.
func gateQueueEvidence() DocumentGateEvidence {
	diff := gateDiff(DocumentDiffComputed, 4, 5, 0)
	diff.Chunks.Locatable = 5
	diff.Rows = gateRowPlane(DocumentRowsComputed)
	diff.Schema = gateSchemaPlane(DocumentRowsComputed)
	return DocumentGateEvidence{
		Diff: diff,
		ACL:  &DocumentGateACLVerdict{Read: true},
		// Classified, not merely "internal": an unclassified dataset's sensitivity row is
		// `skipped` by design (doc/384 §4), and this bundle is the shape that measures nine.
		Sensitivity: &DocumentGateSensitivityEvidence{Level: "confidential", Sensitive: true},
		Retrieval: &DocumentGateRetrievalEvidence{
			RevisionCreatedAt: gateRevisionCreated,
			Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 82, Cases: 100, StartedAt: gateNewerRunStarted},
			Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted},
		},
	}
}

// Every skipped row names its blocker, every measured row names none, and the word is
// always one of the three. One invariant test over five report shapes, because the
// counters have to be right in the shape where everything is empty (a broken rule
// still leaves twelve rows) and in the shapes where one of each kind appears.
func TestEverySkippedRowNamesWhoUnblocksIt(t *testing.T) {
	allowed := map[string]bool{}
	for _, wait := range DocumentGateWaits() {
		allowed[wait] = true
	}

	firstRevision := gateDiff(DocumentDiffComputed, 4, 5, 0)
	firstRevision.Chunks.Locatable = 5
	firstRevision.Rows = gateRowPlane(DocumentRowsComputed)
	firstRevision.Schema = gateSchemaPlane(DocumentRowsComputed)
	firstRevision.Status = DocumentDiffNoPrevious
	firstRevision.Rows.Status = DocumentRowsNoPrevious
	firstRevision.Schema.Status = DocumentRowsNoPrevious

	notTabular := gateDiff(DocumentDiffComputed, 4, 5, 0)
	notTabular.Chunks.Locatable = 5
	notTabular.Rows = gateRowPlane(DocumentRowsNotTabular)
	notTabular.Rows.Reason = "the source is not a table this build can read rows out of"
	notTabular.Schema = gateSchemaPlane(DocumentRowsNotTabular)

	shapes := map[string]DocumentGateEvidence{
		"no evidence at all":     {},
		"healthy peer revision":  fullEvidence(4, 5, 0),
		"the queue's own bundle": gateQueueEvidence(),
		"a first revision":       {Diff: firstRevision, ACL: &DocumentGateACLVerdict{Read: true}},
		"a non-tabular source":   {Diff: notTabular, ACL: &DocumentGateACLVerdict{Read: true}},
		"an unreadable engine":   {Diff: &DocumentDiffSummary{Status: DocumentDiffUnavailable}},
	}

	total := map[string]int{}
	for name, evidence := range shapes {
		report := DocumentGateFromEvidence(evidence)
		for _, check := range report.Checks {
			switch check.Status {
			case DocumentGateSkipped:
				if strings.TrimSpace(check.WaitOn) == "" {
					t.Fatalf("%s: check %q is skipped but names no blocker (doc/385): %+v", name, check.Key, check)
				}
				if !allowed[check.WaitOn] {
					t.Fatalf("%s: check %q has wait_on %q, which is outside the closed set %v",
						name, check.Key, check.WaitOn, DocumentGateWaits())
				}
				total[check.WaitOn]++
			default:
				if check.WaitOn != "" {
					t.Fatalf("%s: check %q is %q and still names a blocker (%q): a measured row waits on nobody",
						name, check.Key, check.Status, check.WaitOn)
				}
			}
		}
	}

	// All three words have to occur, or one of them is a constant nobody can reach and
	// the panel's breakdown silently loses a line.
	for _, wait := range DocumentGateWaits() {
		if total[wait] == 0 {
			t.Fatalf("no shape in this table produces wait_on = %q: the closed set has a member "+
				"that no row can carry (counts: %v)", wait, total)
		}
	}
}

// The queue reads everything, so its report must not contain a single `pass` skip. The
// other two words are the ones the headline counts, and they must both be present —
// "3 wait on a build" for this bundle, with the dataset-level ones measured.
func TestTheQueueNeverPrintsNotReadInThisPass(t *testing.T) {
	report := DocumentGateFromEvidence(gateQueueEvidence())
	for _, check := range report.Checks {
		if check.WaitOn == DocumentGateWaitPass {
			t.Fatalf("check %q is skipped with wait_on=pass in a report built from the full bundle: "+
				"the queue loads ACL, sensitivity and runs, so this row is blaming a read that happened: %+v",
				check.Key, check)
		}
	}
	build := 0
	for _, check := range report.Checks {
		if check.WaitOn == DocumentGateWaitBuild {
			build++
		}
	}
	// vector_integrity, answer_regression, knowledge_model_preview.
	if build != 3 {
		t.Fatalf("build-level skips = %d, want 3 (a vector view, a calibrated judge, a renderer): %+v",
			build, report.Checks)
	}
	if report.Measured() != 9 {
		t.Fatalf("measured = %d, want 9: %+v", report.Measured(), report.Checks)
	}

	// An unclassified dataset's sensitivity row is the one dataset-level skip a populated
	// bundle still produces, and it waits on a classification (data), never on a release: this
	// build *can* record a classification, so telling the operator to wait for a build would be
	// pointing at the wrong blocker.
	unclassified := gateQueueEvidence()
	unclassified.Sensitivity = &DocumentGateSensitivityEvidence{Level: "internal"}
	row, ok := DocumentGateFromEvidence(unclassified).Check(DocumentGateSensitivity)
	if !ok || row.Status != DocumentGateSkipped {
		t.Fatalf("sensitivity = %+v, want skipped for an unclassified dataset", row)
	}
	if row.WaitOn != DocumentGateWaitDataset {
		t.Fatalf("an unclassified dataset waits on %q, want %q: classifying it is an action on this "+
			"screen, not a release", row.WaitOn, DocumentGateWaitDataset)
	}
}

// The distinction that makes the field worth having: the same "skipped" word, two
// different next moves. A first revision waits for data (somebody uploads again); a
// non-tabular source waits for a release (a JSON/Excel row plane, doc/381 §9).
func TestAFirstRevisionWaitsForDataAndANonTabularSourceWaitsForARelease(t *testing.T) {
	first := gateDiff(DocumentDiffComputed, 4, 5, 0)
	first.Chunks.Locatable = 5
	first.Status = DocumentDiffNoPrevious
	first.Rows = gateRowPlane(DocumentRowsNoPrevious)
	first.Schema = gateSchemaPlane(DocumentRowsNoPrevious)
	report := DocumentGateFromEvidence(DocumentGateEvidence{Diff: first, ACL: &DocumentGateACLVerdict{Read: true}})
	for _, key := range []string{DocumentGateVolumeAnomaly, DocumentGateSchemaCompat} {
		check, ok := report.Check(key)
		if !ok || check.Status != DocumentGateSkipped {
			t.Fatalf("check %q = %+v, want skipped", key, check)
		}
		if check.WaitOn != DocumentGateWaitDataset {
			t.Fatalf("check %q waits on %q, want %q: a first revision is unblocked by a second "+
				"upload, not by a release", key, check.WaitOn, DocumentGateWaitDataset)
		}
	}

	flat := gateDiff(DocumentDiffComputed, 4, 5, 0)
	flat.Chunks.Locatable = 5
	flat.Rows = gateRowPlane(DocumentRowsNotTabular)
	flat.Rows.Reason = "the source is not a table this build can read rows out of"
	flat.Schema = gateSchemaPlane(DocumentRowsNotTabular)
	report = DocumentGateFromEvidence(DocumentGateEvidence{Diff: flat, ACL: &DocumentGateACLVerdict{Read: true}})
	for _, key := range []string{DocumentGateStructuredInteg, DocumentGateSchemaCompat} {
		check, _ := report.Check(key)
		if check.Status != DocumentGateSkipped {
			t.Fatalf("check %q = %+v, want skipped", key, check)
		}
		if check.WaitOn != DocumentGateWaitBuild {
			t.Fatalf("check %q waits on %q, want %q: a PDF does not become a table, so the "+
				"missing half is a release", key, check.WaitOn, DocumentGateWaitBuild)
		}
	}
}

// Two runs of the same exam can judge different numbers of questions. The rates stay
// comparable, but a reader who assumes one denominator is reading one number off the
// other, so both are printed. It is still measured — a 100-question and a 92-question
// run over the same golden set answer "did retrieval get worse".
func TestTwoRunsOfOneEvalSetWithDifferentDenominatorsSaySo(t *testing.T) {
	advisory := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 66, Cases: 92, StartedAt: gateNewerRunStarted, EvalSetHash: "hash-a"},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted, EvalSetHash: "hash-a"},
	})
	if advisory.Status != DocumentGateAdvisory {
		t.Fatalf("status = %q, want advisory: %s", advisory.Status, advisory.Detail)
	}
	if !strings.Contains(advisory.Detail, "different numbers of questions (100 and 92)") {
		t.Fatalf("the detail must print both denominators when they differ, got %q", advisory.Detail)
	}

	passed := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 76, Cases: 92, StartedAt: gateNewerRunStarted, EvalSetHash: "hash-a"},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted, EvalSetHash: "hash-a"},
	})
	if passed.Status != DocumentGatePassed {
		t.Fatalf("status = %q, want passed: %s", passed.Status, passed.Detail)
	}
	if !strings.Contains(passed.Detail, "different numbers of questions (100 and 92)") {
		t.Fatalf("the passing sentence must carry the caveat too, got %q", passed.Detail)
	}

	same := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 82, Cases: 100, StartedAt: gateNewerRunStarted, EvalSetHash: "hash-a"},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted, EvalSetHash: "hash-a"},
	})
	if strings.Contains(same.Detail, "different denominators") {
		t.Fatalf("equal denominators must not be caveated: a caveat on every row is a caveat nobody "+
			"reads, got %q", same.Detail)
	}
}

// The `skipped` status has exactly one writer, and it always names a blocker. A second
// writer is how `wait_on` would start drifting from the status it describes — the same
// shape doc/384's stage table guards against, one file over.
func TestSkippedHasOneWriter(t *testing.T) {
	source, err := os.ReadFile("document_gate.go")
	if err != nil {
		t.Fatalf("read document_gate.go: %v", err)
	}
	text := string(source)

	writes := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if strings.Contains(trimmed, "Status = DocumentGateSkipped") {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("`Status = DocumentGateSkipped` appears %d times outside comments, want exactly 1 "+
			"(inside skipOn): every skipped row must be built by the call that also names its blocker", writes)
	}

	// Every call site is a `return skip(...)`; the definition is not.
	named := regexp.MustCompile(`\breturn skip\(\s*DocumentGate[A-Za-z]+,\s*(DocumentGateWait[A-Za-z]+)`)
	calls := named.FindAllStringSubmatch(text, -1)
	sites := regexp.MustCompile(`\breturn skip\(`).FindAllString(text, -1)
	if len(sites) < 10 {
		t.Fatalf("found only %d skip(...) call sites: this guard is meant to cover every skipped "+
			"row in the file, and the file has more", len(sites))
	}
	// The one allowed exception is the pass-through from `rowPlane`, which carries its
	// blocker in the struct; the literals that fill that struct are checked next.
	if len(calls) != len(sites)-1 || !strings.Contains(text, "missing.waitOn") {
		t.Fatalf("%d of %d skip(...) calls name a DocumentGateWait* constant, and the pass-through "+
			"from rowPlane is missing: a skip without the word is a row that cannot be counted",
			len(calls), len(sites))
	}
	allowedWaits := map[string]bool{}
	for _, wait := range DocumentGateWaits() {
		allowedWaits[waitConstantName(wait)] = true
	}
	literals := regexp.MustCompile(`waitOn: (DocumentGateWait[A-Za-z]+)`).FindAllStringSubmatch(text, -1)
	if len(literals) == 0 {
		t.Fatalf("rowPlane carries no waitOn literal: the pass-through names nothing")
	}
	for _, literal := range literals {
		if !allowedWaits[literal[1]] {
			t.Fatalf("rowPlane carries waitOn %q, which is not a constant of the closed set", literal[1])
		}
	}
	used := map[string]bool{}
	for _, call := range calls {
		used[call[1]] = true
	}
	for _, wait := range DocumentGateWaits() {
		if !used[waitConstantName(wait)] {
			t.Fatalf("no skip(...) call uses %q: the closed set has a member nothing can produce", wait)
		}
	}
}

// waitConstantName maps a `wait_on` value back to its Go constant, the way doc/384's
// stage guard maps a stage value back to `DocumentStage*`.
func waitConstantName(wait string) string {
	return "DocumentGateWait" + strings.ToUpper(wait[:1]) + wait[1:]
}

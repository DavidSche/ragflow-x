package model

// doc/384: the two §8.4 rows that stopped being `skipped` when their evidence
// arrived — 检索回归 (the dataset's own trial runs) and 敏感信息 (the dataset's
// classification, the half of the row that has a rule set in this build).
//
// The tests are written around the four ways of *not knowing*, because that is where
// a gate quietly starts lying: "no run has ever happened", "one run is not a rate",
// "the newest run was about the previous revision", and "the classification was not
// read". Every one of them must read `skipped` with its own sentence, and none may
// read `passed`.

import (
	"strings"
	"testing"
	"time"
)

var (
	gateRevisionCreated = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	gateOlderRunStarted = time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	gateNewerRunStarted = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
)

func gateRetrievalRow(t *testing.T, evidence *DocumentGateRetrievalEvidence) DocumentGateCheck {
	t.Helper()
	report := DocumentGateFromEvidence(DocumentGateEvidence{Retrieval: evidence})
	check, ok := report.Check(DocumentGateRetrievalRegress)
	if !ok {
		t.Fatal("the report has no retrieval_regression row")
	}
	return check
}

func TestTheRetrievalRowAsksForAPersonWhenTheRateFellBeyondTheBar(t *testing.T) {
	// 80% before the change, 72% after: eight points, past the five-point bar.
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 72, Cases: 100, StartedAt: gateNewerRunStarted},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted},
	})
	if check.Status != DocumentGateAdvisory {
		t.Fatalf("status = %q, want advisory (a rate over a sample is evidence, not proof): %s", check.Status, check.Detail)
	}
	if !check.Measured {
		t.Fatal("an advisory row must count as measured")
	}
	// The reviewer has to be able to check the arithmetic, so both runs and both rates
	// are in the sentence: a bare "regressed" would be unfalsifiable.
	for _, want := range []string{"run-after", "run-before", "80.0%", "72.0%", "8.0 points", "100 questions"} {
		if !strings.Contains(check.Detail, want) {
			t.Fatalf("detail %q is missing %q", check.Detail, want)
		}
	}
}

// The threshold is strict, like the volume factor: a move of exactly the bar is
// within it. Otherwise the bar and the sentence that names it disagree at the
// boundary, and the boundary is the only case anybody argues about.
func TestADropOfExactlyFivePointsIsWithinTheBar(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 75, Cases: 100, StartedAt: gateNewerRunStarted},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted},
	})
	if check.Status != DocumentGatePassed {
		t.Fatalf("a five-point drop is not past a five-point bar, got %q: %s", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "fell 5.0 points") {
		t.Fatalf("a drop inside the bar must still name its direction and size, got %q", check.Detail)
	}
}

func TestARateThatRoseIsNotADropOfMinusThreePoints(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 83, Cases: 100, StartedAt: gateNewerRunStarted},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted},
	})
	if check.Status != DocumentGatePassed {
		t.Fatalf("status = %q, want passed", check.Status)
	}
	if !strings.Contains(check.Detail, "rose 3.0 points") || strings.Contains(check.Detail, "-3.0") {
		t.Fatalf("a rise must read as a rise, got %q", check.Detail)
	}
}

// Two runs that answered different exams are not two points on one line. An eval set
// that was edited between them makes every "the rate fell" sentence a comparison
// between a harder exam and an easier one -- and the subtraction would still be a
// number, which is what makes it dangerous.
func TestTwoRunsOfDifferentEvalSetsAreNotCompared(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer: &DocumentGateRetrievalRun{ID: "run-after", Hits: 72, Cases: 100, StartedAt: gateNewerRunStarted,
			EvalSetHash: "hash-after"},
		Older: &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted,
			EvalSetHash: "hash-before"},
	})
	if check.Status != DocumentGateSkipped {
		t.Fatalf("status = %q, want skipped; two exams are not a trend", check.Status)
	}
	// Both hashes are printed: a reviewer comparing them is the only way to see what
	// changed, and "the eval set moved" without the two values is not actionable.
	if !strings.Contains(check.Detail, "hash-before") || !strings.Contains(check.Detail, "hash-after") {
		t.Fatalf("both hashes must be on the line, got %q", check.Detail)
	}
	if !strings.Contains(check.Detail, "different eval sets") {
		t.Fatalf("the reason must name the change, got %q", check.Detail)
	}
}

// The same exam twice is the ordinary case, and it must keep being compared.
func TestTwoRunsOfTheSameEvalSetAreStillCompared(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer: &DocumentGateRetrievalRun{ID: "run-after", Hits: 72, Cases: 100, StartedAt: gateNewerRunStarted,
			EvalSetHash: "hash-same"},
		Older: &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted,
			EvalSetHash: "hash-same"},
	})
	if check.Status != DocumentGateAdvisory {
		t.Fatalf("status = %q, want advisory: the same exam twice is a real drop", check.Status)
	}
}

// A run written before the hash was recorded carries no hash. That is not evidence of
// sameness, but it is not evidence of change either, so the row keeps the behaviour it
// had before this branch existed rather than going silent on every old pair.
func TestARunWithoutARecordedHashDoesNotSilenceTheComparison(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-after", Hits: 72, Cases: 100, StartedAt: gateNewerRunStarted},
		Older:             &DocumentGateRetrievalRun{ID: "run-before", Hits: 80, Cases: 100, StartedAt: gateOlderRunStarted},
	})
	if check.Status != DocumentGateAdvisory {
		t.Fatalf("status = %q, want advisory: an unrecorded hash is not a changed eval set", check.Status)
	}
}

// A run that started before the revision existed retrieved the old corpus. Its score
// is evidence about the *previous* revision, and using it to judge this one would
// report a regression the new content cannot have caused.
func TestARunThatStartedBeforeTheRevisionIsNotEvidenceAboutIt(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-stale", Hits: 10, Cases: 100, StartedAt: gateOlderRunStarted},
		Older:             &DocumentGateRetrievalRun{ID: "run-older", Hits: 90, Cases: 100, StartedAt: gateOlderRunStarted.Add(-time.Hour)},
	})
	if check.Status != DocumentGateSkipped {
		t.Fatalf("status = %q, want skipped (a stale run cannot prove a fresh revision regressed): %s", check.Status, check.Detail)
	}
	for _, want := range []string{"run-stale", "before this revision", "Run the eval set again"} {
		if !strings.Contains(check.Detail, want) {
			t.Fatalf("detail %q is missing %q", check.Detail, want)
		}
	}
}

func TestOneRunIsNotARate(t *testing.T) {
	check := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{
		RevisionCreatedAt: gateRevisionCreated,
		Newer:             &DocumentGateRetrievalRun{ID: "run-only", Hits: 72, Cases: 100, StartedAt: gateNewerRunStarted},
	})
	if check.Status != DocumentGateSkipped {
		t.Fatalf("status = %q, want skipped: %s", check.Status, check.Detail)
	}
	if !strings.Contains(check.Detail, "72.0%") {
		t.Fatalf("the one rate that does exist must be printed, got %q", check.Detail)
	}
}

func TestNoRunAndNoEvidenceAreTwoDifferentSkips(t *testing.T) {
	never := gateRetrievalRow(t, &DocumentGateRetrievalEvidence{RevisionCreatedAt: gateRevisionCreated})
	unread := gateRetrievalRow(t, nil)
	for name, check := range map[string]DocumentGateCheck{"never run": never, "not read": unread} {
		if check.Status != DocumentGateSkipped || check.Measured {
			t.Fatalf("%s: status = %q measured = %t, want a skipped row", name, check.Status, check.Measured)
		}
	}
	// "Nobody has run the golden questions" is an operator's to-do; "we did not read
	// the runs in this pass" is a caller's bug. Same status, different owner, so the
	// sentences must differ.
	if never.Detail == unread.Detail {
		t.Fatalf("the two skips say the same thing: %q", never.Detail)
	}
	if !strings.Contains(unread.Detail, "not read in this pass") {
		t.Fatalf("the unread skip must own its reason, got %q", unread.Detail)
	}
	// The "never run" skip must name its unlock, or it is indistinguishable from the
	// other skips in the row.
	if !strings.Contains(never.Detail, "no completed retrieval-only run") {
		t.Fatalf("the never-run skip must say no run exists, got %q", never.Detail)
	}
}

func gateSensitivityRow(t *testing.T, evidence *DocumentGateSensitivityEvidence) DocumentGateCheck {
	t.Helper()
	report := DocumentGateFromEvidence(DocumentGateEvidence{Sensitivity: evidence})
	check, ok := report.Check(DocumentGateSensitivity)
	if !ok {
		t.Fatal("the report has no sensitivity row")
	}
	return check
}

// A dataset that is already classified restricted/confidential has a consequence at
// answer time (its citations are redacted). Publishing into it automatically would be
// the one reader that ignores the classification, so the row asks for a person.
func TestAClassifiedDatasetAsksForAPersonBeforeItGrows(t *testing.T) {
	check := gateSensitivityRow(t, &DocumentGateSensitivityEvidence{Level: "confidential", Sensitive: true})
	if check.Status != DocumentGateAdvisory {
		t.Fatalf("status = %q, want advisory: %s", check.Status, check.Detail)
	}
	if check.Reason != "" {
		// The advisory maps to `needs_review` in the verdict, and that reason is the one
		// an approval may drop. A second reason here would produce a row whose reason
		// cannot be overridden by the click it is asking for.
		t.Fatalf("an advisory must not carry a refusal reason, got %q", check.Reason)
	}
	if !strings.Contains(check.Detail, "confidential") {
		t.Fatalf("the detail must name the level it consulted, got %q", check.Detail)
	}
}

func TestAnUnclassifiedDatasetDoesNotClaimTheRowPassed(t *testing.T) {
	for name, level := range map[string]string{"unclassified": "", "internal": "internal"} {
		check := gateSensitivityRow(t, &DocumentGateSensitivityEvidence{Level: level})
		if check.Status != DocumentGateSkipped {
			t.Fatalf("%s: status = %q, want skipped — the redaction half of this row has no rule set in this build", name, check.Status)
		}
		if !strings.Contains(check.Detail, "rule set") {
			t.Fatalf("%s: the skip must name what would unblock it, got %q", name, check.Detail)
		}
	}
	unread := gateSensitivityRow(t, nil)
	if unread.Status != DocumentGateSkipped || !strings.Contains(unread.Detail, "not read in this pass") {
		t.Fatalf("an unread classification must say so, got %+v", unread)
	}
}

// The report is the same shape whatever evidence arrives: adding two measurable rows
// must not change the number of rows, and the closed set stays the source of truth.
func TestTheTwoNewRowsStillFillTheSameTwelveSlots(t *testing.T) {
	report := DocumentGateFromEvidence(DocumentGateEvidence{})
	if len(report.Checks) != len(DocumentGateChecks()) {
		t.Fatalf("report has %d rows, the closed set has %d", len(report.Checks), len(DocumentGateChecks()))
	}
	for _, key := range []string{DocumentGateRetrievalRegress, DocumentGateSensitivity} {
		check, ok := report.Check(key)
		if !ok || check.Status != DocumentGateSkipped {
			t.Fatalf("with no evidence %s must be skipped, got %+v", key, check)
		}
	}
}

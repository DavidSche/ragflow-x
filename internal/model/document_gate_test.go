package model

// ScenarioID: SC-306-P1C
//
// doc/306 §8.4: the evaluation gate's structural half. Two checks can be answered
// from the chunk snapshot the diff already reads; the rest of §8.4 needs a judge, a
// golden question set or a second engine call and is therefore *not* in the report.
// These tests pin the four ways the report could look right and be wrong:
//
//  1. `skipped` printed as `passed` (the doc/304 E194 shape: 跳过不是通过);
//  2. an unreadable chunk set treated as "no chunks, nothing to worry about";
//  3. an advisory (a human should look) escalated to a refusal, or a refusal
//     downgraded to an advisory that an approval can wave through;
//  4. a blocking check with no reason — an intent row nobody can filter on.

import (
	"strings"
	"testing"
)

func gateDiff(status string, previous, current, empty int) *DocumentDiffSummary {
	return &DocumentDiffSummary{
		Status: status,
		Chunks: DocumentChunkDiff{Previous: previous, Current: current, Empty: empty},
	}
}

func TestParseIntegrityBlocksARevisionWhoseParseProducedNothing(t *testing.T) {
	report := DocumentGateFromDiff(gateDiff(DocumentDiffComputed, 4, 0, 0))
	check, ok := report.Check(DocumentGateParseIntegrity)
	if !ok {
		t.Fatal("the report has no parse_integrity check: the one check §8.4 calls 阻断 is missing")
	}
	if check.Status != DocumentGateBlocking {
		t.Fatalf("status = %q, want blocking", check.Status)
	}
	if check.Reason != PublishBlockedParseIntegrity {
		t.Fatalf("reason = %q, want %q", check.Reason, PublishBlockedParseIntegrity)
	}
	if !strings.Contains(check.Detail, "no chunks") {
		t.Fatalf("the detail must name the evidence, got %q", check.Detail)
	}
}

func TestParseIntegrityBlocksEmptyChunks(t *testing.T) {
	report := DocumentGateFromDiff(gateDiff(DocumentDiffComputed, 4, 5, 2))
	check, _ := report.Check(DocumentGateParseIntegrity)
	if check.Status != DocumentGateBlocking {
		t.Fatalf("status = %q, want blocking: §8.4 says 无空 chunk", check.Status)
	}
	if !strings.Contains(check.Detail, "2 of 5") {
		t.Fatalf("the detail must carry both numbers (how many of how many), got %q", check.Detail)
	}
}

// The dangerous reading of an unreadable engine is "we found nothing, so there is
// nothing wrong". It must block, and it must not be reported as `skipped`: skipped
// says "not measured", while this says "measured and failed".
func TestAnUnreadableChunkSetBlocksInsteadOfSkipping(t *testing.T) {
	summary := &DocumentDiffSummary{Status: DocumentDiffUnavailable, Reason: "provider returned 502"}
	report := DocumentGateFromDiff(summary)
	check, _ := report.Check(DocumentGateParseIntegrity)
	if check.Status != DocumentGateBlocking {
		t.Fatalf("status = %q, want blocking", check.Status)
	}
	if !strings.Contains(check.Detail, "provider returned 502") {
		t.Fatalf("the detail must repeat the failure it is based on, got %q", check.Detail)
	}
	if _, ok := report.Advisory(); ok {
		t.Fatalf("an unavailable diff cannot produce an advisory: %+v", report.Checks)
	}
}

// A draft nobody has asked to publish has no diff. Both checks are `skipped` and
// nothing blocks — the queue lists drafts, and claiming "parse unproven" for a
// revision nobody measured would be a refusal invented by omission.
func TestAMissingDiffIsSkippedAndNeverPassed(t *testing.T) {
	report := DocumentGateFromDiff(nil)
	if _, ok := report.Blocking(); ok {
		t.Fatalf("a missing diff must not block: %+v", report.Checks)
	}
	if _, ok := report.Advisory(); ok {
		t.Fatalf("a missing diff must not advise: %+v", report.Checks)
	}
	for _, check := range report.Checks {
		if check.Status != DocumentGateSkipped {
			t.Fatalf("%s status = %q, want skipped (skipped is not passed)", check.Key, check.Status)
		}
		if check.Detail == "" {
			t.Fatalf("%s is skipped with no reason: indistinguishable from a bug", check.Key)
		}
	}
}

func TestVolumeAnomalyAdvisesOnlyBeyondThreeTimes(t *testing.T) {
	cases := []struct {
		name     string
		previous int
		current  int
		want     string
	}{
		{"growth beyond the factor", 10, 31, DocumentGateAdvisory},
		{"exactly the factor is still growth", 10, 30, DocumentGatePassed},
		{"shrink beyond the factor", 31, 10, DocumentGateAdvisory},
		{"exactly the inverse factor is still shrink", 30, 10, DocumentGatePassed},
		{"ordinary edit", 10, 12, DocumentGatePassed},
	}
	for _, testCase := range cases {
		report := DocumentGateFromDiff(gateDiff(DocumentDiffComputed, testCase.previous, testCase.current, 0))
		check, _ := report.Check(DocumentGateVolumeAnomaly)
		if check.Status != testCase.want {
			t.Fatalf("%s: status = %q, want %q (%s)", testCase.name, check.Status, testCase.want, check.Detail)
		}
	}
	// The advisory must not carry a refusal reason: it is settled by a decision, and
	// a check that named one would let the panel read "how do I unblock this" from
	// the wrong field.
	report := DocumentGateFromDiff(gateDiff(DocumentDiffComputed, 10, 40, 0))
	advisory, ok := report.Advisory()
	if !ok {
		t.Fatal("31 -> 40 chunks should be advisory")
	}
	if advisory.Reason != "" {
		t.Fatalf("an advisory check carries reason %q; only blocking checks record a refusal", advisory.Reason)
	}
}

func TestVolumeAnomalyIsSkippedWhenThereIsNoRatio(t *testing.T) {
	cases := map[string]*DocumentDiffSummary{
		"first revision":          gateDiff(DocumentDiffNoPrevious, 0, 40, 0),
		"previous side was empty": gateDiff(DocumentDiffComputed, 0, 40, 0),
		"unreadable":              {Status: DocumentDiffUnavailable, Reason: "timeout"},
	}
	for name, summary := range cases {
		report := DocumentGateFromDiff(summary)
		check, _ := report.Check(DocumentGateVolumeAnomaly)
		if check.Status != DocumentGateSkipped {
			t.Fatalf("%s: status = %q, want skipped", name, check.Status)
		}
		if check.Detail == "" {
			t.Fatalf("%s: skipped with no reason", name)
		}
	}
}

// A blocking check without a reason would produce an intent row whose
// `blocked_reason` is empty — unfilterable in the queue and unreadable in the audit
// log. This walks the reachable blocking inputs, not the source code.
func TestEveryBlockingCheckNamesAClosedSetReason(t *testing.T) {
	summaries := []*DocumentDiffSummary{
		gateDiff(DocumentDiffComputed, 4, 0, 0),
		gateDiff(DocumentDiffNoPrevious, 0, 0, 0),
		gateDiff(DocumentDiffComputed, 4, 2, 2),
		{Status: DocumentDiffUnavailable, Reason: "boom"},
	}
	blocking := 0
	for _, summary := range summaries {
		report := DocumentGateFromDiff(summary)
		for _, check := range report.Checks {
			if check.Status != DocumentGateBlocking {
				continue
			}
			blocking++
			if check.Reason == "" {
				t.Fatalf("%s blocks with no reason", check.Key)
			}
			found := false
			for _, reason := range PublishBlockedReasons() {
				if reason == check.Reason {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s blocks under %q, which is not in PublishBlockedReasons()", check.Key, check.Reason)
			}
			if PublishBlockedReasonOverridable(check.Reason) {
				t.Fatalf("%s is overridable: an approver cannot fix a parse", check.Key)
			}
		}
	}
	if blocking == 0 {
		t.Fatal("no input in the matrix blocks: this test proves nothing")
	}
}

// The report is a fixed shape: one row per implemented check, in a stable order, so
// the console can render it without inventing a row for a check that never ran.
func TestTheGateReportCoversEveryImplementedCheckExactlyOnce(t *testing.T) {
	report := DocumentGateFromDiff(gateDiff(DocumentDiffComputed, 3, 4, 0))
	if len(report.Checks) != len(DocumentGateChecks()) {
		t.Fatalf("report has %d checks, the closed set has %d", len(report.Checks), len(DocumentGateChecks()))
	}
	for index, key := range DocumentGateChecks() {
		if report.Checks[index].Key != key {
			t.Fatalf("check %d = %q, want %q (report order is the priority order)", index, report.Checks[index].Key, key)
		}
		status := report.Checks[index].Status
		known := false
		for _, candidate := range DocumentGateStatuses() {
			if candidate == status {
				known = true
			}
		}
		if !known {
			t.Fatalf("%s has status %q, which is not in the closed set", key, status)
		}
	}
	if len(DocumentGateStatuses()) != 4 {
		t.Fatalf("status set has %d members; passed/blocking/advisory/skipped are four different answers", len(DocumentGateStatuses()))
	}
}

// Empty chunks are counted where the counts live, so the evidence and the judgement
// cannot disagree. Both diff statuses count them: a first revision with blank
// chunks has blank chunks.
func TestEmptyChunksAreCountedOnTheCurrentSide(t *testing.T) {
	current := []DocumentChunk{
		{ID: "a", Content: "real text"},
		{ID: "b", Content: "   \n\t "},
		{ID: "c", Content: ""},
	}
	if empty := CountEmptyChunks(current); empty != 2 {
		t.Fatalf("CountEmptyChunks = %d, want 2", empty)
	}
	previous := []DocumentChunk{{ID: "a", Content: "real text"}}
	if diff := ComputeDocumentChunkDiff(previous, current); diff.Empty != 2 {
		t.Fatalf("computed diff.Empty = %d, want 2", diff.Empty)
	}
	// The previous side having blank chunks is not what §8.4 asks about: those
	// chunks are not going online.
	if diff := ComputeDocumentChunkDiff(current, previous); diff.Empty != 0 {
		t.Fatalf("diff.Empty counts the previous side: %d", diff.Empty)
	}
}

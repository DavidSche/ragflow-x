package model

// ScenarioID: SC-306-P1C
//
// doc/306 §8.3: the diff is the evidence an approver reads before a revision goes
// online. These tests pin the three substitutions that would make the screen look
// correct while saying something the data does not support:
//
//  1. re-wrapped whitespace reported as a change (the noisiest false positive);
//  2. a rewrite reported as "modified" (understating how much of the document moved);
//  3. "I could not read the old revision" reported as "nothing changed" (the one that
//     makes an unsound approval look safe).

import (
	"strings"
	"testing"
)

func diffChunks(contents ...string) []DocumentChunk {
	chunks := make([]DocumentChunk, 0, len(contents))
	for index, content := range contents {
		chunks = append(chunks, DocumentChunk{ID: string(rune('a' + index)), Content: content})
	}
	return chunks
}

func TestDocumentDiffIgnoresWhitespaceOnlyChanges(t *testing.T) {
	previous := diffChunks("The policy takes effect on January 1.")
	current := diffChunks("  The policy takes\neffect   on January 1.  ")
	diff := ComputeDocumentChunkDiff(previous, current)
	if diff.Unchanged != 1 || diff.Modified != 0 || diff.Added != 0 || diff.Removed != 0 {
		t.Fatalf("a re-wrapped paragraph was reported as a change: %+v", diff)
	}
	if diff.Previous != 1 || diff.Current != 1 {
		t.Fatalf("the denominators must still be the real chunk counts: %+v", diff)
	}
}

func TestDocumentDiffCallsAnEditAModificationWithAPairedSample(t *testing.T) {
	previous := diffChunks("The retention period is thirty days for all customer records.")
	current := diffChunks("The retention period is ninety days for all customer records.")
	diff := ComputeDocumentChunkDiff(previous, current)
	if diff.Modified != 1 || diff.Added != 0 || diff.Removed != 0 {
		t.Fatalf("an edit of one paragraph was not paired: %+v", diff)
	}
	if len(diff.ModifiedSamples) != 1 {
		t.Fatalf("a modification must carry one excerpt: %+v", diff)
	}
	sample := diff.ModifiedSamples[0]
	if sample.ChunkID == "" || sample.PreviousChunkID == "" {
		t.Fatalf("a paired sample must name both sides, otherwise the reader cannot check it: %+v", sample)
	}
	if sample.Similarity < DocumentDiffSimilarityFloor || sample.Similarity > 1 {
		t.Fatalf("similarity %v is not evidence of a pairing", sample.Similarity)
	}
}

func TestDocumentDiffDoesNotPairAReplacementParagraph(t *testing.T) {
	previous := diffChunks("Retention is thirty days for customer records.")
	current := diffChunks("Access requests must be approved by the data owner within two business days.")
	diff := ComputeDocumentChunkDiff(previous, current)
	if diff.Modified != 0 {
		t.Fatalf("unrelated paragraphs were called the same chunk edited: %+v", diff)
	}
	if diff.Added != 1 || diff.Removed != 1 {
		t.Fatalf("an unrelated replacement must read as one removal plus one addition: %+v", diff)
	}
}

func TestDocumentDiffCountsDuplicateChunksAsAMultiset(t *testing.T) {
	previous := diffChunks("Footer: internal use only.", "Footer: internal use only.", "Body one.")
	current := diffChunks("Footer: internal use only.", "Body one.")
	diff := ComputeDocumentChunkDiff(previous, current)
	if diff.Unchanged != 2 || diff.Removed != 1 || diff.Added != 0 {
		t.Fatalf("duplicate chunk handling lost the multiset: %+v", diff)
	}
}

func TestDocumentDiffBoundsSamplesButNeverCounts(t *testing.T) {
	previous := diffChunks()
	current := diffChunks()
	for index := 0; index < 10; index++ {
		previous = append(previous, DocumentChunk{ID: "old-" + string(rune('a'+index)), Content: "Old paragraph number " + string(rune('a'+index)) + " about retention."})
		current = append(current, DocumentChunk{ID: "new-" + string(rune('a'+index)), Content: "New paragraph number " + string(rune('a'+index)) + " about access."})
	}
	diff := ComputeDocumentChunkDiff(previous, current)
	if diff.Added != 10 || diff.Removed != 10 {
		t.Fatalf("counts must be complete: %+v", diff)
	}
	if len(diff.AddedSamples) != documentDiffSampleLimit || len(diff.RemovedSamples) != documentDiffSampleLimit {
		t.Fatalf("samples must be bounded to %d: %+v", documentDiffSampleLimit, diff)
	}
	if !diff.SamplesTruncated {
		t.Fatalf("a truncated sample list must say so: %+v", diff)
	}
}

func TestDocumentDiffExcerptIsBounded(t *testing.T) {
	long := strings.Repeat("retention ", 200)
	diff := ComputeDocumentChunkDiff(diffChunks(), diffChunks(long))
	if len(diff.AddedSamples) != 1 {
		t.Fatalf("expected one added sample: %+v", diff)
	}
	excerpt := diff.AddedSamples[0].Excerpt
	if len([]rune(excerpt)) > DocumentDiffExcerptRunes+1 {
		t.Fatalf("excerpt of %d runes is not bounded", len([]rune(excerpt)))
	}
}

func TestDocumentDiffSummaryDistinguishesMissingFromUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		nilOut bool
	}{
		{"never computed", "", true},
		{"blank column", "   \n", true},
		{"no previous", `{"status":"no_previous"}`, false},
		{"unavailable", `{"status":"unavailable","reason":"engine said 502"}`, false},
		{"no changes", `{"status":"computed","chunks":{"previous":3,"current":3,"unchanged":3}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summary, err := ParseDocumentDiffSummary(tc.raw)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if tc.nilOut != (summary == nil) {
				t.Fatalf("nil = %t, want %t", summary == nil, tc.nilOut)
			}
		})
	}
}

func TestDocumentDiffUsableRequiresTheRevisionItWillBeShownBeside(t *testing.T) {
	previous := &DocumentDiffSummary{Status: DocumentDiffComputed, NewVersionID: "version-1"}
	if !previous.DocumentDiffUsable("version-1") {
		t.Fatal("a computed diff about this revision must be usable")
	}
	if previous.DocumentDiffUsable("version-2") {
		// Stored evidence about a different revision is the exact shape of a stale
		// summary: the row was refused against content that has since been replaced.
		t.Fatal("a diff about another revision must not be usable")
	}
	for _, status := range []string{DocumentDiffUnavailable, "", "whatever"} {
		summary := &DocumentDiffSummary{Status: status, NewVersionID: "version-1"}
		if summary.DocumentDiffUsable("version-1") {
			t.Fatalf("status %q must not be usable for a decision", status)
		}
	}
	if (&DocumentDiffSummary{Status: DocumentDiffNoPrevious, NewVersionID: "version-1"}).DocumentDiffUsable("version-1") != true {
		t.Fatal("the first revision of a document has nothing to compare and must be approvable")
	}
}

func TestDocumentDiffStatusesAreTheThreeHonestAnswers(t *testing.T) {
	for _, status := range DocumentDiffStatuses() {
		switch status {
		case DocumentDiffComputed, DocumentDiffNoPrevious, DocumentDiffUnavailable:
		default:
			t.Fatalf("unexpected diff status %q", status)
		}
	}
	if len(DocumentDiffStatuses()) != 3 {
		t.Fatalf("a fourth status was added without a reader that understands it: %v", DocumentDiffStatuses())
	}
}

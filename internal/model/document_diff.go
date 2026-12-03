package model

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"
)

// P1c slice 1: the diff as evidence (doc/306 §8.3).
//
// The document is explicit that the diff is not decoration: "diff 结果持久化，作为
// 发布审批与事后审计的证据". So this file produces a value that can be stored on
// the revision (`rgx_document_version.diff_summary_json`) and read back later, and
// every field below answers a question an approver will actually ask.
//
// What it deliberately does NOT do:
//
//   - It does not claim an embedding-only change. The engine does not expose
//     vectors through the chunk API, so "content 相同但 embedding 变了" is
//     unknowable here; a summary that reported it would be reporting a field it
//     never read.
//   - It does not treat "I could not read the old revision" as "nothing changed".
//     That is the single most dangerous substitution in a review UI: an empty diff
//     reads as "safe to approve". Unreadable input is `unavailable`, and the
//     approval path refuses to proceed on it.
//   - It does not report partial counts. A chunk listing that stopped early would
//     make every unread chunk look deleted; `Partial` therefore forces
//     `unavailable` instead of publishing a wrong `removed` count.

// Diff statuses. These are the only three honest answers: we compared two
// complete chunk sets, there was nothing to compare against, or we could not
// obtain one of them.
const (
	DocumentDiffComputed    = "computed"
	DocumentDiffNoPrevious  = "no_previous"
	DocumentDiffUnavailable = "unavailable"
)

// DocumentDiffStatuses is the closed set the read path may emit.
func DocumentDiffStatuses() []string {
	return []string{DocumentDiffComputed, DocumentDiffNoPrevious, DocumentDiffUnavailable}
}

// Chunk classifications. `unchanged` is in the set on purpose: a summary that only
// counted changes could not distinguish "1 of 1 chunks changed" from "1 of 900".
const (
	DocumentDiffAdded     = "added"
	DocumentDiffRemoved   = "removed"
	DocumentDiffModified  = "modified"
	DocumentDiffUnchanged = "unchanged"
)

// DocumentDiffSimilarities is the floor at which two chunks are called the same
// chunk, edited. Below it the pair is reported as one removal plus one addition,
// which is what the data supports: a total rewrite is not a modification of a
// paragraph, and pairing them would understate how much of the document moved.
const DocumentDiffSimilarityFloor = 0.6

// documentDiffSampleLimit bounds the excerpts stored with the summary. Counts are
// never truncated (they are the denominator the panel shows); excerpts are a
// reading aid, and a 900-chunk rewrite must not turn one revision row into a
// megabyte of text.
const documentDiffSampleLimit = 3

// DocumentDiffExcerptRunes bounds one excerpt. Long enough to recognize the
// paragraph, short enough that three of them stay readable in a queue row.
const DocumentDiffExcerptRunes = 200

// DocumentChunk is the part of an engine chunk a diff needs. Keeping it a small
// value type (instead of taking `ragflow.Chunk`) is what lets the alignment rules
// be tested without a client, an engine or a database.
type DocumentChunk struct {
	ID      string
	Content string
}

// DocumentDiffSample is one excerpt that supports a count.
type DocumentDiffSample struct {
	ChunkID         string `json:"chunk_id,omitempty"`
	PreviousChunkID string `json:"previous_chunk_id,omitempty"`
	Excerpt         string `json:"excerpt"`
	// Similarity is set only for `modified`: it is the evidence that lets a reader
	// disagree with the classification.
	Similarity float64 `json:"similarity,omitempty"`
}

// DocumentChunkDiff is the chunk layer of the diff.
type DocumentChunkDiff struct {
	Previous  int `json:"previous"`
	Current   int `json:"current"`
	Added     int `json:"added"`
	Removed   int `json:"removed"`
	Modified  int `json:"modified"`
	Unchanged int `json:"unchanged"`
	// Empty counts current-side chunks whose text is empty after normalization
	// (doc/306 §8.4 「无空 chunk」). It is counted here rather than in the gate so
	// the stored evidence and the judgement about it cannot disagree, and it is
	// counted on *both* diff statuses: a first revision with three blank chunks has
	// three blank chunks whether or not there was an earlier revision.
	Empty int `json:"empty"`

	AddedSamples     []DocumentDiffSample `json:"added_samples,omitempty"`
	RemovedSamples   []DocumentDiffSample `json:"removed_samples,omitempty"`
	ModifiedSamples  []DocumentDiffSample `json:"modified_samples,omitempty"`
	SamplesTruncated bool                 `json:"samples_truncated,omitempty"`
}

// DocumentDiffSummary is what gets stored on the revision and shown beside the
// approve button.
//
// `PreviousVersionID`/`NewVersionID` are not decoration: they are how the approval
// path proves the stored diff is about *the revision being approved* and not about
// an earlier request that was refused and later retried against different content.
// A diff without that pair is unusable evidence, which is why `ParseDocumentDiffSummary`
// accepts it but `DocumentDiffCoversVersion` does not.
type DocumentDiffSummary struct {
	Status            string            `json:"status"`
	Reason            string            `json:"reason,omitempty"`
	PreviousVersionID string            `json:"previous_version_id,omitempty"`
	PreviousVersion   int64             `json:"previous_version,omitempty"`
	NewVersionID      string            `json:"new_version_id,omitempty"`
	NewVersion        int64             `json:"new_version,omitempty"`
	Chunks            DocumentChunkDiff `json:"chunks"`
	ComputedAt        string            `json:"computed_at,omitempty"`
}

// ParseDocumentDiffSummary reads a stored summary. An empty column is `nil`, not
// an empty struct: a release that never computed a diff must be distinguishable
// from one that computed "no changes", and both are distinguishable from
// `unavailable`.
func ParseDocumentDiffSummary(raw string) (*DocumentDiffSummary, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var summary DocumentDiffSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}

// DocumentDiffCoversVersion reports whether the summary is about this exact new
// revision. It does not judge freshness of the content — only identity, because
// identity is the one thing the stored JSON can prove on its own.
func (d *DocumentDiffSummary) DocumentDiffCoversVersion(versionID string) bool {
	if d == nil || versionID == "" {
		return false
	}
	return d.NewVersionID == versionID
}

// DocumentDiffUsable reports whether an approver may act on this summary: it must
// be about the revision in hand, and it must be one of the two statuses that say
// "the chunk sets were either compared or genuinely absent".
func (d *DocumentDiffSummary) DocumentDiffUsable(versionID string) bool {
	if d == nil || !d.DocumentDiffCoversVersion(versionID) {
		return false
	}
	return d.Status == DocumentDiffComputed || d.Status == DocumentDiffNoPrevious
}

// NormalizeChunkContent collapses every run of whitespace to one space. Doc/306
// §8.3 requires the default view to ignore pure formatting, and a re-parse that
// re-wraps a paragraph at a different column is the most common false positive
// there is. Leading/trailing whitespace goes too: it is never a substantive edit.
func NormalizeChunkContent(content string) string {
	return strings.Join(strings.Fields(content), " ")
}

// CountEmptyChunks counts chunks whose text is empty after normalization. A chunk
// of pure whitespace is empty for the same reason a whitespace-only edit is not an
// edit: the reader cannot tell the difference, so neither can the gate.
func CountEmptyChunks(chunks []DocumentChunk) int {
	empty := 0
	for _, chunk := range chunks {
		if NormalizeChunkContent(chunk.Content) == "" {
			empty++
		}
	}
	return empty
}

// ComputeDocumentChunkDiff aligns two *complete* chunk sets.
//
// Alignment order follows doc/306 §8.3 as far as chunk data allows: exact content
// equality first (normalized), similarity only for what is left. There is no
// stable-ID step because RAGFlow regenerates chunk ids when a document is
// re-parsed — an id match across revisions of the same logical document is a
// coincidence, not an identity, and pairing on it would invent continuity.
func ComputeDocumentChunkDiff(previous, current []DocumentChunk) DocumentChunkDiff {
	diff := DocumentChunkDiff{Previous: len(previous), Current: len(current), Empty: CountEmptyChunks(current)}
	if len(previous) == 0 && len(current) == 0 {
		return diff
	}

	// Exact matches, as a multiset: two identical chunks on both sides are two
	// unchanged chunks, not one match and one phantom add/remove pair.
	previousByKey := make(map[string][]int, len(previous))
	for index, chunk := range previous {
		key := NormalizeChunkContent(chunk.Content)
		previousByKey[key] = append(previousByKey[key], index)
	}
	matchedPrevious := make([]bool, len(previous))
	currentMatched := make([]bool, len(current))
	previousKeys := make([]string, len(previous))
	for index, chunk := range previous {
		previousKeys[index] = NormalizeChunkContent(chunk.Content)
	}
	currentKeys := make([]string, len(current))
	for index, chunk := range current {
		currentKeys[index] = NormalizeChunkContent(chunk.Content)
	}
	for currentIndex, key := range currentKeys {
		bucket := previousByKey[key]
		if len(bucket) == 0 {
			continue
		}
		previousIndex := bucket[0]
		previousByKey[key] = bucket[1:]
		matchedPrevious[previousIndex] = true
		currentMatched[currentIndex] = true
		diff.Unchanged++
	}

	// Similarity pairing for the leftovers. Greedy over the best pair, not
	// first-come: a chunk whose closest neighbour is taken should still be compared
	// with its second-closest, otherwise document order decides the classification.
	type candidate struct {
		currentIndex  int
		previousIndex int
		similarity    float64
	}
	candidates := make([]candidate, 0)
	previousTokens := make([]map[string]struct{}, len(previous))
	for index := range previous {
		if matchedPrevious[index] {
			continue
		}
		tokens := chunkTokens(previousKeys[index])
		if len(tokens) == 0 {
			continue
		}
		previousTokens[index] = tokens
	}
	for currentIndex, key := range currentKeys {
		if currentMatched[currentIndex] {
			continue
		}
		tokens := chunkTokens(key)
		if len(tokens) == 0 {
			continue
		}
		for previousIndex := range previousTokens {
			if previousTokens[previousIndex] == nil {
				continue
			}
			similarity := tokenSetSimilarity(previousTokens[previousIndex], tokens)
			if similarity >= DocumentDiffSimilarityFloor {
				candidates = append(candidates, candidate{currentIndex, previousIndex, similarity})
			}
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].similarity != candidates[j].similarity {
			return candidates[i].similarity > candidates[j].similarity
		}
		if candidates[i].previousIndex != candidates[j].previousIndex {
			return candidates[i].previousIndex < candidates[j].previousIndex
		}
		return candidates[i].currentIndex < candidates[j].currentIndex
	})
	for _, pair := range candidates {
		if matchedPrevious[pair.previousIndex] || currentMatched[pair.currentIndex] {
			continue
		}
		matchedPrevious[pair.previousIndex] = true
		currentMatched[pair.currentIndex] = true
		diff.Modified++
		if len(diff.ModifiedSamples) < documentDiffSampleLimit {
			diff.ModifiedSamples = append(diff.ModifiedSamples, DocumentDiffSample{
				ChunkID:         current[pair.currentIndex].ID,
				PreviousChunkID: previous[pair.previousIndex].ID,
				Excerpt:         excerpt(current[pair.currentIndex].Content),
				Similarity:      roundSimilarity(pair.similarity),
			})
		} else {
			diff.SamplesTruncated = true
		}
	}

	for index := range previous {
		if matchedPrevious[index] {
			continue
		}
		diff.Removed++
		if len(diff.RemovedSamples) < documentDiffSampleLimit {
			diff.RemovedSamples = append(diff.RemovedSamples, DocumentDiffSample{
				ChunkID: previous[index].ID, Excerpt: excerpt(previous[index].Content),
			})
		} else {
			diff.SamplesTruncated = true
		}
	}
	for index := range current {
		if currentMatched[index] {
			continue
		}
		diff.Added++
		if len(diff.AddedSamples) < documentDiffSampleLimit {
			diff.AddedSamples = append(diff.AddedSamples, DocumentDiffSample{
				ChunkID: current[index].ID, Excerpt: excerpt(current[index].Content),
			})
		} else {
			diff.SamplesTruncated = true
		}
	}
	return diff
}

// chunkTokens is the identity signal for "same paragraph, edited": the set of
// words. Sets, not sequences, so a moved sentence inside a chunk does not read as
// a different chunk; words, not characters, so a typo does not outweigh a rewrite.
func chunkTokens(content string) map[string]struct{} {
	fields := strings.Fields(strings.ToLower(content))
	if len(fields) == 0 {
		return nil
	}
	tokens := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		tokens[field] = struct{}{}
	}
	return tokens
}

// tokenSetSimilarity is Jaccard. It is deliberately a cheap, explainable number:
// the stored sample carries it so a reader can see why two paragraphs were called
// the same one edited.
func tokenSetSimilarity(left, right map[string]struct{}) float64 {
	if len(left) == 0 || len(right) == 0 {
		return 0
	}
	intersection := 0
	for token := range left {
		if _, ok := right[token]; ok {
			intersection++
		}
	}
	union := len(left) + len(right) - intersection
	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

func roundSimilarity(value float64) float64 {
	return float64(int(value*100+0.5)) / 100
}

func excerpt(content string) string {
	normalized := NormalizeChunkContent(content)
	if utf8.RuneCountInString(normalized) <= DocumentDiffExcerptRunes {
		return normalized
	}
	runes := []rune(normalized)
	return string(runes[:DocumentDiffExcerptRunes]) + "…"
}

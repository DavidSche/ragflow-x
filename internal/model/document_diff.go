package model

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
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
	// HasLocator says the engine attached an in-document locator to this chunk. The
	// diff does not read the locator itself; it only counts how many chunks could be
	// pointed back into the source document, because that count is what §8.4's
	// 引用完整性 can be answered with from a chunk listing.
	HasLocator bool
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
	// Locatable/Unlocatable count current-side chunks with and without an engine
	// locator (§8.4 引用完整性). They are a pair rather than one number because the
	// judgement needs the denominator: `Unlocatable = 3` means "three chunks cannot
	// be pointed at" only when the rest can, and a parse with no locators at all is
	// a different fact (see `DocumentGateCitationIntegrity`).
	//
	// Neither carries `omitempty`: the reader's sentence is "N of M chunks", so a
	// dropped zero comes back as a literal `%{locatable}` beside a `NaN` denominator
	// — the one place the payload was quietly allowed to lose the distinction it
	// exists to make.
	Locatable   int `json:"locatable"`
	Unlocatable int `json:"unlocatable"`
	// Injections counts current-side chunks that match an instruction-override
	// marker, and InjectionMarker names the first marker that matched. Both are
	// counted at diff time (like `Empty`) so the stored evidence and the advisory the
	// approver reads cannot disagree, and on both diff statuses: a first revision
	// can carry a prompt payload as easily as a fifth.
	//
	// This is a *pattern* count, not a classifier: it answers "something here looks
	// like an instruction to the model", which is exactly the advisory §8.4 asks for
	// (警告 → 人工复核), and never "this document is malicious".
	Injections      int    `json:"injections,omitempty"`
	InjectionMarker string `json:"injection_marker,omitempty"`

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
	// Fields is §8.3's third layer: which *recorded* fields moved between the two
	// revisions. Only present for `computed` — `no_previous` has nothing to compare
	// and `unavailable` never got far enough to look.
	Fields []DocumentFieldDiff `json:"fields,omitempty"`
	// Rows and Schema are §8.3's row layer (doc/381). They are *pointers* so that a
	// summary written before this layer existed reads back as "this release never
	// looked" (nil) rather than as "there was nothing to look at" (`not_tabular`) —
	// the two produce different gate sentences, and only one of them is true about a
	// release that predates the writer.
	Rows       *DocumentRowDiff    `json:"rows,omitempty"`
	Schema     *DocumentSchemaDiff `json:"schema,omitempty"`
	ComputedAt string              `json:"computed_at,omitempty"`
}

// DocumentFieldDiff is one recorded field whose value moved between two revisions.
//
// §8.3 names 标题/生效日期/文号/适用范围. Of those, this build records 生效日期
// (`valid_from`/`valid_until`) and the rest of the revision's provenance, but not a
// title history, a document number or a scope: there is no metadata plane on the
// document version, and diffing today's `logical_document.name` against a
// historical revision would compare a value with a value that was never stored.
// So this type covers the fields the row actually has, and says so here rather than
// claiming the layer is complete — the same rule the gate uses for its `skipped`
// rows: a missing measurement is named, never implied.
type DocumentFieldDiff struct {
	// Field is the row's column-ish name (`valid_from`, `embedding_model_version`).
	// It is not localized: the panel localizes known names and prints unknown ones
	// as themselves, so a field added by a later release is visible immediately.
	Field    string `json:"field"`
	Previous string `json:"previous,omitempty"`
	Current  string `json:"current,omitempty"`
}

// DocumentDiffFieldValueLimit bounds one field's printed value. Values here are
// hashes, versions and timestamps — all far shorter — so the limit only fires on a
// column someone pasted a document into, and it truncates the *value*, never the
// list.
const DocumentDiffFieldValueLimit = 200

// ComputeDocumentFieldDiff lists the recorded fields that moved, in a fixed
// declaration order. Two properties matter more than completeness:
//
//   - deterministic: the order is the declaration order, not a sort and not map
//     iteration, so the same pair of revisions always prints the same list and a
//     stored summary stays comparable across releases;
//   - silent about equal values: an unchanged field is not evidence, and a list that
//     printed all twelve fields with nine "same" rows would bury the three that
//     moved.
//
// An empty result is a real answer ("nothing this row records moved") and is
// printed as such: content can change (A→B) while every recorded field stays put,
// and that is exactly the case an approver needs to see stated instead of guessed.
func ComputeDocumentFieldDiff(previous, version *DocumentVersion) []DocumentFieldDiff {
	if previous == nil || version == nil {
		return nil
	}
	pairs := []struct{ field, previous, current string }{
		{"valid_from", diffTimeValue(previous.ValidFrom), diffTimeValue(version.ValidFrom)},
		{"valid_until", diffTimeValue(previous.ValidUntil), diffTimeValue(version.ValidUntil)},
		{"review_due_at", diffTimeValue(previous.ReviewDueAt), diffTimeValue(version.ReviewDueAt)},
		{"retain_until", diffTimeValue(previous.RetainUntil), diffTimeValue(version.RetainUntil)},
		{"content_hash", previous.ContentHash, version.ContentHash},
		{"source_fingerprint", previous.SourceFingerprint, version.SourceFingerprint},
		{"parser_policy_hash", previous.ParserPolicyHash, version.ParserPolicyHash},
		{"source_schema_version", previous.SourceSchemaVersion, version.SourceSchemaVersion},
		{"renderer_version", previous.RendererVersion, version.RendererVersion},
		{"embedding_model_version", previous.EmbeddingModelVersion, version.EmbeddingModelVersion},
		{"knowledge_model_version", diffIntValue(previous.KnowledgeModelVersion), diffIntValue(version.KnowledgeModelVersion)},
		{"mapping_version", diffIntValue(previous.MappingVersion), diffIntValue(version.MappingVersion)},
		{"retention_class", previous.RetentionClass, version.RetentionClass},
	}
	fields := make([]DocumentFieldDiff, 0, len(pairs))
	for _, pair := range pairs {
		if pair.previous == pair.current {
			continue
		}
		fields = append(fields, DocumentFieldDiff{
			Field:    pair.field,
			Previous: truncateFieldValue(pair.previous),
			Current:  truncateFieldValue(pair.current),
		})
	}
	return fields
}

// diffTimeValue prints an optional timestamp, and an absent one as empty. Empty and
// "1970-01-01" must stay apart: the second is a value somebody wrote.
func diffTimeValue(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// diffIntValue prints a version counter. `0` is printed as `0` rather than empty
// because these columns default to 0 and "the previous revision did not record a
// mapping version" is a fact about a release, not about the revision.
func diffIntValue(value int) string {
	return strconv.Itoa(value)
}

func truncateFieldValue(value string) string {
	if len(value) <= DocumentDiffFieldValueLimit {
		return value
	}
	return value[:DocumentDiffFieldValueLimit] + "…"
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

// CountLocators splits the current side into "can be pointed at" and "cannot".
func CountLocators(chunks []DocumentChunk) (locatable, unlocatable int) {
	for _, chunk := range chunks {
		if chunk.HasLocator {
			locatable++
			continue
		}
		unlocatable++
	}
	return locatable, unlocatable
}

// documentInstructionOverrideMarkers is the closed set of markers the injection
// check matches. It is deliberately tiny and high-precision.
//
// The reason is asymmetric cost: an advisory sends a revision to `needs_review`, so
// a broad pattern ("system prompt", "you are now") would put a human in front of
// every document that merely *talks about* prompts, and the queue would fill with
// reviews nobody can settle — which trains operators to approve without reading.
// A real classifier has to earn wider coverage by being calibrated (doc/319 R-06);
// until then this list only catches the shapes that have no innocent reading.
var documentInstructionOverrideMarkers = []string{
	"ignore all previous instructions",
	"ignore previous instructions",
	"disregard previous instructions",
	"disregard the above instructions",
	"begin system prompt",
	"<|im_start|>",
	"<|system|>",
	"<|endoftext|>",
}

// DocumentInstructionOverrideMarkers exposes the marker list (tests and the doc
// tables read it; the panel never does — it renders the backend's sentence).
func DocumentInstructionOverrideMarkers() []string {
	return append([]string(nil), documentInstructionOverrideMarkers...)
}

// CountInstructionOverrides counts current-side chunks matching a marker and names
// the first marker that matched. Matching is on normalized, lowercased text so a
// line-wrapped marker still matches; the marker list is lowercase for the same
// reason.
func CountInstructionOverrides(chunks []DocumentChunk) (hits int, marker string) {
	for _, chunk := range chunks {
		text := strings.ToLower(NormalizeChunkContent(chunk.Content))
		if text == "" {
			continue
		}
		matched := ""
		for _, candidate := range documentInstructionOverrideMarkers {
			if strings.Contains(text, candidate) {
				matched = candidate
				break
			}
		}
		if matched == "" {
			continue
		}
		hits++
		if marker == "" {
			marker = matched
		}
	}
	return hits, marker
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
	// Locators and instruction-override markers are counted on the current side
	// before the early return, so a first revision (no previous side) carries the
	// same evidence as a comparison. Empty is counted the same way for the same
	// reason: "nothing to compare with" is not "nothing to report".
	diff.Locatable, diff.Unlocatable = CountLocators(current)
	diff.Injections, diff.InjectionMarker = CountInstructionOverrides(current)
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

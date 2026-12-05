package model

import (
	"fmt"
	"strings"
	"time"
)

// P1c slice 2 + slice 3: the evaluation gate (doc/306 §8.4).
//
// §8.4 lists twelve checks. Slice 2 implemented the two the chunk snapshot could
// already prove (parse integrity, volume anomaly) and deliberately left the other
// ten *absent* from the report, on the grounds that a report printing twelve green
// rows while measuring two would be worse than no report at all.
//
// Slice 3 keeps that discipline and finishes the accounting: all twelve checks are
// now in the report, and every one that this build cannot measure says so in its
// own row (`skipped`, with the reason and with what would unblock it). The change
// is not cosmetic. "Absent" and "we did not measure this" are different facts, and
// only the second one can be acted on: an approver who sees `vector_integrity:
// skipped — the engine's chunk listing carries no vectors` knows exactly which
// question is unanswered and why, while an approver who sees nothing at all has to
// assume the list is complete.
//
// Four more checks became measurable because the evidence they need is already
// read for the diff or for the publication verdict:
//
//	citation_integrity   does every current chunk carry an engine locator (§8.4 引用完整性)
//	prompt_injection     does any chunk contain an instruction-override marker (§8.4 提示注入)
//	acl_integrity        can anyone be proven to read this revision (§8.4 ACL 完整性)
//	parse_integrity, volume_anomaly (slice 2)
//
// Five checks stay `skipped` because the asset they need does not exist in this
// build — a vector view, a calibration judge, a redaction rule set, a row/schema
// plane, a knowledge-model renderer. Each row names its own blocker, so "we did not
// do this" is a to-do item rather than a silent assumption, and none of them is
// reported as `passed`.
//
// The report is derived, never stored. It is a pure function of the evidence below
// (the stored diff summary plus the ACL verdict the publication gate already
// computed), so it cannot disagree with the evidence the approver is looking at,
// and a release that changes a threshold does not have to rewrite history.

// Gate check statuses. The closed set has four members because three would force
// one of the two collapses this repository keeps refusing:
//
//	blocking  the revision must not go online until the work is done
//	advisory  publishable, but a human should confirm first (maps to needs_review)
//	passed    measured, and the measurement cleared the bar
//	skipped   not measured, for a named reason — never a pass (doc/304 E194)
const (
	DocumentGatePassed   = "passed"
	DocumentGateBlocking = "blocking"
	DocumentGateAdvisory = "advisory"
	DocumentGateSkipped  = "skipped"
)

// DocumentGateStatuses is the closed set the read path may emit.
func DocumentGateStatuses() []string {
	return []string{DocumentGatePassed, DocumentGateBlocking, DocumentGateAdvisory, DocumentGateSkipped}
}

// Gate "who unblocks this" values. `doc/380` made every skipped row say what would
// unblock it in a sentence; a sentence is readable by a person and invisible to a
// screen. The panel's headline has to answer "9 of 12 measured" with the reason the
// three are missing, and the three reasons are not the same kind of thing:
//
//	build    nothing in this build reads that evidence (no vector view, no calibrated
//	         judge, no rule set, no knowledge-model renderer, no row plane for this
//	         format). Unblocked by a release, not by anything a user does.
//	dataset  this dataset has not produced the evidence yet (no completed run, only one
//	         run, an eval set that changed, an unclassified dataset, a first revision).
//	         Unblocked by data arriving, which is somebody's next action.
//	pass     this caller did not read that evidence. Nobody outside the process can act
//	         on it, and the queue never emits it: the queue loads the whole bundle.
//
// Three, not one: folding `dataset` into `build` would tell an operator to wait for a
// release when the next move is theirs, and folding `pass` into either would let a
// missing read look like a missing feature.
const (
	DocumentGateWaitBuild   = "build"
	DocumentGateWaitDataset = "dataset"
	DocumentGateWaitPass    = "pass"
)

// DocumentGateWaits is the closed set, in the order an operator can act on it.
func DocumentGateWaits() []string {
	return []string{DocumentGateWaitDataset, DocumentGateWaitBuild, DocumentGateWaitPass}
}

// IsDocumentGateWait reports whether waitOn is one of the three, and it is derived
// from DocumentGateWaits rather than repeating the words: a fourth blocker added
// above must be filterable the same day, and a typo here must not become a filter
// value that matches nothing and therefore answers "no rows" (doc/386).
func IsDocumentGateWait(waitOn string) bool {
	for _, candidate := range DocumentGateWaits() {
		if candidate == waitOn {
			return true
		}
	}
	return false
}

// DocumentGateWaitCount is one line of a report's wait summary: how many of its
// skipped rows are waiting on the same thing.
//
// The count exists on the server for one reason: the filter "only show me rows I can
// unblock today" has to run where paging runs. Filtering in the panel would filter
// the loaded page — the operator would see the three unblockable rows of a fifty-row
// page and be told the queue has three. The panel keeps its own breakdown for the
// approval response, and the two are pinned to the same words and the same order so a
// disagreement is a test failure rather than a screen that adds up to eleven.
type DocumentGateWaitCount struct {
	WaitOn string `json:"wait_on"`
	Count  int    `json:"count"`
}

// Gate check keys. A key, not a sentence, so the console can localize the check
// and the audit row can be filtered; the sentence lives in `Detail`.
const (
	DocumentGateParseIntegrity     = "parse_integrity"
	DocumentGateVectorIntegrity    = "vector_integrity"
	DocumentGateRetrievalRegress   = "retrieval_regression"
	DocumentGateAnswerRegress      = "answer_regression"
	DocumentGateCitationIntegrity  = "citation_integrity"
	DocumentGateSensitivity        = "sensitivity"
	DocumentGateACLIntegrity       = "acl_integrity"
	DocumentGatePromptInjection    = "prompt_injection"
	DocumentGateVolumeAnomaly      = "volume_anomaly"
	DocumentGateStructuredInteg    = "structured_integrity"
	DocumentGateSchemaCompat       = "schema_compat"
	DocumentGateKnowledgeModelView = "knowledge_model_preview"
)

// DocumentGateChecks is the closed set of checks, in §8.4 table order.
//
// `Blocking` reports the first blocking check in this order, so the order is the
// priority of the operator's next action — with one caveat that is enforced
// elsewhere: the ACL check is also a verdict of its own (`aclPublicationVerdict`)
// and is evaluated *before* the gate, because an approval may drop exactly one
// reason and "cannot prove who may read this" must never be the one that is
// dropped by a reviewer's yes.
func DocumentGateChecks() []string {
	return []string{
		DocumentGateParseIntegrity,
		DocumentGateVectorIntegrity,
		DocumentGateRetrievalRegress,
		DocumentGateAnswerRegress,
		DocumentGateCitationIntegrity,
		DocumentGateSensitivity,
		DocumentGateACLIntegrity,
		DocumentGatePromptInjection,
		DocumentGateVolumeAnomaly,
		DocumentGateStructuredInteg,
		DocumentGateSchemaCompat,
		DocumentGateKnowledgeModelView,
	}
}

// DocumentGateVolumeFactor is the §8.4 "如 >3×" threshold. Strict: exactly 3× is
// growth, not an anomaly. Chunk counts, not bytes — the chunk API is the only size
// this build can read, and the detail says so instead of implying a byte count it
// never measured.
const DocumentGateVolumeFactor = 3

// DocumentGateRetrievalDropPoints is the §8.4 "命中率下降 > 5%" threshold, in
// percentage points and strict: falling exactly five points is a move, not a
// regression. Points, not a ratio, because the numbers a reviewer compares are two
// percentages of the same denominator (both runs are judged on golden questions with
// expected citations), and a ratio of two rates says "20% worse" for a drop from 10%
// to 8% — a sentence nobody acts on.
const DocumentGateRetrievalDropPoints = 5

// DocumentGateCheck is one check's answer.
type DocumentGateCheck struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	// Detail is the sentence the operator reads. It is required for every status
	// except `passed`, because "skipped" without a reason is indistinguishable from
	// a bug.
	Detail string `json:"detail,omitempty"`
	// WaitOn names who or what would unblock a `skipped` row: one of the
	// `DocumentGateWait*` values, empty for every measured row. It is serialized
	// because the panel answers "9 of 12 measured" with a breakdown, and it is
	// derived from the same call that writes the status (`skipOn`), so a row cannot
	// be skipped without naming its blocker.
	WaitOn string `json:"wait_on,omitempty"`
	// Measured is true only for a check this build actually ran. It is derived from
	// the status (everything but `skipped`), and serialized because the panel groups
	// the two kinds apart: an approver's screen that mixed "3 chunks cannot be
	// pointed at" with "this build has no vector view" would be one wall of rows
	// where the difference is a single word.
	Measured bool `json:"measured"`
	// Reason is the publish refusal this check records when it blocks, i.e. the
	// `blocked_reason` the intent will carry. It is not serialized: the panel already
	// reads `blocked_reason` from the row, and printing the same word twice on one
	// screen is how two spellings of one fact start.
	Reason string `json:"-"`
}

// DocumentGateACLVerdict is the permission half, passed in rather than re-derived.
//
// The rule ("an inherited projection that is not active blocks") lives in one place
// (`aclPublicationVerdict`), and it must stay there: a second implementation inside
// the gate would eventually disagree with the verdict that actually refuses the
// publish, and the report would then tell an approver that the permission is fine
// while the endpoint answers 409. `Read == false` means the caller did not load the
// projections for this pass, which is `skipped` (not asked), never `passed`.
type DocumentGateACLVerdict struct {
	Read    bool
	Blocked bool
	Detail  string
}

// DocumentGateRetrievalRun is one completed retrieval-only run, reduced to the two
// numbers §8.4 compares. It carries no case rows: the check must not be able to
// re-average a denominator the run already fixed.
type DocumentGateRetrievalRun struct {
	ID    string
	Hits  int
	Cases int
	// StartedAt is when the run exercised the corpus. A run that started before the
	// revision existed cannot have retrieved it, whatever its score was.
	StartedAt time.Time
	// EvalSetHash is the golden-question set the run asked. Two runs whose hashes
	// differ answered two different exams, so their hit rates are not two points on
	// one line -- the comparison has no meaning and the row has to say so instead of
	// subtracting them. Empty means "a run written before the hash was recorded": it
	// is not evidence of sameness, but neither is it evidence of change, so the
	// comparison proceeds and this row keeps its old behaviour.
	EvalSetHash string
}

// Rate is the run's hit@k as a fraction in [0,1]. Cases is guaranteed > 0 by the
// caller (a run with no judgeable case is not evidence), so there is no zero-division
// branch: the guard lives where the numbers are counted, not here.
func (r DocumentGateRetrievalRun) Rate() float64 {
	return float64(r.Hits) / float64(r.Cases)
}

// DocumentGateRetrievalEvidence is what §8.4's 检索回归 row needs: two runs over the
// same golden questions, and the revision under judgement so the check can tell
// "nobody has run them since this content arrived" from "nobody has ever run them".
//
// It is evidence passed in, not a query: the gate stays a pure function, and the
// caller that already loads the dataset's trial runs does it once per queue listing.
type DocumentGateRetrievalEvidence struct {
	RevisionCreatedAt time.Time
	Newer             *DocumentGateRetrievalRun
	Older             *DocumentGateRetrievalRun
}

// DocumentGateSensitivityEvidence is the classification half of §8.4's 敏感信息 row:
// what the dataset this revision belongs to is classified as, and whether that
// classification already means "do not ship this automatically".
//
// It is one field pair rather than a rule set because a rule set is the half this
// build does not have; `Level` is printed so the reader can see what was consulted
// instead of trusting a boolean.
type DocumentGateSensitivityEvidence struct {
	Level     string
	Sensitive bool
}

// DocumentGateEvidence is everything the report is derived from. A nil field means
// "the caller could not or did not ask", and each check that needs it answers
// `skipped` with that fact rather than guessing.
type DocumentGateEvidence struct {
	Diff        *DocumentDiffSummary
	ACL         *DocumentGateACLVerdict
	Sensitivity *DocumentGateSensitivityEvidence
	Retrieval   *DocumentGateRetrievalEvidence
}

// DocumentGateReport is the gate's answer for one revision.
type DocumentGateReport struct {
	Checks []DocumentGateCheck `json:"checks"`
}

// Check returns one check's answer.
func (r DocumentGateReport) Check(key string) (DocumentGateCheck, bool) {
	for _, check := range r.Checks {
		if check.Key == key {
			return check, true
		}
	}
	return DocumentGateCheck{}, false
}

// Blocking returns the first blocking check, in report order.
func (r DocumentGateReport) Blocking() (DocumentGateCheck, bool) {
	for _, check := range r.Checks {
		if check.Status == DocumentGateBlocking {
			return check, true
		}
	}
	return DocumentGateCheck{}, false
}

// Advisory returns the first advisory check, in report order.
func (r DocumentGateReport) Advisory() (DocumentGateCheck, bool) {
	for _, check := range r.Checks {
		if check.Status == DocumentGateAdvisory {
			return check, true
		}
	}
	return DocumentGateCheck{}, false
}

// Waits groups this report's skipped rows by who unblocks them, in the closed-set
// order and omitting every blocker with no row — a zero is not a fact anybody needs to
// read, and a list that carries zeros makes "3 waiting" and "3 kinds of waiting" look
// the same. A `wait_on` outside the closed set is dropped for the same reason the panel
// drops it (doc/385 §8): the closed set is the vocabulary, and inventing a fourth label
// from a typo teaches the operator a word no filter accepts.
func (r DocumentGateReport) Waits() []DocumentGateWaitCount {
	waits := make([]DocumentGateWaitCount, 0, len(DocumentGateWaits()))
	for _, waitOn := range DocumentGateWaits() {
		count := 0
		for _, check := range r.Checks {
			if check.Status == DocumentGateSkipped && check.WaitOn == waitOn {
				count++
			}
		}
		if count > 0 {
			waits = append(waits, DocumentGateWaitCount{WaitOn: waitOn, Count: count})
		}
	}
	return waits
}

// WaitsOn answers the filter's question: does any row of this report wait on waitOn?
// A report with no gate at all waits on nothing, which is why the service checks the
// report before asking (an absent report is "not read", not "measured and clean").
func (r DocumentGateReport) WaitsOn(waitOn string) bool {
	for _, check := range r.Checks {
		if check.Status == DocumentGateSkipped && check.WaitOn == waitOn {
			return true
		}
	}
	return false
}

// Measured/Skipped split the report into "we ran it" and "we did not". Both are
// derived so the panel cannot count differently from the rows it renders.
func (r DocumentGateReport) Measured() int {
	count := 0
	for _, check := range r.Checks {
		if check.Measured {
			count++
		}
	}
	return count
}

func (r DocumentGateReport) Skipped() int {
	return len(r.Checks) - r.Measured()
}

// DocumentGateFromDiff derives a report from a diff summary alone. It exists for the
// callers that have no ACL answer in hand (tests, and a read path that only parsed
// the stored column); the production reader uses `DocumentGateFromEvidence`.
func DocumentGateFromDiff(summary *DocumentDiffSummary) DocumentGateReport {
	return DocumentGateFromEvidence(DocumentGateEvidence{Diff: summary})
}

// DocumentGateFromEvidence derives the whole report.
//
// `evidence.Diff == nil` means no diff was ever computed for this revision (a row
// from a release before P1c, or a draft nobody asked to publish). The chunk-based
// checks are `skipped` there, and skipped is not blocking: a queue listing drafts
// must not report "parse unproven" for a revision nobody has measured yet. The one
// place where a missing diff *is* fatal is the approval path, which refuses through
// `DocumentDiffUsable` before this function is reached.
func DocumentGateFromEvidence(evidence DocumentGateEvidence) DocumentGateReport {
	checks := []DocumentGateCheck{
		parseIntegrityCheck(evidence.Diff),
		vectorIntegrityCheck(),
		retrievalRegressionCheck(evidence.Retrieval),
		answerRegressionCheck(),
		citationIntegrityCheck(evidence.Diff),
		sensitivityCheck(evidence.Sensitivity),
		aclIntegrityCheck(evidence.ACL),
		promptInjectionCheck(evidence.Diff),
		volumeAnomalyCheck(evidence.Diff),
		structuredIntegrityCheck(evidence.Diff),
		schemaCompatibilityCheck(evidence.Diff),
		knowledgeModelPreviewCheck(),
	}
	for index := range checks {
		checks[index].Measured = checks[index].Status != DocumentGateSkipped
	}
	return DocumentGateReport{Checks: checks}
}

// skip builds a `skipped` row. Every skipped check must say *what would unblock it*,
// not just that it is absent: "no vector view" is a state of the world, "the chunk
// listing carries no vectors, so a vector view would have to come from the engine"
// is a to-do item. `waitOn` is that same answer as a word the screen can count
// (doc/385).
func skip(key, waitOn, detail string) DocumentGateCheck {
	check := DocumentGateCheck{Key: key}
	return check.skipOn(waitOn, detail)
}

// skipOn is the only writer of the `skipped` status. The status and the blocker are
// set by one call so that "skipped without a blocker" is not a shape the code can
// produce; `TestSkippedHasOneWriter` scans this file for a second one.
func (c *DocumentGateCheck) skipOn(waitOn, detail string) DocumentGateCheck {
	c.Status = DocumentGateSkipped
	c.WaitOn = waitOn
	c.Detail = detail
	return *c
}

func parseIntegrityCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	if summary == nil {
		return skip(DocumentGateParseIntegrity, DocumentGateWaitPass,
			"no diff has been computed for this revision, so its parse has not been inspected")
	}
	check := DocumentGateCheck{Key: DocumentGateParseIntegrity}
	if summary.Status == DocumentDiffUnavailable {
		// Fail closed. `unavailable` means the chunk set could not be read at all,
		// and an unreadable revision is not a revision we can prove parsed — the
		// dangerous reading ("no chunks found, so nothing to worry about") is the
		// one this branch exists to make impossible.
		check.Status = DocumentGateBlocking
		check.Reason = PublishBlockedParseIntegrity
		check.Detail = "the chunk set could not be read, so the parse cannot be verified: " + summary.Reason
		return check
	}
	if summary.Chunks.Current == 0 {
		check.Status = DocumentGateBlocking
		check.Reason = PublishBlockedParseIntegrity
		check.Detail = "the parse produced no chunks: re-parse the revision before publishing"
		return check
	}
	if summary.Chunks.Empty > 0 {
		check.Status = DocumentGateBlocking
		check.Reason = PublishBlockedParseIntegrity
		check.Detail = fmt.Sprintf("%d of %d chunks contain no text: re-parse or fix the parser before publishing",
			summary.Chunks.Empty, summary.Chunks.Current)
		return check
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("%d chunks, none empty", summary.Chunks.Current)
	return check
}

// vectorIntegrityCheck is `skipped`, and the reason is a fact about the engine
// boundary rather than a missing feature on this side: `ragflow.Chunk` carries id,
// text, keywords, questions and availability. There is no embedding and no
// dimension in the listing, so "every chunk has an embedding, and its dimension
// matches the dataset" cannot be proven from here — only asserted by a caller who
// watched the engine write it.
func vectorIntegrityCheck() DocumentGateCheck {
	return skip(DocumentGateVectorIntegrity, DocumentGateWaitBuild,
		"the engine's chunk listing carries neither vectors nor a dimension, so \"every chunk has an embedding\" cannot be proven from this side; it needs an engine-side vector view or a dataset-level embedding census")
}

// retrievalRegressionCheck compares the two most recent completed retrieval-only
// runs over the dataset, once the newer one is known to have started *after* this
// revision was created.
//
// The rule is the repo's usual one applied to a new asset: the numbers have to come
// from the run that fixed them (`DocumentGateRetrievalRun` carries a hit count and a
// denominator, never the case rows), and every way of not knowing is `skipped` with
// its own sentence rather than `passed`. Four of those ways are real:
//
//   - no run at all — the asset exists but nobody has asked;
//   - one run only — a rate needs something to be a rate *against*;
//   - the newest run started before the revision — it retrieved the old corpus, so
//     its score is evidence about the previous revision;
//   - zero judgeable cases — a run whose golden questions carry no expected citation
//     produces `hit_at_k = nil`, and averaging nils would fabricate a 0%.
//
// A drop beyond the threshold is `advisory`, not `blocking`, and the reason is the
// same one `volume_anomaly` uses: a hit rate over a sample of golden questions is a
// measurement, not a proof that the new revision answers worse. The reviewer is shown
// both runs and both rates and decides; an approval can release it through
// `needs_review`. §8.4's column says 阻断（可配）— the configuration this build has is
// "a person confirms", and the honest alternative to that is not a hard block but
// saying `skipped`, which is what a build with no runs does.
func retrievalRegressionCheck(evidence *DocumentGateRetrievalEvidence) DocumentGateCheck {
	if evidence == nil {
		return skip(DocumentGateRetrievalRegress, DocumentGateWaitPass,
			"the dataset's retrieval runs were not read in this pass, so §8.4's \"hit rate fell more than 5 points\" has nothing to compare; the runs are read from rgx_trial_run when the queue or the approval path builds this report")
	}
	if evidence.Newer == nil {
		return skip(DocumentGateRetrievalRegress, DocumentGateWaitDataset,
			"no completed retrieval-only run over this dataset has a judgeable hit rate: either no run covers it, or none of its golden questions names an expected citation. Golden questions live in eval sets and a retrieval run is an explicit act, so run the eval set against this dataset to unblock this row")
	}
	if evidence.Older == nil {
		return skip(DocumentGateRetrievalRegress, DocumentGateWaitDataset,
			fmt.Sprintf("only one completed retrieval-only run covers this dataset (%s, hit@k %.1f%% on %d questions): a rate needs an earlier rate to be compared against. Run the eval set once more to unblock this row",
				evidence.Newer.ID, 100*evidence.Newer.Rate(), evidence.Newer.Cases))
	}
	if evidence.Newer.EvalSetHash != evidence.Older.EvalSetHash {
		return skip(DocumentGateRetrievalRegress, DocumentGateWaitDataset,
			fmt.Sprintf("the two runs answered different eval sets (%s: %s, %s: %s), so their hit rates are two exams rather than two points on one line: re-run the same eval set twice to unblock this row",
				evidence.Older.ID, orUnrecordedHash(evidence.Older.EvalSetHash),
				evidence.Newer.ID, orUnrecordedHash(evidence.Newer.EvalSetHash)))
	}
	if evidence.Newer.StartedAt.Before(evidence.RevisionCreatedAt) {
		return skip(DocumentGateRetrievalRegress, DocumentGateWaitDataset,
			fmt.Sprintf("the most recent run (%s) started at %s, before this revision was created at %s: it retrieved the previous revision, so its hit rate is evidence about that one. Run the eval set again after this revision is parsed to unblock this row",
				evidence.Newer.ID,
				evidence.Newer.StartedAt.UTC().Format(time.RFC3339),
				evidence.RevisionCreatedAt.UTC().Format(time.RFC3339)))
	}
	newer, older := evidence.Newer.Rate(), evidence.Older.Rate()
	// Two runs of the same exam can still have judged different numbers of questions
	// (one run's cases were skipped for lack of an expected citation). The percentages
	// stay comparable as rates, but a reader who assumes "80 of 100" against "72 of
	// 100" is reading one number off the other, so the denominators are printed
	// whenever they differ. Not a reason to skip: a 100-question and a 92-question run
	// over the same golden set still answer "did retrieval get worse".
	denominators := ""
	if evidence.Newer.Cases != evidence.Older.Cases {
		denominators = fmt.Sprintf("; the two runs judged different numbers of questions (%d and %d), so the percentages are over different denominators",
			evidence.Older.Cases, evidence.Newer.Cases)
	}
	drop := 100 * (older - newer)
	check := DocumentGateCheck{Key: DocumentGateRetrievalRegress}
	if retrievalDropExceedsBar(*evidence.Newer, *evidence.Older) {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("hit@k fell %.1f points, from %.1f%% (%s, %d questions) to %.1f%% (%s, %d questions), beyond the %d-point bar: read both runs before publishing%s",
			drop, 100*older, evidence.Older.ID, evidence.Older.Cases,
			100*newer, evidence.Newer.ID, evidence.Newer.Cases,
			DocumentGateRetrievalDropPoints, denominators)
		return check
	}
	// A rate that went *up* is not a drop of -3.2 points: the sentence names the
	// direction, so the number is printed once and signed by the verb.
	moved, points := "rose", -drop
	if drop > 0 {
		moved, points = "fell", drop
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("hit@k %s %.1f points, from %.1f%% (%s, %d questions) to %.1f%% (%s, %d questions), within the %d-point bar%s",
		moved, points,
		100*older, evidence.Older.ID, evidence.Older.Cases,
		100*newer, evidence.Newer.ID, evidence.Newer.Cases,
		DocumentGateRetrievalDropPoints, denominators)
	return check
}

// answerRegressionCheck is `skipped` and stays that way until a *calibrated* judge
// exists (doc/319 R-06: an uncalibrated judge may only advise, and this build has
// none at all). Reporting `passed` from \"no judge ran\" would be the exact
// substitution the status set exists to prevent.
func answerRegressionCheck() DocumentGateCheck {
	return skip(DocumentGateAnswerRegress, DocumentGateWaitBuild,
		"no calibrated answer judge is registered in this build (doc/319 R-06 allows an uncalibrated judge to advise only), so \"the cited facts still hold\" has not been checked")
}

func citationIntegrityCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	if summary == nil {
		return skip(DocumentGateCitationIntegrity, DocumentGateWaitPass,
			"no diff has been computed for this revision, so its chunks have not been inspected")
	}
	if summary.Status == DocumentDiffUnavailable {
		return skip(DocumentGateCitationIntegrity, DocumentGateWaitPass,
			"the chunk set could not be read, so no chunk's locator was inspected")
	}
	check := DocumentGateCheck{Key: DocumentGateCitationIntegrity}
	// A parse where *nothing* carries a locator is a different fact from a parse
	// where some chunks do (a plain-text or markdown parse has no page geometry, and
	// there is nothing to point at because there is nothing to point *into*). The
	// blocking reading of "0 of 900 chunks have positions" would freeze every text
	// source in the corpus, which is why the denominator decides the sentence.
	if summary.Chunks.Locatable == 0 {
		// `build`, not `dataset`: a plain-text or markdown parse has no page geometry
		// and will not grow one, so the missing half is a non-page locator scheme.
		return skip(DocumentGateCitationIntegrity, DocumentGateWaitBuild,
			"this parse carries no locators at all (a plain-text or markdown parse has no page geometry), so there is nothing to point a citation at")
	}
	if summary.Chunks.Unlocatable > 0 {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("%d of %d chunks have no locator while the rest do: a citation of those chunks cannot be shown inside the source document",
			summary.Chunks.Unlocatable, summary.Chunks.Locatable+summary.Chunks.Unlocatable)
		return check
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("all %d chunks carry a locator", summary.Chunks.Locatable)
	return check
}

// retrievalDropExceedsBar is the threshold comparison, in exact integer arithmetic.
//
// The rates are ratios of counts, and the boundary case is the only one anybody
// argues about: `100*(0.80-0.75)` is `5.000000000000004` in float64, which would put a
// drop of exactly five points on the wrong side of a strict five-point bar. Comparing
// cross-multiplied counts has no such edge: `100*(olderHits*newerCases -
// newerHits*olderCases)` against `points*olderCases*newerCases`.
// orUnrecordedHash prints an empty hash as a fact about the row rather than as an
// empty string, because "the run predates hash recording" and "the eval set is
// literally empty" are not the same thing.
func orUnrecordedHash(hash string) string {
	if hash == "" {
		return "eval set hash not recorded"
	}
	return hash
}

func retrievalDropExceedsBar(newer, older DocumentGateRetrievalRun) bool {
	left := 100 * (older.Hits*newer.Cases - newer.Hits*older.Cases)
	right := DocumentGateRetrievalDropPoints * older.Cases * newer.Cases
	return left > right
}

// sensitivityCheck answers the classification half of §8.4's 敏感信息 row — the half
// that has a rule set in this build.
//
// A dataset classified restricted/confidential already has a consequence elsewhere:
// answer delivery redacts the citations of any answer that cites it
// (`citationRedactionReasons`), and the retrieval path pushes the same level down as a
// metadata filter. Publishing new content into such a dataset automatically would be
// the one place that ignores the classification the other two readers honour, so the
// row is `advisory` — a person says yes — rather than a silent pass.
//
// Two things it deliberately does *not* claim:
//
//   - the redaction half (does the content contain something a rule would redact) has
//     no rule set in this build, so a dataset that is not classified says `skipped`
//     with that fact instead of `passed`. A row that passed by having nothing to look
//     with is the substitution the four statuses exist to prevent.
//   - "unclassified" is not treated as "sensitive". Failing closed here would freeze
//     every dataset nobody has classified yet, and the consequence of the cautious
//     reading (an advisory a reviewer clicks through) would train operators to click
//     through advisories.
func sensitivityCheck(evidence *DocumentGateSensitivityEvidence) DocumentGateCheck {
	if evidence == nil {
		return skip(DocumentGateSensitivity, DocumentGateWaitPass,
			"the dataset's classification was not read in this pass, so \"this content may not be published automatically\" cannot be evaluated")
	}
	level := strings.TrimSpace(evidence.Level)
	if evidence.Sensitive {
		check := DocumentGateCheck{Key: DocumentGateSensitivity}
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("this dataset is classified %q, so its citations are already redacted at answer time: publishing this revision needs a person confirming the new content may leave the boundary",
			level)
		return check
	}
	described := fmt.Sprintf("%q", level)
	if level == "" {
		described = "unclassified"
	}
	return skip(DocumentGateSensitivity, DocumentGateWaitDataset,
		fmt.Sprintf("the dataset is %s, so no classification rule is hit; the redaction half of this row has no rule set in this build. Configure a classification or a redaction rule set to unblock it", described))
}

func aclIntegrityCheck(verdict *DocumentGateACLVerdict) DocumentGateCheck {
	if verdict == nil || !verdict.Read {
		return skip(DocumentGateACLIntegrity, DocumentGateWaitPass,
			"the ACL projections were not read in this pass, so inherited permissions have not been checked")
	}
	check := DocumentGateCheck{Key: DocumentGateACLIntegrity}
	if verdict.Blocked {
		check.Status = DocumentGateBlocking
		check.Reason = PublishBlockedACLNotReady
		check.Detail = verdict.Detail
		return check
	}
	check.Status = DocumentGatePassed
	check.Detail = "the ACL projection is active (an inherited permission is provable, or the source is public/restricted without a projection)"
	return check
}

func promptInjectionCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	if summary == nil {
		return skip(DocumentGatePromptInjection, DocumentGateWaitPass,
			"no diff has been computed for this revision, so its chunks were not scanned")
	}
	if summary.Status == DocumentDiffUnavailable {
		return skip(DocumentGatePromptInjection, DocumentGateWaitPass,
			"the chunk set could not be read, so no chunk was scanned")
	}
	check := DocumentGateCheck{Key: DocumentGatePromptInjection}
	if summary.Chunks.Injections > 0 {
		// Advisory, not blocking: §8.4 asks for 警告 → 人工复核, and a pattern match is
		// not evidence of intent — a security handbook quoting an attack has the same
		// text as the attack. The reviewer reads the chunk and decides.
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("%d of %d chunks match an instruction-override marker (%q): read them before publishing",
			summary.Chunks.Injections, summary.Chunks.Current, summary.Chunks.InjectionMarker)
		return check
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("scanned %d chunks for %d instruction-override markers, none matched",
		summary.Chunks.Current, len(documentInstructionOverrideMarkers))
	return check
}

func volumeAnomalyCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	if summary == nil {
		return skip(DocumentGateVolumeAnomaly, DocumentGateWaitPass,
			"no diff has been computed for this revision")
	}
	switch summary.Status {
	case DocumentDiffUnavailable:
		return skip(DocumentGateVolumeAnomaly, DocumentGateWaitPass,
			"the chunk sets could not be compared")
	case DocumentDiffNoPrevious:
		return skip(DocumentGateVolumeAnomaly, DocumentGateWaitDataset,
			"this is the document's first revision: there is no earlier chunk count to compare")
	}
	check := DocumentGateCheck{Key: DocumentGateVolumeAnomaly}
	if summary.Chunks.Previous == 0 {
		// Growth from zero is not a ratio. Reporting "infinite growth" would name a
		// number that does not exist; the honest answer is that the previous side
		// has no chunk to divide by.
		return skip(DocumentGateVolumeAnomaly, DocumentGateWaitDataset,
			"the previous revision had no chunks, so there is no ratio to compute")
	}
	previous, current := summary.Chunks.Previous, summary.Chunks.Current
	if current > DocumentGateVolumeFactor*previous {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("chunk count grew from %d to %d (>%d×): confirm this is not a parser or layout change",
			previous, current, DocumentGateVolumeFactor)
		return check
	}
	if previous > DocumentGateVolumeFactor*current {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("chunk count shrank from %d to %d (>%d×): confirm the content was not truncated",
			previous, current, DocumentGateVolumeFactor)
		return check
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("chunk count moved from %d to %d, within %d×", previous, current, DocumentGateVolumeFactor)
	return check
}

// structuredIntegrityCheck answers §8.4's 「结构化完整性」 from the row plane the
// upload wrote (doc/381). Until that writer existed this row was `skipped` for every
// source, with the reason "everything here is a file the engine parses into chunks".
// That sentence was true for a PDF and false for a CSV, which is the only source in
// this build where a row count and a row identity actually exist.
//
// Severity is decided by consequence, not by tidiness:
//
//   - **ragged rows are blocking.** Chunk assembly reads cells by position. A row with
//     four cells where the header has six does not merely look odd — every cell after
//     the short one is attributed to the wrong column name, which is a wrong answer
//     that reads like a right one. Nothing downstream can repair that, and no reviewer
//     can accept it, so approval cannot settle it: `blocking`.
//   - **a truncated window is advisory.** The counts are true about the rows that were
//     read (the first `DocumentRowsMaxRows`); the caveat is that "0 ragged rows" is a
//     claim about that window. A human decides whether the window is enough.
//   - **repeated rows are advisory.** The same table row twice means retrieval returns
//     it twice; a duplicate in a rate table is sometimes a real second rate, so the
//     remedy is judgement.
//   - **all-empty rows are mentioned, not judged.** `parse_integrity` already owns the
//     retrieval consequence of empty content; flagging the same hole twice trains
//     operators to click through advisories, which is the failure mode doc/380 §4
//     names for the injection list.
func structuredIntegrityCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	rows, missing := rowPlane(summary)
	if missing != nil {
		return skip(DocumentGateStructuredInteg, missing.waitOn, missing.detail)
	}
	check := DocumentGateCheck{Key: DocumentGateStructuredInteg}
	window := ""
	if rows.Truncated {
		window = fmt.Sprintf(" (the snapshot covers the first %d of %d rows, so every count here is about that window)",
			rows.Current, rows.SourceRows)
	}
	if rows.Ragged > 0 {
		// Blocking outranks the window caveat: a defect that was found is a fact even
		// when the search only covered part of the file.
		check.Status = DocumentGateBlocking
		check.Detail = fmt.Sprintf("%d of %d rows do not have %d fields (first at row %d): cells are read by position, so every row after that point is attributed to the wrong column%s",
			rows.Ragged, rows.Current, rows.Width, rows.RaggedFirst, window)
		return check
	}
	if rows.Truncated {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("only the first %d of %d rows were read%s; no ragged row was found in that window",
			rows.Current, rows.SourceRows, "")
		return check
	}
	if rows.DuplicateRows > 0 {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("%d of %d rows repeat the content of an earlier row: retrieval will return the same table row more than once",
			rows.DuplicateRows, rows.Current)
		return check
	}
	empty := ""
	if rows.EmptyRows > 0 {
		empty = fmt.Sprintf("; %d rows are empty (parse_integrity owns the empty-chunk consequence)", rows.EmptyRows)
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("%d rows read against a %d-column %s header: no ragged rows, no repeated rows%s",
		rows.Current, rows.Width, rows.Format, empty)
	return check
}

// schemaCompatibilityCheck answers §8.4's 「schema 兼容」 for the column set: a column
// that disappeared, or the same columns in a different order.
//
// Both are advisory rather than blocking because the remedy is a decision, not a
// repair: dropping `currency` from a price table is sometimes a mistake and sometimes
// the point (the unit became fixed), and only a human knows which. What the check
// refuses to do is *pass* while claiming to have covered the whole requirement, which
// is why `TypesDeclared` is carried and printed: a CSV has no types, so a retype is
// not observable here and the passing sentence says so instead of implying it was
// checked.
func schemaCompatibilityCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	if summary == nil {
		return skip(DocumentGateSchemaCompat, DocumentGateWaitPass,
			"no diff has been computed for this revision, so no column set was compared")
	}
	if summary.Schema == nil {
		return skip(DocumentGateSchemaCompat, DocumentGateWaitPass,
			"this revision's stored diff carries no schema layer (written before the row writer landed): re-requesting the publish recomputes the diff")
	}
	schema := *summary.Schema
	switch schema.Status {
	case DocumentRowsNotTabular:
		return skip(DocumentGateSchemaCompat, DocumentGateWaitBuild, schema.Reason)
	case DocumentRowsUnavailable:
		return skip(DocumentGateSchemaCompat, DocumentGateWaitPass,
			"one of the two column sets could not be read")
	case DocumentRowsNoPrevious:
		return skip(DocumentGateSchemaCompat, DocumentGateWaitDataset,
			fmt.Sprintf("this is the document's first revision (%d columns recorded): compatibility is a question about the previous column set",
				len(schema.CurrentColumns)))
	}
	check := DocumentGateCheck{Key: DocumentGateSchemaCompat}
	columns := len(schema.CurrentColumns)
	if len(schema.Removed) > 0 {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("%d of %d columns were removed (%s): a mapping, filter or saved question that names them now returns nothing",
			len(schema.Removed), columns, strings.Join(SortedColumnNames(schema.Removed), ", "))
		return check
	}
	if schema.DuplicateColumns > 0 {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("%d header cells are empty or repeat an earlier name (%d columns): a mapping that names the column cannot say which cell it means",
			schema.DuplicateColumns, columns)
		return check
	}
	if schema.Reordered {
		check.Status = DocumentGateAdvisory
		check.Detail = fmt.Sprintf("the same %d columns arrived in a different order: a positional mapping now reads the same names off different data",
			columns)
		return check
	}
	added := ""
	if len(schema.Added) > 0 {
		added = fmt.Sprintf(", and %d column(s) were added (%s)", len(schema.Added), strings.Join(SortedColumnNames(schema.Added), ", "))
	}
	types := ""
	if !schema.TypesDeclared {
		types = "; this format declares no types, so a retyped column cannot be seen here"
	}
	check.Status = DocumentGatePassed
	check.Detail = fmt.Sprintf("the same %d columns in the same order%s%s", columns, added, types)
	return check
}

// rowPlane is the shared "is there a row plane to judge" guard. It returns the row
// layer, or the sentence that explains why there is none — three different facts,
// because the operator's next move differs for each: a release that never stored a
// row layer is fixed by re-requesting the publish, a non-tabular source is fixed by
// nothing (there are no rows to check), and an unread plane is fixed by looking at
// the reader.
func rowPlane(summary *DocumentDiffSummary) (*DocumentRowDiff, *rowPlaneMiss) {
	if summary == nil {
		return nil, &rowPlaneMiss{
			waitOn: DocumentGateWaitPass,
			detail: "no diff has been computed for this revision, so no row plane was read",
		}
	}
	if summary.Rows == nil {
		return nil, &rowPlaneMiss{
			waitOn: DocumentGateWaitPass,
			detail: "this revision's stored diff carries no row layer (written before the row writer landed): re-requesting the publish recomputes the diff",
		}
	}
	switch summary.Rows.Status {
	case DocumentRowsNotTabular:
		detail := summary.Rows.Reason
		if detail == "" {
			detail = "the source is not a table this build can read rows out of"
		}
		// `build`: a PDF will not become a table, and the row plane covers csv/tsv
		// only. `doc/381 §9`'s JSON/Excel plane is the release this waits on.
		return nil, &rowPlaneMiss{waitOn: DocumentGateWaitBuild, detail: detail}
	case DocumentRowsUnavailable:
		return nil, &rowPlaneMiss{
			waitOn: DocumentGateWaitPass,
			detail: "the row snapshot for this revision could not be read",
		}
	}
	return summary.Rows, nil
}

// rowPlaneMiss is why a row plane could not be judged, and who unblocks it.
type rowPlaneMiss struct {
	waitOn string
	detail string
}

// knowledgeModelPreviewCheck is `skipped` because nothing in this build renders a
// knowledge model: the revision carries `knowledge_model_version`, but no renderer
// reads it, so \"the rendering is empty / too long / missing a template variable\"
// has not been looked at.
func knowledgeModelPreviewCheck() DocumentGateCheck {
	return skip(DocumentGateKnowledgeModelView, DocumentGateWaitBuild,
		"no knowledge-model renderer is registered in this build (`knowledge_model_version` is carried but never rendered), so an empty, oversized or variable-missing rendering would not be noticed here")
}

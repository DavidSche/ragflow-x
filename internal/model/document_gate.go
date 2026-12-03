package model

import "fmt"

// P1c slice 2: the structural half of the evaluation gate (doc/306 §8.4).
//
// §8.4 lists twelve checks. Only some of them can be answered without a judge, a
// golden question set or a second engine call; this file implements exactly the two
// that the chunk snapshot already read for the diff can prove:
//
//	parse integrity  the parse produced text at all (chunk count > 0, no empty chunk)
//	volume anomaly   the chunk count jumped by more than 3× (a human should look)
//
// Everything else (retrieval regression, answer regression, citation integrity,
// prompt injection, schema compatibility, model preview) is *absent* from the
// report rather than reported as `passed`. That distinction is the whole point of
// the status set: "we did not measure this" and "this passed" are different facts,
// and a report that printed twelve green rows while measuring two would be worse
// than no report at all.
//
// The report is derived, never stored. It is a pure function of the diff summary,
// so it cannot disagree with the evidence the approver is looking at, and a release
// that changes a threshold does not have to rewrite history (the stored diff keeps
// the counts; the judgement is re-derived on read, the same discipline
// `product_status` follows).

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

// Gate check keys. A key, not a sentence, so the console can localize the check
// and the audit row can be filtered; the sentence lives in `Detail`.
const (
	DocumentGateParseIntegrity = "parse_integrity"
	DocumentGateVolumeAnomaly  = "volume_anomaly"
)

// DocumentGateChecks is the closed set of checks this build implements, in report
// order. `Blocking` reports the first blocking check in this order, so the order is
// the priority of the operator's next action.
func DocumentGateChecks() []string {
	return []string{DocumentGateParseIntegrity, DocumentGateVolumeAnomaly}
}

// DocumentGateVolumeFactor is the §8.4 "如 >3×" threshold. Strict: exactly 3× is
// growth, not an anomaly. Chunk counts, not bytes — the chunk API is the only size
// this build can read, and the detail says so instead of implying a byte count it
// never measured.
const DocumentGateVolumeFactor = 3

// DocumentGateCheck is one check's answer.
type DocumentGateCheck struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	// Detail is the sentence the operator reads. It is required for every status
	// except `passed`, because "skipped" without a reason is indistinguishable from
	// a bug.
	Detail string `json:"detail,omitempty"`
	// Reason is the publish refusal this check records when it blocks, i.e. the
	// `blocked_reason` the intent will carry. It is not serialized: the panel already
	// reads `blocked_reason` from the row, and printing the same word twice on one
	// screen is how two spellings of one fact start.
	Reason string `json:"-"`
}

// DocumentGateReport is the structural gate's answer for one revision.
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

// DocumentGateFromDiff derives the structural gate from a diff summary.
//
// `summary == nil` means no diff was ever computed for this revision (a row from a
// release before P1c, or a draft nobody asked to publish). Both checks are
// `skipped` there, and skipped is not blocking: a queue listing drafts must not
// report "parse unproven" for a revision nobody has measured yet. The one place
// where a missing diff *is* fatal is the approval path, which refuses through
// `DocumentDiffUsable` before this function is reached.
func DocumentGateFromDiff(summary *DocumentDiffSummary) DocumentGateReport {
	return DocumentGateReport{Checks: []DocumentGateCheck{
		parseIntegrityCheck(summary),
		volumeAnomalyCheck(summary),
	}}
}

func parseIntegrityCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	check := DocumentGateCheck{Key: DocumentGateParseIntegrity}
	if summary == nil {
		check.Status = DocumentGateSkipped
		check.Detail = "no diff has been computed for this revision, so its parse has not been inspected"
		return check
	}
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

func volumeAnomalyCheck(summary *DocumentDiffSummary) DocumentGateCheck {
	check := DocumentGateCheck{Key: DocumentGateVolumeAnomaly}
	if summary == nil {
		check.Status = DocumentGateSkipped
		check.Detail = "no diff has been computed for this revision"
		return check
	}
	switch summary.Status {
	case DocumentDiffUnavailable:
		check.Status = DocumentGateSkipped
		check.Detail = "the chunk sets could not be compared"
		return check
	case DocumentDiffNoPrevious:
		check.Status = DocumentGateSkipped
		check.Detail = "this is the document's first revision: there is no earlier chunk count to compare"
		return check
	}
	if summary.Chunks.Previous == 0 {
		// Growth from zero is not a ratio. Reporting "infinite growth" would name a
		// number that does not exist; the honest answer is that the previous side
		// has no chunk to divide by.
		check.Status = DocumentGateSkipped
		check.Detail = "the previous revision had no chunks, so there is no ratio to compute"
		return check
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

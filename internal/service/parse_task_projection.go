package service

// The operator queue's parse rows are a projection of two machines that answer
// different questions, and doc/365 §9 recorded what happens when each of them
// writes the projection on its own:
//
//	the engine says how far the parse got  — "parsed", 100%, "layout done"
//	the ledger says what that means        — active, needs_review, failed, retired
//
// Before this file, `SyncTaskProgress` wrote the engine's word first (one UPDATE
// per document, filtered by doc_id) and `syncIncrementalLedgerForDataset` wrote
// the ledger's verdict afterwards (one UPDATE per ledger row, filtered by
// parse_task_id). Three defects followed from that shape, and each of them is a
// row an operator could look at and be told something untrue:
//
//  1. **A superseded verdict.** `mapRAGFlowDocument` calls a finished parse
//     `done`, and "finished" is not "serving". A document whose chunks came back
//     empty, whose embedding reference moved, or which the engine disabled is
//     `needs_review` in the ledger and `done, 100%` in the queue — the green row
//     doc/306 §1.4 describes ("sitting failed with zero chunks while every
//     surface said synced").
//  2. **An unlinked row.** The ledger writer returned early when the ledger row
//     carried no `parse_task_id`, which is exactly the shape an upload produces:
//     `ParseDocuments` creates the task, the ledger row is written by a scan
//     minutes later. So the verdict that would have corrected the row never
//     reached it.
//  3. **A row nobody owned.** Public documents (no ledger row at all) and
//     deleted documents (no engine listing row) were rewritten by nobody: the
//     first never got a ledger verdict by design, the second kept saying
//     `running` forever after its document was gone.
//
// The convergence is one sentence: **the engine says how far, the ledger says
// what it means, and the row is written once from both.** One pure function
// derives the projection (§2), one writer persists it (§3), and the rule about
// which rows may move at all is a model function instead of a literal per call
// site (§1).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
)

// The detail column is operator-facing prose, so it is a closed set: every
// sentence below can be produced by exactly one branch of projectParseTask — or,
// for the link sweep, by its single writer — and a test can name each one. Free text from the engine is carried only while the
// engine is still the only thing that knows (open rows) or when the ledger has no
// reason of its own to give.
const (
	parseTaskDetailDocumentMissing    = "engine document no longer exists"
	parseTaskDetailRetiredReplaced    = "revision superseded by a newer upload"
	parseTaskDetailRetiredTombstoned  = "source removed from the scan"
	parseTaskDetailRetiredDeleted     = "source deleted"
	parseTaskDetailFailedUnattributed = "parse did not complete"
	parseTaskDetailNeedsReviewPrefix  = "needs_review: "
	// A review nobody attributed: the row must still refuse to read done, and it
	// must not borrow the "did not complete" sentence, because the parse *did*
	// complete — what failed is the verification of what it produced.
	parseTaskDetailNeedsReviewUnattributed = "needs_review: verification did not pass"
	// The link sweep's sentence: nothing went wrong with the parse, the workspace
	// the row belongs to is gone (tasks.go::markTasksWithoutDatasetLink).
	parseTaskDetailDatasetLinkRemoved = "dataset link removed"
)

// parseTaskFacts is the engine's word about one document, plus whether the engine
// listed the document at all. `Present == false` is not "queued": it means the
// listing no longer contains the document, which is evidence of its own.
type parseTaskFacts struct {
	Present  bool
	Status   string
	Progress int
	Detail   string
}

// parseTaskProjection is everything a queue row is allowed to say.
type parseTaskProjection struct {
	Status   string
	Progress int
	Detail   string
}

// parseTaskFactsFor folds a listing row into the facts the projection reads. A
// document the listing did not return carries no facts: fabricating a status for
// it would answer a question nobody asked the engine.
func parseTaskFactsFor(document *ragflow.Document) parseTaskFacts {
	if document == nil || document.ID == "" {
		return parseTaskFacts{}
	}
	status, progress, detail := mapRAGFlowDocument(*document)
	return parseTaskFacts{Present: true, Status: status, Progress: progress, Detail: detail}
}

// retiredParseTaskDetail names *why* a source stopped being served, in the
// ledger's vocabulary, or "" when the ledger state is not a retirement. Unknown
// states deliberately return "": a row written by a newer release must not be
// described by an older release's sentence (doc/362 §4).
func retiredParseTaskDetail(state string) string {
	switch state {
	case model.IncrementalStateReplaced:
		return parseTaskDetailRetiredReplaced
	case model.IncrementalStateTombstone:
		return parseTaskDetailRetiredTombstoned
	case model.IncrementalStateDeleted:
		return parseTaskDetailRetiredDeleted
	default:
		return ""
	}
}

// projectParseTask is the single derivation of a queue row (doc/369 §2). It is
// pure: same facts plus same ledger row, same projection.
//
// Precedence, and why:
//
//   - The document is gone from the listing → the engine has no word, so the row
//     must stop. A ledger row survives the engine document and says why; without
//     one the honest sentence is that the document no longer exists.
//   - No ledger row → the document is not governed by the publication path
//     (public documents predate it, and the ledger is written for uploads). The
//     projection cannot invent a verdict it has no evidence for, so the engine's
//     word stands. This is the boundary that keeps legacy rows converging.
//   - needs_review / failed → the source is not serving and a human or a rule
//     already recorded why. `failed` rather than `done` is the whole point
//     (doc/306 §1.4): "the parse finished" is not "you can retrieve from it".
//   - active + engine still working (or failing) → the engine is newer than the
//     ledger; it is a re-parse or a stop, and the pessimistic reading wins until
//     the next scan's ledger convergence catches up.
//   - retired (replaced/tombstone/deleted) → the revision is no longer served, so
//     a `done` row would claim knowledge the dataset no longer has.
func projectParseTask(facts parseTaskFacts, ledger *model.IncrementalLedger) parseTaskProjection {
	if !facts.Present {
		if ledger != nil {
			if detail := retiredParseTaskDetail(ledger.State); detail != "" {
				return parseTaskProjection{Status: model.TaskStatusStopped, Detail: detail}
			}
		}
		return parseTaskProjection{Status: model.TaskStatusStopped, Detail: parseTaskDetailDocumentMissing}
	}
	if ledger == nil {
		return parseTaskProjection{Status: facts.Status, Progress: facts.Progress, Detail: facts.Detail}
	}
	switch ledger.State {
	case model.IncrementalStateFailed:
		return parseTaskProjection{Status: model.TaskStatusFailed, Progress: facts.Progress, Detail: failedParseTaskDetail(ledger.FailureReason, facts.Detail)}
	case model.IncrementalStateNeedsReview:
		detail := strings.TrimSpace(ledger.FailureReason)
		if detail == "" {
			detail = parseTaskDetailNeedsReviewUnattributed
		} else {
			detail = parseTaskDetailNeedsReviewPrefix + detail
		}
		return parseTaskProjection{Status: model.TaskStatusFailed, Progress: facts.Progress, Detail: detail}
	case model.IncrementalStateActive, model.IncrementalStateParsing:
		return parseTaskProjection{Status: facts.Status, Progress: facts.Progress, Detail: facts.Detail}
	default:
		if detail := retiredParseTaskDetail(ledger.State); detail != "" {
			return parseTaskProjection{Status: model.TaskStatusStopped, Progress: facts.Progress, Detail: detail}
		}
		// A state this release does not know: fall back to the engine's word
		// rather than to a sentence about a state we cannot describe.
		return parseTaskProjection{Status: facts.Status, Progress: facts.Progress, Detail: facts.Detail}
	}
}

// failedParseTaskDetail prefers the ledger's reason (it is the rule that refused
// the source and the only one that can name itself), then the engine's own
// detail, then a sentence that claims nothing more than "this did not complete".
func failedParseTaskDetail(reason, engineDetail string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(engineDetail); trimmed != "" {
		return trimmed
	}
	return parseTaskDetailFailedUnattributed
}

// projectParseTasks writes the projection for one dataset, after the ledger of
// that dataset has converged (doc/369 §3).
//
// It reads the rows that can still move instead of walking documents, because the
// question the queue answers is "what does this row say" — a document with no open
// row needs nothing written, and a document that left the listing still has a row
// that must stop. That inversion is what closed defect 3 above.
func (s *Service) projectParseTasks(ctx context.Context, link *model.DatasetLink, documents []ragflow.Document, rows []model.IncrementalLedger) error {
	tasks, err := s.Store.ListOpenParseTasksByDataset(ctx, link.TenantID, link.ID)
	if err != nil {
		return fmt.Errorf("list open parse tasks for dataset %s: %w", link.ID, err)
	}
	if len(tasks) == 0 {
		return nil
	}
	documentsByID := make(map[string]*ragflow.Document, len(documents))
	for index := range documents {
		documentsByID[documents[index].ID] = &documents[index]
	}
	ledgersByDocument := make(map[string]*model.IncrementalLedger, len(rows))
	for index := range rows {
		ledgersByDocument[rows[index].RAGFlowDocumentID] = &rows[index]
	}
	var failures []error
	for index := range tasks {
		task := &tasks[index]
		next := projectParseTask(parseTaskFactsFor(documentsByID[task.DocID]), ledgersByDocument[task.DocID])
		if task.Status == next.Status && task.Progress == next.Progress && task.Detail == next.Detail {
			// A projection that rewrites an unchanged row makes `updated_at`
			// meaningless, and `updated_at` is the only evidence an operator has
			// that anything moved at all.
			continue
		}
		task.Status, task.Progress, task.Detail = next.Status, next.Progress, next.Detail
		if err := s.Store.UpdateTask(ctx, task); err != nil {
			failures = append(failures, fmt.Errorf("project parse task %s: %w", task.ID, err))
		}
	}
	return errors.Join(failures...)
}

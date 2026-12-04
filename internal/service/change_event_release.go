package service

import (
	"context"
	"fmt"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// B-1: two tables spell the same word, and the change event was reading the wrong one
// (doc/371 §1).
//
// `rgx_incremental_ledger.state = 'active'` and `rgx_document_version.status = 'active'`
// are not the same fact. The first one is the *scanner's* word: the engine holds this
// revision for this source key, its parse came back, and a chunk sample verified it —
// which is what lets the next scan recognise an unchanged upload instead of re-parsing
// the same bytes (doc/366 D2-a, `incremental_governed.go`). The second one is the
// *release* word: retrieval is allowed to serve this revision.
//
// Publishing a change event is a claim about the second one. `published` is what the
// queue panel prints as "this change landed", what the reconciler greps for when it
// looks for events stuck behind nothing, and what the audit trail says about a
// connector observation. Until B-1 that claim was derived from the ledger alone: a
// governed dataset whose revision was still `draft` (nobody approved it), or `failed`,
// or `superseded` by a restore, published its event anyway — a queue row announcing
// content readers cannot see, and no reader could catch it because the ledger and the
// release table are both self-consistent.
//
// The rule is one sentence: **the ledger says the engine has it, the release table says
// readers have it, and an event publishes only when both are true** — except where there
// is no release row at all, which is not a contradiction but an absence: a legacy or
// public document has no revision, so the ledger is the only word there is (the boundary
// `governedRevisionRetired(nil)` already draws for the debt sweep).
//
// Why each non-`active` status gets the verdict it does:
//
//   - `publishing` — a commit is in flight. Waiting fixes this, so it is a retry, not a
//     dead letter.
//   - `draft` — nobody has published it. Waiting cannot fix that by itself (a person has
//     to), and the event would hold the source key's one slot for that entire time; the
//     dead letter is where "a person must decide" already lives, and the remedy named in
//     the sentence is the requeue after that decision.
//   - `failed`, `superseded`, `archived` — the revision this event announced will never
//     be the serving one. Terminal for the same reason `changeEventCoversRevision` is.
//
// A read failure is *not* a refusal (doc/366 D2): the event stays open and retries,
// because "I could not look" and "the revision is a draft" are different sentences and
// only one of them belongs in a dead letter.

// changeEventReleaseVerdict turns the release table's word into the event's verdict.
// `nil` is the absence documented above, not a missing read: the caller looked and this
// engine document has no revision.
func changeEventReleaseVerdict(revision *model.DocumentVersion) (bool, changeEventNotLive) {
	if revision == nil {
		return true, changeEventNotLive{}
	}
	switch revision.Status {
	case model.DocumentVersionActive:
		return true, changeEventNotLive{}
	case model.DocumentVersionPublishing:
		return false, changeEventNotLive{
			reason: fmt.Sprintf(
				"revision %d is publishing: the engine was switched but the release has not committed", revision.Version,
			),
		}
	case model.DocumentVersionDraft:
		return false, changeEventNotLive{
			reason: fmt.Sprintf(
				"revision %d is a draft: nobody has published it, so readers cannot see this change; "+
					"publish it and requeue this event", revision.Version,
			),
			terminal: true,
		}
	default:
		return false, changeEventNotLive{
			reason: fmt.Sprintf(
				"revision %d is %s: the release table has moved past the revision this change announced",
				revision.Version, revision.Status,
			),
			terminal: true,
		}
	}
}

// changeEventReleaseIsLive reads the release row behind the ledger row and applies the
// verdict. The ledger must already have said `active` and verified; this is the second
// half of the same question, not a second opinion about the first.
func (s *Service) changeEventReleaseIsLive(
	ctx context.Context, tenantID string, ledger *model.IncrementalLedger,
) (bool, changeEventNotLive) {
	if ledger.RAGFlowDocumentID == "" {
		// An `active` ledger row without an engine document cannot exist in practice, and
		// guessing a revision for it would be worse than reading the absence as one.
		return true, changeEventNotLive{}
	}
	revision, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ledger.RAGFlowDocumentID)
	if err != nil {
		return false, changeEventNotLive{reason: fmt.Sprintf("read the release table: %v", err)}
	}
	return changeEventReleaseVerdict(revision)
}

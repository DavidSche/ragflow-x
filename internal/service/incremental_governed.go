package service

import (
	"context"
	"fmt"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// D2-a: which writer owns "this engine document may go offline" (doc/366).
//
// Two tables describe the same engine documents. The incremental ledger is the
// scanner's book: which revision of a source the engine currently holds, and whether a
// human still has to look at it. The document-version table is the release authority:
// which revision of a logical document retrieval is allowed to see, and whether a
// publish has committed. Neither is wrong, but the debt sweep was asking the first
// table a question only the second one can answer — "is this engine document
// superseded?" — and it answered with "is there an older ledger revision than mine".
//
// Those are the same answer only when the source moves forward one revision at a
// time, through the scanner. They differ exactly where it matters: a governed publish
// can put an *older* revision online (restore, supersede with a non-newest revision,
// or two revisions created out of order), and the ledger's newest row is then a
// candidate while the engine document the control plane calls `active` is a sibling.
// The sweep took that sibling offline and labeled it `replaced`, which is the §8.5
// zero-result window written by the background job instead of by a request.
//
// So the sweep now asks the release table before it touches anything, and the answer
// is one of three:
//
//   - the ledger row's engine document belongs to a *retired* revision (superseded or
//     archived) → settle it, exactly as before;
//   - it belongs to no revision at all → the ledger is the only word there is, settle
//     it (this is what keeps a purely legacy dataset working);
//   - it belongs to a revision that is `draft`, `publishing`, `failed` or `active` →
//     leave it alone, both halves. Not because disabling it would be unsafe
//     (`ensurePublishTargetEnabled` re-enables the target on the next publish) but
//     because the ledger has no state for "disabled, still a candidate": its only
//     settled states say the source moved past this revision, and that is a claim the
//     release table has not made.
//
// What this file deliberately does *not* do is second-guess the ledger's own word.
// A ledger row may call itself `active` while its governed revision is still `draft`,
// and that is not a second writer claiming the revision is online — `active` there
// describes what the *engine* holds for one source key, and it is what lets the
// scanner recognise an unchanged upload instead of re-parsing the same bytes. Forcing
// it away from `active` would trade a wrong label nobody reads for the scanner's
// identity check, which everybody depends on.

// governedRevisionRetired reports whether the release table has moved past this
// revision. `nil` (no governed revision) is retired-by-absence: nothing in the release
// table contradicts the ledger.
func governedRevisionRetired(revision *model.DocumentVersion) bool {
	if revision == nil {
		return true
	}
	switch revision.Status {
	case model.DocumentVersionSuperseded, model.DocumentVersionArchived:
		return true
	default:
		// `active` is the live revision (taking it offline is the zero-result window),
		// `publishing` is a publish in flight (the publisher owns that document's flag
		// until it commits or rolls back), and `draft`/`failed` are candidates the
		// ledger would be calling replaced.
		return false
	}
}

// governedReleases is what one scan knows about the release table, keyed by engine
// document id. An unreadable table is carried as a flag rather than as an empty map:
// "I could not look" must make the sweep stop, not settle everything.
type governedReleases struct {
	byDocument map[string]*model.DocumentVersion
	readable   bool
}

// allowsSettle answers the sweep's question and names the reason it said no, so the
// warning in the log is the same sentence an operator would need to explain it.
func (g governedReleases) allowsSettle(engineDocumentID string) (bool, string) {
	if !g.readable {
		return false, "the release table could not be read during this scan"
	}
	revision, exists := g.byDocument[engineDocumentID]
	if !exists || revision == nil {
		return true, ""
	}
	if governedRevisionRetired(revision) {
		return true, ""
	}
	return false, fmt.Sprintf(
		"revision %d is %s, which is not retired; the publish path owns this document",
		revision.Version, revision.Status,
	)
}

// loadGovernedReleases reads the revisions behind the rows this scan is about. It is
// one query per scan, not one per sibling: the sweep runs for every active source, and
// a per-sibling read would make a dataset's cost quadratic in its revision count.
func (s *Service) loadGovernedReleases(ctx context.Context, tenantID string, rows []model.IncrementalLedger) (governedReleases, error) {
	documentIDs := make([]string, 0, len(rows))
	for index := range rows {
		if rows[index].RAGFlowDocumentID != "" {
			documentIDs = append(documentIDs, rows[index].RAGFlowDocumentID)
		}
	}
	releases := governedReleases{byDocument: map[string]*model.DocumentVersion{}, readable: true}
	if len(documentIDs) == 0 {
		return releases, nil
	}
	versions, err := s.Store.ListDocumentVersionsByRAGFlowDocuments(ctx, tenantID, documentIDs)
	if err != nil {
		releases.readable = false
		return releases, err
	}
	for index := range versions {
		version := &versions[index]
		if version.RAGFlowDocumentID == "" {
			continue
		}
		releases.byDocument[version.RAGFlowDocumentID] = version
	}
	return releases, nil
}

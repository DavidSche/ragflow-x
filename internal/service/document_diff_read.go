package service

import (
	"context"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// M1 / N-01: comparing any two revisions of one logical document, on demand.
//
// `document_diff.go` computes the summary a *publish* needs — "this revision against
// the one it would replace" — and stores it on the revision row so the approver reads
// evidence that was written before the decision. That is the right evidence for a
// gate and the wrong one for an audit question: "what changed between v2 and v5" is
// not answerable from a per-revision preview, because the preview's other side is
// whichever revision was active at that moment, not the one the reader picked.
//
// So this read path computes a fresh summary and **does not persist it**. Two reasons:
//
//   - `diff_summary_json` is the approval's evidence. It is written by the publish
//     request and rewritten at decision time (`approvalDocumentDiff`), and its whole
//     value is that it says what the approver saw. A read-only page overwriting that
//     column would make "why is this the stored preview" unanswerable, and it would do
//     so on behalf of nobody — a person merely looking at two revisions.
//   - The comparison is a pure function of the two revisions' chunk sets, so a stale
//     stored copy cannot help: the engine content behind a revision id may have been
//     re-parsed since. Recomputing is the honest answer to "what is there now".
//
// Engine unreadability is *not* an error here, for the same reason it is not one on
// the write path: the caller's question has an answer — "these two cannot be compared,
// and here is why" — and turning it into a 5xx would leave the panel with nothing to
// print but an empty box that reads as "nothing changed".

// inspectDocumentDiffCode is the 400 used when the caller asks to compare a revision
// with itself. The pair is a contradiction in the URL rather than a missing object, so
// it is a request error, not a 404.
const inspectDocumentDiffCode = 40350

// InspectDocumentVersionDiff returns the diff from `fromVersionID` to `toVersionID`
// for one logical document.
//
// Both sides must be revisions *of that document*: a mismatched id is reported as
// "not found" rather than "forbidden", because a revision of another document is not a
// thing the caller is allowed to know exists through this path.
func (s *Service) InspectDocumentVersionDiff(
	ctx context.Context,
	tenantID, logicalDocumentID, fromVersionID, toVersionID string,
	actorIDs ...string,
) (*model.DocumentDiffSummary, error) {
	if fromVersionID == toVersionID {
		return nil, httperr.BadRequest(inspectDocumentDiffCode,
			"a revision cannot be compared with itself: pick two different revisions")
	}
	logical, err := s.GetLogicalDocument(ctx, tenantID, logicalDocumentID, actorIDs...)
	if err != nil {
		return nil, err
	}
	from, err := s.documentVersionOf(ctx, tenantID, logical.ID, fromVersionID)
	if err != nil {
		return nil, err
	}
	to, err := s.documentVersionOf(ctx, tenantID, logical.ID, toVersionID)
	if err != nil {
		return nil, err
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	if datasetLink == nil {
		// A logical document whose dataset link is gone can still be listed, but its
		// revisions cannot be read out of the engine: the dataset id is how the provider
		// addresses them. Saying so is better than an empty comparison.
		return nil, httperr.NotFound("dataset not found")
	}
	return s.buildDocumentDiffSummary(ctx, datasetLink.RAGFlowDatasetID, from, to, time.Now().UTC()), nil
}

// documentVersionOf loads one revision and proves it belongs to the document the URL
// names. The ownership check is here rather than in the handler so every future caller
// of the read path inherits it.
func (s *Service) documentVersionOf(ctx context.Context, tenantID, logicalDocumentID, versionID string) (*model.DocumentVersion, error) {
	version, err := s.Store.GetDocumentVersion(ctx, tenantID, versionID)
	if err != nil {
		return nil, err
	}
	if version == nil || version.LogicalDocumentID != logicalDocumentID {
		return nil, httperr.NotFound("document version not found")
	}
	return version, nil
}

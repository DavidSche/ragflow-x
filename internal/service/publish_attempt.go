package service

import (
	"context"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
)

// The evidence and the exit of a publish (D2, doc/366).
//
// A publish attempt is a coordination record: `state` says who may publish this
// document, `engine_phase` says how far the engine was written, and the two durable
// metadata snapshots are the only evidence that can be checked after a crash. When
// the worker stops (crashed twice, spent its retry budget with an engine nobody can
// read, or reached `manual_review`), the row stays in the partial unique index and
// nothing in the system can move it: no request retries it, the claim query only
// picks it up while it is idle, and its revision can never publish again. doc/306
// §11.4 (line 1909) asks for exactly one thing here — a human release that is
// audited, and that verifies the engine before it writes.
//
// Two halves, one file:
//
//	evidence — what a stored row can prove on its own, and which rows are waiting
//	           for a human at all (ListDatasetPublishAttempts);
//	exit     — a declaration of what the engine shows (`applied` / `not_applied`),
//	           checked against the same proof the reconciler uses, then written
//	           through the same commit/compensation code (ResolveVersionPublishAttempt).

const (
	// PublishResolutionApplied: the engine holds the new revision; finish the publish.
	PublishResolutionApplied = "applied"
	// PublishResolutionNotApplied: the engine was left untouched; give the slot back.
	PublishResolutionNotApplied = "not_applied"
)

// PublishResolutions is the closed set a release may declare. There is no third
// value: "both" is `applied` (the commit cleans up the old document afterwards), and
// "neither" is what `unknown` means — and `unknown` is precisely the case a human may
// not declare, because it is the one the reconciler refuses to guess at.
func PublishResolutions() []string {
	return []string{PublishResolutionApplied, PublishResolutionNotApplied}
}

// PublishAttemptResolveRefusal says why this row must not be released, or "" when it
// may be. It is the single derivation behind three readers: the list's `can_resolve`,
// the list's buckets, and the release endpoint's guard. Deriving "is this stuck" a
// second time in the handler is how a panel ends up offering a button the service
// refuses.
func PublishAttemptResolveRefusal(attempt *model.VersionPublishAttempt) string {
	if attempt == nil {
		return "publish attempt not found"
	}
	switch attempt.State {
	case model.VersionPublishManualReview:
		// The worker has already given up; nothing else can move this row.
		return ""
	case model.VersionPublishPreparing, model.VersionPublishRAGFlowUpdate:
		if attempt.EnginePhase == model.VersionPublishStepCompensationRequired {
			// The publisher changed the engine and then could not prove it was back
			// where it started. This is the dead end 50331 creates: the row stays open
			// on purpose (doc/306 §8.5), and only a human can say what the engine shows.
			return ""
		}
		if attempt.Attempts > versionPublishMaxAttempts {
			// Budget spent and the engine was not provably untouched (a provably
			// untouched engine becomes `manual_review`). The reconciler keeps retrying
			// this row forever otherwise; a human release is the only end.
			return ""
		}
		return "the reconciler still owns this attempt: it is in flight, or its retry budget is not spent"
	case model.VersionPublishBlocked:
		// A refusal never reached the engine (doc/306 §11.4), and its exit already
		// exists — the publish-intent decision. Released here it would free the slot
		// while the intent still says the revision may not go online.
		return "a blocked attempt is released by deciding its publish intent"
	default:
		return "the publish attempt is already closed"
	}
}

// PublishAttemptResolvable reports whether a human release is the only way forward.
func PublishAttemptResolvable(attempt *model.VersionPublishAttempt) bool {
	return PublishAttemptResolveRefusal(attempt) == ""
}

// PublishAttemptFilter narrows the list. Both fields are optional; an empty state
// means "every open state". The service validates `state` against the model's closed
// set and answers 400 for an unknown word instead of an empty page.
type PublishAttemptFilter struct {
	// Resolvable is a pointer because "only the rows waiting for me" and "all open
	// rows" are different questions, and `false` is a real answer to the first one.
	Resolvable *bool  `json:"resolvable,omitempty"`
	State      string `json:"state,omitempty"`
}

// PublishAttemptItem is one open attempt plus the labels a panel needs to show it
// without a second round trip.
type PublishAttemptItem struct {
	model.VersionPublishAttempt
	DocumentName string `json:"document_name"`
	// Version/PreviousVersion are the revision numbers the attempt names; 0 means the
	// row points at nothing (a deleted revision), which the panel must not render as
	// "revision 0".
	Version         int64 `json:"version"`
	PreviousVersion int64 `json:"previous_version,omitempty"`
	// ProvablePhase is what this row can prove about the engine *on its own*
	// (model.VersionPublishEnginePhase). The stored `engine_phase` is what the writer
	// claimed at the time; this is the pessimistic read-side answer, and a list cannot
	// do better without one metadata read per row.
	ProvablePhase  string `json:"provable_phase"`
	CanResolve     bool   `json:"can_resolve"`
	ResolveRefusal string `json:"resolve_refusal,omitempty"`
}

// PublishAttemptTotals counts the whole dataset, not the page. The three buckets are
// disjoint and cover every open row, so a reader can check them against `open` instead
// of trusting the sum: `resolvable + blocked + reconciling == open`.
type PublishAttemptTotals struct {
	Open        int `json:"open"`
	Resolvable  int `json:"resolvable"`
	Blocked     int `json:"blocked"`
	Reconciling int `json:"reconciling"`
}

// PublishAttemptList is the dataset's evidence page.
type PublishAttemptList struct {
	Items    []PublishAttemptItem `json:"items"`
	Totals   PublishAttemptTotals `json:"totals"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
}

// PublishAttemptResolutionInput is the operator's declaration about the engine.
type PublishAttemptResolutionInput struct {
	Resolution string `json:"resolution"`
	Reason     string `json:"reason"`
}

// PublishAttemptResolution reports what was actually written. It is deliberately thin:
// the attempt row carries the state, and the revision is readable through the version
// endpoints. `RevisionStatusRestored` is empty when a `not_applied` release declined to
// restore a status the attempt never recorded — the revision then keeps whatever
// status it has, and `RevisionNote` says so.
type PublishAttemptResolution struct {
	Resolution          string `json:"resolution"`
	ObservedEnginePhase string `json:"observed_engine_phase"`
	// ReleasedBy is the actor the audit row was actually signed with, echoed back so the
	// operator reads the name the system recorded rather than the one the console believes
	// it is. The two differ exactly when a proxy or an impersonating session is in play,
	// and that difference is the thing an audit exists to make visible.
	ReleasedBy             string                      `json:"released_by"`
	ResolvedAt             time.Time                   `json:"resolved_at"`
	Attempt                model.VersionPublishAttempt `json:"attempt"`
	RevisionStatusRestored string                      `json:"revision_status_restored,omitempty"`
	RevisionNote           string                      `json:"revision_note,omitempty"`
}

// ListDatasetPublishAttempts answers "who in this dataset is waiting on a human, and
// what can the row prove?". It reads only open attempts, then buckets them with one
// predicate; totals are computed before the filter, like the publish queue, because a
// filtered page must not pretend to be the whole answer.
func (s *Service) ListDatasetPublishAttempts(ctx context.Context, tenantID, datasetID string, filter PublishAttemptFilter, page, pageSize int, actorIDs ...string) (*PublishAttemptList, error) {
	state := strings.TrimSpace(filter.State)
	if state != "" && !containsString(model.OpenVersionPublishStates(), state) {
		return nil, httperr.BadRequest(40090, "state is not an open publish state")
	}
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	if err := s.enforceBusinessDatasetIDDataScope(ctx, tenantID, knowledgeOpsActorID(actorIDs), dataset.ID); err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	list := &PublishAttemptList{Items: []PublishAttemptItem{}, Page: page, PageSize: pageSize}
	attempts, err := s.Store.ListOpenVersionPublishAttemptsByDataset(ctx, tenantID, dataset.ID)
	if err != nil {
		return nil, err
	}
	if len(attempts) == 0 {
		return list, nil
	}
	documentIDs := make([]string, 0, len(attempts))
	versionIDs := make([]string, 0, len(attempts)*2)
	seenDocument := make(map[string]bool, len(attempts))
	for index := range attempts {
		attempt := attempts[index]
		if !seenDocument[attempt.LogicalDocumentID] {
			seenDocument[attempt.LogicalDocumentID] = true
			documentIDs = append(documentIDs, attempt.LogicalDocumentID)
		}
		versionIDs = append(versionIDs, attempt.NewVersionID)
		if attempt.PreviousVersionID != nil && *attempt.PreviousVersionID != "" {
			versionIDs = append(versionIDs, *attempt.PreviousVersionID)
		}
	}
	names, err := s.logicalDocumentNames(ctx, tenantID, documentIDs)
	if err != nil {
		return nil, err
	}
	versions, err := s.Store.ListDocumentVersionsByIDs(ctx, tenantID, versionIDs)
	if err != nil {
		return nil, err
	}
	versionByID := make(map[string]model.DocumentVersion, len(versions))
	for _, version := range versions {
		versionByID[version.ID] = version
	}
	filtered := make([]PublishAttemptItem, 0, len(attempts))
	for index := range attempts {
		attempt := attempts[index]
		refusal := PublishAttemptResolveRefusal(&attempt)
		item := PublishAttemptItem{
			VersionPublishAttempt: attempt,
			DocumentName:          names[attempt.LogicalDocumentID],
			Version:               versionByID[attempt.NewVersionID].Version,
			ProvablePhase:         model.VersionPublishEnginePhase(attempt.State),
			CanResolve:            refusal == "",
			ResolveRefusal:        refusal,
		}
		if attempt.PreviousVersionID != nil {
			item.PreviousVersion = versionByID[*attempt.PreviousVersionID].Version
		}
		list.Totals.Open++
		switch {
		case attempt.State == model.VersionPublishBlocked:
			list.Totals.Blocked++
		case item.CanResolve:
			list.Totals.Resolvable++
		default:
			list.Totals.Reconciling++
		}
		if state != "" && attempt.State != state {
			continue
		}
		if filter.Resolvable != nil && item.CanResolve != *filter.Resolvable {
			continue
		}
		filtered = append(filtered, item)
	}
	start := (page - 1) * pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	list.Items = filtered[start:end]
	return list, nil
}

// ResolveVersionPublishAttempt is the human exit for a held publish (D2). It is a
// release, not a retry: the operator does not ask the engine to do anything, they
// declare what it shows and the service checks that declaration against the same
// durable snapshots the reconciler uses. Nothing is written until the declaration is
// proven, and the write goes through the reconciler's own commit/compensation so the
// ordering rules of doc/306 §8.5 hold for both actors.
func (s *Service) ResolveVersionPublishAttempt(ctx context.Context, tenantID, userID, logicalDocumentID, attemptID string, input PublishAttemptResolutionInput) (*PublishAttemptResolution, error) {
	resolution := strings.TrimSpace(input.Resolution)
	if !containsString(PublishResolutions(), resolution) {
		return nil, httperr.BadRequest(40090, "resolution must be applied or not_applied")
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len(reason) > 512 {
		return nil, httperr.BadRequest(40090, "reason must contain 1 to 512 characters")
	}
	logical, err := s.Store.GetLogicalDocument(ctx, tenantID, logicalDocumentID)
	if err != nil {
		return nil, err
	}
	if logical == nil {
		return nil, httperr.NotFound("logical document not found")
	}
	attempt, err := s.Store.GetVersionPublishAttempt(ctx, tenantID, attemptID)
	if err != nil {
		return nil, err
	}
	if attempt == nil || attempt.LogicalDocumentID != logical.ID {
		return nil, httperr.NotFound("publish attempt not found")
	}
	if refusal := PublishAttemptResolveRefusal(attempt); refusal != "" {
		return nil, httperr.New(409, httperr.CodePublishAttemptNotResolvable, refusal)
	}
	newVersion, err := s.Store.GetDocumentVersion(ctx, tenantID, attempt.NewVersionID)
	if err != nil {
		return nil, err
	}
	if newVersion == nil {
		return nil, httperr.NotFound("document version not found")
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, tenantID, logical.DatasetID)
	if err != nil {
		return nil, err
	}
	if datasetLink == nil {
		return nil, httperr.NotFound("dataset not found")
	}
	var previous *model.DocumentVersion
	if attempt.PreviousVersionID != nil && *attempt.PreviousVersionID != "" {
		previous, err = s.Store.GetDocumentVersion(ctx, tenantID, *attempt.PreviousVersionID)
		if err != nil {
			return nil, err
		}
		if previous == nil {
			return nil, httperr.NotFound("previous document version not found")
		}
	}
	now := time.Now().UTC()
	proof, err := s.revisionServingProof(ctx, datasetLink, attempt, newVersion)
	if err != nil {
		return nil, httperr.New(502, 50200, "read RAGFlow document metadata failed")
	}
	actor := publishActor{
		userID:                 userID,
		commitAction:           "document_version.publish.released",
		compensateAction:       "document_version.publish.released",
		mayLeaveRevisionStatus: true,
		detail: map[string]interface{}{
			"released_by": userID,
			"resolution":  resolution,
			"reason":      reason,
		},
	}
	result := &PublishAttemptResolution{
		Resolution:          resolution,
		ObservedEnginePhase: proof.Serving.Phase,
		ReleasedBy:          userID,
		ResolvedAt:          now,
	}
	switch resolution {
	case PublishResolutionApplied:
		// "Done" needs both halves: the new metadata AND a document that is being
		// served. Committing on the metadata alone would publish a document retrieval
		// filters out — the same zero-result state §8.5 exists to prevent.
		if proof.Serving.Phase != model.VersionPublishEngineApplied {
			return nil, httperr.New(409, httperr.CodePublishAttemptEngineMismatch,
				"the engine does not hold this revision: "+proof.Serving.Detail)
		}
		if _, err := s.commitVersionPublish(ctx, attempt, logical, datasetLink, newVersion, previous, now, actor); err != nil {
			return nil, err
		}
	case PublishResolutionNotApplied:
		// "Untouched" is the metadata question, and only that question: a document that
		// was written and then disabled is not untouched, and rolling the revision back
		// under it would leave a revision history that describes a different engine than
		// the one that exists.
		if proof.Metadata.Phase != model.VersionPublishEngineNotApplied {
			return nil, httperr.New(409, httperr.CodePublishAttemptEngineMismatch,
				"the engine is not provably untouched: "+proof.Metadata.Detail)
		}
		restored, err := s.compensateVersionPublish(ctx, attempt, logical, newVersion, previous, now, nil, actor)
		if err != nil {
			return nil, err
		}
		result.RevisionStatusRestored = restored
		if restored == "" {
			result.RevisionNote = "the attempt does not record the revision's pre-publish status, so the revision was left as it is; move it with the version transition endpoint"
		}
	}
	result.Attempt = *attempt
	return result, nil
}

// publishEngineProof is two answers, not one, because the release accepts a
// different proof for each declaration:
//
//	Metadata  — what the durable snapshots say the metadata shows (the reconciler's own
//	            comparison, `publishMetadataVerdict`);
//	Serving   — that same answer folded through the enable flag
//	            (`publishEnabledVerdict`), i.e. "is anything actually served".
//
// `applied` needs Serving; `not_applied` needs Metadata. One verdict would force one of
// the two declarations to accept a weaker proof than the sentence it claims.
type publishEngineProof struct {
	Metadata publishEngineVerdict
	Serving  publishEngineVerdict
}

// revisionServingProof reads the engine through the same two pure functions the
// reconciler uses, so a human cannot finish a publish on evidence a worker would have
// refused. A read failure is an error rather than `unknown`, because the caller must
// answer 502 — "I could not look" may not be turned into a refusal that reads like
// evidence.
func (s *Service) revisionServingProof(ctx context.Context, datasetLink *model.DatasetLink, attempt *model.VersionPublishAttempt, newVersion *model.DocumentVersion) (publishEngineProof, error) {
	observed, err := s.observedVersionPublishPhase(ctx, attempt)
	if err != nil {
		return publishEngineProof{}, err
	}
	metadata := publishMetadataVerdict(observed)
	proof := publishEngineProof{Metadata: metadata, Serving: metadata}
	if metadata.Phase != model.VersionPublishEngineApplied {
		return proof, nil
	}
	enabled, found, probeErr := s.engineDocumentEnabled(ctx, datasetLink.RAGFlowDatasetID, newVersion.RAGFlowDocumentID)
	if probeErr != nil {
		return publishEngineProof{}, probeErr
	}
	proof.Serving = publishEnabledVerdict(metadata, enabled, found)
	return proof, nil
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

const (
	versionPublishReconcileInterval = time.Minute
	versionPublishReconcileIdleFor  = time.Minute
	versionPublishReconcileLease    = 5 * time.Minute
	versionPublishReconcileBatch    = 10
	versionPublishMaxAttempts       = 5
)

type versionPublishSnapshot struct {
	Desired  map[string]map[string]interface{}
	Rollback map[string]map[string]interface{}
}

// ProcessVersionPublishReconciler recovers publish attempts that survived a
// crash between Transaction A, RAGFlow metadata replacement, and Transaction B.
// It only rewrites RAGFlow metadata when the observed state matches one of the
// two durable snapshots; ambiguous state always becomes manual review.
func (s *Service) ProcessVersionPublishReconciler(ctx context.Context, limit int) error {
	if limit <= 0 {
		limit = versionPublishReconcileBatch
	}
	now := time.Now().UTC()
	attempts, err := s.Store.ClaimDueVersionPublishAttempts(
		ctx, limit, now, versionPublishReconcileIdleFor, versionPublishReconcileLease,
	)
	if err != nil {
		return err
	}
	var processErrs []error
	for index := range attempts {
		if err := s.reconcileVersionPublishAttempt(ctx, &attempts[index], now); err != nil {
			processErrs = append(processErrs, err)
		}
	}
	// One publish can leave two debts behind: an open attempt needs a decision, and a
	// committed one may still owe the old document's disable. They are different rows
	// with different predicates, so they are two sweeps, not two branches.
	if err := s.ProcessVersionPublishCleanup(ctx, limit); err != nil {
		processErrs = append(processErrs, err)
	}
	return errors.Join(processErrs...)
}

func (s *Service) reconcileVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt, now time.Time) error {
	logical, err := s.Store.GetLogicalDocument(ctx, attempt.TenantID, attempt.LogicalDocumentID)
	if err != nil {
		return s.retryVersionPublishAttempt(ctx, attempt, err, now)
	}
	if logical == nil {
		return s.reviewVersionPublishAttempt(ctx, attempt, errors.New("logical document not found"), now)
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, attempt.TenantID, logical.DatasetID)
	if err != nil {
		return s.retryVersionPublishAttempt(ctx, attempt, err, now)
	}
	if datasetLink == nil {
		return s.reviewVersionPublishAttempt(ctx, attempt, errors.New("dataset not found"), now)
	}
	newVersion, err := s.Store.GetDocumentVersion(ctx, attempt.TenantID, attempt.NewVersionID)
	if err != nil {
		return s.retryVersionPublishAttempt(ctx, attempt, err, now)
	}
	if newVersion == nil {
		return s.reviewVersionPublishAttempt(ctx, attempt, errors.New("document version not found"), now)
	}
	var previous *model.DocumentVersion
	if attempt.PreviousVersionID != nil && *attempt.PreviousVersionID != "" {
		previous, err = s.Store.GetDocumentVersion(ctx, attempt.TenantID, *attempt.PreviousVersionID)
		if err != nil {
			return s.retryVersionPublishAttempt(ctx, attempt, err, now)
		}
		if previous == nil {
			return s.reviewVersionPublishAttempt(ctx, attempt, errors.New("previous document version not found"), now)
		}
	}
	snapshot, err := decodeVersionPublishSnapshot(attempt)
	if err != nil {
		return s.reviewVersionPublishAttempt(ctx, attempt, err, now)
	}

	observed := map[string]map[string]interface{}{}
	for documentID := range snapshot.Desired {
		metadata, metadataErr := s.RAGFlow.GetDatasetDocumentMetadata(
			ctx, datasetLink.RAGFlowDatasetID, documentID,
		)
		if metadataErr != nil {
			return s.retryVersionPublishAttempt(ctx, attempt, fmt.Errorf("read RAGFlow document metadata: %w", metadataErr), now)
		}
		observed[documentID] = metadata
	}

	var desiredCount, rollbackCount, mismatchCount int
	for documentID, metadata := range observed {
		if equalDocumentMetadata(metadata, snapshot.Desired[documentID]) {
			desiredCount++
		} else if equalDocumentMetadata(metadata, snapshot.Rollback[documentID]) {
			rollbackCount++
		} else {
			mismatchCount++
		}
	}
	if mismatchCount > 0 {
		return s.reviewVersionPublishAttempt(ctx, attempt, errors.New("RAGFlow metadata does not match a durable publish snapshot"), now)
	}

	if rollbackCount == len(observed) {
		// The compensation has already decided whether it could restore a status; a
		// refusal there turns the attempt into `manual_review`, so the reconciler only
		// has to propagate the error.
		_, compensateErr := s.compensateVersionPublish(ctx, attempt, logical, newVersion, previous, now, nil, systemPublishActor())
		return compensateErr
	}
	if desiredCount > 0 && rollbackCount > 0 {
		return s.rollbackPartialVersionPublish(
			ctx, attempt, logical, datasetLink, newVersion, previous, snapshot, observed, now,
		)
	}
	// Metadata matching the desired snapshot is not enough to commit any more: the
	// publish also has to leave the target *enabled* (doc/306 §8.5 step 3). Only
	// attempts written by the publisher that records engine steps are asked for this
	// proof — a legacy row never promised to write the flag, and demanding it
	// retroactively would turn an upgrade into a queue full of manual reviews.
	if attempt.EnginePhase != "" {
		enabled, found, enableErr := s.engineDocumentEnabled(ctx, datasetLink.RAGFlowDatasetID, newVersion.RAGFlowDocumentID)
		if enableErr != nil {
			return s.retryVersionPublishAttempt(ctx, attempt, fmt.Errorf("read target document status: %w", enableErr), now)
		}
		verdict := publishEnabledVerdict(publishMetadataVerdict(model.VersionPublishEngineApplied), enabled, found)
		switch {
		case verdict.Missing:
			return s.reviewVersionPublishAttempt(ctx, attempt, errors.New(verdict.Detail), now)
		case verdict.Phase != model.VersionPublishEngineApplied:
			// Retry through the normal budget instead of committing or compensating: the
			// engine is verifiably *not* serving the new revision, so nothing is online
			// yet, and the honest move is to try the enable again (a fleet hiccup is the
			// common cause). If the budget runs out, the phase is not provably "untouched",
			// so the attempt is held open rather than released.
			return s.retryVersionPublishAttempt(ctx, attempt, errors.New(verdict.Detail), now)
		}
	}
	return s.commitFromReconciler(ctx, attempt, logical, datasetLink, newVersion, previous, now)
}

func (s *Service) rollbackPartialVersionPublish(
	ctx context.Context,
	attempt *model.VersionPublishAttempt,
	logical *model.LogicalDocument,
	datasetLink *model.DatasetLink,
	newVersion, previous *model.DocumentVersion,
	snapshot *versionPublishSnapshot,
	observed map[string]map[string]interface{},
	now time.Time,
) error {
	documents := make([]string, 0, len(snapshot.Desired))
	for documentID, metadata := range observed {
		if equalDocumentMetadata(metadata, snapshot.Desired[documentID]) {
			documents = append(documents, documentID)
		}
	}
	rollbackErr := s.rollbackPublishMetadata(
		ctx, datasetLink.RAGFlowDatasetID, snapshot.Rollback, documents,
	)
	if rollbackErr != nil {
		return s.retryVersionPublishAttempt(
			ctx, attempt, fmt.Errorf("rollback partially updated RAGFlow metadata: %w", rollbackErr), now,
		)
	}
	_, compensateErr := s.compensateVersionPublish(ctx, attempt, logical, newVersion, previous, now, nil, systemPublishActor())
	return compensateErr
}

// publishActor is who finishes a publish attempt that outlived its request. There are
// exactly two: the reconciler, a machine finishing what a crash interrupted, and a
// human releasing a held row (doc/306 §11.4 line 1909 requires that release to be
// audited and to verify the engine first). They share every write of the commit and
// the compensation — the alternative is a second write path with its own ordering
// bugs — and differ only in who the audit row names and in one policy.
type publishActor struct {
	userID string
	// commitAction/compensateAction are audit actions, not HTTP routes. The release
	// path names the human in `detail` as well, because the action alone cannot say
	// which half of a two-part resolution the operator asked for.
	commitAction     string
	compensateAction string
	detail           map[string]interface{}
	// mayLeaveRevisionStatus lets a human release close a row whose pre-publish status
	// the attempt never recorded, leaving the revision where it is and saying so in the
	// answer. The reconciler may not: a status it invents is a second truth nobody
	// signed. A human can still move the revision with the transition endpoint, and
	// the response names that half explicitly (`revision_status_restored` is empty).
	mayLeaveRevisionStatus bool
}

// systemPublishActor is the reconciler: no human, and every finish is recorded as a
// reconciliation so an audit reader can tell recovery from a request.
func systemPublishActor() publishActor {
	return publishActor{
		userID:           "system",
		commitAction:     "document_version.publish",
		compensateAction: "document_version.publish.reconciled",
		detail:           map[string]interface{}{"reconciled": true},
	}
}

func mergePublishActorDetail(base map[string]interface{}, actor publishActor) map[string]interface{} {
	for key, value := range actor.detail {
		base[key] = value
	}
	return base
}

// compensateVersionPublish closes an attempt as `compensated` and puts the revision
// back where it was before the publish. `restoredStatus` is the status actually
// written, which is empty when a human release declined to restore one.
func (s *Service) compensateVersionPublish(
	ctx context.Context,
	attempt *model.VersionPublishAttempt,
	logical *model.LogicalDocument,
	newVersion, previous *model.DocumentVersion,
	now time.Time,
	rollbackErr error,
	actor publishActor,
) (restoredStatus string, err error) {
	sourceStatus, statusErr := inferVersionPublishSourceStatus(attempt, newVersion, previous)
	if statusErr != nil && !actor.mayLeaveRevisionStatus {
		// The caller has already proved the engine is back on the rollback snapshot, so
		// nothing is pointed at the new revision — but the revision's own status cannot be
		// restored without inventing one. Guessing `draft` (what this used to do) marks a
		// revision that started as `superseded` as never-published, and the next publish
		// would then be allowed to supersede nothing (doc/306 line 1160). Hand the row to
		// a human with the reason instead; the revision stays `publishing`, which is the
		// one status that says "nobody knows where this is".
		if reviewErr := s.reviewVersionPublishAttempt(ctx, attempt, errors.Join(rollbackErr, statusErr), now); reviewErr != nil {
			return "", reviewErr
		}
		return "", nil
	}
	if statusErr != nil {
		sourceStatus = ""
	}
	attempt.State = model.VersionPublishCompensated
	attempt.LastError = truncatePublishError(rollbackErr)
	attempt.ClaimedAt = nil
	attempt.ClaimExpiresAt = nil
	attempt.UpdatedAt = now
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if sourceStatus != "" {
			changed, updateErr := tx.UpdateDocumentVersionStatus(
				ctx, attempt.TenantID, newVersion.ID, model.DocumentVersionPublishing, sourceStatus,
			)
			if updateErr != nil {
				return updateErr
			}
			if !changed {
				return httperr.New(409, 40995, "target document version changed during rollback")
			}
		}
		if err := tx.UpdateVersionPublishAttempt(ctx, attempt); err != nil {
			return err
		}
		detail := mergePublishActorDetail(map[string]interface{}{
			"logical_document_id": logical.ID,
			"new_version_id":      newVersion.ID,
			"publish_attempt_id":  attempt.ID,
			"source_status":       sourceStatus,
			"reason":              "rollback_state_recovered",
		}, actor)
		if rollbackErr != nil {
			detail["reason"] = "metadata_rollback_failed"
		}
		if sourceStatus == "" {
			// The half that did not happen is a fact of the audit too, and it is the only
			// thing that explains why the revision is still `publishing` afterwards.
			detail["revision_status_restored"] = false
			detail["source_status_error"] = statusErr.Error()
		}
		return tx.CreateAudit(ctx, &model.AuditLog{
			ID: id.New(), TenantID: attempt.TenantID, ActorTenantID: attempt.TenantID,
			TargetTenantID: attempt.TenantID, UserID: actor.userID,
			Action: actor.compensateAction, Resource: "document-version",
			ResourceID: newVersion.ID, DetailJSON: encodeAuditDetail(detail), At: now,
			Result: "SUCCESS", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
		})
	})
	if err != nil {
		return "", err
	}
	return sourceStatus, nil
}

// commitFromReconciler is the reconciler's wrapper around the shared commit: a failed
// commit is retried inside the attempt's budget, and the retry decision stays here so
// the release path can report the same failure to the human instead of hiding it
// behind a lease.
func (s *Service) commitFromReconciler(
	ctx context.Context,
	attempt *model.VersionPublishAttempt,
	logical *model.LogicalDocument,
	datasetLink *model.DatasetLink,
	newVersion, previous *model.DocumentVersion,
	now time.Time,
) error {
	originalState := attempt.State
	if _, err := s.commitVersionPublish(ctx, attempt, logical, datasetLink, newVersion, previous, now, systemPublishActor()); err != nil {
		attempt.State = originalState
		return s.retryVersionPublishAttempt(ctx, attempt, fmt.Errorf("commit reconciled version publish: %w", err), now)
	}
	return nil
}

// commitVersionPublish makes the revision active in the control plane and records the
// publish event. It returns whether the replaced engine document still owes its
// disable (doc/306 §8.5 step 5): a post-commit debt, not a reason to fail the publish.
func (s *Service) commitVersionPublish(
	ctx context.Context,
	attempt *model.VersionPublishAttempt,
	logical *model.LogicalDocument,
	datasetLink *model.DatasetLink,
	newVersion, previous *model.DocumentVersion,
	now time.Time,
	actor publishActor,
) (bool, error) {
	committedAt := now
	newVersion.Status = model.DocumentVersionActive
	newVersion.UpdatedAt = committedAt
	// Same two stamps as the direct publish path: a reconciled commit reaches the
	// same state, so it must leave the same evidence (doc/306 §11.4).
	newVersion.PublishedAt = &committedAt
	if previous != nil {
		previous.Status = model.DocumentVersionSuperseded
		previous.EffectiveTo = &newVersion.EffectiveFrom
		previous.SupersededAt = &committedAt
		previous.UpdatedAt = committedAt
	}
	attempt.State = model.VersionPublishCommitted
	// A reconciled commit reaches the same step as a direct one; recording it keeps
	// `engine_phase` a fact about the engine instead of a fact about which code path
	// happened to run.
	attempt.EnginePhase = model.VersionPublishStepActiveCommitted
	attempt.LastError = ""
	attempt.ClaimedAt = nil
	attempt.ClaimExpiresAt = nil
	attempt.UpdatedAt = committedAt
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if previous != nil {
			changed, updateErr := tx.UpdateDocumentVersionStatus(
				ctx, attempt.TenantID, previous.ID, model.DocumentVersionActive, model.DocumentVersionSuperseded,
			)
			if updateErr != nil {
				return updateErr
			}
			if !changed {
				return httperr.New(409, 40995, "active document version changed during publish")
			}
			if err := tx.UpdateDocumentVersion(ctx, previous); err != nil {
				return err
			}
		}
		changed, updateErr := tx.UpdateDocumentVersionStatus(
			ctx, attempt.TenantID, newVersion.ID, model.DocumentVersionPublishing, model.DocumentVersionActive,
		)
		if updateErr != nil {
			return updateErr
		}
		if !changed {
			return httperr.New(409, 40995, "target document version changed during publish")
		}
		if err := tx.UpdateDocumentVersion(ctx, newVersion); err != nil {
			return err
		}
		if err := tx.UpdateVersionPublishAttempt(ctx, attempt); err != nil {
			return err
		}
		previousVersionID := ""
		if previous != nil {
			previousVersionID = previous.ID
		}
		eventPayload, eventErr := json.Marshal(DocumentVersionPublishedPayload{
			LogicalDocumentID: logical.ID, NewVersionID: newVersion.ID,
			PreviousVersionID: &previousVersionID, NewVersion: newVersion.Version,
			PreviousVersion: previousVersionNo(previous), PublishAttemptID: attempt.ID,
			ContentHash: newVersion.ContentHash,
		})
		if eventErr != nil {
			return eventErr
		}
		if err := tx.CreateOutboxEvent(ctx, &model.OutboxEvent{
			ID: id.New(), TenantID: attempt.TenantID,
			EventType:     model.EventTypeDocumentVersionPublished,
			AggregateType: model.AggregateTypeDocumentVersion, AggregateID: newVersion.ID,
			Payload: string(eventPayload), OccurredAt: committedAt,
			CreatedAt: committedAt, UpdatedAt: committedAt,
		}); err != nil {
			return err
		}
		detailJSON := ""
		if encoded, encodeErr := json.Marshal(mergePublishActorDetail(map[string]interface{}{
			"logical_document_id": logical.ID,
			"published_version":   newVersion.Version,
			"previous_version":    previousVersionNo(previous),
			"publish_attempt_id":  attempt.ID,
		}, actor)); encodeErr == nil {
			detailJSON = string(encoded)
		}
		return tx.CreateAudit(ctx, &model.AuditLog{
			ID: id.New(), TenantID: attempt.TenantID, ActorTenantID: attempt.TenantID,
			TargetTenantID: attempt.TenantID, UserID: actor.userID,
			Action: actor.commitAction, Resource: "document-version",
			ResourceID: newVersion.ID, DetailJSON: detailJSON, At: committedAt,
			Result: "SUCCESS", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
		})
	})
	if err != nil {
		return false, err
	}
	// Same post-commit cleanup as the request path (doc/306 §8.5 step 5). The
	// reconciler used to stop at the control-plane commit, which left the replaced
	// engine document enabled forever whenever recovery — not the request — was the
	// one that finished the publish.
	return s.settlePreviousDocumentAfterPublish(ctx, attempt.TenantID, attempt, datasetLink.RAGFlowDatasetID, previous), nil
}

func (s *Service) retryVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt, cause error, now time.Time) error {
	attempts := attempt.Attempts + 1
	if attempts > versionPublishMaxAttempts {
		phase, phaseErr := s.observedVersionPublishPhase(ctx, attempt)
		if phaseErr == nil && phase == model.VersionPublishEngineNotApplied {
			// The engine is provably untouched, so releasing the coordination record cannot
			// expose a half-published revision to the next publish attempt. This is the only
			// branch that may move the row out of the partial unique index (doc/306 line 1178).
			return s.reviewVersionPublishAttempt(ctx, attempt, cause, now)
		}
		return s.holdVersionPublishAttempt(ctx, attempt, errors.Join(cause, phaseErr), phase, now)
	}
	if err := s.Store.RetryVersionPublishAttempt(ctx, attempt.ID, attempts, truncatePublishError(cause), now); err != nil {
		return err
	}
	attempt.Attempts = attempts
	attempt.LastError = truncatePublishError(cause)
	attempt.ClaimedAt = nil
	attempt.ClaimExpiresAt = nil
	attempt.UpdatedAt = now
	return nil
}

// holdVersionPublishAttempt keeps an attempt open after its retry budget is spent,
// because the engine may already hold the new revision.
//
// `manual_review` would move the row outside the partial unique index
// (`preparing`/`ragflow_updated`), and the index is what makes "one publish at a
// time per document" true in the database rather than in the service. The
// service-level open-attempt check is not a substitute: two concurrent publishers
// both read no open attempt before either insert lands.
//
// It deliberately does not write `blocked_reason`: the claim query only picks up
// attempts whose `blocked_reason` is empty, so writing one here would stop the
// reconciler from ever revisiting the row. doc/306 line 1178 suggests "记录
// blocked_reason 并告警" — read literally against this repository, that sentence
// would freeze the very recovery it asks for, so the field that carries the reason
// is `last_error` and the queue-visible reason stays empty (this is not an intent).
func (s *Service) holdVersionPublishAttempt(
	ctx context.Context, attempt *model.VersionPublishAttempt, cause error, phase string, now time.Time,
) error {
	firstHold := attempt.Attempts <= versionPublishMaxAttempts
	attempt.LastError = truncatePublishError(cause)
	if firstHold {
		// `max+1` is the marker for "budget spent, held for reconciliation": attempts
		// stop growing so the reason on the row stays the reason of the last real try.
		attempt.Attempts = versionPublishMaxAttempts + 1
	}
	attempt.ClaimedAt = nil
	attempt.ClaimExpiresAt = nil
	attempt.UpdatedAt = now
	if err := s.Store.UpdateVersionPublishAttempt(ctx, attempt); err != nil {
		return err
	}
	if !firstHold {
		return nil
	}
	if err := s.Store.CreateAudit(ctx, &model.AuditLog{
		ID: id.New(), TenantID: attempt.TenantID, ActorTenantID: attempt.TenantID,
		TargetTenantID: attempt.TenantID, UserID: "system",
		Action: "document_version.publish.awaiting_reconcile", Resource: "document-version",
		ResourceID: attempt.NewVersionID,
		DetailJSON: encodeAuditDetail(map[string]interface{}{
			"publish_attempt_id": attempt.ID,
			"engine_phase":       phase,
			"reason":             "retry_budget_spent_engine_state_not_provably_untouched",
		}), At: now,
		Result: "NEEDS_REVIEW", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
	}); err != nil {
		return err
	}
	if alertErr := s.RecordAlert(ctx, notify.Event{
		ID: id.New(), Title: "Version publish is waiting for reconciliation", Severity: "warn",
		Type: "document_version.publish.awaiting_reconcile", TenantID: attempt.TenantID,
		Resource: "document-version", ResourceID: attempt.NewVersionID,
		Detail: "A version publish used up its retry budget while the engine could not be proven to have been left untouched. " +
			"The publish slot stays closed until the reconciler clears it; do not start another publish for this document.",
		OccurredAt: now,
		Fields: map[string]string{
			"logical_document_id": attempt.LogicalDocumentID,
			"publish_attempt_id":  attempt.ID,
			"new_version_id":      attempt.NewVersionID,
			"engine_phase":        phase,
		},
	}); alertErr != nil {
		logger.Warn("failed to record version publish awaiting-reconcile alert", "attempt_id", attempt.ID, "error", alertErr)
	}
	return nil
}

// observedVersionPublishPhase answers the reconciler's question — where is the
// engine really — by comparing live metadata against the attempt's two durable
// snapshots. It is the only phase source allowed to decide whether the publish slot
// may be released: `VersionPublishEnginePhase` reads what the row *says*, and a row
// that says `preparing` can still have written the engine before it crashed.
//
// A read that fails is `unknown`, never `not_applied`: "I could not look" is not
// evidence that nothing was written.
func (s *Service) observedVersionPublishPhase(ctx context.Context, attempt *model.VersionPublishAttempt) (string, error) {
	logical, err := s.Store.GetLogicalDocument(ctx, attempt.TenantID, attempt.LogicalDocumentID)
	if err != nil {
		return model.VersionPublishEngineUnknown, err
	}
	if logical == nil {
		return model.VersionPublishEngineUnknown, errors.New("logical document not found")
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, attempt.TenantID, logical.DatasetID)
	if err != nil {
		return model.VersionPublishEngineUnknown, err
	}
	if datasetLink == nil {
		return model.VersionPublishEngineUnknown, errors.New("dataset not found")
	}
	snapshot, err := decodeVersionPublishSnapshot(attempt)
	if err != nil {
		return model.VersionPublishEngineUnknown, err
	}
	var desired, rollback, other int
	for documentID := range snapshot.Desired {
		metadata, metadataErr := s.RAGFlow.GetDatasetDocumentMetadata(ctx, datasetLink.RAGFlowDatasetID, documentID)
		if metadataErr != nil {
			return model.VersionPublishEngineUnknown, fmt.Errorf("read RAGFlow document metadata: %w", metadataErr)
		}
		switch {
		case equalDocumentMetadata(metadata, snapshot.Desired[documentID]):
			desired++
		case equalDocumentMetadata(metadata, snapshot.Rollback[documentID]):
			rollback++
		default:
			other++
		}
	}
	switch {
	case other > 0 || (desired > 0 && rollback > 0):
		// Neither snapshot describes the engine: someone else wrote it. Releasing the
		// slot here would let a new publish start on top of an unexplained state.
		return model.VersionPublishEngineUnknown, nil
	case desired == len(snapshot.Desired):
		return model.VersionPublishEngineApplied, nil
	default:
		return model.VersionPublishEngineNotApplied, nil
	}
}

func (s *Service) reviewVersionPublishAttempt(ctx context.Context, attempt *model.VersionPublishAttempt, cause error, now time.Time) error {
	attempt.State = model.VersionPublishManualReview
	attempt.LastError = truncatePublishError(cause)
	attempt.ClaimedAt = nil
	attempt.ClaimExpiresAt = nil
	attempt.UpdatedAt = now
	err := s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if err := tx.UpdateVersionPublishAttempt(ctx, attempt); err != nil {
			return err
		}
		return tx.CreateAudit(ctx, &model.AuditLog{
			ID: id.New(), TenantID: attempt.TenantID, ActorTenantID: attempt.TenantID,
			TargetTenantID: attempt.TenantID, UserID: "system",
			Action: "document_version.publish.manual_review", Resource: "document-version",
			ResourceID: attempt.NewVersionID,
			DetailJSON: encodeAuditDetail(map[string]interface{}{
				"publish_attempt_id": attempt.ID,
				"reason":             "reconciliation_requires_manual_review",
			}), At: now,
			Result: "NEEDS_REVIEW", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
		})
	})
	if err != nil {
		return err
	}
	if alertErr := s.RecordAlert(ctx, notify.Event{
		ID: id.New(), Title: "Version publish requires manual review", Severity: "warn",
		Type: "document_version.publish.manual_review", TenantID: attempt.TenantID,
		Resource: "document-version", ResourceID: attempt.NewVersionID,
		Detail:     "A recovered version publish could not be resolved safely from durable snapshots; review RAGFlow metadata before retrying.",
		OccurredAt: now,
		Fields: map[string]string{
			"logical_document_id": attempt.LogicalDocumentID,
			"publish_attempt_id":  attempt.ID,
			"new_version_id":      attempt.NewVersionID,
		},
	}); alertErr != nil {
		logger.Warn("failed to record version publish manual review alert", "attempt_id", attempt.ID, "error", alertErr)
	}
	return nil
}

func decodeVersionPublishSnapshot(attempt *model.VersionPublishAttempt) (*versionPublishSnapshot, error) {
	desired := map[string]map[string]interface{}{}
	rollback := map[string]map[string]interface{}{}
	if strings.TrimSpace(attempt.DesiredMetadata) != "" {
		if err := json.Unmarshal([]byte(attempt.DesiredMetadata), &desired); err != nil {
			return nil, fmt.Errorf("decode desired version publish metadata: %w", err)
		}
	}
	if strings.TrimSpace(attempt.RollbackMetadata) != "" {
		if err := json.Unmarshal([]byte(attempt.RollbackMetadata), &rollback); err != nil {
			return nil, fmt.Errorf("decode rollback version publish metadata: %w", err)
		}
	}
	if len(desired) == 0 {
		return nil, errors.New("desired version publish metadata is missing")
	}
	for documentID, metadata := range desired {
		if metadata == nil {
			desired[documentID] = map[string]interface{}{}
		}
	}
	for documentID, metadata := range rollback {
		if metadata == nil {
			rollback[documentID] = map[string]interface{}{}
		}
	}
	for documentID := range desired {
		if _, exists := rollback[documentID]; !exists {
			return nil, fmt.Errorf("rollback version publish metadata is missing document %s", documentID)
		}
	}
	return &versionPublishSnapshot{Desired: desired, Rollback: rollback}, nil
}

func equalDocumentMetadata(actual, expected map[string]interface{}) bool {
	if expected == nil {
		expected = map[string]interface{}{}
	}
	if actual == nil {
		actual = map[string]interface{}{}
	}
	actualJSON, actualErr := json.Marshal(actual)
	expectedJSON, expectedErr := json.Marshal(expected)
	return actualErr == nil && expectedErr == nil && string(actualJSON) == string(expectedJSON)
}

func encodeAuditDetail(detail map[string]interface{}) string {
	encoded, err := json.Marshal(detail)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// errVersionPublishSourceStatusUnknown is the one compensation outcome the recovery
// path may not invent. It is exported to nobody: the reason travels to the operator
// through `last_error` and the audit row, and the test asserts it by text.
var errVersionPublishSourceStatusUnknown = errors.New("publish attempt does not record the revision's pre-publish status")

func inferVersionPublishSourceStatus(attempt *model.VersionPublishAttempt, newVersion, previous *model.DocumentVersion) (string, error) {
	switch status := strings.TrimSpace(attempt.SourceStatus); status {
	case model.DocumentVersionDraft, model.DocumentVersionSuperseded:
		return status, nil
	case "":
		// Fall through: an attempt written before `source_status` was filled in can still
		// be recovered from the previous revision it declares to supersede.
	default:
		return "", fmt.Errorf("%w: %q is not a publishable source status", errVersionPublishSourceStatusUnknown, status)
	}
	if previous != nil && newVersion.SupersedesVersion != nil && *newVersion.SupersedesVersion == previous.Version {
		return model.DocumentVersionSuperseded, nil
	}
	return "", fmt.Errorf(
		"%w: attempt %s has no source_status and no previous revision to restore to",
		errVersionPublishSourceStatusUnknown, attempt.ID,
	)
}

// ScheduleVersionPublishReconciler arms the platform-wide recurring recovery
// scan. It never keeps two active jobs for the same task kind.
func (s *Service) ScheduleVersionPublishReconciler(ctx context.Context, excludeID string) (bool, error) {
	if s.Runner == nil {
		return false, httperr.Internal("async worker not initialized")
	}
	active, err := s.Store.CountActiveJobsExcept(ctx, model.JobKindVersionPublishReconcile, SystemTenantID, excludeID)
	if err != nil {
		return false, err
	}
	if active > 0 {
		return false, nil
	}
	runAfter := time.Now().UTC().Add(versionPublishReconcileInterval)
	return s.Runner.Enqueue(ctx, model.JobKindVersionPublishReconcile,
		"version_publish_reconcile:"+time.Now().UTC().Format("20060102T150405Z"),
		SystemTenantID, "", runAfter, 0,
	)
}

type versionPublishReconcileWorker struct {
	svc *Service
}

func (w *versionPublishReconcileWorker) Kind() string {
	return model.JobKindVersionPublishReconcile
}

func (w *versionPublishReconcileWorker) Run(ctx context.Context, job *model.Job) error {
	if err := w.svc.ProcessVersionPublishReconciler(ctx, versionPublishReconcileBatch); err != nil {
		logger.Warn("version publish reconcile failed", "job_id", job.ID, "error", err)
		return err
	}
	if _, err := w.svc.ScheduleVersionPublishReconciler(ctx, job.ID); err != nil {
		logger.Warn("version publish reconcile reschedule failed", "job_id", job.ID, "error", err)
		return err
	}
	return nil
}

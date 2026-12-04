package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/notify"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/pkg/logger"
)

// The engine half of a publish (doc/306 §8.5 steps 3-5).
//
// The control plane alone cannot say whether a document is online: RAGFlow serves
// what *its* `status` flag says, and this project published revisions for two
// releases without ever writing that flag. The result was a revision marked
// `active` whose document the engine still refused to retrieve — the pair of
// answers §8.5 exists to collapse into one.
//
// Three rules keep the two sides from disagreeing:
//
//  1. Enable the target *before* the control plane commits. If the flag cannot be
//     set, the database must not say `active`, because a filter that trusts the
//     database would then drop every chunk.
//  2. Never roll the target back after the commit. That window has the old
//     revision hidden by the active filter and the new one unreachable, which is
//     the zero-result window §8.5 forbids.
//  3. Disabling the previous document is *cleanup*, not part of the publish. Its
//     failure is recorded as a debt on the attempt (`old_cleanup_pending`) and
//     retried by the reconciler; it is never reported as a failed publish.
const versionPublishCleanupBatch = 10

// publishEngineVerdict is the closed answer to "does the engine already serve the
// revision this attempt was going to publish?". It is derived in one place because
// two very different callers ask it — the reconciler, on its own schedule, and a human
// releasing a held row — and an operator's declaration must not be checked against a
// weaker proof than the machine uses.
type publishEngineVerdict struct {
	Phase string
	// Detail names the evidence. A refusal quotes it instead of saying "it did not
	// match", which is the sentence that makes operators re-check everything.
	Detail string
	// Missing says the target engine document is gone. That is not a phase: a publish
	// cannot be committed against an id the engine no longer has, and it cannot be
	// compensated by guessing either.
	Missing bool
}

// publishMetadataVerdict turns the metadata comparison into an answer. `unknown` covers
// both "neither durable snapshot" and "the two snapshots disagree document by document"
// — in each case someone else wrote the engine and no phase may be claimed.
func publishMetadataVerdict(observedPhase string) publishEngineVerdict {
	switch observedPhase {
	case model.VersionPublishEngineApplied:
		return publishEngineVerdict{
			Phase:  model.VersionPublishEngineApplied,
			Detail: "RAGFlow metadata matches the desired publish snapshot",
		}
	case model.VersionPublishEngineNotApplied:
		return publishEngineVerdict{
			Phase:  model.VersionPublishEngineNotApplied,
			Detail: "RAGFlow metadata still matches the rollback snapshot",
		}
	default:
		return publishEngineVerdict{
			Phase:  model.VersionPublishEngineUnknown,
			Detail: "RAGFlow metadata matches neither durable publish snapshot",
		}
	}
}

// publishEnabledVerdict refines a metadata verdict with the engine's enable flag
// (doc/306 §8.5 step 3). Metadata that matches while the document is disabled means the
// engine is *not* serving the revision, so `applied` would be a lie: the control plane
// would point `active` at a document retrieval filters out.
func publishEnabledVerdict(base publishEngineVerdict, enabled, found bool) publishEngineVerdict {
	if base.Phase != model.VersionPublishEngineApplied {
		return base
	}
	if !found {
		return publishEngineVerdict{
			Phase:   model.VersionPublishEngineUnknown,
			Detail:  "target RAGFlow document no longer exists",
			Missing: true,
		}
	}
	if !enabled {
		return publishEngineVerdict{
			Phase:  model.VersionPublishEngineNotApplied,
			Detail: "RAGFlow holds the new metadata but the document is disabled, so nothing is being served",
		}
	}
	return publishEngineVerdict{
		Phase:  model.VersionPublishEngineApplied,
		Detail: "RAGFlow holds the new metadata and the document is enabled",
	}
}

// engineDocumentEnabled asks the engine what it currently believes.
//
// `found=false` is a distinct answer from `enabled=false`: a document missing from
// the listing is not a disabled document, and treating the two the same would let a
// publish "succeed" against an id the engine no longer has.
func (s *Service) engineDocumentEnabled(ctx context.Context, datasetID, documentID string) (enabled, found bool, err error) {
	documents, err := s.RAGFlow.ListDocuments(ctx, datasetID)
	if err != nil {
		return false, false, fmt.Errorf("list RAGFlow documents: %w", err)
	}
	for _, document := range documents {
		if document.ID == documentID {
			return document.Enabled == "1", true, nil
		}
	}
	return false, false, nil
}

// ensurePublishTargetEnabled sets the engine flag on the revision that is about to
// become active. It is idempotent: a document that is already enabled costs one
// read and no write, which matters because the same revision can be retried after
// a crash between the engine call and the control-plane commit.
func (s *Service) ensurePublishTargetEnabled(ctx context.Context, datasetID string, version *model.DocumentVersion) error {
	if s.RAGFlow.Name() == "mock" {
		// The mock keeps no flag: it answers `enabled` for everything it lists. The
		// call is skipped rather than faked so a test that asserts the *order* of
		// engine writes never sees a write the real engine would not receive.
		return nil
	}
	enabled, found, err := s.engineDocumentEnabled(ctx, datasetID, version.RAGFlowDocumentID)
	if err != nil {
		return err
	}
	if !found {
		return httperr.New(502, 50331, "the target document is missing from the engine")
	}
	if enabled {
		return nil
	}
	if err := s.RAGFlow.SetDocumentsStatus(ctx, datasetID, []string{version.RAGFlowDocumentID}, true); err != nil {
		return httperr.New(502, 50331, "enabling the target document failed")
	}
	return nil
}

// disableSupersededPublishDocument turns off the *previous* engine document once
// the control plane points at the new one.
//
// The guard is the second half of doc/306 §8.5's retry rule: a cleanup that runs
// after a crash may find that the "previous" revision has meanwhile been restored
// and is active again. Disabling it then would take the online revision offline to
// satisfy a stale debt, so a previous that is no longer `superseded` is left alone.
func (s *Service) disableSupersededPublishDocument(ctx context.Context, datasetID string, previous *model.DocumentVersion) error {
	if previous == nil || previous.RAGFlowDocumentID == "" {
		return nil
	}
	if previous.Status != model.DocumentVersionSuperseded {
		// Not an error: this is the guard doing its job, and the caller's debt is
		// settled (there is nothing to disable).
		return nil
	}
	if s.RAGFlow.Name() == "mock" {
		return nil
	}
	if err := s.RAGFlow.SetDocumentsStatus(ctx, datasetID, []string{previous.RAGFlowDocumentID}, false); err != nil {
		return httperr.New(502, 50206, "disabling the replaced document failed")
	}
	return nil
}

// recordPublishEngineStep stamps the attempt with the step it just completed.
//
// A failure to write the stamp is logged and swallowed on the *cleanup* path (the
// publish already committed; the debt will be retried by the next cleanup sweep)
// but returned everywhere else, because a step nobody recorded is a step the
// reconciler will guess about.
func (s *Service) recordPublishEngineStep(ctx context.Context, attempt *model.VersionPublishAttempt, step string, cause error) error {
	if !model.IsVersionPublishStep(step) {
		return fmt.Errorf("unknown publish engine step %q", step)
	}
	attempt.EnginePhase = step
	attempt.LastError = truncatePublishError(cause)
	attempt.UpdatedAt = time.Now().UTC()
	return s.Store.UpdateVersionPublishAttempt(ctx, attempt)
}

// ProcessVersionPublishCleanup retries the post-commit half of §8.5 step 5: a
// committed publish whose previous engine document may still be enabled.
//
// It is separate from ProcessVersionPublishReconciler on purpose. The reconciler
// decides *whether a publish happened*; this sweep finishes one that already did.
// Merging them would make the reconciler's claim query (`state IN preparing/
// ragflow_updated/blocked`) the only entry point for a debt that belongs to a
// `committed` row, i.e. to a publish there is nothing left to decide about.
func (s *Service) ProcessVersionPublishCleanup(ctx context.Context, limit int) error {
	if limit <= 0 {
		limit = versionPublishCleanupBatch
	}
	attempts, err := s.Store.ListVersionPublishAttemptsByEnginePhase(ctx, model.VersionPublishStepOldCleanupPending, limit)
	if err != nil {
		return err
	}
	var errs []error
	for index := range attempts {
		if err := s.finishVersionPublishCleanup(ctx, &attempts[index]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) finishVersionPublishCleanup(ctx context.Context, attempt *model.VersionPublishAttempt) error {
	now := time.Now().UTC()
	logical, err := s.Store.GetLogicalDocument(ctx, attempt.TenantID, attempt.LogicalDocumentID)
	if err != nil {
		return err
	}
	if logical == nil {
		// The document is gone: there is no engine document to disable that anyone
		// could still read through this revision. Settle the debt instead of
		// retrying it forever.
		return s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldDisabled, nil)
	}
	datasetLink, err := s.Store.GetDatasetLink(ctx, attempt.TenantID, logical.DatasetID)
	if err != nil {
		return err
	}
	if datasetLink == nil {
		return s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldDisabled, nil)
	}
	var previous *model.DocumentVersion
	if attempt.PreviousVersionID != nil && *attempt.PreviousVersionID != "" {
		previous, err = s.Store.GetDocumentVersion(ctx, attempt.TenantID, *attempt.PreviousVersionID)
		if err != nil {
			return err
		}
	}
	if err := s.disableSupersededPublishDocument(ctx, datasetLink.RAGFlowDatasetID, previous); err != nil {
		attempt.Attempts++
		attempt.UpdatedAt = now
		if updateErr := s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldCleanupPending, err); updateErr != nil {
			return errors.Join(err, updateErr)
		}
		return err
	}
	if err := s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldDisabled, nil); err != nil {
		return err
	}
	detailJSON := encodeAuditDetail(map[string]interface{}{
		"publish_attempt_id":  attempt.ID,
		"engine_phase":        model.VersionPublishStepOldDisabled,
		"previous_version_id": derefVersionID(attempt.PreviousVersionID),
	})
	if auditErr := s.Store.CreateAudit(ctx, &model.AuditLog{
		ID: id.New(), TenantID: attempt.TenantID, ActorTenantID: attempt.TenantID,
		TargetTenantID: attempt.TenantID, UserID: "system",
		Action: "document_version.publish.old_cleanup", Resource: "document-version",
		ResourceID: attempt.NewVersionID, DetailJSON: detailJSON, At: now,
		Result: "SUCCESS", AuthorizationDecision: "ALLOW", AuthorizationPolicyVersion: "explicit-rbac-v1",
	}); auditErr != nil {
		logger.Warn("failed to audit version publish cleanup", "attempt_id", attempt.ID, "error", auditErr)
	}
	return nil
}

// settlePreviousDocumentAfterPublish is the one place that closes out §8.5 step 5,
// shared by the request path and the reconciler so the two cannot disagree about
// what "published with a pending cleanup" means.
//
// It returns true only when the disable was attempted and failed. Callers must treat
// that as a *successful* publish: the revision is active, the active-version filter
// hides the old chunks, and the debt sits on the attempt for the next cleanup sweep.
func (s *Service) settlePreviousDocumentAfterPublish(
	ctx context.Context, tenantID string, attempt *model.VersionPublishAttempt,
	datasetID string, previous *model.DocumentVersion,
) bool {
	if previous == nil {
		return false
	}
	if cleanupErr := s.disableSupersededPublishDocument(ctx, datasetID, previous); cleanupErr != nil {
		if updateErr := s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldCleanupPending, cleanupErr); updateErr != nil {
			logger.Warn("failed to record pending old-document cleanup",
				"attempt_id", attempt.ID, "error", updateErr)
		}
		if alertErr := s.RecordAlert(ctx, notify.Event{
			ID: id.New(), Title: "Version published but the previous document is still enabled", Severity: "warn",
			Type: "document_version.publish.old_cleanup_pending", TenantID: tenantID,
			Resource: "document-version", ResourceID: attempt.NewVersionID,
			Detail:     "The new revision is active; the replaced engine document could not be disabled. Retrieval already hides it through the active-version filter, and the reconciler will retry the disable.",
			OccurredAt: time.Now().UTC(),
			Fields: map[string]string{
				"logical_document_id":       attempt.LogicalDocumentID,
				"publish_attempt_id":        attempt.ID,
				"new_version_id":            attempt.NewVersionID,
				"previous_ragflow_document": previous.RAGFlowDocumentID,
			},
		}); alertErr != nil {
			logger.Warn("failed to record old-cleanup alert", "attempt_id", attempt.ID, "error", alertErr)
		}
		return true
	}
	if updateErr := s.recordPublishEngineStep(ctx, attempt, model.VersionPublishStepOldDisabled, nil); updateErr != nil {
		// The cleanup happened; only the stamp is missing. Retrying the stamp is cheap
		// and harmless, so report it but do not fail the publish.
		logger.Warn("failed to stamp the old-document disable",
			"attempt_id", attempt.ID, "error", updateErr)
	}
	return false
}

func derefVersionID(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

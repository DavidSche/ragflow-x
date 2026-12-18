package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/id"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// The second half of doc/419 row 26: registration says "the engine has these bytes",
// and this says "readers get them".
//
// Why the half is needed at all. `changeEventReleaseVerdict` (change_event_release.go,
// doc/371 §1 B-1) publishes a change event only when the ledger says `active` **and**
// the release table agrees — and it reads a `draft` revision as "nobody has published
// it, so readers cannot see this change", terminal, dead letter. That rule was written
// when a revision row could only come from an explicit publish, so `draft` really did
// mean "not served". Ingestion now registers one per ingested revision (row 26), and
// the incremental chain is what puts that revision online: the same scan that flips the
// ledger to `active`/verified has already enabled the staged engine document and, on
// the next pass, disables the one it replaced. Leaving the revision at `draft` would
// therefore make every connector change event a dead letter — an event announcing
// content readers *can* see, refused because a row nobody wrote says they cannot.
//
// So the two tables are moved together, in the one place that decides the ledger is
// active and verified. The release row is not derived from the ledger (that is what B-1
// exists to prevent); it is written by the plane that actually performs the switch, at
// the moment it performs it. What this path does *not* write, and why:
//
//   - a `VersionPublishAttempt` — there is no publish to compensate. The engine switch
//     here is the ledger's (enable staged → disable replaced) and it is idempotent per
//     scan, not a two-phase commit with metadata rollback.
//   - the engine metadata label (`rgx_version`/`rgx_status`, doc/306 §8.5) — that label
//     exists so retrieval can push the active-version filter down to the engine.
//     Without it the same filter is applied after retrieval (`PostFiltered` in
//     `KnowledgeStrategyVersionResolution`), which is the documented fallback; writing
//     a label from here would be a second writer of publish metadata with no rollback.
//   - `DocumentVersionPublished` outbox events — that type names a publish attempt it
//     can cite, and an ingested activation has none. Instead this path writes a
//     `DocumentVersionActivated` outbox event in the same transaction as the status
//     change, citing the incremental ledger row and revision that caused it. Its
//     consumer runs the same evidence-staleness mark as the published event, so an
//     ingested revision reaches downstream evaluation without faking an attempt id.

// errRevisionActivationRaced is not a failure: another writer moved the revision while
// this scan was between reading it and writing it. The scan's job is to observe, and
// the row it observed has since been superseded by a decision it is not allowed to undo.
var errRevisionActivationRaced = errors.New("document version changed during activation")

// activateIngestedRevision moves the revision behind one engine document from `draft`
// to `active`, retiring the revision it replaces, when the incremental chain has just
// declared the engine document live.
//
// `governed` is the release snapshot the scan read before it looped; it is updated in
// place on success, because the settle that runs right after this call asks the same
// question ("is this revision retired?") and a stale answer would refuse to disable the
// engine document this activation just replaced — leaving both revisions served for a
// whole scan interval.
func (s *Service) activateIngestedRevision(
	ctx context.Context, tenantID string,
	siblings []*model.IncrementalLedger, current *model.IncrementalLedger,
	at time.Time, governed *governedReleases,
) error {
	ledger := current
	if ledger.RAGFlowDocumentID == "" {
		return nil
	}
	// Only the source's *current* revision may be activated. A source key keeps one row per
	// revision, and the older rows are settled (marked replaced) after the newest one goes
	// live; an older row that is still `active` in the ledger — because its release row was
	// demoted, or because the settle refused to touch it — is not this scan's to publish.
	// Same predicate as the settle's sibling filter, so the two cannot disagree about which
	// revision a source is on.
	for _, sibling := range siblings {
		if sibling.ID == ledger.ID || sibling.Revision <= ledger.Revision {
			continue
		}
		switch sibling.State {
		case model.IncrementalStateReplaced, model.IncrementalStateDeleted, model.IncrementalStateTombstone:
			continue
		}
		return nil
	}
	version, err := s.Store.GetDocumentVersionByRAGFlowDocument(ctx, tenantID, ledger.RAGFlowDocumentID)
	if err != nil {
		return err
	}
	if version == nil {
		// No revision behind this engine document. That is the legacy/public shape the
		// release rule already treats as "the ledger is the only word there is", so there
		// is nothing here to move and nothing to invent.
		return nil
	}
	if version.Status != model.DocumentVersionDraft {
		// `active` means a previous scan (or a person) already published it; `publishing`
		// means the publish path owns it right now; the rest are terminal. In every case
		// this scan is not the writer.
		return nil
	}
	previous, err := s.Store.GetActiveDocumentVersion(ctx, tenantID, version.LogicalDocumentID)
	if err != nil {
		return err
	}
	if previous != nil && previous.ID == version.ID {
		return nil
	}
	if previous != nil {
		// A revision somebody *published* is a revision somebody is serving on purpose —
		// the publish path is the only writer that reaches `active` and it always records
		// an attempt, so an attempt is the structural form of "a person decided this".
		// The chain may retire its own lineage (each revision it activated leaves no
		// attempt) but it may not undo a person's restore or rollback behind their back:
		// that is the same red line the scan refuses to cross when it declines to
		// re-enable a document a human disabled. The ingested revision stays a draft, and
		// its change event dead-letters with "nobody has published it" — the sentence
		// that is true and actionable in exactly this state.
		published, err := s.Store.CountVersionPublishAttempts(ctx, tenantID, previous.ID)
		if err != nil {
			return err
		}
		if published > 0 {
			return nil
		}
	}
	// The same interval rule the publish path applies, from the same function: an
	// ingested revision whose `effective_from` overlaps a revision nobody retired is a
	// data defect, and activating it would put two revisions in one interval. Refused,
	// not repaired — the scan has no evidence about which interval is intended.
	if err := s.ensureSupersedeVersionOverlap(ctx, tenantID, version.LogicalDocumentID, version, previous); err != nil {
		return err
	}
	committedAt := at.UTC()
	version.Status = model.DocumentVersionActive
	version.PublishedAt = &committedAt
	// doc/419 row 8: `indexed_at` is the moment the engine was observed to have finished
	// indexing this document — which is this one. The scan calls this function from the
	// branch that has just read the parse as done, non-empty and verified, so the stamp is
	// an observation, not an inference from `created_at`. Parsing lag
	// (`staged_at` → here) is therefore real; verification lag collapses to zero on this
	// path, and that is what the same scan having performed the checks before the write
	// means.
	version.IndexedAt = &committedAt
	version.UpdatedAt = committedAt
	if previous != nil {
		previous.Status = model.DocumentVersionSuperseded
		previous.EffectiveTo = &version.EffectiveFrom
		previous.SupersededAt = &committedAt
		previous.UpdatedAt = committedAt
	}
	var previousVersionID *string
	var previousVersion *int64
	if previous != nil {
		idValue, versionValue := previous.ID, previous.Version
		previousVersionID = &idValue
		previousVersion = &versionValue
	}
	eventPayload, err := json.Marshal(DocumentVersionActivatedPayload{
		LogicalDocumentID: version.LogicalDocumentID,
		NewVersionID:      version.ID,
		PreviousVersionID: previousVersionID,
		NewVersion:        version.Version,
		PreviousVersion:   previousVersion,
		LedgerID:          ledger.ID,
		LedgerRevision:    ledger.Revision,
		SourceKey:         ledger.SourceKey,
		ContentHash:       version.ContentHash,
	})
	if err != nil {
		return fmt.Errorf("encode ingested revision activation event: %w", err)
	}
	err = s.Store.WithinTransaction(ctx, func(tx repository.Store) error {
		if previous != nil {
			changed, updateErr := tx.UpdateDocumentVersionStatus(ctx, tenantID, previous.ID, model.DocumentVersionActive, model.DocumentVersionSuperseded)
			if updateErr != nil {
				return updateErr
			}
			if !changed {
				return errRevisionActivationRaced
			}
			if err := tx.UpdateDocumentVersion(ctx, previous); err != nil {
				return err
			}
		}
		changed, updateErr := tx.UpdateDocumentVersionStatus(ctx, tenantID, version.ID, model.DocumentVersionDraft, model.DocumentVersionActive)
		if updateErr != nil {
			return updateErr
		}
		if !changed {
			return errRevisionActivationRaced
		}
		if err := tx.UpdateDocumentVersion(ctx, version); err != nil {
			return err
		}
		return tx.CreateOutboxEvent(ctx, &model.OutboxEvent{
			ID: id.New(), TenantID: tenantID,
			EventType:     model.EventTypeDocumentVersionActivated,
			AggregateType: model.AggregateTypeDocumentVersion, AggregateID: version.ID,
			Payload: string(eventPayload), OccurredAt: committedAt,
			CreatedAt: committedAt, UpdatedAt: committedAt,
		})
	})
	if errors.Is(err, errRevisionActivationRaced) {
		return nil
	}
	if err != nil {
		return err
	}
	if governed != nil && governed.readable {
		governed.byDocument[version.RAGFlowDocumentID] = version
		if previous != nil {
			governed.byDocument[previous.RAGFlowDocumentID] = previous
		}
	}
	detail := map[string]interface{}{
		"logical_document_id": version.LogicalDocumentID,
		"published_version":   version.Version,
		"source_key":          ledger.SourceKey,
		"ledger_revision":     ledger.Revision,
		"ragflow_document_id": version.RAGFlowDocumentID,
		"effective_from":      version.EffectiveFrom.UTC().Format(time.RFC3339),
		"actor":               "ingestion",
	}
	if previous != nil {
		detail["previous_version"] = previous.Version
		detail["previous_ragflow_document_id"] = previous.RAGFlowDocumentID
	}
	// The audit verb is its own, not the publish path's: `document_version.publish` is a
	// decision a person made (it names the reason and the attempt), and this is the
	// ingestion plane confirming what the engine already serves. Sharing the verb would
	// make the audit trail unable to tell the two apart.
	if auditErr := s.recordDocumentVersionAudit(ctx, tenantID, incrementalIdentityUser,
		"document_version.ingested_activate", "document-version", version.ID, detail); auditErr != nil {
		return fmt.Errorf("record ingested revision activation: %w", auditErr)
	}
	return nil
}

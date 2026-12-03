package service

// ScenarioID: SC-306-P1B
//
// doc/306 §11.8 (P1b): `acl_update` lands on the projection.
//
// P1a built the projection, the retrieval gate and the fail-closed rules; P0b
// gave the ACL a stream of its own (`model.ChangeStreamOf`) and refused to record
// anything in it, because a row nobody consumes is worse than a refusal (doc/340
// §S5). This file is the writer that was missing, and the order of its two writes
// is the whole design:
//
//	1. write the projection            (the tightening is in force — retrieval is
//	                                    already narrowed when this returns)
//	2. record the change event         (the delivery is tracked, and the Worker
//	                                    can prove the projection is the one it
//	                                    announced)
//
// Projection first, event second. A crash between them leaves a tightening with
// no delivery record: nobody is told about a change that already happened, which
// is a gap in the audit trail. The other order leaves an event whose announcement
// is not yet true, which the Worker retries and then dead-letters — a queue row
// that reads like pending work for a permission that is already in force. Between
// "an audit gap" and "a lie about pending work", the audit gap is the one that
// cannot hurt a reader.
//
// Three things this deliberately does not do:
//
//   - It never creates a content revision. An ACL change is not new knowledge; it
//     is the same knowledge with a different audience (doc/306 §5.2). A revision
//     here would force a re-parse, a re-evaluation and a republish, which is
//     exactly the latency the fast channel exists to avoid.
//   - It never writes mode `public` or `restricted`. An `acl_update` payload is a
//     principal snapshot, which only `inherit` can express; `public` needs
//     evidence and `restricted` needs a decision — both are policy writes
//     (`PutConnectorACLPolicy`), not source observations. Letting an observation
//     choose the mode would let a source adapter open a dataset by sending a
//     snapshot that happens to look public.
//   - It never projects onto *one* revision. The revision readers get (the
//     active one) and the revision they will get (the newest one) are two engine
//     documents while a replacement is parsing, and a tightening that lands on
//     only one of them is a window in which the other is served under the old
//     permission set. Two upserts against one source key, stated here because
//     "the projection follows the source key, not the revision" is the rule the
//     cost is paying for.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/pkg/httperr"
	"github.com/ragflow-x/ragflow-x/internal/pkg/keygen"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// ACLUpdateOutcome is what one `acl_update` observation did. It reports the engine
// documents the projection was written for, the hash the projection now carries,
// and the change event that tracks the delivery, so an API caller can verify the
// tightening without a second read.
type ACLUpdateOutcome struct {
	SourceKey          string   `json:"source_key"`
	ACLHash            string   `json:"acl_hash"`
	RAGFlowDocumentIDs []string `json:"ragflow_document_ids"`
	ChangeEventID      string   `json:"change_event_id"`
	// EventReused is true when the recorded delivery already existed (the same
	// snapshot observed again). The projection was still rewritten — the write is
	// idempotent — but no second work item was queued for one permission set.
	EventReused bool `json:"event_reused"`
}

// aclUpdateScanID names the entry point in `rgx_change_event.scan_id`. An ACL
// observation has no page cursor and no scan, but the column is required (it is
// how two observers are told apart), and saying `acl-batch` is more honest than
// borrowing a connector scan id that does not exist.
const aclUpdateScanID = "acl-batch"

// ApplySourceACLUpdate projects a principal snapshot onto the engine documents
// that serve one source key, then records the observation in the ACL stream.
//
// The snapshot is normalized before it is hashed (doc/model.NormalizeACLPrincipals):
// a redelivery of the same permission set in a different order must read as "no
// change", not as a new grant.
func (s *Service) ApplySourceACLUpdate(
	ctx context.Context, tenantID, userID, datasetID, sourceKey string, principals []string,
) (*ACLUpdateOutcome, error) {
	sourceKey = strings.TrimSpace(sourceKey)
	if sourceKey == "" {
		return nil, httperr.BadRequest(40090, "acl_update requires source_key")
	}
	snapshot := model.NormalizeACLPrincipals(principals)
	if len(snapshot) == 0 {
		// An empty snapshot is not "public" and not "leave it alone": under `inherit`
		// it means nobody may read. Accepting it silently would turn a broken source
		// adapter into either an outage (interpreted as nobody) or an open dataset
		// (interpreted as everybody). Neither reading is ours to guess.
		return nil, httperr.BadRequest(40090, "acl_update requires at least one acl principal")
	}
	if len(snapshot) > 512 {
		return nil, httperr.BadRequest(40090, "at most 512 principals per projection")
	}
	for _, principal := range snapshot {
		if len(principal) > 128 {
			return nil, httperr.BadRequest(40090, "principal ids must be at most 128 characters")
		}
	}
	dataset, err := s.resolveDataset(ctx, tenantID, datasetID)
	if err != nil {
		return nil, err
	}
	newest, err := s.Store.GetIncrementalLedger(ctx, tenantID, dataset.ID, sourceKey)
	if err != nil {
		return nil, err
	}
	if newest == nil || newest.State == model.IncrementalStateDeleted {
		// Nothing to protect: a permission observation about a document we never
		// received (or have already deleted) has no reader to narrow. Refusing is
		// what keeps the caller from believing a tightening was applied.
		return nil, httperr.New(409, 40298, fmt.Sprintf(
			"acl_update requires a revision for source_key %q: nothing has been uploaded under that key", sourceKey))
	}
	active, err := s.Store.FindActiveIncrementalLedger(ctx, tenantID, dataset.ID, sourceKey)
	if err != nil {
		return nil, err
	}
	logicalDocumentID := ""
	if identity, identityErr := s.ResolveSourceIdentity(ctx, tenantID, dataset.ID, sourceKey); identityErr != nil {
		return nil, identityErr
	} else if identity != nil {
		logicalDocumentID = identity.LogicalDocumentID
	}

	aclHash := model.ACLPrincipalSnapshotHash(snapshot)
	outcome := &ACLUpdateOutcome{SourceKey: sourceKey, ACLHash: aclHash, RAGFlowDocumentIDs: []string{}}
	for _, documentID := range aclUpdateTargets(newest, active) {
		projection, putErr := s.PutSourceACLProjection(ctx, tenantID, userID, dataset.ID, documentID, ACLProjectionInput{
			Mode:              model.ACLModeInherit,
			AllowPrincipals:   snapshot,
			ACLHash:           aclHash,
			ACLStatus:         model.ACLStatusActive,
			LogicalDocumentID: logicalDocumentID,
			Reason:            "acl_update observed for source key " + sourceKey,
		})
		if putErr != nil {
			return nil, putErr
		}
		outcome.RAGFlowDocumentIDs = append(outcome.RAGFlowDocumentIDs, projection.RAGFlowDocumentID)
	}

	revision := newest.Revision
	event, reused, err := s.recordSourceACLChangeEvent(ctx, dataset, sourceKey, aclHash, &revision, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	outcome.ChangeEventID = event.ID
	outcome.EventReused = reused
	if err := s.recordDocumentVersionAudit(ctx, tenantID, userID, "source_acl_projection.acl_update", "source-acl-projection", dataset.ID, map[string]interface{}{
		"source_key": sourceKey, "acl_hash": aclHash,
		"ragflow_document_ids": outcome.RAGFlowDocumentIDs,
		"change_event_id":      event.ID, "change_event_reused": reused,
	}); err != nil {
		return nil, err
	}
	return outcome, nil
}

// aclUpdateTargets is the set of engine documents one source key's permission
// snapshot must be written to.
//
// `newest` is what the key's next reader will get; `active` is what today's
// reader gets. While a replacement parses they are different documents, and a
// projection written to only one of them leaves the other served under the
// previous permission set — the exact window doc/306 §11.8 exists to close. The
// set is small and deduplicated; a tombstoned newest row still names the engine
// document a delete is protecting until it is purged, which is why the tombstone
// state is not filtered out here (only `deleted` is, by the caller).
func aclUpdateTargets(newest, active *model.IncrementalLedger) []string {
	targets := make([]string, 0, 2)
	seen := make(map[string]struct{}, 2)
	appendTarget := func(ledger *model.IncrementalLedger) {
		if ledger == nil {
			return
		}
		documentID := strings.TrimSpace(ledger.RAGFlowDocumentID)
		if documentID == "" {
			return
		}
		if _, ok := seen[documentID]; ok {
			return
		}
		seen[documentID] = struct{}{}
		targets = append(targets, documentID)
	}
	appendTarget(newest)
	appendTarget(active)
	return targets
}

// recordSourceACLChangeEvent appends the observation to the ACL stream.
//
// The delivery identity is `(source key, snapshot hash)` and not a timestamp: a
// re-sent snapshot is the same delivery, and the projection it announced is
// already in force (write order above), so answering with the existing event is
// the truth. A→B→A on the ACL is therefore two events, not three, and the third
// "A" still re-writes the projection — the state is right, only the queue does not
// grow a row for a permission set that is once again what readers have.
//
// This is the one place where the A→B→A rule from doc/306 §5.2 is satisfied
// differently from content, and the reason is that the ACL's published *state* is
// the projection row itself (one row, keyed by engine document), not a revision
// the source can return to. The content stream needs the third A because a
// revision is immutable; the ACL stream does not, because its state is not.
func (s *Service) recordSourceACLChangeEvent(
	ctx context.Context, dataset *model.DatasetLink, sourceKey, aclHash string, ledgerRevision *int64, observedAt time.Time,
) (*model.ChangeEvent, bool, error) {
	request := repository.AppendChangeEventRequest{
		TenantID:          dataset.TenantID,
		DatasetID:         dataset.ID,
		SourceKey:         sourceKey,
		SourceKeyHash:     connectorSourceKeyHash(sourceKey),
		Op:                model.ChangeOpACLUpdate,
		ScanID:            aclUpdateScanID,
		SourceChangeID:    aclHash,
		IdempotencyKey:    keygen.Hash("acl-delivery:" + sourceKey + ":" + aclHash),
		SourceFingerprint: aclHash,
		LedgerRevision:    ledgerRevision,
		ObservedAt:        observedAt,
		Now:               time.Now().UTC(),
	}
	open, err := s.openChangeEventForDataset(ctx, dataset, sourceKey, model.ChangeStreamACL)
	if err != nil {
		return nil, false, err
	}
	// Same reuse rule as the content stream (S43): an open event that already
	// describes this snapshot is this delivery's own earlier attempt. Carrying its
	// dedupe key coalesces (observation_count++) instead of queueing a second row.
	if shouldSkipAsDuplicate(open, model.ChangeOpACLUpdate, aclHash) && open.OpenDedupeKey != nil {
		request.OpenDedupeKey = *open.OpenDedupeKey
	}
	event, err := s.Store.AppendChangeEvent(ctx, request)
	if err != nil {
		return nil, false, err
	}
	// A row that already existed when this call arrived is a reused delivery: either
	// the same snapshot re-sent (found by idempotency key) or an open event this
	// observation coalesced into. `AppendChangeEvent` stamps `CreatedAt` with the
	// call's own clock for a new row, so "earlier than now" is exactly that answer.
	reused := event.CreatedAt.Before(request.Now)
	return event, reused, nil
}

// openChangeEventForDataset is `openChangeEvent` for callers that hold a dataset
// and not a connector (the HTTP batch path). It reads the one open event in the
// requested stream, or nil.
func (s *Service) openChangeEventForDataset(
	ctx context.Context, dataset *model.DatasetLink, sourceKey, stream string,
) (*model.ChangeEvent, error) {
	events, err := s.Store.ListOpenChangeEvents(ctx, dataset.TenantID, dataset.ID, connectorSourceKeyHash(sourceKey))
	if err != nil {
		return nil, err
	}
	return openChangeEventInStream(events, stream), nil
}

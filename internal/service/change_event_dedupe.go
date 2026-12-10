package service

// The three questions doc/340 S5 has to answer, in one file so the answers can be
// read together — they are easy to confuse and the confusion is a published defect:
//
//  1. "Is this observation already a queued work item?"   → shouldSkipAsDuplicate
//  2. "Is this observation already what readers get?"     → observationMatchesActiveRevision
//  3. "Which open event belongs to the stream this op writes?" → openChangeEventInStream
//
// The two de-duplications are *different* and mixing them is doc/306 §0.5's A→B→A
// mistake in its most common form:
//
//	Question 1 is about delivery.  Same idempotency key        → same work item  (skip)
//	Question 2 is about content.   Same fingerprint as *active* → nothing to publish
//	Neither is "I have seen these bytes before in some earlier event", which is not
//	a reason to drop anything: a source that goes A→B→A must be able to say "A"
//	three times, and the third A is a real change *for a reader who now has B*.
//
// The one place where a historical fingerprint does matter is question 2, and it is
// asked of the *active* revision only — never of "any revision I ever recorded". That
// distinction is what keeps a failed B from blocking the return to A, and what stops
// this file from quietly becoming a permanent per-fingerprint key.

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/provider/ragflow"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// shouldSkipAsDuplicate reports whether an open event already *is* this observation,
// so the scan attaches to it instead of queueing a second work item for one change.
//
// The signature is deliberately narrow, and that is the whole argument of the
// function: it can only see the open event, the operation and the fingerprint. It
// cannot see history. A version that could see history would be tempted to answer
// "these bytes were recorded once, in March" — which is exactly the permanent
// (source_key, fingerprint, op) key doc/306 §5.2 constraint 9 forbids, and it would
// reject the third A of an A→B→A as a duplicate.
//
// Both halves of the condition are load-bearing:
//   - the fingerprint must match, or the open event describes a *different* revision
//     and coalescing would silently rewrite what a publisher is about to publish;
//   - the op must match, or an ACL change would swallow a content change. The two
//     already live in different streams (`model.ChangeStreamOf`), so in practice the
//     op check is the belt to that suspenders — it is kept because the reasoning
//     here must not depend on a table constraint three layers away.
//
// A nil open event is not a duplicate, however familiar the fingerprint looks.
func shouldSkipAsDuplicate(open *model.ChangeEvent, op, fingerprint string) bool {
	if open == nil {
		return false
	}
	return open.Op == op && open.SourceFingerprint == fingerprint
}

// openChangeEventInStream picks the open event that belongs to one stream.
//
// `ListOpenChangeEvents` returns at most one row per stream (the migration's two
// partial unique indexes guarantee it), so this is a filter and not a search. The
// stream of an event is decided by `model.ChangeStreamOf` and nowhere else: using
// `op == acl_update` here would be a second copy of that mapping, and the two copies
// would drift the day a fourth operation appears.
func openChangeEventInStream(events []model.ChangeEvent, stream string) *model.ChangeEvent {
	for i := range events {
		if events[i].Stream() == stream {
			return &events[i]
		}
	}
	return nil
}

// observationMatchesActiveRevision reports whether the observation is already the
// revision the knowledge base serves. `active` is the newest *active* ledger row
// (repository.FindActiveIncrementalLedger), not the newest row: after a failed
// attempt the newest row is the failure, and the point of the question is what
// readers actually get (doc/306 §0.5, "B failed, source went back to A → no event").
//
// The comparison reuses incrementalRevisionMatches rather than comparing content
// hashes alone, because "same bytes" is not "already published": a parse-policy or
// embedding change means the same bytes must be parsed again, and treating that as a
// no-op would leave the corpus on a stale parser forever.
func observationMatchesActiveRevision(active *model.IncrementalLedger, name string, content []byte, config *ragflow.DatasetConfig, mappingTag string) bool {
	if active == nil {
		return false
	}
	return incrementalRevisionMatches(active, name, incrementalSHA256Hex(content), parsePolicyHash(config), config.EmbeddingModel, mappingTag)
}

// observationRevertsToActiveRevision is question 2 asked the way a scan can ask it:
// download the object, resolve the dataset's parse policy, then compare against the
// newest active revision.
//
// It costs one engine call for the policy, which is why the scan only asks when the
// answer can change the outcome: the newest ledger row is a *failed* attempt (or one
// waiting for review). In the ordinary changed-content case the upload itself answers
// the question by leaving a `parsing` row behind, and no extra call is made.
func (s *Service) observationRevertsToActiveRevision(ctx context.Context, c *model.Connector, sourceKey, name, mappingTag string, content []byte) (bool, error) {
	active, err := s.Store.FindActiveIncrementalLedger(ctx, c.TenantID, c.TargetDatasetID, sourceKey)
	if err != nil {
		return false, err
	}
	if active == nil {
		// Nothing is being served for this source: whatever the source says next is a
		// real change, and it has to go through the upload path.
		return false, nil
	}
	d, err := s.resolveDataset(ctx, c.TenantID, c.TargetDatasetID)
	if err != nil {
		return false, err
	}
	config, err := s.RAGFlow.GetDatasetConfig(ctx, d.RAGFlowDatasetID)
	if err != nil {
		return false, fmt.Errorf("read dataset parse policy: %w", err)
	}
	return observationMatchesActiveRevision(active, name, content, config, mappingTag), nil
}

// openChangeEvent reads the source key's open work items and returns the one in the
// requested stream, or nil. This is S43's "reuse across scans": the scan asks the
// queue what is already open before it decides an observation is new.
func (s *Service) openChangeEvent(ctx context.Context, c *model.Connector, sourceKey, stream string) (*model.ChangeEvent, error) {
	events, err := s.Store.ListOpenChangeEvents(ctx, c.TenantID, c.TargetDatasetID, connectorSourceKeyHash(sourceKey))
	if err != nil {
		return nil, err
	}
	return openChangeEventInStream(events, stream), nil
}

// closeOpenChangeEvent marks the source key's open event in one stream as moot, with
// the reason the caller observed. `model.ChangeIgnoredReverted` is the one S5 needs:
// the event described a revision the source has since left again, so the intent it
// carried is no longer an intent.
//
// Called with no open event it does nothing and returns nil — "there is nothing to
// close" is the success case, not an error, because the scan asks this after every
// observation that published nothing.
func (s *Service) closeOpenChangeEvent(ctx context.Context, c *model.Connector, sourceKey, stream, reason string) error {
	open, err := s.openChangeEvent(ctx, c, sourceKey, stream)
	if err != nil {
		return err
	}
	if open == nil {
		return nil
	}
	if _, err := s.Store.IgnoreOpenChangeEvent(ctx, c.TenantID, open.ID, reason, time.Now().UTC()); err != nil {
		return err
	}
	return nil
}

// connectorChangeEventForSource builds the delivery for one observation and, when an
// open event already describes it, attaches to that event instead of opening a second
// one (S43). Attaching is expressed by carrying the open event's `OpenDedupeKey`: the
// append then coalesces (observation_count++, no new sequence) rather than inserting.
//
// It deliberately does *not* consult history. `connectorDeliveryKey` already keeps two
// scans apart, so the only way an open event can match here is that the earlier
// delivery never finished — a dead letter kept its slot (doc/306 §5.1) and this run is
// the retry the operator is waiting for.
// `ledgerRevision` is the `rgx_incremental_ledger` revision this observation produced,
// or nil when the observation created none (a delete of a key that was never uploaded).
// It travels with the event so `published` can mean "the revision this event carried is
// the live one" instead of "some revision of this key is live" — see
// model.ChangeEvent.LedgerRevision and changeEventIsLive.
func (s *Service) connectorChangeEventForSource(
	ctx context.Context, c *model.Connector, scanID, sourceKey, op, fingerprint string, ledgerRevision *int64, observedAt time.Time,
) (repository.AppendChangeEventRequest, error) {
	request := s.connectorChangeEvent(c, scanID, sourceKey, op, fingerprint, ledgerRevision, observedAt)
	open, err := s.openChangeEvent(ctx, c, sourceKey, model.ChangeStreamOf(op))
	if err != nil {
		return request, err
	}
	if shouldSkipAsDuplicate(open, op, fingerprint) && open.OpenDedupeKey != nil {
		request.OpenDedupeKey = *open.OpenDedupeKey
	}
	return request, nil
}

// connectorObjectName is the display name the ledger stores for a source object. Kept
// next to the dedupe code because both callers must agree on it: the name is part of
// `incrementalRevisionMatches`, so "same object" and "same revision" are the same
// question only while both sides derive the name the same way.
//
// A v2 database key ends in a table segment before the base name
// (`postgresql:erp:public.orders:orders__id=7.md`, doc/410 §4.1), so the base name is
// already table-scoped and needs no second step. `scope` is accepted so that a key
// which somehow lacks its segment still resolves to the same display name instead of
// to the bare primary key — and so the caller states which table it believes it is
// reading.
func connectorObjectName(key, scope string) string {
	base := path.Base(key)
	if scope != "" && !strings.Contains(base, connectorTableSeparator) {
		return path.Base(scope) + connectorTableSeparator + base
	}
	return base
}

// connectorTableSeparator splits the table from the primary key inside a v2
// document's display name. `__` is what the provider writes, so the two spellings
// here and in `database.go` must not drift apart.
const connectorTableSeparator = "__"

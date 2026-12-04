package service

// The change-event worker: the loop that takes a persisted intent and settles it.
//
// doc/306 §5.2 splits the pipeline in two on purpose — `rgx_change_event` records "the
// source said something changed", and the revision's own row records what was published.
// This worker is the join: it claims one intent (S3's lease), proves the intent is still
// the newest thing the source said for that key (S2's head sequence), and only then
// writes a terminal status. Every one of those steps is a conditional UPDATE whose
// `RowsAffected` is the proof, because the process holding the claim can pause for longer
// than the lease without anything noticing (S28).
//
// What this release can settle, and what it cannot, is the part worth reading:
//
//	upsert → the key's newest revision is `active` and `verified`  ⇒ published
//	delete → the key's newest revision is `tombstone`              ⇒ published
//	acl_update → the engine document's projection carries this event's snapshot hash
//	             and is `active`                                   ⇒ published
//
// The third row is doc/306 §11.8's fast channel, and its proof is a *hash* rather than a
// state: the projection is written before the event (source_acl_update.go), so "the row
// carries the hash this event announced" is the statement "the permission set this event
// carries is the one retrieval is enforcing". A mismatch is not a stall to wait out — it
// means another writer moved the permission set after this observation, and the event's
// snapshot will never be the live one again.
//
// Nothing in this file publishes content. The connector scan uploads and the parse
// verifies; the worker's contribution is that an event stops being open exactly when the
// thing it announced became true, which is what releases the source key's single slot and
// lets the next observation in. Downgrading that to "ack whatever we claimed" would make
// `published` mean "we looked at it", and the state machine's most load-bearing word would
// be a lie.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/obs"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

// Change-event worker defaults. The interval is the cadence a scan's outcome becomes
// visible as a settled event; the lease is six intervals so a Worker that pauses (a slow
// engine call, a GC stop, a suspended container) finishes inside its own claim instead of
// handing the same event to a second Worker, while a Worker that dies still loses the
// claim within a couple of minutes.
const (
	ChangeEventWorkerDefaultIntervalSec = 15
	ChangeEventWorkerDefaultLeaseSec    = 90
	// ChangeEventWorkerBatch bounds one pass. A pass holds leases, so a large page turns
	// one slow event into a stall for the whole page.
	ChangeEventWorkerBatch = 32
	// ChangeEventRetryDelay is how long a retried event waits before it is claimable
	// again. It is shorter than the interval on purpose: "the revision is still parsing"
	// is the normal case, not a failure.
	ChangeEventRetryDelay = 10 * time.Second
)

// ChangeEventWorkerOptions are the knobs the loop is built from. Zero values take the
// defaults above, so a caller that only knows the interval does not have to know the rest.
type ChangeEventWorkerOptions struct {
	Interval   time.Duration
	Lease      time.Duration
	Batch      int
	RetryDelay time.Duration
	// Now is the clock the claim/ack fences are computed from. Injected because the lease
	// is the subject of two guards (S28's crash recovery, S34's stale Worker) and a test
	// that waits for a real lease expiry is a slow test that still does not control the
	// boundary.
	Now func() time.Time
}

func (o ChangeEventWorkerOptions) withDefaults() ChangeEventWorkerOptions {
	if o.Interval <= 0 {
		o.Interval = ChangeEventWorkerDefaultIntervalSec * time.Second
	}
	if o.Lease <= 0 {
		o.Lease = ChangeEventWorkerDefaultLeaseSec * time.Second
	}
	if o.Lease < o.Interval {
		// A lease shorter than the cadence is not a tuning choice: the next pass would
		// re-claim the event this pass is still working on, and the attempt counter would
		// burn down on a Worker that was doing fine.
		o.Lease = o.Interval
	}
	if o.Batch <= 0 {
		o.Batch = ChangeEventWorkerBatch
	}
	if o.RetryDelay <= 0 {
		o.RetryDelay = ChangeEventRetryDelay
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return o
}

// ChangeEventWorkerReport is what one pass did. Every field is a reading an operator can
// quote — "the queue moved 4 events and put 1 in the dead letter" — not an internal
// counter: the supersede path and the dead-letter path leave different marks on different
// rows, and a single `processed` number would make them indistinguishable in a log line.
type ChangeEventWorkerReport struct {
	Claimed      int
	Published    int
	Superseded   int
	Retried      int
	DeadLettered int
	LeaseLost    int
}

// RunChangeEventWorker runs the settling loop until ctx is cancelled.
//
// One pass runs before the first tick: a restart is also the first chance to settle what
// the previous process left leased, and waiting an interval for that would mean every
// deploy leaves a full cadence of stuck events.
func (s *Service) RunChangeEventWorker(ctx context.Context, opts ChangeEventWorkerOptions) error {
	opts = opts.withDefaults()
	s.runChangeEventWorkerPass(ctx, opts)
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.runChangeEventWorkerPass(ctx, opts)
		}
	}
}

// runChangeEventWorkerPass is the loop body: one report, logged when it did anything.
// Errors are logged rather than returned because the loop outlives them — a database
// blip must not end the worker, and the next tick retries the same rows (their leases
// expire on their own).
func (s *Service) runChangeEventWorkerPass(ctx context.Context, opts ChangeEventWorkerOptions) {
	opts = opts.withDefaults()
	report, err := s.SettleChangeEvents(ctx, opts)
	s.publishChangeEventWorkerReport(report, err, opts.Now().UTC())
	if errors.Is(err, context.Canceled) {
		// Shutdown, not a failure: the process was stopping mid-pass. The next process's first
		// pass re-claims whatever this one left leased (leases expire on their own), so there is
		// nothing for an operator to do — and a warning per deploy would train them to ignore
		// the line that matters.
		return
	}
	if err != nil {
		slog.Warn("change event worker pass failed", "error", err, "claimed", report.Claimed,
			"published", report.Published, "superseded", report.Superseded,
			"retried", report.Retried, "dead_lettered", report.DeadLettered)
		return
	}
	if report.Claimed == 0 {
		return
	}
	slog.Info("change event worker pass", "claimed", report.Claimed, "published", report.Published,
		"superseded", report.Superseded, "retried", report.Retried,
		"dead_lettered", report.DeadLettered, "lease_lost", report.LeaseLost)
}

// publishChangeEventWorkerReport mirrors one pass onto /metrics.
//
// The counters are incremented here rather than inside `SettleChangeEvents` for the reason
// doc/306 S28 cares about: `SettleChangeEvents` is also called directly by tests and by any
// caller that wants one pass without the loop, and a metric that fires on a call nobody
// scheduled would report work the deployed process never did. The pass is the unit a
// dashboard counts, so the count lives at the pass.
//
// A failed pass still counts its outcomes: the events it settled before the failure *were*
// settled, and dropping them would make "error" look like "nothing happened", which is how a
// half-run pass hides. Only the liveness timestamp is withheld on error, because that is the
// one reading whose staleness is the alert.
//
// A *cancelled* pass is neither: the process is stopping. Its outcomes still count, but it is
// not a `result="error"` — otherwise every deploy would add one error to the series and
// `ChangeEventWorkerPassErrors` would read every restart as a fault. Nor is it a success: the
// liveness timestamp must not be refreshed by a pass that stopped halfway.
func (s *Service) publishChangeEventWorkerReport(report ChangeEventWorkerReport, err error, now time.Time) {
	o := obs.Get()
	o.AddChangeEventSettled("published", report.Published)
	o.AddChangeEventSettled("superseded", report.Superseded)
	o.AddChangeEventSettled("retried", report.Retried)
	o.AddChangeEventSettled("dead_lettered", report.DeadLettered)
	o.AddChangeEventLeaseLost(report.LeaseLost)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			o.AddChangeEventWorkerPass("error")
		}
		return
	}
	o.AddChangeEventWorkerPass("ok")
	o.SetChangeEventWorkerLastSuccess(float64(now.Unix()))
}

// SettleChangeEvents claims up to one batch of events and settles each one.
//
// The returned error is the first failure that is not "someone else already moved this
// row": a lost lease is a normal outcome (the crashed Worker's event was taken over), while
// a failed update is not, and continuing the pass after one would report a page of numbers
// that describe a database that is not working.
func (s *Service) SettleChangeEvents(ctx context.Context, opts ChangeEventWorkerOptions) (ChangeEventWorkerReport, error) {
	opts = opts.withDefaults()
	report := ChangeEventWorkerReport{}
	now := opts.Now().UTC()

	claimed, err := s.Store.ClaimChangeEvents(ctx, opts.Batch, now, opts.Lease)
	if err != nil {
		return report, fmt.Errorf("claim change events: %w", err)
	}
	report.Claimed = len(claimed)
	for i := range claimed {
		event := &claimed[i]
		outcome, err := s.settleChangeEvent(ctx, event, opts, now)
		if err != nil {
			if errors.Is(err, repository.ErrChangeEventLeaseLost) {
				// Another Worker (or the scan's revert path) closed this row while this
				// pass held the claim. The event is not lost: it is terminal, and the
				// terminal write that won says what happened.
				report.LeaseLost++
				continue
			}
			return report, err
		}
		switch outcome {
		case changeEventSettledPublished:
			report.Published++
		case changeEventSettledSuperseded:
			report.Superseded++
		case changeEventSettledRetried:
			report.Retried++
		case changeEventSettledDeadLettered:
			report.DeadLettered++
		}
	}
	return report, nil
}

// changeEventOutcome names the four ways a claimed event can leave a pass. It is a type
// rather than a string so the report's switch cannot silently miss a new way.
type changeEventOutcome int

const (
	changeEventSettledUnknown changeEventOutcome = iota
	changeEventSettledPublished
	changeEventSettledSuperseded
	changeEventSettledRetried
	changeEventSettledDeadLettered
)

// settleChangeEvent decides one claimed event's terminal state.
func (s *Service) settleChangeEvent(ctx context.Context, event *model.ChangeEvent, opts ChangeEventWorkerOptions, now time.Time) (changeEventOutcome, error) {
	// The fence is the claim itself. A caller that hands this function an event it did not
	// claim has no way to express "any claim", and the repository would refuse the write
	// anyway — refusing here keeps the failure at the call site that made the mistake.
	if event.ClaimedAt == nil {
		return changeEventSettledUnknown, fmt.Errorf("change event %s has no claim fence: settle it from a claim, not from a read", event.ID)
	}
	claimAt := *event.ClaimedAt

	// ① Is this still the newest thing the source said about this key?
	//
	// The head is the only total order for one source key (doc/306 §5.2 constraint 10):
	// `observed_at`, `created_at` and commit order are all partial. If the pointer moved
	// on, a newer intent owns this key now, and publishing this one would publish content
	// the source has already superseded — doc/340's S34, the "old Worker comes back"
	// defect. The event does not fail; it becomes moot, and `superseded` is the word for
	// that (the scan's revert path uses `reverted` for its own, different, mootness).
	current, head, err := s.changeEventStillOwnsTheSlot(ctx, event)
	if err != nil {
		return changeEventSettledUnknown, err
	}
	if !current {
		// Two shapes land here and both end the same way. Normally a newer intent took the
		// slot, and `superseded` is literally what happened. With no head row at all — the
		// anchor this event was numbered against is gone — nothing can ever point at this
		// event again, so leaving it open would hold a slot that no head can release; the
		// terminal transition is the only one that leaves the schema consistent, and the
		// reconciler reports the missing head as the orphan it is. The distinction survives
		// in the log line because `head` is what told the two apart.
		if head == nil {
			slog.Warn("change event settles against a deleted source key head",
				"event_id", event.ID, "source_key", event.SourceKey, "dataset_id", event.DatasetID)
		}
		return s.ignoreChangeEvent(ctx, event, model.ChangeIgnoredSuperseded, now)
	}

	// ② Has the thing it announced become true?
	live, why := s.changeEventIsLive(ctx, event)
	if live {
		acked, err := s.Store.AckChangeEvent(ctx, event.TenantID, event.ID, claimAt, now)
		if err != nil {
			return changeEventSettledUnknown, err
		}
		if acked == nil {
			return changeEventSettledUnknown, fmt.Errorf("ack change event %s: row disappeared inside its own claim", event.ID)
		}
		return changeEventSettledPublished, nil
	}
	if why.terminal {
		return s.deadLetterChangeEvent(ctx, event, claimAt, now, why.reason)
	}
	return s.retryChangeEvent(ctx, event, claimAt, now, why.reason, opts.RetryDelay)
}

// changeEventStillOwnsTheSlot reports whether the head still points at this event for its
// stream, and returns the head row so the caller can tell "a newer intent took the slot"
// from "the slot is gone".
func (s *Service) changeEventStillOwnsTheSlot(ctx context.Context, event *model.ChangeEvent) (bool, *model.SourceEventHead, error) {
	head, err := s.Store.GetSourceEventHead(ctx, event.TenantID, event.DatasetID, event.SourceKeyHash)
	if err != nil {
		return false, nil, fmt.Errorf("read source event head for %s: %w", event.SourceKey, err)
	}
	if head == nil {
		return false, nil, nil
	}
	pointed := head.OpenEventID(event.Stream())
	if pointed == nil || *pointed != event.ID {
		return false, head, nil
	}
	return true, head, nil
}

// changeEventNotLive explains why an intent's effect is not visible yet, and whether
// waiting can change that.
type changeEventNotLive struct {
	reason string
	// terminal means the state will not change without a person: retrying it burns the
	// attempt budget to produce the same sentence five times, and the dead letter is where
	// that sentence belongs anyway.
	terminal bool
}

// changeEventIsLive answers "is the change this event announces the state readers get".
//
// Two facts are needed and they come from two rows: the ledger row must be the revision
// *this event* announced (`ledger_revision`, doc/306 §5.3 rule 2), and that revision must
// be inside the state the operation claims (`active`+verified for an upsert, `tombstone`
// for a delete).
//
// The first fact used to be approximated by "the key's newest revision is active", and
// the approximation is a lie with no reader able to catch it: a manual re-upload of the
// same source key while an event is in flight mints a newer revision, and the event then
// publishes while announcing content that revision does not contain. Comparing the
// *revision number* rather than the fingerprint is deliberate — `source_fingerprint` is
// the source's change id (an ETag, an object version, an mtime+size tuple) while the
// ledger keeps a content hash, two namespaces that never meet. The revision number is
// the one identity both sides already share: (source key, revision) is the ledger's
// unique key.
//
// An unassociated event (nil `ledger_revision`: a row recorded before the column
// existed, or a delete of a key that was never uploaded) keeps the key-level reading,
// because there is nothing else to check and refusing it would strand every historical
// row. That fallback is stated here rather than inferred at the call site.
//
// A coalesced event (`observation_count > 1`) settles on the newest revision its logical
// change produced: `touchChangeEvent` re-points the association when a later observation
// hands the same change over again, so "the same change, second attempt" publishes once.
func (s *Service) changeEventIsLive(ctx context.Context, event *model.ChangeEvent) (bool, changeEventNotLive) {
	switch event.Op {
	case model.ChangeOpUpsert:
		ledger, err := s.Store.GetIncrementalLedger(ctx, event.TenantID, event.DatasetID, event.SourceKey)
		if err != nil {
			return false, changeEventNotLive{reason: fmt.Sprintf("read incremental ledger: %v", err), terminal: true}
		}
		if ledger == nil {
			return false, changeEventNotLive{reason: "no revision for the source key yet: nothing has been uploaded"}
		}
		if !changeEventCoversRevision(ledger, event) {
			// The key moved past the revision this event announced. Waiting cannot fix
			// that (the announced revision will never be the newest again), and publishing
			// would attach this event's intent to content it never described.
			return false, changeEventNotLive{
				reason: fmt.Sprintf("the source key's newest revision is %d, but this event announced revision %d: "+
					"the change it carries was superseded before it published", ledger.Revision, *event.LedgerRevision),
				terminal: true,
			}
		}
		switch ledger.State {
		case model.IncrementalStateActive:
			if ledger.VerifiedAt == nil {
				return false, changeEventNotLive{reason: "the revision is active but unverified: the parse has not been sampled yet"}
			}
			// B-1: the ledger's `active` is the engine's word, not the release's. The
			// event claims the release one (doc/371 §1).
			return s.changeEventReleaseIsLive(ctx, event.TenantID, ledger)
		case model.IncrementalStateParsing:
			return false, changeEventNotLive{reason: "the revision is still parsing"}
		case model.IncrementalStateFailed:
			return false, changeEventNotLive{reason: firstNonEmpty(ledger.FailureReason, "the revision failed to parse")}
		case model.IncrementalStateNeedsReview:
			return false, changeEventNotLive{
				reason:   firstNonEmpty(ledger.FailureReason, "the revision needs review before it can be published"),
				terminal: true,
			}
		case model.IncrementalStateTombstone:
			return false, changeEventNotLive{
				reason:   "the source key is tombstoned: an upsert cannot publish over a deletion",
				terminal: true,
			}
		default:
			return false, changeEventNotLive{reason: "the revision is in state " + ledger.State}
		}
	case model.ChangeOpDelete:
		ledger, err := s.Store.GetIncrementalLedger(ctx, event.TenantID, event.DatasetID, event.SourceKey)
		if err != nil {
			return false, changeEventNotLive{reason: fmt.Sprintf("read incremental ledger: %v", err), terminal: true}
		}
		if ledger == nil {
			// Nothing was ever uploaded for the key, so there is nothing to remove and the
			// deletion is already the state of the world.
			return true, changeEventNotLive{}
		}
		if ledger.State == model.IncrementalStateTombstone && changeEventCoversDeletion(ledger, event) {
			return true, changeEventNotLive{}
		}
		return false, changeEventNotLive{reason: "the deletion has not been applied: the revision is still " + ledger.State}
	case model.ChangeOpACLUpdate:
		return s.aclChangeEventIsLive(ctx, event)
	default:
		return false, changeEventNotLive{
			reason:   "unknown change operation " + event.Op,
			terminal: true,
		}
	}
}

// aclChangeEventIsLive answers the ACL stream's version of the same question: is the
// permission set this event announced the one retrieval is enforcing right now?
//
// Three facts, in the order they can fail:
//
//  1. the source key still has a revision, so there is an engine document to protect;
//  2. a projection exists for that document — a *missing* row is fail-closed in the
//     retrieval gate (nobody can read), so this is genuinely not-yet-done work and the
//     event waits rather than blaming anyone;
//  3. the projection carries this event's `acl_hash` and is `active`. A different hash
//     means another writer (a manual PUT, a later observation) moved the permission set
//     after this one was recorded: waiting cannot make this event's snapshot live again,
//     which is the same reasoning `changeEventCoversRevision` uses for a superseded
//     revision, so it is terminal.
//
// A projection that exists but is not `active` (`outdated`/`unavailable`/`failed`) is
// retryable, not terminal: those statuses mean the last read of the source ACL did not
// answer, and the documented remedy is a refresh — the event is where that remedy becomes
// visible.
//
// Note what this function does *not* check: `ledger_revision`. The engine document an ACL
// event protects is the one its source key serves, and the source key's revision may have
// moved on while the permission set stayed the same — that is not a superseded intent, it
// is one permission snapshot applying to the newer document too (the write path projects
// onto both the newest and the active revision for exactly this reason).
func (s *Service) aclChangeEventIsLive(ctx context.Context, event *model.ChangeEvent) (bool, changeEventNotLive) {
	ledger, err := s.Store.GetIncrementalLedger(ctx, event.TenantID, event.DatasetID, event.SourceKey)
	if err != nil {
		return false, changeEventNotLive{reason: fmt.Sprintf("read incremental ledger: %v", err), terminal: true}
	}
	if ledger == nil {
		return false, changeEventNotLive{reason: "no revision for the source key: the document this permission set protects does not exist"}
	}
	if ledger.State == model.IncrementalStateDeleted {
		return false, changeEventNotLive{
			reason:   "the source key's engine document was deleted: a permission observation no longer protects anything",
			terminal: true,
		}
	}
	projection, err := s.Store.GetSourceACLProjection(ctx, event.TenantID, event.DatasetID, ledger.RAGFlowDocumentID)
	if err != nil {
		return false, changeEventNotLive{reason: fmt.Sprintf("read acl projection: %v", err), terminal: true}
	}
	if projection == nil {
		return false, changeEventNotLive{
			reason: "the acl projection for engine document " + ledger.RAGFlowDocumentID + " has not been written yet",
		}
	}
	if projection.ACLStatus != model.ACLStatusActive {
		return false, changeEventNotLive{
			reason: "the acl projection is " + projection.ACLStatus + ": refresh it from the source",
		}
	}
	if projection.ACLHash != event.SourceFingerprint {
		return false, changeEventNotLive{
			reason: fmt.Sprintf(
				"the projection carries acl_hash %q but this event announced %q: the permission set moved on",
				projection.ACLHash, event.SourceFingerprint,
			),
			terminal: true,
		}
	}
	return true, changeEventNotLive{}
}

// changeEventCoversRevision reports whether the newest ledger row may be the revision the
// event announced.
//
// Identity (`==`) is the answer whenever the event named a revision. `true` for an
// unassociated event is the documented P0b fallback, not an equality claim: those rows
// predate the association (or have no revision to name) and the key-level reading is the
// only one available.
func changeEventCoversRevision(ledger *model.IncrementalLedger, event *model.ChangeEvent) bool {
	if event.LedgerRevision == nil {
		return true
	}
	return ledger.Revision == *event.LedgerRevision
}

// changeEventCoversDeletion is the monotone half of the same question, for deletes.
//
// A deletion is not "revision N is live" but "revision N is gone", and the tombstone
// keeps the number of the revision it retired. So the announced revision only has to be
// *at or before* the newest row: a delete that was applied and then followed by a fresh
// upload has still happened, and demanding identity would dead-letter an event that told
// the truth. The newest revision being older than the announced one is the impossible
// direction and stays a refusal.
func changeEventCoversDeletion(ledger *model.IncrementalLedger, event *model.ChangeEvent) bool {
	if event.LedgerRevision == nil {
		return true
	}
	return ledger.Revision >= *event.LedgerRevision
}

func (s *Service) ignoreChangeEvent(ctx context.Context, event *model.ChangeEvent, reason string, now time.Time) (changeEventOutcome, error) {
	closed, err := s.Store.IgnoreOpenChangeEvent(ctx, event.TenantID, event.ID, reason, now)
	if err != nil {
		return changeEventSettledUnknown, err
	}
	if closed == nil {
		return changeEventSettledUnknown, fmt.Errorf("ignore change event %s: row disappeared inside its own claim", event.ID)
	}
	// The CAS is on `open_dedupe_key IS NOT NULL`, so a concurrent terminal write makes
	// this call a read. The recorded status is the answer, not the argument: counting a
	// row that someone else published as "superseded" would make the report disagree with
	// the table it describes.
	if closed.Status == model.ChangeEventPublished {
		return changeEventSettledPublished, nil
	}
	return changeEventSettledSuperseded, nil
}

func (s *Service) retryChangeEvent(ctx context.Context, event *model.ChangeEvent, claimAt, now time.Time, cause string, delay time.Duration) (changeEventOutcome, error) {
	retried, deadLettered, err := s.Store.RetryChangeEvent(ctx, event.TenantID, event.ID, claimAt, now, delay, cause)
	if err != nil {
		return changeEventSettledUnknown, err
	}
	if retried == nil {
		return changeEventSettledUnknown, fmt.Errorf("retry change event %s: row disappeared inside its own claim", event.ID)
	}
	// The budget is the repository's to spend (it counts the attempt at claim time), and
	// its second return value is the only place "I retried" and "it is now a dead letter"
	// differ. Ignoring it would report a retry for an event that will never be claimed
	// again.
	if deadLettered {
		return changeEventSettledDeadLettered, nil
	}
	return changeEventSettledRetried, nil
}

func (s *Service) deadLetterChangeEvent(ctx context.Context, event *model.ChangeEvent, claimAt, now time.Time, cause string) (changeEventOutcome, error) {
	dead, err := s.Store.DeadLetterChangeEvent(ctx, event.TenantID, event.ID, claimAt, now, cause)
	if err != nil {
		return changeEventSettledUnknown, err
	}
	if dead == nil {
		return changeEventSettledUnknown, fmt.Errorf("dead-letter change event %s: row disappeared inside its own claim", event.ID)
	}
	return changeEventSettledDeadLettered, nil
}

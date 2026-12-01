package repository

// The queue side of doc/306 P0b: taking an event out of the table, and saying what
// happened to it. `change_event.go` decides *what* an event is; this file decides *who
// is working on it right now* and *whether it may be worked on again*.
//
// Four sentences have to stay true, and each one is a defect doc/306 names:
//
//  1. "two Workers never own one event" — the claim is a conditional UPDATE whose
//     `RowsAffected == 1` is the only proof of ownership (the same shape
//     `document_version.go::ClaimOutboxEvents` already uses). Selecting ids first and
//     updating them one by one is not an optimisation: it is what keeps the loser of a
//     race from claiming a row it only *read* as free.
//  2. "an Ack from a Worker whose lease expired and was re-claimed fails" — every
//     terminal transition here is fenced on the `claimed_at` value this Worker was
//     handed at claim time. Without the fence, the old Worker's late Ack would write
//     `published` over the new Worker's live lease (S28's "the old Worker comes back").
//     The fence is that timestamp and not a new `claim_token` column because the value
//     is written and read back by the same code: equality on a value we ourselves
//     stored is a token, without a migration.
//  3. "a change that is still unfinished keeps its slot when an attempt fails" —
//     `failed` stays *open* (model.ChangeEventFailed), so the next scan of the same
//     source coalesces into the dead letter instead of queueing a second event for one
//     edit. Retry therefore only moves the retry clock, never the open slot.
//  4. "an event that goes terminal releases its slot" — a published event must clear
//     both its own `open_dedupe_key` and the head's pointer to it. Skipping the head
//     pointer is silent and fatal: the next observation of that source key finds a
//     pointer to a terminal event, cannot supersede it (the CAS demands an open key),
//     retries three times, and fails — one published event would poison its source key
//     for good. `TestAckReleasesTheSlotSoTheNextChangeSucceeds` is that failure, and it
//     was written before the fix it guards.
//
// Lock order: every path that touches the head takes it *first* (head UPDATE, then the
// event row), matching `change_event.go::appendChangeEventOnce`. The reverse order in
// an Ack would deadlock against a concurrent append on PostgreSQL (append holds the
// head and wants the event; Ack would hold the event and want the head).

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

// ErrChangeEventLeaseLost: the event is not (or no longer) leased by this claim — the
// lease expired and another Worker took it, or the event went terminal while this
// Worker was working. Both are the same refusal, because both mean "your write would
// overwrite a fact you did not observe".
//
// It is a sentinel and not a code, for the reason doc/develop/340 §S1 wrote down: no
// client can reach it yet. The band 46000-46999 stays Reserved until the refusal has a
// producer a caller can see (S6's Worker surface), and a code with no return point is a
// tombstone.
var ErrChangeEventLeaseLost = errors.New("repository: change event lease is not held by this claim")

// ErrChangeEventNotRequeueable: the event is not in `failed`, so there is nothing for a
// person to restart. It is the write half of model.ChangeEvent.CanBeRequeued, and it
// exists because "hand it back to a Worker" is only meaningful for the one status the
// queue gave up on: `pending`/`staged` are already queued (a requeue would be a no-op
// dressed as an action) and `published`/`ignored` are facts a second attempt cannot
// improve.
//
// Unlike ErrChangeEventLeaseLost this one *is* reachable by a client, so the service
// maps it to a real code (46002) instead of leaving it as an internal refusal.
var ErrChangeEventNotRequeueable = errors.New("repository: change event is not waiting for a person")

// ChangeEventMaxAttempts is the retry budget. It is a repository constant rather than a
// Worker convention because the budget has one observable consequence — the transition
// to the dead letter — and a Worker that forgot to apply it would produce an event that
// is retried forever. Five attempts at the Worker's cadence covers a transient upstream
// outage; a source that fails six times needs a person, not a seventh try.
const ChangeEventMaxAttempts = 5

// changeEventErrorLimit bounds `last_error`. The column is text, and a Worker will
// eventually pass it a whole response body plus a stack trace; an unbounded column
// turns one bad source into a table that no longer fits in memory.
const changeEventErrorLimit = 1000

// ClaimChangeEvents leases up to `limit` claimable events for one Worker.
//
// Ordering is `observed_at, id` — oldest observation first — which is what makes the
// sequence the order of *publication* rather than of *claim*. It is not "the newest
// first": the newest intent of a source key has already superseded the older ones
// (change_event.go step 3), so publishing oldest-first cannot publish an older
// observation after a newer one for the same source key.
func (s *store) ClaimChangeEvents(ctx context.Context, limit int, now time.Time, leaseDuration time.Duration) ([]model.ChangeEvent, error) {
	if limit <= 0 {
		limit = 1
	}
	if leaseDuration <= 0 {
		leaseDuration = time.Minute
	}
	now = now.UTC()
	// The lease's fence is compared at the resolution the column keeps. Truncating the
	// write here (rather than trusting the driver) is what makes the `claimed_at = ?`
	// predicate in Ack/Retry match a value that travelled through PostgreSQL's
	// timestamptz or SQLite's text column and back.
	claimedAt := now.Truncate(time.Microsecond)
	expiresAt := claimedAt.Add(leaseDuration)

	claimed := make([]model.ChangeEvent, 0, limit)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Model(&model.ChangeEvent{}).
			Where("status IN ? AND (next_retry_at IS NULL OR next_retry_at <= ?) AND (claim_expires_at IS NULL OR claim_expires_at <= ?)",
				model.ChangeEventClaimableStatuses(), now, now).
			Order("observed_at ASC, id ASC").
			Limit(limit).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		claimedIDs := make([]string, 0, len(ids))
		for _, eventID := range ids {
			// The predicate is repeated here on purpose: the Pluck above ran without a
			// lock, so every id it returned may have been taken, retried or published by
			// someone else between the two statements. Only the UPDATE decides.
			result := tx.Model(&model.ChangeEvent{}).
				Where("id = ? AND status IN ? AND (next_retry_at IS NULL OR next_retry_at <= ?) AND (claim_expires_at IS NULL OR claim_expires_at <= ?)",
					eventID, model.ChangeEventClaimableStatuses(), now, now).
				Updates(map[string]interface{}{
					"claimed_at":       claimedAt,
					"claim_expires_at": expiresAt,
					// The attempt is counted when it starts, not when it fails: a Worker
					// that dies mid-publish must consume budget, or "crash" becomes the one
					// failure mode that never exhausts it.
					"attempts":   gorm.Expr("attempts + 1"),
					"updated_at": now,
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				claimedIDs = append(claimedIDs, eventID)
			}
		}
		if len(claimedIDs) == 0 {
			return nil
		}
		return tx.Where("id IN ?", claimedIDs).Order("observed_at ASC, id ASC").Find(&claimed).Error
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// AckChangeEvent publishes the event this Worker leased, and releases its stream slot.
//
// `claimAt` is the fence: the `claim_expires_at`/`claimed_at` pair returned by
// ClaimChangeEvents, passed back unchanged. A zero fence cannot identify a claim and is
// refused as invalid rather than treated as "any claim" — the difference between the two
// is exactly the bug this parameter exists to prevent.
func (s *store) AckChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time) (*model.ChangeEvent, error) {
	if claimAt.IsZero() {
		return nil, fmt.Errorf("%w: ack needs the claim fence (claimed_at) this Worker was handed", ErrChangeEventInvalid)
	}
	now = now.UTC()
	var result model.ChangeEvent
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := readChangeEvent(tx, tenantID, eventID)
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		// Lock order: head first (see the file comment). A plain SELECT above takes no
		// lock, so the first lock this transaction acquires is still the head's.
		if err := lockSourceEventHeadForEvent(tx, event, now); err != nil {
			return err
		}
		acked := tx.Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND id = ? AND claimed_at = ? AND status IN ?",
				tenantID, eventID, claimAt.UTC().Truncate(time.Microsecond), model.ChangeEventOpenStatuses()).
			Updates(map[string]interface{}{
				"status":           model.ChangeEventPublished,
				"open_dedupe_key":  nil,
				"claimed_at":       nil,
				"claim_expires_at": nil,
				"next_retry_at":    nil,
				"last_error":       "",
				"updated_at":       now,
			})
		if acked.Error != nil {
			return acked.Error
		}
		if acked.RowsAffected != 1 {
			return fmt.Errorf("%w: event %s was not leased by the claim at %s (re-claimed or terminal)",
				ErrChangeEventLeaseLost, eventID, claimAt.UTC().Format(time.RFC3339Nano))
		}
		if err := releaseStreamSlot(tx, event, now); err != nil {
			return err
		}
		return tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&result).Error
	})
	if err != nil {
		return nil, err
	}
	if result.ID == "" {
		return nil, nil
	}
	return &result, nil
}

// IgnoreOpenChangeEvent closes an observed change that will never publish, and records
// why. The retry / dead-letter paths above cover "the attempt failed"; this one covers
// "the change itself became moot" — doc/306 §0.5's A→B→A: the B attempt failed, the
// source went back to A, and the active revision is already A. Queueing an A event
// would tell a publisher to publish content that is already live, and leaving B open
// would keep this source key's only slot occupied by a change nobody will ever finish.
//
// Idempotent on purpose, and the CAS is what makes it idempotent: `open_dedupe_key IS
// NOT NULL` is false once the event is terminal, so a second call matches zero rows and
// returns the row as it stands. That is the desired end state rather than a silent
// no-op — the caller gets back the reason that was actually recorded, not the one it
// passed in. (The alternative, "return the row and pretend the write happened", is how
// an operator ends up reading `reverted` on an event that was superseded.)
//
// No lease fence: this is not a Worker finishing work it claimed, it is the scan saying
// the work item no longer describes a change. A Worker mid-flight on the same event
// loses the race on its own terminal transition (its reverse-CAS demands an open key
// too), which is the same refusal as a lost lease and is reported as
// ErrChangeEventLeaseLost.
func (s *store) IgnoreOpenChangeEvent(ctx context.Context, tenantID, eventID, reason string, now time.Time) (*model.ChangeEvent, error) {
	if !model.ChangeEventIgnoredReasonIsKnown(reason) {
		return nil, fmt.Errorf("%w: unknown ignored reason %q (want one of %v)",
			ErrChangeEventInvalid, reason, model.ChangeEventIgnoredReasons())
	}
	now = now.UTC()
	var result model.ChangeEvent
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := readChangeEvent(tx, tenantID, eventID)
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		// Lock order: head first, then the event row (file comment above).
		if err := lockSourceEventHeadForEvent(tx, event, now); err != nil {
			return err
		}
		ignored := tx.Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND id = ? AND open_dedupe_key IS NOT NULL", tenantID, eventID).
			Updates(map[string]interface{}{
				"status":           model.ChangeEventIgnored,
				"ignored_reason":   reason,
				"open_dedupe_key":  nil,
				"claimed_at":       nil,
				"claim_expires_at": nil,
				"next_retry_at":    nil,
				"last_error":       "",
				"updated_at":       now,
			})
		if ignored.Error != nil {
			return ignored.Error
		}
		if ignored.RowsAffected == 1 {
			// Releasing the slot is the half that is easy to forget and fatal to skip:
			// a head still pointing at a terminal event cannot supersede anything, so
			// every later change for this source key would fail its CAS (S3's
			// TestAckReleasesTheSlotSoTheNextChangeSucceeds is that defect).
			if err := releaseStreamSlot(tx, event, now); err != nil {
				return err
			}
		}
		return tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&result).Error
	})
	if err != nil {
		return nil, err
	}
	if result.ID == "" {
		return nil, nil
	}
	return &result, nil
}

// RetryChangeEvent records a failed attempt and schedules the next one.
//
// The second result reports that the retry budget was already spent, in which case the
// event went to the dead letter instead of being rescheduled. Callers must not treat
// "failed" as "will be retried" without reading it: an event is claimable only while its
// status is pending/staged, so a dead letter that a Worker believed it had retried would
// simply never move again.
//
// The open slot is *not* released here (see the file comment, sentence 3): the change is
// still unfinished, and the next scan of the same source must coalesce into this row
// rather than enqueue a second event for one edit.
func (s *store) RetryChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time, delay time.Duration, cause string) (*model.ChangeEvent, bool, error) {
	if claimAt.IsZero() {
		return nil, false, fmt.Errorf("%w: retry needs the claim fence (claimed_at) this Worker was handed", ErrChangeEventInvalid)
	}
	if delay < 0 {
		delay = 0
	}
	now = now.UTC()
	var (
		result       model.ChangeEvent
		deadLettered bool
	)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := readChangeEvent(tx, tenantID, eventID)
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		updates := map[string]interface{}{
			"status":           model.ChangeEventPending,
			"next_retry_at":    now.Add(delay),
			"claimed_at":       nil,
			"claim_expires_at": nil,
			"last_error":       truncateChangeEventError(cause),
			"updated_at":       now,
		}
		if event.Attempts >= ChangeEventMaxAttempts {
			// The budget is checked against the row, not against the caller's belief: the
			// attempt was counted at claim time, and a Worker that lost count cannot
			// extend the budget by asking for one more try.
			deadLettered = true
			updates["status"] = model.ChangeEventFailed
			updates["next_retry_at"] = nil
		}
		retried := tx.Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND id = ? AND claimed_at = ? AND status IN ?",
				tenantID, eventID, claimAt.UTC().Truncate(time.Microsecond), model.ChangeEventOpenStatuses()).
			Updates(updates)
		if retried.Error != nil {
			return retried.Error
		}
		if retried.RowsAffected != 1 {
			return fmt.Errorf("%w: event %s was not leased by the claim at %s",
				ErrChangeEventLeaseLost, eventID, claimAt.UTC().Format(time.RFC3339Nano))
		}
		return tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&result).Error
	})
	if err != nil {
		return nil, false, err
	}
	if result.ID == "" {
		return nil, false, nil
	}
	return &result, deadLettered, nil
}

// DeadLetterChangeEvent closes an event's attempts without closing the change.
//
// It exists next to Retry because the two are different statements: Retry says "not now"
// (a budget remains), DeadLetter says "not by a Worker" (a permanent refusal, a spent
// budget, or an operator's decision). Both leave `open_dedupe_key` in place, so the dead
// letter keeps its stream slot and the recorded failure stays the one thing an operator
// sees for that change.
func (s *store) DeadLetterChangeEvent(ctx context.Context, tenantID, eventID string, claimAt, now time.Time, cause string) (*model.ChangeEvent, error) {
	if claimAt.IsZero() {
		return nil, fmt.Errorf("%w: dead letter needs the claim fence (claimed_at) this Worker was handed", ErrChangeEventInvalid)
	}
	now = now.UTC()
	var result model.ChangeEvent
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := readChangeEvent(tx, tenantID, eventID)
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		closed := tx.Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND id = ? AND claimed_at = ? AND status IN ?",
				tenantID, eventID, claimAt.UTC().Truncate(time.Microsecond), model.ChangeEventOpenStatuses()).
			Updates(map[string]interface{}{
				"status":           model.ChangeEventFailed,
				"next_retry_at":    nil,
				"claimed_at":       nil,
				"claim_expires_at": nil,
				"last_error":       truncateChangeEventError(cause),
				"updated_at":       now,
			})
		if closed.Error != nil {
			return closed.Error
		}
		if closed.RowsAffected != 1 {
			return fmt.Errorf("%w: event %s was not leased by the claim at %s",
				ErrChangeEventLeaseLost, eventID, claimAt.UTC().Format(time.RFC3339Nano))
		}
		return tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&result).Error
	})
	if err != nil {
		return nil, err
	}
	if result.ID == "" {
		return nil, nil
	}
	return &result, nil
}

// readChangeEvent is the unlocked read every transition starts from. It answers "does
// this event exist" and gives Retry the row's own `attempts`, which must not be taken
// from the caller.
func readChangeEvent(tx *gorm.DB, tenantID, eventID string) (*model.ChangeEvent, error) {
	var event model.ChangeEvent
	err := tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&event).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &event, nil
}

// lockSourceEventHeadForEvent takes the head lock in the append path's order.
//
// Zero rows is not an error: an event cannot outlive its head row, so a missing head
// means there is no pointer to correct — and turning that into a refusal would make a
// published event undeletable.
func lockSourceEventHeadForEvent(tx *gorm.DB, event *model.ChangeEvent, now time.Time) error {
	locked := tx.Model(&model.SourceEventHead{}).
		Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ?",
			event.TenantID, event.DatasetID, event.SourceKeyHash).
		Update("updated_at", now)
	return locked.Error
}

// releaseStreamSlot clears the head's open pointer when it still names this event. If it
// names a newer one (a supersede committed while this Worker was working), zero rows is
// the correct outcome: the newer pointer is not this Worker's to clear.
func releaseStreamSlot(tx *gorm.DB, event *model.ChangeEvent, now time.Time) error {
	pointer, seqColumn := "open_content_event_id", "open_content_event_seq"
	if event.Stream() == model.ChangeStreamACL {
		pointer, seqColumn = "open_acl_event_id", "open_acl_event_seq"
	}
	cleared := tx.Model(&model.SourceEventHead{}).
		Where("tenant_id = ? AND dataset_id = ? AND source_key_hash = ? AND "+pointer+" = ?",
			event.TenantID, event.DatasetID, event.SourceKeyHash, event.ID).
		Updates(map[string]interface{}{pointer: nil, seqColumn: nil, "updated_at": now})
	return cleared.Error
}

// truncateChangeEventError bounds the message and keeps it valid UTF-8: cutting a
// multi-byte sequence in half would store a string that PostgreSQL accepts and a JSON
// encoder rejects, which turns a diagnostic into a second incident.
func truncateChangeEventError(cause string) string {
	if utf8.RuneCountInString(cause) <= changeEventErrorLimit {
		return cause
	}
	runes := []rune(cause)
	return string(runes[:changeEventErrorLimit-1]) + "…"
}

// RequeueChangeEvent hands a dead letter back to the queue: `failed → pending`, budget
// reset, slot kept.
//
// It exists because the dead letter is, by design, the end of the automatic story
// (model.ChangeEventFailed keeps its stream slot so the next scan coalesces into it
// instead of queueing a second event for one edit). Without this transition, "the
// budget ran out" would be a state with no exit but a database console — the source key
// would stay wedged forever, and the only way out would be to delete a row by hand.
// doc/306 §5.3 names the transition explicitly: `failed` is "not claimed by default,
// must be CAS'd back to `pending` by backoff or by a person".
//
// Three details are load-bearing:
//
//   - **the CAS is the status itself** (`status = 'failed'`). A requeue that raced a
//     Worker's own retry must not reset the budget of an event that is already moving;
//     RowsAffected == 0 says so and the caller turns it into a refusal, not a retry.
//   - **`attempts` goes to zero**. The budget exists to bound *unattended* retries; a
//     person who looked at the failure is exactly the input the budget was waiting for.
//   - **`last_error` is kept**. It is the sentence the operator read before deciding to
//     requeue, and erasing it at that moment would delete the evidence of the decision.
//     The next attempt replaces it with its own outcome.
//
// No head lock and no lease fence: this path neither reads nor writes the source head
// (the slot is already held by the event), and it is not a Worker finishing work it
// claimed — it is a person overriding the queue's verdict.
func (s *store) RequeueChangeEvent(ctx context.Context, tenantID, eventID string, now time.Time) (*model.ChangeEvent, error) {
	now = now.UTC()
	var result model.ChangeEvent
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		event, err := readChangeEvent(tx, tenantID, eventID)
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		requeued := tx.Model(&model.ChangeEvent{}).
			Where("tenant_id = ? AND id = ? AND status = ?", tenantID, eventID, model.ChangeEventFailed).
			Updates(map[string]interface{}{
				"status":   model.ChangeEventPending,
				"attempts": 0,
				// Claimable on the next pass rather than "in RetryDelay": the reason the
				// event waited was a person, and that wait is over when they say so.
				"next_retry_at":    now,
				"claimed_at":       nil,
				"claim_expires_at": nil,
				"updated_at":       now,
			})
		if requeued.Error != nil {
			return requeued.Error
		}
		if requeued.RowsAffected != 1 {
			return fmt.Errorf("%w: event %s is %q, and only %q events can be requeued",
				ErrChangeEventNotRequeueable, eventID, event.Status, model.ChangeEventFailed)
		}
		return tx.Where("tenant_id = ? AND id = ?", tenantID, eventID).First(&result).Error
	})
	if err != nil {
		return nil, err
	}
	if result.ID == "" {
		return nil, nil
	}
	return &result, nil
}

package repository

// The queue's four sentences (change_event_queue.go's file comment) are each pinned by a
// test that fails when the sentence stops being true. Two of them cannot be seen on
// SQLite at all — "two Workers never own one event" is proved by
// change_event_postgres_contract_test.go, because SQLite serialises every writer and a
// missing predicate would still look correct here.
//
// The one test to read first is TestAckReleasesTheSlotSoTheNextChangeSucceeds: it is the
// bug this slice found *after* S2 was signed off. An Ack that publishes an event but
// leaves the head pointing at it poisons its source key — the next observation finds a
// pointer to a terminal event, cannot supersede it, and fails after three attempts.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func changeEventClaim(t *testing.T, s *store, now time.Time, lease time.Duration) []model.ChangeEvent {
	t.Helper()
	claimed, err := s.ClaimChangeEvents(context.Background(), 10, now, lease)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return claimed
}

func TestChangeEventLeasePreventsDoubleClaim(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	if _, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a")); err != nil {
		t.Fatalf("append: %v", err)
	}

	first := changeEventClaim(t, s, now, time.Minute)
	if len(first) != 1 {
		t.Fatalf("first claim got %d events, want 1", len(first))
	}
	if first[0].Attempts != 1 {
		t.Fatalf("claimed event attempts = %d, want 1 (the attempt is counted when it starts)", first[0].Attempts)
	}
	if first[0].ClaimedAt == nil || first[0].ClaimExpiresAt == nil {
		t.Fatalf("claimed event carries no lease: claimed_at=%v claim_expires_at=%v", first[0].ClaimedAt, first[0].ClaimExpiresAt)
	}

	// Inside the lease the event belongs to the first Worker: a second claim must be
	// empty, not "the same event again".
	if second := changeEventClaim(t, s, now.Add(30*time.Second), time.Minute); len(second) != 0 {
		t.Fatalf("second claim inside the lease got %d events, want 0", len(second))
	}
}

func TestExpiredLeaseIsReclaimedAndCountsTheAttempt(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	first := changeEventClaim(t, s, now, time.Minute)
	if len(first) != 1 {
		t.Fatalf("first claim got %d, want 1", len(first))
	}

	// A Worker that claimed and died never acks. The lease must be the only thing that
	// releases the event, and the second attempt must be visible in `attempts`.
	reclaimed := changeEventClaim(t, s, now.Add(2*time.Minute), time.Minute)
	if len(reclaimed) != 1 || reclaimed[0].ID != event.ID {
		t.Fatalf("reclaim after lease expiry got %d events, want the same one", len(reclaimed))
	}
	if reclaimed[0].Attempts != 2 {
		t.Fatalf("reclaimed attempts = %d, want 2", reclaimed[0].Attempts)
	}
	if reclaimed[0].ClaimedAt == nil || reclaimed[0].ClaimedAt.Equal(*first[0].ClaimedAt) {
		t.Fatalf("reclaim did not move claimed_at: %v -> %v", first[0].ClaimedAt, reclaimed[0].ClaimedAt)
	}
}

func TestAckAfterLeaseLossFails(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	first := changeEventClaim(t, s, now, time.Minute)
	if len(first) != 1 {
		t.Fatalf("first claim got %d, want 1", len(first))
	}
	second := changeEventClaim(t, s, now.Add(2*time.Minute), time.Minute)
	if len(second) != 1 {
		t.Fatalf("reclaim got %d, want 1", len(second))
	}

	// The old Worker comes back (S28) and acks with the fence it was handed. It must be
	// refused: its statement is about a lease somebody else now holds.
	if _, err := s.AckChangeEvent(ctx, scope.tenant, event.ID, *first[0].ClaimedAt, now.Add(2*time.Minute)); !errors.Is(err, ErrChangeEventLeaseLost) {
		t.Fatalf("stale ack error = %v, want ErrChangeEventLeaseLost", err)
	}
	stored, err := s.GetChangeEvent(ctx, scope.tenant, event.ID)
	if err != nil || stored == nil {
		t.Fatalf("read event: %v", err)
	}
	if stored.Status != model.ChangeEventPending {
		t.Fatalf("stale ack changed the status to %q, want pending", stored.Status)
	}
	if stored.ClaimedAt == nil || !stored.ClaimedAt.Equal(*second[0].ClaimedAt) {
		t.Fatalf("stale ack overwrote the live lease: claimed_at=%v want %v", stored.ClaimedAt, second[0].ClaimedAt)
	}

	// The Worker that actually holds the lease can publish.
	acked, err := s.AckChangeEvent(ctx, scope.tenant, event.ID, *second[0].ClaimedAt, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("ack by lease holder: %v", err)
	}
	if acked == nil || acked.Status != model.ChangeEventPublished {
		t.Fatalf("acked event = %+v, want published", acked)
	}
}

func TestAckReleasesTheSlotSoTheNextChangeSucceeds(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	first, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append first: %v", err)
	}
	claimed := changeEventClaim(t, s, now, time.Minute)
	if len(claimed) != 1 {
		t.Fatalf("claim got %d, want 1", len(claimed))
	}
	acked, err := s.AckChangeEvent(ctx, scope.tenant, first.ID, *claimed[0].ClaimedAt, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("ack: %v", err)
	}
	if acked.OpenDedupeKey != nil {
		t.Fatalf("published event kept its open dedupe key %q", *acked.OpenDedupeKey)
	}

	// Both halves of the slot must be released: the event's key and the head's pointer.
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.OpenContentEventID != nil {
		t.Fatalf("head still points at the published event %s: the next observation of this source key will fail",
			*head.OpenContentEventID)
	}
	if head.LatestEventSeq != 1 {
		t.Fatalf("head latest sequence = %d, want 1 (history must survive the release)", head.LatestEventSeq)
	}

	// The source changes again. This is the whole point: publishing one event must not
	// poison its source key.
	second, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-b", "logical-b"))
	if err != nil {
		t.Fatalf("append after ack: %v", err)
	}
	if second.SourceEventSeq != 2 {
		t.Fatalf("second event sequence = %d, want 2", second.SourceEventSeq)
	}
	open, err := s.ListOpenChangeEvents(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	if len(open) != 1 || open[0].ID != second.ID {
		t.Fatalf("open events after ack = %d, want only the new one", len(open))
	}
}

func TestRetrySchedulesTheNextAttemptWithoutReleasingTheSlot(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	claimed := changeEventClaim(t, s, now, time.Minute)
	if len(claimed) != 1 {
		t.Fatalf("claim got %d, want 1", len(claimed))
	}

	cause := "engine: 50289 ragflow agent completion failed"
	retried, deadLettered, err := s.RetryChangeEvent(ctx, scope.tenant, event.ID, *claimed[0].ClaimedAt, now.Add(10*time.Second), time.Minute, cause)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if deadLettered {
		t.Fatalf("first failure was dead-lettered; the budget is %d", ChangeEventMaxAttempts)
	}
	if retried.Status != model.ChangeEventPending {
		t.Fatalf("retried status = %q, want pending", retried.Status)
	}
	if retried.LastError != cause {
		t.Fatalf("retried last_error = %q, want %q", retried.LastError, cause)
	}
	if retried.NextRetryAt == nil || !retried.NextRetryAt.Equal(now.Add(70*time.Second)) {
		t.Fatalf("next_retry_at = %v, want %v", retried.NextRetryAt, now.Add(70*time.Second))
	}

	// The retry clock is a delay, not a release: the change is still unfinished and must
	// keep its slot so the next scan coalesces instead of queueing a second event.
	if retried.OpenDedupeKey == nil {
		t.Fatalf("a retried event must keep its open dedupe key")
	}
	if head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash); err != nil || head == nil || head.OpenContentEventID == nil || *head.OpenContentEventID != event.ID {
		t.Fatalf("head lost the open pointer on retry: %+v (err %v)", head, err)
	}

	// Not claimable before the retry clock, claimable after it.
	if early := changeEventClaim(t, s, now.Add(30*time.Second), time.Minute); len(early) != 0 {
		t.Fatalf("claimed %d events before next_retry_at", len(early))
	}
	again := changeEventClaim(t, s, now.Add(2*time.Minute), time.Minute)
	if len(again) != 1 || again[0].Attempts != 2 {
		t.Fatalf("claim after next_retry_at = %+v, want one event with attempts 2", again)
	}
}

func TestAttemptsExhaustionDeadLettersTheEvent(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	var (
		deadLettered bool
		attempts     int
	)
	for attempt := 1; attempt <= ChangeEventMaxAttempts; attempt++ {
		claimed := changeEventClaim(t, s, now.Add(time.Duration(attempt)*time.Hour), time.Minute)
		if len(claimed) != 1 {
			t.Fatalf("attempt %d claimed %d events, want 1", attempt, len(claimed))
		}
		attempts = claimed[0].Attempts
		_, deadLettered, err = s.RetryChangeEvent(ctx, scope.tenant, event.ID, *claimed[0].ClaimedAt,
			now.Add(time.Duration(attempt)*time.Hour+time.Second), time.Second, "engine: 502")
		if err != nil {
			t.Fatalf("retry %d: %v", attempt, err)
		}
	}
	if attempts != ChangeEventMaxAttempts {
		t.Fatalf("used %d attempts, want %d", attempts, ChangeEventMaxAttempts)
	}
	if !deadLettered {
		t.Fatalf("the last retry did not report a dead letter: the budget is invisible to the caller")
	}

	stored, err := s.GetChangeEvent(ctx, scope.tenant, event.ID)
	if err != nil || stored == nil {
		t.Fatalf("read event: %v", err)
	}
	if stored.Status != model.ChangeEventFailed {
		t.Fatalf("dead letter status = %q, want failed", stored.Status)
	}
	if stored.LastError == "" {
		t.Fatalf("dead letter carries no last_error: the operator has nothing to read")
	}
	if stored.NextRetryAt != nil {
		t.Fatalf("dead letter still has next_retry_at %v", stored.NextRetryAt)
	}

	// A dead letter is open (it keeps its slot) but never claimable — otherwise "the
	// budget ran out" would only mean "wait".
	if late := changeEventClaim(t, s, now.Add(24*time.Hour), time.Minute); len(late) != 0 {
		t.Fatalf("a dead letter was claimed again: %d events", len(late))
	}
}

func TestDeadLetterKeepsTheSlotForTheNextScanToReuse(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	claimed := changeEventClaim(t, s, now, time.Minute)
	if len(claimed) != 1 {
		t.Fatalf("claim got %d, want 1", len(claimed))
	}
	dead, err := s.DeadLetterChangeEvent(ctx, scope.tenant, event.ID, *claimed[0].ClaimedAt, now.Add(time.Minute), "policy: source unsupported")
	if err != nil {
		t.Fatalf("dead letter: %v", err)
	}
	if dead.Status != model.ChangeEventFailed || dead.OpenDedupeKey == nil {
		t.Fatalf("dead letter = status %q, open key %v; it must stay open", dead.Status, dead.OpenDedupeKey)
	}

	// S43's first half: the next scan observes the same unfinished change. It must
	// coalesce into the dead letter (one row, one sequence) instead of queueing a second
	// event for one edit.
	reused, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append after dead letter: %v", err)
	}
	if reused.ID != event.ID {
		t.Fatalf("the next scan created a second event %s for one unfinished change (dead letter kept its slot, so this must coalesce into %s)",
			reused.ID, event.ID)
	}
	if reused.SourceEventSeq != 1 {
		t.Fatalf("coalesced event sequence = %d, want 1 (no new sequence for the same unfinished change)", reused.SourceEventSeq)
	}
	if reused.ObservationCount != 2 {
		t.Fatalf("observation count = %d, want 2", reused.ObservationCount)
	}
}

// TestIgnoreReleasesTheSlotAndIsIdempotent pins S5's "the change became moot" path: the
// event goes terminal with the reason it was given, the head stops pointing at it, and a
// second call on the now-terminal row changes nothing.
//
// The idempotence half is not decoration. A scan that re-observes the same rollback (a
// retried page, a replayed snapshot) calls this again on an event that is already
// ignored; returning an error there would turn "nothing left to do" into a failed run
// whose only effect is to keep the checkpoint from moving.
func TestIgnoreReleasesTheSlotAndIsIdempotent(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-b", "logical-b"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	ignored, err := s.IgnoreOpenChangeEvent(ctx, scope.tenant, event.ID, model.ChangeIgnoredReverted, now)
	if err != nil {
		t.Fatalf("ignore: %v", err)
	}
	if ignored.Status != model.ChangeEventIgnored {
		t.Fatalf("status = %q, want ignored", ignored.Status)
	}
	if ignored.IgnoredReason == nil || *ignored.IgnoredReason != model.ChangeIgnoredReverted {
		t.Fatalf("ignored reason = %v, want %q", ignored.IgnoredReason, model.ChangeIgnoredReverted)
	}
	if ignored.OpenDedupeKey != nil {
		t.Fatalf("terminal event still holds its slot: %v", *ignored.OpenDedupeKey)
	}
	head, err := s.GetSourceEventHead(ctx, scope.tenant, scope.dataset, event.SourceKeyHash)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if head.OpenContentEventID != nil || head.OpenContentEventSeq != nil {
		t.Fatalf("head still points at the ignored event: %v / %v", head.OpenContentEventID, head.OpenContentEventSeq)
	}

	// A source key whose slot was released accepts the next change, which is the failure
	// mode the release exists to prevent (S3's TestAckReleasesTheSlot...).
	next, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append after ignore: %v", err)
	}
	if next.SourceEventSeq != 2 || next.Status != model.ChangeEventPending {
		t.Fatalf("next event = seq %d status %q, want seq 2 pending", next.SourceEventSeq, next.Status)
	}

	// Idempotent: same call, same row, no new write, and the recorded reason wins over
	// the argument.
	again, err := s.IgnoreOpenChangeEvent(ctx, scope.tenant, event.ID, model.ChangeIgnoredSuperseded, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second ignore: %v", err)
	}
	if again.ID != ignored.ID || again.Status != model.ChangeEventIgnored {
		t.Fatalf("second ignore returned %+v", again)
	}
	if again.IgnoredReason == nil || *again.IgnoredReason != model.ChangeIgnoredReverted {
		t.Fatalf("second ignore rewrote the reason to %v; a terminal fact is not rewritten", again.IgnoredReason)
	}
}

// TestIgnoreRefusesAnUnknownReason keeps `ignored_reason` inside the closed set: the
// column is terminal, so a typo cannot be corrected by a later write, only by another
// full transition nobody will perform.
func TestIgnoreRefusesAnUnknownReason(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := s.IgnoreOpenChangeEvent(ctx, scope.tenant, event.ID, "became-moot", time.Now().UTC()); !errors.Is(err, ErrChangeEventInvalid) {
		t.Fatalf("unknown reason error = %v, want ErrChangeEventInvalid", err)
	}
	kept, err := s.GetChangeEvent(ctx, scope.tenant, event.ID)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if kept.Status != model.ChangeEventPending || kept.OpenDedupeKey == nil {
		t.Fatalf("refused ignore still wrote: %+v", kept)
	}
}

func TestTerminalEventsAreNeverClaimed(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	publishedScope := newChangeEventScope()
	published, err := s.AppendChangeEvent(ctx, publishedScope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append published: %v", err)
	}
	claimed := changeEventClaim(t, s, now, time.Minute)
	if len(claimed) != 1 {
		t.Fatalf("claim got %d, want 1", len(claimed))
	}
	if _, err := s.AckChangeEvent(ctx, publishedScope.tenant, published.ID, *claimed[0].ClaimedAt, now.Add(time.Minute)); err != nil {
		t.Fatalf("ack: %v", err)
	}

	supersededScope := newChangeEventScope()
	older, err := s.AppendChangeEvent(ctx, supersededScope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append older: %v", err)
	}
	req := supersededScope.request(model.ChangeOpUpsert, "sha-b", "logical-b")
	req.Now = now.Add(4 * time.Minute)
	if _, err := s.AppendChangeEvent(ctx, req); err != nil {
		t.Fatalf("append newer: %v", err)
	}

	remaining := changeEventClaim(t, s, now.Add(time.Hour), time.Minute)
	for _, event := range remaining {
		if event.ID == published.ID || event.ID == older.ID {
			t.Fatalf("terminal event %s (status %q) was claimed", event.ID, event.Status)
		}
	}
	if len(remaining) != 1 {
		t.Fatalf("claim after the terminals got %d events, want only the one open event", len(remaining))
	}
}

func TestClaimOrderIsOldestObservationFirst(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	newerScope := newChangeEventScope()
	newer := newerScope.request(model.ChangeOpUpsert, "sha-a", "logical-a")
	newer.ObservedAt = base.Add(time.Minute)
	newerEvent, err := s.AppendChangeEvent(ctx, newer)
	if err != nil {
		t.Fatalf("append newer: %v", err)
	}

	olderScope := newChangeEventScope()
	older := olderScope.request(model.ChangeOpUpsert, "sha-b", "logical-b")
	older.ObservedAt = base
	olderEvent, err := s.AppendChangeEvent(ctx, older)
	if err != nil {
		t.Fatalf("append older: %v", err)
	}

	claimed, err := s.ClaimChangeEvents(ctx, 1, base.Add(time.Hour), time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claim got %d, want 1", len(claimed))
	}
	if claimed[0].ID != olderEvent.ID {
		t.Fatalf("claimed %s, want the older observation %s (publication order follows observed_at, not insertion order)",
			claimed[0].ID, olderEvent.ID)
	}
	if claimed[0].ID == newerEvent.ID {
		t.Fatalf("claimed the newer observation first")
	}
}

func TestLeaseTransitionsRefuseAZeroFence(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := s.AckChangeEvent(ctx, scope.tenant, event.ID, time.Time{}, now); !errors.Is(err, ErrChangeEventInvalid) {
		t.Fatalf("ack with no fence error = %v, want ErrChangeEventInvalid (an empty fence must not mean 'any lease')", err)
	}
	if _, _, err := s.RetryChangeEvent(ctx, scope.tenant, event.ID, time.Time{}, now, time.Minute, "x"); !errors.Is(err, ErrChangeEventInvalid) {
		t.Fatalf("retry with no fence error = %v, want ErrChangeEventInvalid", err)
	}
	if _, err := s.DeadLetterChangeEvent(ctx, scope.tenant, event.ID, time.Time{}, now, "x"); !errors.Is(err, ErrChangeEventInvalid) {
		t.Fatalf("dead letter with no fence error = %v, want ErrChangeEventInvalid", err)
	}
	if stored, err := s.GetChangeEvent(ctx, scope.tenant, event.ID); err != nil || stored.Status != model.ChangeEventPending {
		t.Fatalf("refused transitions changed the event: %+v (err %v)", stored, err)
	}
}

func TestChangeEventErrorIsBoundedAndValidUTF8(t *testing.T) {
	long := ""
	for i := 0; i < changeEventErrorLimit; i++ {
		long += "索"
	}
	truncated := truncateChangeEventError(long + "尾")
	if runes := []rune(truncated); len(runes) > changeEventErrorLimit {
		t.Fatalf("truncated message is %d runes, limit %d", len(runes), changeEventErrorLimit)
	}
	if truncated == "" || []rune(truncated)[len([]rune(truncated))-1] != '…' {
		t.Fatalf("truncated message lost its ellipsis: %q", truncated)
	}
	if got := truncateChangeEventError("short"); got != "short" {
		t.Fatalf("short message changed to %q", got)
	}
}

// TestRequeueGivesADeadLetterANewBudgetAndKeepsItsEvidence is doc/develop/342's claim:
// the one transition no Worker may make is an operator's, and it is *only* that
// transition — the row must come back claimable, with the retry budget whole again, and
// with the sentence the operator read before deciding still in place.
//
// `last_error` surviving is not cosmetic. `RetryChangeEvent` writes the cause of the last
// failed attempt, and requeue is ordered *because* a person read it; clearing it would
// delete the only record of what went wrong at the moment somebody acted on it.
func TestRequeueGivesADeadLetterANewBudgetAndKeepsItsEvidence(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	for attempt := 1; attempt <= ChangeEventMaxAttempts; attempt++ {
		claimed := changeEventClaim(t, s, now.Add(time.Duration(attempt)*time.Hour), time.Minute)
		if len(claimed) != 1 {
			t.Fatalf("attempt %d claimed %d events", attempt, len(claimed))
		}
		if _, _, err := s.RetryChangeEvent(ctx, scope.tenant, event.ID, *claimed[0].ClaimedAt,
			now.Add(time.Duration(attempt)*time.Hour+time.Second), time.Second, "engine: parse failed"); err != nil {
			t.Fatalf("retry %d: %v", attempt, err)
		}
	}

	requeued, err := s.RequeueChangeEvent(ctx, scope.tenant, event.ID, now.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("requeue: %v", err)
	}
	if requeued.Status != model.ChangeEventPending {
		t.Fatalf("status after requeue = %q, want pending", requeued.Status)
	}
	if requeued.Attempts != 0 {
		t.Fatalf("attempts after requeue = %d, want 0: the budget must be whole again", requeued.Attempts)
	}
	if requeued.ClaimedAt != nil || requeued.ClaimExpiresAt != nil {
		t.Fatalf("requeue left a lease behind: claimed_at=%v claim_expires_at=%v",
			requeued.ClaimedAt, requeued.ClaimExpiresAt)
	}
	if requeued.LastError != "engine: parse failed" {
		t.Fatalf("last_error after requeue = %q, want the operator's evidence kept", requeued.LastError)
	}
	if requeued.OpenDedupeKey == nil {
		t.Fatalf("requeue released the slot: the event is still the source key's open intent")
	}

	// Claimable again, immediately: `next_retry_at` is reset to the requeue instant, not to
	// the last backoff the dead letter carried.
	claimed := changeEventClaim(t, s, now.Add(3*time.Hour), time.Minute)
	if len(claimed) != 1 || claimed[0].ID != event.ID {
		t.Fatalf("requeued event is not claimable: %d events", len(claimed))
	}
}

// TestRequeueRefusesEveryStatusButFailed is the CAS as a sentence: the queue's other
// statuses are not "not yet", they are answers, and a requeue of any of them must be a
// refusal rather than a silent reset of somebody else's work in progress.
func TestRequeueRefusesEveryStatusButFailed(t *testing.T) {
	s := changeEventStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := s.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-a"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	// pending
	if _, err := s.RequeueChangeEvent(ctx, scope.tenant, event.ID, now); !errors.Is(err, ErrChangeEventNotRequeueable) {
		t.Fatalf("requeue of a pending event = %v, want ErrChangeEventNotRequeueable", err)
	}

	// claimed (a Worker owns it right now)
	claimed := changeEventClaim(t, s, now, time.Minute)
	if len(claimed) != 1 {
		t.Fatalf("claim: %d events", len(claimed))
	}
	if _, err := s.RequeueChangeEvent(ctx, scope.tenant, event.ID, now); !errors.Is(err, ErrChangeEventNotRequeueable) {
		t.Fatalf("requeue of a claimed event = %v, want ErrChangeEventNotRequeueable", err)
	}

	// published
	if _, err := s.AckChangeEvent(ctx, scope.tenant, event.ID, *claimed[0].ClaimedAt, now.Add(time.Second)); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if _, err := s.RequeueChangeEvent(ctx, scope.tenant, event.ID, now.Add(2*time.Second)); !errors.Is(err, ErrChangeEventNotRequeueable) {
		t.Fatalf("requeue of a published event = %v, want ErrChangeEventNotRequeueable", err)
	}
	stored, err := s.GetChangeEvent(ctx, scope.tenant, event.ID)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if stored.Status != model.ChangeEventPublished || stored.Attempts != 1 {
		t.Fatalf("refused requeues still wrote: %+v", stored)
	}
}

// TestRequeueOfAnUnknownEventIsNotFound keeps the two refusals apart: "no such event"
// (nil, and the service turns it into a 404) and "this event is not waiting for a person"
// (ErrChangeEventNotRequeueable, a 409/46002) are different answers, and collapsing them
// would tell a caller that an id it mistyped once existed.
func TestRequeueOfAnUnknownEventIsNotFound(t *testing.T) {
	s := changeEventStore(t)
	requeued, err := s.RequeueChangeEvent(context.Background(), "tenant-x", "no-such-event", time.Now().UTC())
	if err != nil {
		t.Fatalf("requeue of an unknown event = %v, want (nil, nil)", err)
	}
	if requeued != nil {
		t.Fatalf("requeue of an unknown event returned %+v", requeued)
	}
}

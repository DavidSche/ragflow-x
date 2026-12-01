package repository

// The SQLite suite proves the append path's *decisions*. It cannot prove the head is a
// serialization point: SQLite serialises every writer for us, so a missing lock would
// still look correct. This contract runs the same path on PostgreSQL with real
// concurrency, which is the only place "two scans, one sequence" is a readable fact.
//
// It also pins the two-sided defence described in change_event.go's file comment: the
// row UPDATE is the lock, and the `latest_event_seq = ?` CAS is the witness. Run it
// with the lock removed and the CAS + retry still produce distinct sequences (slower,
// and `ErrSourceHeadContended` starts appearing under eight writers); remove the CAS
// and the duplicate sequence is a unique-index violation instead of a silent
// overwrite. Either way the invariant holds — which is the point of having both.

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
)

func TestAppendChangeEventSerialisesOnTheHeadPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	const writers = 8

	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		seqs    []int64
		errs    []error
		eventID = make([]string, writers)
	)
	for i := 0; i < writers; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			event, err := store.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-"+strconv.Itoa(index), "logical-"+strconv.Itoa(index)))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			seqs = append(seqs, event.SourceEventSeq)
			eventID[index] = event.ID
		}(i)
	}
	wait.Wait()

	for _, err := range errs {
		// Contention is allowed to surface as an error only after the retry budget is
		// spent, and the scan's response to it is to retry the observation — so this
		// test treats it as a failure: eight writers on one key must not exhaust three
		// attempts per writer, and if it does, the lock is not doing its job.
		if errors.Is(err, ErrSourceHeadContended) {
			t.Fatalf("append exhausted its attempts under %d writers: %v", writers, err)
		}
		t.Fatalf("append: %v", err)
	}

	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for index, seq := range seqs {
		if seq != int64(index+1) {
			t.Fatalf("sequences = %v, want 1..%d: a source key allocates one number per observation", seqs, writers)
		}
	}

	head, err := store.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.LatestEventSeq != int64(writers) {
		t.Fatalf("head latest = %d, want %d", head.LatestEventSeq, writers)
	}
	// First contact is a race of its own (S49): eight scans discovering one brand-new
	// source at once must produce one head row, not one per scan. The `ON CONFLICT DO
	// NOTHING` insert makes that structural, and this count is what keeps it visible —
	// two heads would split the sequence and the sorted check above would fail with a
	// much less obvious message.
	raw, ok := store.(RawDBProvider)
	if !ok {
		t.Fatal("the postgres store must expose its pool, or this count cannot be made")
	}
	var heads int
	if err := raw.RawDB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rgx_source_event_head WHERE tenant_id = $1 AND dataset_id = $2 AND source_key_hash = $3`,
		scope.tenant, scope.dataset, scope.sourceKeyHash).Scan(&heads); err != nil {
		t.Fatalf("count heads: %v", err)
	}
	if heads != 1 {
		t.Fatalf("head rows = %d, want 1: one source key is one sequence anchor", heads)
	}

	// Exactly one event may still hold the content slot, and it must be the one the
	// head points at — a head pointer that disagrees with the table is the orphan the
	// reconcile sweep exists to report.
	open, err := store.ListOpenChangeEvents(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("open content events = %d, want 1", len(open))
	}
	if head.OpenContentEventID == nil || *head.OpenContentEventID != open[0].ID {
		t.Fatalf("head content pointer = %v, open event = %s", head.OpenContentEventID, open[0].ID)
	}
	if open[0].SourceEventSeq != int64(writers) {
		t.Fatalf("the open event has sequence %d, want the newest (%d)", open[0].SourceEventSeq, writers)
	}
}

// TestAppendChangeEventReplayUnderConcurrencyPostgreSQL is the replay half: the same
// delivery arriving from two scans at once must yield one row, and the loser must read
// the winner's event rather than a duplicate-key error. The unique index on
// (tenant, dataset, source_key_hash, idempotency_key) is what would otherwise turn a
// harmless retry into a scan failure.
func TestAppendChangeEventReplayUnderConcurrencyPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	request := scope.request(model.ChangeOpUpsert, "sha-a", "logical-1")

	const replays = 4
	var (
		wait   sync.WaitGroup
		mu     sync.Mutex
		ids    []string
		seqs   []int64
		errsCh []error
	)
	for i := 0; i < replays; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			event, err := store.AppendChangeEvent(ctx, request)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errsCh = append(errsCh, err)
				return
			}
			ids = append(ids, event.ID)
			seqs = append(seqs, event.SourceEventSeq)
		}()
	}
	wait.Wait()
	for _, err := range errsCh {
		t.Fatalf("concurrent replay: %v", err)
	}
	for index := 1; index < len(ids); index++ {
		if ids[index] != ids[0] || seqs[index] != seqs[0] {
			t.Fatalf("concurrent replays produced %v / %v, want one event and one sequence", ids, seqs)
		}
	}
	head, err := store.GetSourceEventHead(ctx, scope.tenant, scope.dataset, scope.sourceKeyHash)
	if err != nil || head == nil {
		t.Fatalf("read head: %v", err)
	}
	if head.LatestEventSeq != 1 {
		t.Fatalf("head latest = %d, want 1: replays must not allocate", head.LatestEventSeq)
	}
}

func TestClaimChangeEventsHandsOneEventToOneWorkerPostgreSQL(t *testing.T) {
	store := newPostgresContractStore(t)
	ctx := context.Background()
	scope := newChangeEventScope()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	event, err := store.AppendChangeEvent(ctx, scope.request(model.ChangeOpUpsert, "sha-a", "logical-1"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	// SQLite serialises writers, so "one event, one owner" is unreadable there: a claim
	// without a repeatable predicate would still look correct. Here eight Workers race
	// for one row, and the number of winners is the fact.
	const workers = 8
	var (
		wait    sync.WaitGroup
		mu      sync.Mutex
		winners []model.ChangeEvent
		errsCh  []error
	)
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			claimed, err := store.ClaimChangeEvents(ctx, 1, now, time.Minute)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errsCh = append(errsCh, err)
				return
			}
			winners = append(winners, claimed...)
		}()
	}
	wait.Wait()
	for _, err := range errsCh {
		t.Fatalf("concurrent claim: %v", err)
	}
	if len(winners) != 1 {
		t.Fatalf("%d Workers claimed the event, want exactly 1: %+v", len(winners), winners)
	}
	if winners[0].ID != event.ID {
		t.Fatalf("claimed %s, want %s", winners[0].ID, event.ID)
	}
	if winners[0].Attempts != 1 {
		t.Fatalf("attempts after one claim = %d, want 1: a losing claim must not count an attempt", winners[0].Attempts)
	}
	if winners[0].ClaimedAt == nil || winners[0].ClaimExpiresAt == nil {
		t.Fatalf("winner carries no lease")
	}
}

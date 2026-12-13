package service

// doc/410 §4.5's cursor rule under the one interleave a lock-free checkpoint cannot
// survive: two pages that each read the key set and then each write one, where the
// slower writer's write lands last.
//
// The tests here are deterministic on purpose. The parallel-table acceptance test
// reproduces the same loss by timing, which makes it a report of a real failure and a
// poor guard: it needs a loaded machine to go red. These three drive the interleave by
// hand — one commit held open while the others land — so the lost update is either
// impossible (merged writes) or guaranteed (whole-map writes), never "sometimes".

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ragflow-x/ragflow-x/internal/model"
	"github.com/ragflow-x/ragflow-x/internal/repository"
)

func cursorCommitFixture(t *testing.T, cursorJSON string) (*Service, *model.Connector) {
	t.Helper()
	svc := newScanBatchTestService(t)
	seedScanBatchDataset(t, svc, "tenant-cursor", "ds-cursor")
	c := seedScanBatchConnector(t, svc, "tenant-cursor", "conn-cursor", "ds-cursor", "http://127.0.0.1:1", cursorJSON)
	return svc, c
}

// pageCommit is one table's page, ready to commit: the keys it moved and the events
// they produced. Its cursor starts from the checkpoint text it read, which is what
// makes two commits from the same base an overlap rather than a sequence.
func pageCommit(t *testing.T, svc *Service, c *model.Connector, base, scanID string, keys map[string]string) (*connectorCursors, *[]repository.AppendChangeEventRequest) {
	t.Helper()
	cursors := newConnectorCursors(parseConnectorCursor(base), base)
	pending := make([]repository.AppendChangeEventRequest, 0, len(keys))
	for key, revision := range keys {
		cursors.set(key, revision)
		pending = append(pending, svc.connectorChangeEvent(c, scanID, "docs/"+key, model.ChangeOpUpsert, revision, nil, time.Now().UTC()))
	}
	return cursors, &pending
}

// commitGate holds one page's commit open while the other pages land.
//
// The page is identified by a marker in the keys it carries rather than by call order,
// so the test does not depend on which table the scheduler happened to start first. The
// batch's shape differs between the write styles this file exists to tell apart — a
// delta names its keys in a map, a whole-map write names them in JSON — and the marker
// check deliberately looks at whatever text the batch spells its keys in, so the gate
// works the same for both.
type commitGate struct {
	marker  string
	paused  chan struct{}
	release chan struct{}
	landed  chan struct{}
	once    sync.Once
}

func newCommitGate(marker string) *commitGate {
	return &commitGate{
		marker:  marker,
		paused:  make(chan struct{}),
		release: make(chan struct{}),
		landed:  make(chan struct{}, 8),
	}
}

type gatedStore struct {
	repository.Store
	gate *commitGate
}

func (g *gatedStore) CommitScanBatch(ctx context.Context, batch repository.ScanBatch) (*repository.ScanBatchResult, error) {
	if strings.Contains(fmt.Sprintf("%v", batch), g.gate.marker) {
		g.gate.once.Do(func() {
			close(g.gate.paused)
			<-g.gate.release
		})
	}
	result, err := g.Store.CommitScanBatch(ctx, batch)
	if err == nil {
		select {
		case g.gate.landed <- struct{}{}:
		default:
		}
	}
	return result, err
}

// waitLanded reports how many commits landed within the deadline. It is a bounded wait
// and not a bare one because the fix under test is supposed to make the other pages
// *unable* to land while one is being committed: waiting for a count that a correct
// implementation cannot reach would hang instead of asserting.
func (g *commitGate) waitLanded(want int, within time.Duration) int {
	deadline := time.After(within)
	landed := 0
	for landed < want {
		select {
		case <-g.landed:
			landed++
		case <-deadline:
			return landed
		}
	}
	return landed
}

// TestCommitScanPageKeepsEveryPagesKeysWhenCommitsInterleave is the lost update: three
// tables commit from the same checkpoint, one of them slowly. Whatever the order, the
// checkpoint on disk afterwards names all six keys.
//
// A whole-map write cannot pass this. The paused page's key set is from before the other
// two wrote, so its write — last, by construction — silently retires them, and the next
// run re-reads rows it had already handled (or, on a delete gate, concludes they are
// gone). Commit holding "take the delta, write it" as one critical section is what makes
// the assertion an invariant rather than a race.
func TestCommitScanPageKeepsEveryPagesKeysWhenCommitsInterleave(t *testing.T) {
	svc, c := cursorCommitFixture(t, `{}`)
	gate := newCommitGate("paused-")
	svc.Store = &gatedStore{Store: svc.Store, gate: gate}

	base := c.CursorJSON
	paused, pausedPending := pageCommit(t, svc, c, base, "scan-a", map[string]string{"paused-1": "ra1", "paused-2": "ra2"})
	otherB, pendingB := pageCommit(t, svc, c, base, "scan-b", map[string]string{"b-1": "rb1", "b-2": "rb2"})
	otherC, pendingC := pageCommit(t, svc, c, base, "scan-c", map[string]string{"c-1": "rc1", "c-2": "rc2"})

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	commit := func(cursors *connectorCursors, pending *[]repository.AppendChangeEventRequest) {
		defer wg.Done()
		if err := svc.commitScanPage(context.Background(), c, cursors, pending); err != nil {
			errs <- err
		}
	}

	wg.Add(3)
	go commit(paused, pausedPending)
	select {
	case <-gate.paused:
	case <-time.After(5 * time.Second):
		t.Fatal("no page ever paused to commit: the gate could not see a checkpoint write")
	}
	go commit(otherB, pendingB)
	go commit(otherC, pendingC)

	// The two neighbours get their chance to land while the paused page is still open.
	// Under the fix they cannot — the commit lock is the paused page's — so this returns
	// early with 0 and the assertion below is unaffected.
	gate.waitLanded(2, 200*time.Millisecond)
	close(gate.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("commit: %v", err)
	}

	cursor := persistedCursor(t, svc, c.TenantID, c.ID)
	want := map[string]string{
		"paused-1": "ra1", "paused-2": "ra2",
		"b-1": "rb1", "b-2": "rb2",
		"c-1": "rc1", "c-2": "rc2",
	}
	if len(cursor) != len(want) {
		t.Fatalf("checkpoint = %v, want all %d keys: a page's write retired another page's progress", cursor, len(want))
	}
	for key, revision := range want {
		if cursor[key] != revision {
			t.Fatalf("checkpoint[%s] = %q, want %q (cursor %v)", key, cursor[key], revision, cursor)
		}
	}
}

// TestCommitScanPageAdvancesFromAStaleCheckpoint is the same failure across runs rather
// than across tables: two runs read the same checkpoint, the first commits, and the
// second must add its key to the first's instead of restoring its own starting view.
//
// This is the shape that survives even a perfect in-process lock — a second process, a
// manual re-run, a second instance — which is why the checkpoint write itself names the
// text it was computed from and merges onto whatever it finds.
func TestCommitScanPageAdvancesFromAStaleCheckpoint(t *testing.T) {
	svc, c := cursorCommitFixture(t, `{}`)
	base := c.CursorJSON

	first, firstPending := pageCommit(t, svc, c, base, "scan-run-1", map[string]string{"docs/a.txt": "rev-a"})
	if err := svc.commitScanPage(context.Background(), c, first, firstPending); err != nil {
		t.Fatalf("first run commit: %v", err)
	}
	// The second run started before the first committed, so its base is the old text.
	second, secondPending := pageCommit(t, svc, c, base, "scan-run-2", map[string]string{"docs/b.txt": "rev-b"})
	if err := svc.commitScanPage(context.Background(), c, second, secondPending); err != nil {
		t.Fatalf("second run commit: %v", err)
	}

	cursor := persistedCursor(t, svc, c.TenantID, c.ID)
	if cursor["docs/a.txt"] != "rev-a" || cursor["docs/b.txt"] != "rev-b" {
		t.Fatalf("checkpoint = %v, want both runs' keys", cursor)
	}
}

// TestCommitScanPageDoesNotReviveAKeyAnotherWriterRemoved is the deletion path: a table
// that retires a key must not have it resurrected by a neighbour whose view still holds
// it, and the neighbour must not lose its own new key either.
//
// Retiring a table removes keys from the checkpoint (the documents are gone from the
// source), so a merge that unioned "keys still in my map" with "keys on disk" would turn
// every removal into a ghost key that the next run reports as a deletion it already did.
// The delta names the removal explicitly for exactly this reason.
func TestCommitScanPageDoesNotReviveAKeyAnotherWriterRemoved(t *testing.T) {
	svc, c := cursorCommitFixture(t, `{"docs/a.txt":"rev-a","docs/b.txt":"rev-b"}`)
	base := c.CursorJSON

	retire := newConnectorCursors(parseConnectorCursor(base), base)
	retire.remove("docs/b.txt")
	retirePending := []repository.AppendChangeEventRequest{
		svc.connectorChangeEvent(c, "scan-retire", "docs/docs/b.txt", model.ChangeOpDelete, "rev-b", nil, time.Now().UTC()),
	}
	if err := svc.commitScanPage(context.Background(), c, retire, &retirePending); err != nil {
		t.Fatalf("retire commit: %v", err)
	}
	// The neighbour's snapshot predates the retirement, so its view still names rev-b.
	neighbour, neighbourPending := pageCommit(t, svc, c, base, "scan-neighbour", map[string]string{"docs/c.txt": "rev-c"})
	if err := svc.commitScanPage(context.Background(), c, neighbour, neighbourPending); err != nil {
		t.Fatalf("neighbour commit: %v", err)
	}

	cursor := persistedCursor(t, svc, c.TenantID, c.ID)
	if _, revived := cursor["docs/b.txt"]; revived {
		t.Fatalf("retired key came back: %v", cursor)
	}
	if cursor["docs/a.txt"] != "rev-a" || cursor["docs/c.txt"] != "rev-c" {
		t.Fatalf("checkpoint = %v, want the untouched key and the neighbour's new one", cursor)
	}
}

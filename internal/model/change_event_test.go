package model

// The change-event closed sets are small, and every one of them is *partitioned* by a
// helper in change_event.go. These tests exist so that adding a value without deciding
// which side it falls on fails here rather than in the Worker.

import "testing"

func TestChangeEventStatusesPartitionIntoTerminalAndOpen(t *testing.T) {
	for _, status := range ChangeEventStatuses() {
		terminal := ChangeEventStatusIsTerminal(status)
		open := ChangeEventStatusIsOpen(status)
		if terminal && open {
			t.Fatalf("status %q is both terminal and open", status)
		}
		if !terminal && !open {
			t.Fatalf("status %q is neither terminal nor open: a new status must be classified, "+
				"because the migration's partial unique index is built on the open side", status)
		}
	}

	// The two asymmetric decisions this schema depends on, spelled out so a "cleanup"
	// cannot quietly reclassify them.
	for _, c := range []struct {
		status   string
		terminal bool
		why      string
	}{
		{ChangeEventPublished, true, "the active revision is in place"},
		{ChangeEventIgnored, true, "superseded/reverted/expired/dismissed"},
		{ChangeEventPending, false, "persisted but unconsumed"},
		{ChangeEventStaged, false, "a staging revision is not a publication"},
		{ChangeEventFailed, false, "keeps the dedupe key so a failing source does not enqueue a copy per scan"},
	} {
		if got := ChangeEventStatusIsTerminal(c.status); got != c.terminal {
			t.Fatalf("%q terminal = %v, want %v (%s)", c.status, got, c.terminal, c.why)
		}
	}
}

func TestEveryOpenStatusIsDecidedOnItsClaimability(t *testing.T) {
	claimable := map[string]bool{}
	for _, status := range ChangeEventClaimableStatuses() {
		claimable[status] = true
	}

	for _, status := range ChangeEventStatuses() {
		isClaimable := ChangeEventStatusIsClaimable(status)
		if isClaimable != claimable[status] {
			t.Fatalf("%q claimable = %v by predicate but %v by list", status, isClaimable, claimable[status])
		}
		// Claimable must imply open: a lease on a terminal event would let a Worker
		// publish over a fact that is already settled.
		if isClaimable && !ChangeEventStatusIsOpen(status) {
			t.Fatalf("%q is claimable but not open", status)
		}
	}

	// The one asymmetry, spelled out: `failed` keeps its slot but is never leased
	// again. Collapsing the two sets produces either one event per scan (if failed
	// releases the slot) or a dead letter that retries forever (if it stays claimable).
	if !ChangeEventStatusIsOpen(ChangeEventFailed) {
		t.Fatalf("failed must stay open: it holds the dedupe key its source coalesces into")
	}
	if ChangeEventStatusIsClaimable(ChangeEventFailed) {
		t.Fatalf("failed must not be claimable: the retry budget has to mean something")
	}
	if ChangeEventStatusIsClaimable(ChangeEventPublished) || ChangeEventStatusIsClaimable(ChangeEventIgnored) {
		t.Fatalf("terminal statuses must not be claimable")
	}
}

func TestEveryChangeOpBelongsToExactlyOneStream(t *testing.T) {
	streams := map[string]bool{}
	for _, s := range ChangeStreams() {
		streams[s] = true
	}
	content, acl := 0, 0
	for _, op := range ChangeOps() {
		stream := ChangeStreamOf(op)
		if !streams[stream] {
			t.Fatalf("op %q maps to stream %q, which is not in the closed set", op, stream)
		}
		switch stream {
		case ChangeStreamContent:
			content++
		case ChangeStreamACL:
			acl++
		}
		// Stream() must agree with the free function: the event row carries only the
		// operation, so a divergence would put one row in two streams.
		if got := (ChangeEvent{Op: op}).Stream(); got != stream {
			t.Fatalf("ChangeEvent{Op:%q}.Stream() = %q, want %q", op, got, stream)
		}
	}
	if content == 0 || acl == 0 {
		t.Fatalf("both streams must be reachable from the operation set: content=%d acl=%d", content, acl)
	}
	// An unknown operation is content by fallback. That is deliberate and safe (content
	// is the conservative slot), but the closed set is what callers validate against,
	// so the set itself must not contain anything that falls through by accident.
	if ChangeStreamOf("metadata") != ChangeStreamContent {
		t.Fatal("an unknown operation must fall back to the content stream, not to the acl stream")
	}
}

func TestIgnoredReasonsAreDistinctAndNonEmpty(t *testing.T) {
	seen := map[string]bool{}
	for _, reason := range ChangeEventIgnoredReasons() {
		if reason == "" {
			t.Fatal("empty ignored reason")
		}
		if seen[reason] {
			t.Fatalf("ignored reason %q declared twice", reason)
		}
		seen[reason] = true
	}
	// Superseded and reverted are not the same fact and must not be merged: the first
	// says a newer observation arrived, the second says the source went back to what is
	// already active (doc/306 §5.2 constraint 9), and an operator reading the log needs
	// to tell them apart.
	if ChangeIgnoredSuperseded == ChangeIgnoredReverted {
		t.Fatal("superseded and reverted must stay distinct reasons")
	}
}

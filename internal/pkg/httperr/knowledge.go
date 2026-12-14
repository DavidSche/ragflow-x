package httperr

// The knowledge-freshness block (doc/306 P0a/P0b), opened by doc/develop/342.
//
// doc/306 was granted 46000-46999 while it had no producer (blocks.go, "a band is a
// reservation of numbers, not a promise of codes"). This file is the first time a code
// in that band has a *return point a client can reach*, so it is also the moment the
// band stops being reserved: a band is either reserved-and-empty or open-and-declared,
// and `blocks_test.go` fails if it is both or neither.
//
// The closed set is one code wide on purpose. Everything else the change-event queue can
// refuse — a lost lease, a spent budget, a head that no longer points at the event — is
// answered *inside* the Worker, with an event status (`failed`, `ignored`) and a report
// counter. Those are not HTTP refusals, and minting codes for them would produce numbers
// with no return statement (doc/319 §8.7: a code with no producer is a tombstone).
//
// Adding a code here:
//  1. prove it has a call site outside this package (the guard in
//     codes_producer_test.go scans both registries);
//  2. add the Chinese sentence to web/src/lib/errors.ts and pin it in errors.test.ts;
//  3. keep the number inside 46000-46999 and inside the documented grouping:
//     46000-46009  change event queue administration
//     46010-46019  freshness policy and evaluation gate (P1a, still unused)
const (
	// KnowledgeBlockMin/KnowledgeBlockMax bound the knowledge-freshness block.
	KnowledgeBlockMin = 46000
	KnowledgeBlockMax = 46999

	// Change event queue administration (46000-46009).
	//
	// CodeChangeEventNotRequeueable: an operator asked to hand a change event back to the
	// Worker, and the event is not in `failed`. The three shapes are one sentence because
	// the client's action is the same in all of them — refresh and look at the row: the
	// event is already queued (`pending`/`staged`, so the requeue would be a no-op dressed
	// as an action) or it is terminal (`published`/`ignored`, so a second attempt cannot
	// improve it).
	CodeChangeEventNotRequeueable = 46002

	// CodeChangeEventNotDismissable: an operator asked to close a change event for good, and
	// the event is not in `failed`. Same one-sentence answer as 46002 and a different code on
	// purpose: the console's recovery differs (a requeue refusal means "look at it again", a
	// dismiss refusal means "this one is still moving — wait for it or stop its dataset"),
	// and the two buttons sit next to each other on the same row. One code would tell an
	// operator that the press they just made was the *other* press.
	CodeChangeEventNotDismissable = 46003
)

// KnowledgeDeclared is the knowledge band's registry: one row per code, one meaning per
// code, exactly like Declared for the request-precondition block. It is a separate
// table because the two bands answer different questions, and mixing them would make
// `TestEveryDeclaredCodeResolvesToItsOwnBlock` (which pins Declared to 411xx) either
// false or unenforceable.
var KnowledgeDeclared = []Declaration{
	{CodeChangeEventNotRequeueable, "change_event_not_requeueable", "变更事件不是失败态，只有失败态的事件可以重新入队"},
	{CodeChangeEventNotDismissable, "change_event_not_dismissable", "变更事件不是失败态，只有失败态的事件可以人工终止"},
}

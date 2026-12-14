package httperr

// The document revision lifecycle block (41200-41299), opened by doc/411 M1 / N-02.
//
// Why a band of its own instead of the tail of 41100-41199 (request-precondition): the
// 411xx block answers "a well-formed request that cannot be honoured" for scenario,
// dataset, approval, role and tenant lifecycles, and it is full. A rollback refusal is a
// statement about a *revision* — the session is fine, the body is fine, the revision is
// in a state that refuses to come back online — and the remediation differs per code
// (a citation checkbox versus a different screen entirely). Squeezing it into 411xx
// would have made a lifecycle answer sound like a request-shape answer, and the next
// lifecycle refusal would then have to argue with the citation codes for a number.
//
// The registry is a separate table for the same reason `KnowledgeDeclared` is: `Declared`
// is pinned to 41100-41199 by `TestEveryDeclaredCodeResolvesToItsOwnBlock`, and a second
// band's rows inside it would make that assertion either false or unenforceable.
//
// Adding a code here:
//  1. prove it has a call site outside this package (`codes_producer_test.go` scans this
//     registry too);
//  2. add the Chinese sentence to web/src/lib/errors.ts and pin it in errors.test.ts;
//  3. keep the number inside 41200-41299 and inside the documented grouping:
//     41200-41209  rollback of a superseded revision (N-02)
const (
	// DocumentLifecycleBlockMin/Max bound the document revision lifecycle block.
	DocumentLifecycleBlockMin = 41200
	DocumentLifecycleBlockMax = 41299

	// Rollback of a superseded revision (41200-41209).
	//
	// CodeDocumentRollbackCitationsUnacknowledged: the revision the rollback retires is
	// still quoted by saved answers and the request did not confirm the count it was
	// shown (or confirmed a smaller one than is true now). One code for both shapes
	// because the client's action is the same in both — re-read the number, confirm it,
	// send again — and splitting it would only teach the reader two names for "confirm
	// the count".
	CodeDocumentRollbackCitationsUnacknowledged = 41201
	// CodeDocumentRollbackSourceRemoved: the revision's source was removed by a scan, so
	// its engine document is inside the observation window (doc/306 §8.6). A separate
	// code, not a 40995, because the remedy is a different surface: the removed-sources
	// panel and its window, not the timeline button that was just pressed.
	CodeDocumentRollbackSourceRemoved = 41202
)

// DocumentLifecycleDeclared is the lifecycle band's registry: one row per code, one
// meaning per code, exactly like `Declared` for the request-precondition block.
var DocumentLifecycleDeclared = []Declaration{
	{CodeDocumentRollbackCitationsUnacknowledged, "document_rollback_citations_unacknowledged", "要回滚上线的旧版本仍被问答引用，需确认引用读数后才能回滚"},
	{CodeDocumentRollbackSourceRemoved, "document_rollback_source_removed", "该版本对应的源已被扫描移除，只能到「已移除源」面板在观察期内恢复"},
}

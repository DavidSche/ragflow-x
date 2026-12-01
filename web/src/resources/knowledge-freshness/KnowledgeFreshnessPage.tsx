/** The workspace freshness page = the three dimensions (P0a) + the queue (P0b, doc/344)
 *  + the reconcile findings (doc/345). */
import { ChangeEventBacklogPanel } from "./ChangeEventBacklogPanel";
import { ChangeEventOrphansPanel } from "./ChangeEventOrphansPanel";
import { KnowledgeFreshnessBoard } from "./KnowledgeFreshnessBoard";

/**
 * Why this wrapper exists instead of a fourth card inside the board: the board's stated
 * invariant is that every number it prints comes from `row.summary[dimension]` (doc/331). The
 * queue is not a fourth dimension — it is a different subject (who has to act, not how fresh
 * the corpus is), and folding it in would quietly make that invariant false.
 *
 * The findings panel is here for the same reason and one more: it is the *only* reader of the
 * reconciler's sweep, so it has to live where an operator already looks for "something is
 * wrong", not inside the dataset they would have to suspect first.
 */
export const KnowledgeFreshnessPage = () => (
  <div className="space-y-3" data-testid="knowledge-freshness-page">
    <KnowledgeFreshnessBoard />
    <ChangeEventBacklogPanel />
    <ChangeEventOrphansPanel />
  </div>
);

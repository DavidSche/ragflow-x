/**
 * Cross-panel freshness on one page (doc/375, the first half of B-7).
 *
 * The dataset page mounts five panels that read the *same* dataset from four different routes. When
 * one of them performs a mutation, only that one reloads: `RemovedSourcePanel` re-reads its own list
 * after a restore, and `DatasetFreshnessPanel` / `SourceGovernancePanel` two centimetres down keep
 * printing the coverage and identity they read before it. Nothing is broken in isolation — every
 * panel's numbers are true of the moment it loaded — which is why the defect is invisible in a panel
 * test and only shows up as "the top of the page says one thing and the bottom says another".
 *
 * The rule this module encodes, so it can be tested without a DOM:
 *
 *  * A panel declares the **facts** it reads, not the routes it calls. Two panels reading the same
 *    fact through different routes must be refreshed by the same announcement; a panel that
 *    declared routes would silently stop matching the day a route is added.
 *  * A mutation declares the facts it invalidates, in **one** table. The mapping from "what I did"
 *    to "what is now stale" is the only thing here that can be wrong in a way readers cannot see,
 *    so it is a single closed map rather than a per-caller list of facts.
 *  * One announcement = at most **one** reload per panel, even when the panel reads several of the
 *    invalidated facts. Two facts changing is one fact about the page having moved; two reloads of
 *    the same panel is the same request twice, and with `page_size` reads it is a visible stutter.
 *
 * Deliberately not here: a generic event bus keyed by string. An open vocabulary would let a
 * mutation announce a fact no panel reads (silently useless) or a panel subscribe to a fact no
 * mutation invalidates (a subscription that never fires). The fact set is closed and the mutation
 * set is closed; `factsForMutation` is exhaustive over it.
 */
import { useEffect, useRef } from "react";

/** The facts a dataset-page read is true or false about. Closed on purpose. */
export const DATASET_FACTS = ["sources", "publication"] as const;

export type DatasetFact = (typeof DATASET_FACTS)[number];

/**
 * Mutations the page performs that change other panels' readings.
 *
 * `restore` invalidates both: it walks a source out of `removed` (sources) *and* re-publishes a
 * revision (publication). `publish_settled` (a human settling a blocked publish attempt) moves the
 * publication facts only — the source identity rows it was blocked on do not change.
 *
 * `document_uploaded` (doc/382) moves `sources` **only**, and the "only" is the load-bearing word:
 * an upload writes a ledger row — the freshness panel's `total_sources` and per-source table are
 * computed from those rows — but it does **not** write a revision. A draft revision is created by
 * the reconciler once the engine reports the parse, so the queue gains a row minutes later, in a
 * process no call on this page returns from. Announcing `publication` here would reload the queue to
 * show the same rows and teach the next reader that the announcement means "something will change",
 * which is not a fact this module can observe. (That the queue cannot hear about engine-side
 * progress at all is a polling question, declared in the panel's own docstring rather than papered
 * over here.)
 *
 * `document_removed` moves both, and each for its own reason: the ledger row retires (sources), and
 * the draft revisions behind those engine documents are *not* deleted — so the queue keeps printing
 * them with a `parse_integrity` verdict that was true only while the engine still had the document
 * (publication).
 *
 * `version_rollback` (doc/411 M1 / N-02) moves `publication` **only**, exactly like
 * `publish_settled`: a revision that was superseded becomes the online one, so every panel that
 * prints "which revision is live" is now reading a fact that moved. It does not say `sources` —
 * a rollback writes a revision pointer, and the ledger rows a refresh would re-read did not
 * change. Naming the wrong fact here would teach the next reader that the announcement means
 * "the page is stale", which is not a fact this module can observe.
 *
 * `policy_updated` (ACL policy or a projection refresh) moves `publication`: the queue's
 * `acl_integrity` check is computed from the projections at read time, so the same row now gets a
 * different verdict. It deliberately does **not** say `sources`: the identity/projection rows a
 * policy edit rewrites are printed by the panel that performed the edit, and that panel reloads
 * itself — an announcement there would tell the actor about its own write, which is exactly the
 * "initiator does not subscribe to its own announcement" rule this module keeps.
 */
export const DATASET_MUTATIONS = [
  "restore",
  "publish_settled",
  "version_rollback",
  "document_uploaded",
  "document_removed",
  "policy_updated",
] as const;

export type DatasetMutation = (typeof DATASET_MUTATIONS)[number];

const INVALIDATED: Record<DatasetMutation, readonly DatasetFact[]> = {
  restore: ["sources", "publication"],
  publish_settled: ["publication"],
  version_rollback: ["publication"],
  document_uploaded: ["sources"],
  document_removed: ["sources", "publication"],
  policy_updated: ["publication"],
};

/** Which facts a mutation invalidates. Unknown mutations invalidate nothing, and say so. */
export const factsForMutation = (mutation: DatasetMutation): DatasetFact[] => {
  const facts = INVALIDATED[mutation];
  return facts ? [...facts] : [];
};

const versions: Record<DatasetFact, number> = { sources: 0, publication: 0 };

type Listener = { facts: readonly DatasetFact[]; notify: () => void };

const listeners = new Set<Listener>();

/**
 * Subscribe to a set of facts. Returns the unsubscribe function; callers that mount in a component
 * must pass it to a cleanup, because a listener that outlives its panel calls `setState` on an
 * unmounted tree and — worse — makes the next test see the previous test's subscription.
 */
export const subscribeDatasetFacts = (facts: readonly DatasetFact[], notify: () => void): (() => void) => {
  const listener: Listener = { facts, notify };
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
};

/**
 * Announce that a mutation happened.
 *
 * The notify walk is deduped per listener: `restore` invalidates two facts, and a panel reading both
 * must be told once. It also returns the number of listeners told, which is what the tests assert
 * against — a mutation that nobody hears is a fact nobody reads, not a success.
 */
export const announceDatasetMutation = (mutation: DatasetMutation): number => {
  const invalidated = factsForMutation(mutation);
  if (invalidated.length === 0) return 0;
  for (const fact of invalidated) versions[fact] += 1;
  let told = 0;
  for (const listener of [...listeners]) {
    if (!listener.facts.some((fact) => invalidated.includes(fact))) continue;
    listener.notify();
    told += 1;
  }
  return told;
};

/** The version of a fact. Exposed so a panel can show *when* it last read a fact, not just what. */
export const datasetFactVersion = (fact: DatasetFact): number => versions[fact];

/**
 * How many live subscriptions exist. Exposed because "the listener is gone" is the half of a
 * subscription a test cannot see: a leaked listener is invisible until the next panel mounts and
 * gets the previous test's callback.
 */
export const datasetFactListenerCount = (): number => listeners.size;

/** Test hook: forget every listener and reset the counters between cases. */
export const resetDatasetFacts = (): void => {
  listeners.clear();
  for (const fact of DATASET_FACTS) versions[fact] = 0;
};

/**
 * Re-run `reload` whenever one of `facts` is invalidated by a mutation on this page.
 *
 * It does **not** run on mount: the panel already has its own mount load, and a hook that loaded too
 * would turn every page open into two requests per panel (and would make the mutation tests pass by
 * accident, because the first call would look like a refresh).
 */
export const useDatasetFacts = (facts: readonly DatasetFact[], reload: () => void): void => {
  const latest = useRef(reload);
  latest.current = reload;
  // The subscription identity follows the fact list's *contents*, not the array's identity: a caller
  // passing `["sources"]` inline re-renders with a new array every time, and keying the effect on the
  // array object would unsubscribe and resubscribe on every render.
  const key = DATASET_FACTS.filter((fact) => facts.includes(fact)).join(",");
  useEffect(() => {
    if (key === "") return;
    const subscribed = key.split(",") as DatasetFact[];
    return subscribeDatasetFacts(subscribed, () => latest.current());
  }, [key]);
};

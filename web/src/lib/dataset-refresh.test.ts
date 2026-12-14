/**
 * Guards for the dataset-page refresh bus (doc/375).
 *
 * Each case below exists because the module could be written the obvious other way and still look
 * correct in the console:
 *
 *  * "a restore invalidates two facts" — a bus keyed by route or by a single "data changed" flag
 *    would pass every panel test and reload every panel on the page. The mapping is the assertion.
 *  * "one announcement, one reload per panel" — a panel reading both facts is the only fixture that
 *    separates the deduped walk from a per-fact walk; with a one-fact subscriber both are identical.
 *  * "a publish settlement does not reload source panels" — needs a mutation that touches one fact
 *    only; the restore case cannot tell an intersection from a union.
 *  * "an unknown fact is not a member" — the closed set is only closed if saying something else is
 *    refused, not absorbed.
 *  * "the hook does not load on mount" — otherwise every page open doubles its requests and the
 *    mutation tests pass for the wrong reason.
 *  * "the subscription is an effect, not a render" — an inline `["sources"]` re-renders the panel
 *    with a new array every time; keying on the array would churn subscriptions on every render.
 *  * "unmount unsubscribes" — a leaked listener calls setState on a dead tree and is the classic
 *    way a mutation test starts passing because of the *previous* test's panel.
 */
import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  DATASET_FACTS,
  DATASET_MUTATIONS,
  announceDatasetMutation,
  datasetFactListenerCount,
  datasetFactVersion,
  factsForMutation,
  resetDatasetFacts,
  subscribeDatasetFacts,
  useDatasetFacts,
} from "./dataset-refresh";

beforeEach(() => {
  resetDatasetFacts();
});

describe("the invalidation table", () => {
  it("says a restore moves sources and publication", () => {
    expect(factsForMutation("restore")).toEqual(["sources", "publication"]);
  });

  it("says settling a publish attempt moves publication only", () => {
    expect(factsForMutation("publish_settled")).toEqual(["publication"]);
  });

  it("says a version rollback moves publication and nothing else", () => {
    // doc/411 M1 / N-02: the rollback swaps which revision is online. The ledger rows a source
    // re-read would print did not change, so saying `sources` here would send panels to re-read
    // rows this write never touched.
    expect(factsForMutation("version_rollback")).toEqual(["publication"]);
  });

  it("says an upload moves the source rows and nothing else", () => {
    // The "nothing else" is the assertion: an upload writes a ledger row, but the draft revision
    // that makes a queue row appear is written later, by the reconciler, after the engine parses.
    // A table that said `publication` here would reload the queue to show the rows it already had.
    expect(factsForMutation("document_uploaded")).toEqual(["sources"]);
  });

  it("says a deletion moves both, for two different reasons", () => {
    expect(factsForMutation("document_removed")).toEqual(["sources", "publication"]);
  });

  it("says an ACL policy edit moves the queue's verdict, not the writer's own rows", () => {
    // The governance panel is the writer *and* the reader of the identity/projection rows, so
    // announcing `sources` there would tell the actor about its own write — the one rule this
    // module keeps. The queue's `acl_integrity` is computed from the same projections.
    expect(factsForMutation("policy_updated")).toEqual(["publication"]);
  });

  it("hands out a copy, so a caller cannot edit the table", () => {
    const facts = factsForMutation("restore");
    facts.push("sources");
    facts.length = 0;
    expect(factsForMutation("restore")).toEqual(["sources", "publication"]);
  });

  it("covers every mutation in the closed set and no other fact", () => {
    for (const mutation of DATASET_MUTATIONS) {
      const facts = factsForMutation(mutation);
      expect(facts.length).toBeGreaterThan(0);
      for (const fact of facts) expect(DATASET_FACTS).toContain(fact);
    }
  });

  it("refuses a mutation it does not know, and tells nobody", () => {
    const listener = vi.fn();
    subscribeDatasetFacts(["sources"], listener);
    // The cast is the point: the runtime sees a string the type system forbids.
    expect(factsForMutation("reindex" as never)).toEqual([]);
    expect(announceDatasetMutation("reindex" as never)).toBe(0);
    expect(listener).not.toHaveBeenCalled();
    expect(datasetFactVersion("sources")).toBe(0);
  });
});

describe("announcing a mutation", () => {
  it("tells the sources readers, and not the publication-only readers", () => {
    const sources = vi.fn();
    const publication = vi.fn();
    subscribeDatasetFacts(["sources"], sources);
    subscribeDatasetFacts(["publication"], publication);

    expect(announceDatasetMutation("publish_settled")).toBe(1);
    expect(sources).not.toHaveBeenCalled();
    expect(publication).toHaveBeenCalledTimes(1);

    expect(announceDatasetMutation("restore")).toBe(2);
    expect(sources).toHaveBeenCalledTimes(1);
    expect(publication).toHaveBeenCalledTimes(2);
  });

  it("tells a two-fact reader once, not twice", () => {
    const both = vi.fn();
    subscribeDatasetFacts(["sources", "publication"], both);

    announceDatasetMutation("restore");

    expect(both).toHaveBeenCalledTimes(1);
  });

  it("counts the listeners told, not the facts touched", () => {
    subscribeDatasetFacts(["sources"], vi.fn());
    subscribeDatasetFacts(["sources", "publication"], vi.fn());
    subscribeDatasetFacts(["publication"], vi.fn());

    // Three listeners, two facts: the return value is the audience size.
    expect(announceDatasetMutation("restore")).toBe(3);
  });

  it("bumps the version of each invalidated fact once per announcement", () => {
    announceDatasetMutation("restore");
    expect(datasetFactVersion("sources")).toBe(1);
    expect(datasetFactVersion("publication")).toBe(1);

    announceDatasetMutation("publish_settled");
    expect(datasetFactVersion("sources")).toBe(1);
    expect(datasetFactVersion("publication")).toBe(2);
  });

  it("stops after unsubscribe", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeDatasetFacts(["sources"], listener);
    expect(datasetFactListenerCount()).toBe(1);

    unsubscribe();
    unsubscribe();

    expect(datasetFactListenerCount()).toBe(0);
    expect(announceDatasetMutation("restore")).toBe(0);
    expect(listener).not.toHaveBeenCalled();
  });
});

describe("the hook", () => {
  it("does not run on mount", () => {
    const reload = vi.fn();
    renderHook(() => useDatasetFacts(["sources"], reload));
    expect(reload).not.toHaveBeenCalled();
    expect(datasetFactListenerCount()).toBe(1);
  });

  it("reloads on an announcement that touches one of its facts", () => {
    const reload = vi.fn();
    renderHook(() => useDatasetFacts(["publication"], reload));

    act(() => {
      announceDatasetMutation("restore");
    });
    expect(reload).toHaveBeenCalledTimes(1);

    act(() => {
      announceDatasetMutation("publish_settled");
    });
    expect(reload).toHaveBeenCalledTimes(2);
  });

  it("reloads once when two of its facts change together", () => {
    const reload = vi.fn();
    renderHook(() => useDatasetFacts(["sources", "publication"], reload));

    act(() => {
      announceDatasetMutation("restore");
    });

    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("keeps one subscription across re-renders with an inline fact list", () => {
    const reload = vi.fn();
    const { rerender } = renderHook(() => useDatasetFacts(["sources"], reload));
    rerender();
    rerender();

    expect(datasetFactListenerCount()).toBe(1);

    act(() => {
      announceDatasetMutation("restore");
    });
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("calls the newest reload, not the one captured at mount", () => {
    const first = vi.fn();
    const second = vi.fn();
    const { rerender } = renderHook(({ reload }) => useDatasetFacts(["sources"], reload), {
      initialProps: { reload: first },
    });
    rerender({ reload: second });

    act(() => {
      announceDatasetMutation("restore");
    });

    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledTimes(1);
  });

  it("unsubscribes on unmount", () => {
    const reload = vi.fn();
    const { unmount } = renderHook(() => useDatasetFacts(["sources"], reload));

    unmount();

    expect(datasetFactListenerCount()).toBe(0);
    expect(announceDatasetMutation("restore")).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });

  it("subscribes to nothing when it reads no known fact", () => {
    const reload = vi.fn();
    renderHook(() => useDatasetFacts(["nonsense" as never], reload));

    expect(datasetFactListenerCount()).toBe(0);
    expect(announceDatasetMutation("restore")).toBe(0);
    expect(reload).not.toHaveBeenCalled();
  });
});

/**
 * doc/383 — the timer and its three stopping rules.
 *
 * Every case here is about a number of requests, not about a rendering: a poller has no visible
 * output, so "it works" and "it fires every 5 seconds forever" look the same on screen. The tests
 * therefore assert call counts against the clock, and each one is named after the mistake it
 * refuses (stacking reads, polling an idle queue, polling a hidden tab, never stopping).
 */
import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  POLL_IDLE_LIMIT_TICKS,
  POLL_INTERVAL_MS,
  nextPollMode,
  usePollWhileMoving,
  useVisibleReload,
} from "./page-freshness";

/** jsdom's `visibilityState` is read-only, so the tests own it through a getter. */
function setVisibility(state: "visible" | "hidden") {
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
  document.dispatchEvent(new Event("visibilitychange"));
}

describe("the poll decision", () => {
  it("does not poll a queue where nothing can move by itself", () => {
    expect(nextPollMode({ inFlight: false, hidden: false, idleTicks: 0 })).toBe("still");
  });

  it("stops polling a hidden tab, and that outranks a stalled queue", () => {
    expect(nextPollMode({ inFlight: true, hidden: true, idleTicks: 0 })).toBe("hidden");
    // Even when the idle budget is spent: a window nobody observed is not evidence that the stage
    // stalled, so the tab answer wins and the budget restarts on return.
    expect(nextPollMode({ inFlight: true, hidden: true, idleTicks: 10_000 })).toBe("hidden");
  });

  it("stops after the idle budget instead of polling a stalled stage forever", () => {
    expect(nextPollMode({ inFlight: true, hidden: false, idleTicks: POLL_IDLE_LIMIT_TICKS - 1 })).toBe(
      "watching",
    );
    expect(nextPollMode({ inFlight: true, hidden: false, idleTicks: POLL_IDLE_LIMIT_TICKS })).toBe(
      "stopped",
    );
  });

  it("lets a caller narrow the budget, which is how the hook's own tests stay fast", () => {
    expect(nextPollMode({ inFlight: true, hidden: false, idleTicks: 2, idleLimit: 3 })).toBe("watching");
    expect(nextPollMode({ inFlight: true, hidden: false, idleTicks: 3, idleLimit: 3 })).toBe("stopped");
  });
});

/**
 * `act` + one interval per turn, repeated: the hook re-arms its timer only after the read it awaited
 * has been committed, so a single `advanceTimersByTimeAsync(3 * POLL_INTERVAL_MS)` would report one
 * call and look like the chain is broken. The loop is the test's way of saying "three reads".
 */
async function advanceTicks(times: number) {
  for (let index = 0; index < times; index += 1) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
  }
}

describe("usePollWhileMoving", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("sends nothing when nothing is in flight", async () => {
    const onTick = vi.fn();
    const { result } = renderHook(() =>
      usePollWhileMoving({ inFlight: false, fingerprint: "a", onTick }),
    );

    await advanceTicks(10);

    expect(onTick).not.toHaveBeenCalled();
    expect(result.current.mode).toBe("still");
    expect(result.current.ticks).toBe(0);
  });

  it("re-reads once per interval while a row is moving", async () => {
    const onTick = vi.fn();
    const { result } = renderHook(() =>
      usePollWhileMoving({ inFlight: true, fingerprint: "a", onTick }),
    );

    await advanceTicks(3);

    // Three intervals, three reads — not four (the mount read belongs to the panel, not the timer).
    expect(onTick).toHaveBeenCalledTimes(3);
    expect(result.current.mode).toBe("watching");
    expect(result.current.ticks).toBe(3);
  });

  it("stops itself after an unchanged queue, and says so", async () => {
    const onTick = vi.fn();
    const { result } = renderHook(() =>
      usePollWhileMoving({ inFlight: true, fingerprint: "same", onTick, idleLimit: 3 }),
    );

    await advanceTicks(10);

    // The budget is the bound on a stalled stage: ten intervals pass, three requests were sent.
    expect(onTick).toHaveBeenCalledTimes(3);
    expect(result.current.mode).toBe("stopped");
    expect(result.current.idleTicks).toBe(3);
  });

  it("keeps polling when the rows are actually changing", async () => {
    const onTick = vi.fn();
    const { result, rerender } = renderHook(
      ({ fingerprint }) => usePollWhileMoving({ inFlight: true, fingerprint, onTick, idleLimit: 3 }),
      { initialProps: { fingerprint: "staged" } },
    );

    // A read that changed the stage is progress, so the idle counter restarts. Without this, a
    // parse that reports `parsing → parsed → verifying` would be abandoned mid-flight.
    for (const fingerprint of ["parsing", "parsed", "verifying", "verified"]) {
      await advanceTicks(1);
      rerender({ fingerprint });
    }

    expect(onTick).toHaveBeenCalledTimes(4);
    expect(result.current.mode).toBe("watching");
  });

  it("never has two reads in flight at once", async () => {
    let resolveTick: (() => void) | null = null;
    const onTick = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveTick = resolve;
        }),
    );
    renderHook(() => usePollWhileMoving({ inFlight: true, fingerprint: "a", onTick }));

    await advanceTicks(3);
    // The first read has not answered yet, so no second one may start: two overlapping reads let
    // the older answer land last, and the panel would show a queue from before the change.
    expect(onTick).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveTick?.();
      await Promise.resolve();
    });
    await advanceTicks(1);
    expect(onTick).toHaveBeenCalledTimes(2);
  });

  it("pauses while the tab is hidden and resumes when it is looked at again", async () => {
    const onTick = vi.fn();
    const { result } = renderHook(() =>
      usePollWhileMoving({ inFlight: true, fingerprint: "a", onTick }),
    );

    await act(async () => {
      setVisibility("hidden");
    });
    await advanceTicks(5);
    expect(onTick).not.toHaveBeenCalled();
    expect(result.current.mode).toBe("hidden");

    await act(async () => {
      setVisibility("visible");
    });
    await advanceTicks(1);
    expect(onTick).toHaveBeenCalledTimes(1);
    expect(result.current.mode).toBe("watching");
  });

  it("restarts the idle budget when the operator comes back instead of resuming stopped", async () => {
    const onTick = vi.fn();
    const { result } = renderHook(() =>
      usePollWhileMoving({ inFlight: true, fingerprint: "same", onTick, idleLimit: 3 }),
    );

    await advanceTicks(3);
    expect(result.current.mode).toBe("stopped");

    await act(async () => {
      setVisibility("hidden");
    });
    await act(async () => {
      setVisibility("visible");
    });
    // Back from another tab: the page looks again rather than staying silent forever, and the reads
    // it may now spend are bounded by the same budget.
    expect(result.current.idleTicks).toBe(0);
    expect(result.current.mode).toBe("watching");
    await advanceTicks(4);
    expect(onTick).toHaveBeenCalledTimes(6);
    expect(result.current.mode).toBe("stopped");
  });

  it("takes its timer with it when the panel unmounts", async () => {
    const onTick = vi.fn();
    const { unmount } = renderHook(() => usePollWhileMoving({ inFlight: true, fingerprint: "a", onTick }));

    unmount();
    await advanceTicks(5);

    // A leaked timer keeps reading a component that no longer exists — and in a test suite it makes
    // the *next* case see reads it did not cause.
    expect(onTick).not.toHaveBeenCalled();
  });
});

describe("useVisibleReload", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("does not read on mount", () => {
    const reload = vi.fn();
    renderHook(() => useVisibleReload(reload));
    // The card already loads on mount; a second read here would be a duplicate request on every
    // page open, which is exactly how a "freshness" feature becomes a performance bug.
    expect(reload).not.toHaveBeenCalled();
  });

  it("reads once when the operator comes back to the tab", async () => {
    const reload = vi.fn();
    renderHook(() => useVisibleReload(reload));

    await act(async () => {
      setVisibility("hidden");
    });
    expect(reload).not.toHaveBeenCalled();
    await act(async () => {
      setVisibility("visible");
    });

    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("stays quiet when the tab was never hidden", async () => {
    const reload = vi.fn();
    renderHook(() => useVisibleReload(reload));

    // A `visibilitychange` fired while still visible (some browsers do it on window focus) is not
    // a return, and re-reading on every focus event would be a request per alt-tab.
    await act(async () => {
      setVisibility("visible");
    });

    expect(reload).not.toHaveBeenCalled();
  });
});

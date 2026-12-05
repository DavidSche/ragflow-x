/**
 * Page freshness for reads that have to keep up with work happening elsewhere (doc/383).
 *
 * `dataset-refresh.ts` answers "somebody on this page wrote something" — an announcement, in
 * memory, fired by the panel that did it. It cannot answer this module's question, and the reason
 * is not a missing subscription: **the work is happening in another process**. A revision goes
 * `staged → parsing → parsed → …` in the engine and its projection is written by a reconciler, so
 * no call this page makes returns from it and no announcement can be raised. A panel that shows
 * that progress has exactly two honest options: keep re-reading on a timer, or say it is not
 * current. This module makes the first one bounded.
 *
 * Four rules, and three of them are about *stopping* — a timer that only knows how to start is a
 * request loop with a friendly name:
 *
 *  1. **Poll only while something can move by itself.** The row says so
 *     (`queueRowsMovingByThemselves`, a reading computed by the backend). "Nothing in flight" is a
 *     reason to stop, not a reason to poll slower: an idle queue is answered once, by the read that
 *     showed it was idle.
 *  2. **Poll only while somebody is looking.** A hidden tab stops the timer, and coming back both
 *     re-reads once immediately and restarts the idle budget (a window nobody observed is not
 *     evidence that nothing is happening). The one-shot re-read is also what the pure-read cards
 *     (timeline, citation impact) get from `useVisibleReload`: their staleness is repaired on the
 *     transition instead of by asking every few seconds while nobody is there.
 *  3. **Stop when nothing has changed for a while.** A stage can stall (an engine that never
 *     answers, a worker that died), and then "in flight" is true forever. After `idleLimit` reads
 *     with an identical fingerprint the panel stops and says so; a manual reload, or any change,
 *     starts it again. The point is that the number of requests a stuck queue can cause is bounded
 *     by the page, not by how long someone leaves it open.
 *  4. **Never fight the reader.** A poll only *adds information*: a row that left the queue is kept
 *     on screen (marked as no longer queued) instead of being deleted under the pointer, because
 *     the row may be the one whose decision form the operator is typing into. That rule lives in
 *     the panel; the module exposes the fingerprint that makes "changed" decidable.
 *
 * Deliberately not here: adaptive intervals, exponential backoff, SSE. Backoff would need a
 * distribution nobody measured, and SSE needs a server that pushes — both are the sort of thing
 * that looks like an improvement while making the failure mode ("the number is old and says
 * nothing") harder to see.
 */
import { useEffect, useRef, useState } from "react";

/** How often a page with work in flight re-reads. One list request; the queue is bounded by the dataset. */
export const POLL_INTERVAL_MS = 5000;

/**
 * How many unchanged reads before the timer gives up. 60 × 5 s = five minutes: long enough for a
 * large PDF to finish parsing (the reason the timer exists), short enough that a queue stalled on a
 * dead worker stops costing requests within the same cup of coffee.
 */
export const POLL_IDLE_LIMIT_TICKS = 60;

export type PollMode =
  /** Nothing on screen can change without a person: the timer is not running. */
  | "still"
  /** A row is moving, and the page will re-read it. */
  | "watching"
  /** A row is moving, but the tab is hidden: the timer is off until the page is looked at again. */
  | "hidden"
  /** Rows are still moving, but nothing has changed for `POLL_IDLE_LIMIT_TICKS` reads. */
  | "stopped";

export type PollSnapshot = {
  mode: PollMode;
  /** Reads performed by the timer (not the mount read, not a manual reload). */
  ticks: number;
  /** Consecutive reads with an identical fingerprint. */
  idleTicks: number;
};

/**
 * The pure decision behind the timer. Exported because a `setTimeout` chain is hard to assert on and
 * this function is where the four rules actually live.
 */
export const nextPollMode = (input: {
  inFlight: boolean;
  hidden: boolean;
  idleTicks: number;
  idleLimit?: number;
}): PollMode => {
  // Order is the policy: "nothing can move" > "nobody is looking" > "it stopped moving". A hidden tab
  // that has also blown its budget reports `hidden`, because the budget is a judgement about an
  // observation window and, while nobody watches, there is no window to judge.
  if (!input.inFlight) return "still";
  if (input.hidden) return "hidden";
  if (input.idleTicks >= (input.idleLimit ?? POLL_IDLE_LIMIT_TICKS)) return "stopped";
  return "watching";
};

/** `hidden` is a browser fact; tests drive it through `visibilitychange`. */
const useDocumentHidden = (): boolean => {
  const [hidden, setHidden] = useState<boolean>(
    () => typeof document !== "undefined" && document.visibilityState === "hidden",
  );
  useEffect(() => {
    if (typeof document === "undefined") return;
    const read = () => setHidden(document.visibilityState === "hidden");
    read();
    document.addEventListener("visibilitychange", read);
    return () => document.removeEventListener("visibilitychange", read);
  }, []);
  return hidden;
};

/**
 * Re-read once whenever the tab becomes visible again.
 *
 * This is the whole of the "cross-page freshness" the pure-read cards get (doc/375 §7(5)): they have
 * no timer because nothing they show moves by itself — but a document's revision list *does* move
 * while the operator is on another tab (a publish elsewhere, a re-parse). Repairing that on the
 * transition costs one request per return and none while the tab sits in the background.
 *
 * Not on mount: the card has its own mount load, and a hook that loaded too would double it.
 */
export const useVisibleReload = (reload: () => void): void => {
  const latest = useRef(reload);
  latest.current = reload;
  const hidden = useDocumentHidden();
  const wasHidden = useRef(hidden);
  useEffect(() => {
    const becameVisible = wasHidden.current && !hidden;
    wasHidden.current = hidden;
    if (becameVisible) latest.current();
  }, [hidden]);
};

/**
 * Re-read `onTick` while `inFlight`, bounded by rules 1–3.
 *
 * The chain is `setTimeout`-based and waits for `onTick` before scheduling the next read, so a slow
 * request cannot stack: two reads in flight at once would show the older one's answer if it landed
 * second, which is the one failure this hook must not have.
 */
export const usePollWhileMoving = (options: {
  inFlight: boolean;
  /** Changes whenever the rows changed. An unchanged fingerprint counts as an idle read. */
  fingerprint: string;
  onTick: () => void | Promise<void>;
  intervalMs?: number;
  idleLimit?: number;
}): PollSnapshot => {
  const { inFlight, fingerprint, onTick, intervalMs = POLL_INTERVAL_MS, idleLimit = POLL_IDLE_LIMIT_TICKS } = options;
  const latestTick = useRef(onTick);
  latestTick.current = onTick;
  const hidden = useDocumentHidden();
  const [snapshot, setSnapshot] = useState<PollSnapshot>({ mode: "still", ticks: 0, idleTicks: 0 });
  // The fingerprint the *last completed read* produced. A read that changes it is progress, so the
  // idle counter goes back to zero — otherwise a long parse that reports a new stage every read
  // would still be abandoned after the limit.
  const lastFingerprint = useRef(fingerprint);

  useEffect(() => {
    if (lastFingerprint.current === fingerprint) return;
    lastFingerprint.current = fingerprint;
    setSnapshot((previous) => ({ ...previous, idleTicks: 0 }));
  }, [fingerprint]);

  // Coming back to the tab is a new observation window: the idle budget was spent while nobody was
  // watching, so carrying it forward would leave a page that resumes as `stopped` and never says
  // anything again — the exact failure this module exists to prevent, in the other direction.
  const wasHidden = useRef(hidden);
  useEffect(() => {
    const returned = wasHidden.current && !hidden;
    wasHidden.current = hidden;
    if (returned) setSnapshot((previous) => (previous.idleTicks === 0 ? previous : { ...previous, idleTicks: 0 }));
  }, [hidden]);

  const mode = nextPollMode({ inFlight, hidden, idleTicks: snapshot.idleTicks, idleLimit });

  useEffect(() => {
    if (mode !== "watching") {
      setSnapshot((previous) => (previous.mode === mode ? previous : { ...previous, mode }));
      return;
    }
    setSnapshot((previous) => (previous.mode === "watching" ? previous : { ...previous, mode: "watching" }));
    let cancelled = false;
    const timer = setTimeout(async () => {
      if (cancelled) return;
      await latestTick.current();
      if (cancelled) return;
      setSnapshot((previous) => ({
        mode: previous.mode,
        ticks: previous.ticks + 1,
        idleTicks: previous.idleTicks + 1,
      }));
    }, intervalMs);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
    // `snapshot.ticks` is a dependency on purpose: it re-arms the timer after each read, which is
    // what makes the chain sequential instead of an interval that can overlap with itself.
  }, [intervalMs, mode, snapshot.ticks]);

  return { ...snapshot, mode };
};

import { useCallback, useEffect, useRef, useState } from "react";

/**
 * Roving row focus for the table list (doc/410 §9.6: a fifty-row table has to be
 * walkable from the keyboard, not just tabbable).
 *
 * The whole list is one Tab stop. Inside it the arrow keys move a "row cursor"
 * — exactly one row is at `tabIndex=0`, the rest at `-1` — and the row itself
 * answers Space (select) and Enter (open the editor). So a fifty-row list costs
 * one Tab to enter, fifty presses to read, and two to change something, instead
 * of a hundred-odd Tabs through every checkbox and button.
 *
 * Kept as a hook over row *keys* rather than indices so a filtered list keeps the
 * cursor on the same row it was on, and the arithmetic lives in `nextRowIndex`
 * so it can be tested without a DOM.
 */
export type RowMoveKey = "ArrowUp" | "ArrowDown" | "Home" | "End";

export function isRowMoveKey(key: string): key is RowMoveKey {
  return key === "ArrowUp" || key === "ArrowDown" || key === "Home" || key === "End";
}

/** Where the cursor lands. Clamped, and `0` for an empty list. */
export function nextRowIndex(current: number, count: number, key: RowMoveKey): number {
  if (count <= 0) return 0;
  const at = Math.min(Math.max(current, 0), count - 1);
  switch (key) {
    case "Home":
      return 0;
    case "End":
      return count - 1;
    case "ArrowUp":
      return Math.max(0, at - 1);
    default:
      return Math.min(count - 1, at + 1);
  }
}

function clampIndex(index: number, count: number): number {
  if (count <= 0) return 0;
  return Math.min(Math.max(index, 0), count - 1);
}

export interface RovingRows {
  /** Index of the row that owns the list's single Tab stop. */
  activeIndex: number;
  /** Callback ref for one row, keyed by the row's identity. */
  registerRow: (key: string) => (node: HTMLElement | null) => void;
  /** Move the cursor for `key` and put DOM focus on the row it lands on. */
  navigate: (from: number, key: RowMoveKey) => void;
  /** Put the cursor on `index` (row focused by Tab or by a click). */
  setActiveIndex: (index: number) => void;
}

export function useRovingRows(keys: string[]): RovingRows {
  const [active, setActive] = useState(0);
  const nodes = useRef(new Map<string, HTMLElement>());
  const count = keys.length;

  // A filter that shortens the list must not leave the Tab stop past the end.
  useEffect(() => {
    setActive((prev) => clampIndex(prev, count));
  }, [count]);

  const registerRow = useCallback(
    (key: string) => (node: HTMLElement | null) => {
      if (node) nodes.current.set(key, node);
      else nodes.current.delete(key);
    },
    [],
  );

  const navigate = useCallback(
    (from: number, key: RowMoveKey) => {
      const next = nextRowIndex(from, count, key);
      setActive(next);
      const target = keys[next];
      // Rows are ordinary `<tr>` elements: focus() works on a tabIndex=-1 node,
      // and the browser scrolls the list container so the cursor stays visible.
      if (target) nodes.current.get(target)?.focus();
    },
    [count, keys],
  );

  return {
    activeIndex: clampIndex(active, count),
    registerRow,
    navigate,
    setActiveIndex: (index: number) => setActive(clampIndex(index, count)),
  };
}

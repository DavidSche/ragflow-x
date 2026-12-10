import { describe, expect, it } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { isRowMoveKey, nextRowIndex, useRovingRows } from "./useRovingRows";

describe("nextRowIndex", () => {
  it("moves one row per arrow key and stops at both ends", () => {
    expect(nextRowIndex(3, 50, "ArrowDown")).toBe(4);
    expect(nextRowIndex(3, 50, "ArrowUp")).toBe(2);
    expect(nextRowIndex(0, 50, "ArrowUp")).toBe(0);
    expect(nextRowIndex(49, 50, "ArrowDown")).toBe(49);
  });

  it("jumps to the first and last row", () => {
    expect(nextRowIndex(20, 50, "Home")).toBe(0);
    expect(nextRowIndex(20, 50, "End")).toBe(49);
  });

  it("answers zero for an empty list and clamps a stale cursor", () => {
    expect(nextRowIndex(5, 0, "ArrowDown")).toBe(0);
    expect(nextRowIndex(5, 0, "End")).toBe(0);
    // The cursor was left past the end by a filter that just ran.
    expect(nextRowIndex(9, 3, "ArrowDown")).toBe(2);
    expect(nextRowIndex(9, 3, "ArrowUp")).toBe(1);
  });

  it("only claims the four arrow-shaped keys", () => {
    for (const key of ["ArrowUp", "ArrowDown", "Home", "End"]) expect(isRowMoveKey(key)).toBe(true);
    for (const key of [" ", "Enter", "Escape", "Tab", "PageDown"]) expect(isRowMoveKey(key)).toBe(false);
  });
});

describe("useRovingRows", () => {
  const keys = ["a", "b", "c"];

  it("keeps the cursor inside a list that shrank under it", () => {
    const { result, rerender } = renderHook(({ rows }: { rows: string[] }) => useRovingRows(rows), {
      initialProps: { rows: keys },
    });
    act(() => result.current.navigate(0, "End"));
    expect(result.current.activeIndex).toBe(2);

    rerender({ rows: ["a"] });
    expect(result.current.activeIndex).toBe(0);
  });

  it("is 0 when there is nothing to point at", () => {
    const { result } = renderHook(() => useRovingRows([]));
    expect(result.current.activeIndex).toBe(0);
    expect(() => act(() => result.current.navigate(0, "ArrowDown"))).not.toThrow();
  });
});

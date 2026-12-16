// The geometry a `StackedTable` is judged by, read in a real browser.
//
// jsdom has no layout, so the component's unit tests can only prove that a label and
// its header come from one `t()` call. Whether a 12-column table still has to be
// dragged sideways on a 390px phone is a fact about boxes, and only Chromium knows it.
//
// Two specs measure the same thing (doc/399 §8.1 for `/usage`, doc/419 row 10/23 for
// the knowledge and logical-document tables), so the reading lives here once: a second
// copy would drift, and the two would stop meaning the same PASS.
import type { Page } from "@playwright/test";

export interface StackedMeasurement {
  /** Whether the table rendered at all — an empty card measures as happily as a stack. */
  found: boolean;
  rowCount: number;
  /** `block` below `md`; `table-row` from `md` up (the desktop control reads this). */
  rowDisplay: string;
  rowWidth: number;
  tableScrollWidth: number;
  containerClientWidth: number;
  /** Visible per-cell labels on the first row, in the component's order. */
  labels: string[];
  /** Visible `thead th` texts — must be empty on a phone, non-empty on a desktop. */
  headers: string[];
  pageScrollWidth: number;
  innerWidth: number;
}

export async function measureStacked(page: Page, testId: string): Promise<StackedMeasurement> {
  return page.evaluate((id) => {
    const table = document.querySelector<HTMLElement>(
      `table:has([data-testid="${id}-mobile-label"])`,
    );
    const container = table?.parentElement ?? null;
    const rows = Array.from(table?.querySelectorAll<HTMLElement>("tbody tr") ?? []);
    const first = rows[0] ?? null;
    // A header counts as gone when it has no box: `StackedTable` hides the whole
    // `<thead>`, so the `th` itself still computes `display: table-cell`.
    const visible = (el: Element) => el.getBoundingClientRect().width > 0;
    const labels = first
      ? Array.from(first.querySelectorAll<HTMLElement>(`[data-testid="${id}-mobile-label"]`))
          .filter((span) => span.getBoundingClientRect().width > 0)
          .map((span) => (span.textContent ?? "").trim())
          .filter(Boolean)
      : [];
    const headers = Array.from(table?.querySelectorAll<HTMLElement>("thead th") ?? [])
      .filter(visible)
      .map((th) => (th.textContent ?? "").trim())
      .filter(Boolean);
    return {
      found: Boolean(table),
      rowCount: rows.length,
      rowDisplay: first ? getComputedStyle(first).display : "",
      rowWidth: first?.getBoundingClientRect().width ?? 0,
      tableScrollWidth: table?.scrollWidth ?? 0,
      containerClientWidth: container?.clientWidth ?? 0,
      labels,
      headers,
      pageScrollWidth: document.scrollingElement?.scrollWidth ?? 0,
      innerWidth: window.innerWidth,
    };
  }, testId);
}

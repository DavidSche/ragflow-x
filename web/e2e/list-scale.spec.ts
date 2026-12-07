/**
 * doc/403 §4 — "measure before claiming speed", plus the premise check that comes first.
 *
 * The plan says the 151 conversation list has "a few hundred rows" and suspects the card
 * layout (doc/401) makes it the first place that needs virtualisation. Two numbers decide
 * that, and neither exists yet:
 *
 *   - how many rows are actually in the DOM at rest. The list is paged at 20
 *     (`use-context-list.ts: CONTEXT_PAGE_LIMIT`) and "加载更多" *appends*, so the real
 *     risk is not the first page — it is a reader who keeps pressing it;
 *   - what it costs to get to N rows: the sum of the append gestures, the longest
 *     single main-thread task, and the DOM size at the end.
 *
 * This spec is a measurement, not a gate: it never fails on a number, it prints one table
 * line per reading. It is off by default so a release run does not pay for it:
 *
 *   MEASURE_LIST_SCALE=1 npx playwright test e2e/list-scale.spec.ts --project=chromium --project=mobile-chrome --workers=1
 *
 * Rows are stubbed (20 per page, like the real endpoint) because what is being measured is
 * the *client*: fetch latency would answer a question nobody asked.
 */
import { expect, test, type Page } from "@playwright/test";

import { mockBackend, json } from "./support/backend-mock";
import { openTargetPanel } from "./support/target-panel";

const ENABLED = !!process.env.MEASURE_LIST_SCALE;
const SIZES = [100, 500, 2000];
const PAGE_SIZE = 20;

function sessions(count: number) {
  return Array.from({ length: count }, (_, index) => ({
    id: `session-${index}`,
    name: `会话 ${index} · 合同复审与条款比对`,
    updated_at: new Date(Date.UTC(2026, 11, 7, 12, 0, 0) - index * 3_600_000).toISOString(),
  }));
}

async function stubSessions(page: Page, count: number) {
  const all = sessions(count);
  await page.route("**/api/v1/chats/chat-1/sessions**", async (route) => {
    const url = new URL(route.request().url());
    const pageNo = Number(url.searchParams.get("page") ?? 1);
    const size = Number(url.searchParams.get("page_size") ?? PAGE_SIZE);
    const slice = all.slice((pageNo - 1) * size, pageNo * size);
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: json({ items: slice, total: all.length }),
    });
  });
}

/** Count main-thread tasks longer than 50ms, from now on. */
async function watchLongTasks(page: Page) {
  await page.evaluate(() => {
    const w = window as unknown as { __longTasks: number[] };
    w.__longTasks = [];
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) w.__longTasks.push(Math.round(entry.duration));
    }).observe({ type: "longtask", buffered: false });
  });
}

async function readings(page: Page) {
  return page.evaluate(() => {
    const w = window as unknown as { __longTasks: number[] };
    return {
      nodes: document.getElementsByTagName("*").length,
      longTasks: w.__longTasks ?? [],
    };
  });
}

async function scrollToBottomMs(page: Page) {
  return page.evaluate(async () => {
    const scrollables = [...document.querySelectorAll<HTMLElement>("div")].filter(
      (el) => /auto|scroll/.test(getComputedStyle(el).overflowY) && el.scrollHeight > el.clientHeight + 40,
    );
    // the tallest one: the panel that actually holds the rows, not a nested line clamp
    const scroller = scrollables.sort((a, b) => b.scrollHeight - b.clientHeight - (a.scrollHeight - a.clientHeight))[0];
    if (!scroller) return -1;
    const start = performance.now();
    scroller.scrollTop = scroller.scrollHeight;
    await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    return Math.round(performance.now() - start);
  });
}

test.describe("list scale", () => {
  test.skip(!ENABLED, "measurement, not a gate — set MEASURE_LIST_SCALE=1 to run");
  test.describe.configure({ mode: "serial" });
  // 2000 rows means 99 appends; the reading is a table, so the wall clock is allowed to be long.
  test.setTimeout(240_000);

  for (const size of SIZES) {
    test(`${size} rows`, async ({ page }) => {
      const viewport = test.info().project.name;
      await mockBackend(page);
      await stubSessions(page, size);
      await page.goto("/#/conversation-center?kind=chat");
      await page.getByText("Contract Assistant").first().waitFor();
      await openTargetPanel(page);

      const loadMore = page.getByRole("button", { name: "加载更多" });
      await loadMore.waitFor();
      const rows = page.getByRole("button", { name: /^会话 \d/ });
      const firstPaint = await readings(page);
      await watchLongTasks(page);

      const started = Date.now();
      let clicks = 0;
      let shown = await rows.count();
      // Appends until the seed is fully on screen. The stopping rule is the row count, not
      // a click budget: the last real page also has a cursor (it is full), so one more click
      // would fetch an empty page and look like "stuck".
      while (shown < size && (await loadMore.count()) > 0) {
        await loadMore.click();
        try {
          await expect.poll(async () => rows.count(), { timeout: 60_000 }).toBeGreaterThan(shown);
        } catch (error) {
          console.log(`LISTSCALE-STUCK shown=${shown} after=${await rows.count()} more=${await loadMore.count()}`);
          throw error;
        }
        shown = await rows.count();
        clicks += 1;
      }
      const appendMs = Date.now() - started;
      const after = await readings(page);
      const scrollMs = await scrollToBottomMs(page);

      const over50 = after.longTasks.filter((ms) => ms > 50);
      console.log(
        [
          "LISTSCALE",
          `project=${viewport}`,
          `seed=${size}`,
          `rendered=${shown}`,
          `first_page_nodes=${firstPaint.nodes}`,
          `dom_nodes=${after.nodes}`,
          `append_total_ms=${appendMs}`,
          `appends=${clicks}`,
          `long_tasks=${over50.length}`,
          `longest_task_ms=${over50.length ? Math.max(...over50) : 0}`,
          `scroll_to_bottom_ms=${scrollMs}`,
        ].join(" "),
      );
    });
  }
});

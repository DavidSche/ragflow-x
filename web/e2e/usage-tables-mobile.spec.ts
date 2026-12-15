import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";

// doc/399 §8.1（G11）在真浏览器里的那一半。
//
// `UsageDetailTable.test.tsx` 与 `OperationalAttribution.test.tsx` 用 jsdom 断言的是
// 「标签与表头取自同一次 `t()`」；jsdom 没有布局，所以它们证不了那个真正的问题：
// 一张 12 列的归因表在 390px 上是不是还得横着拖。这里读的是几何——容器的
// `scrollWidth`、每行有没有变成块、标签有没有真的占着位置。
//
// 两个面板都在 `/usage` 上，数据来自 `/usage/details` 与 `/usage/attribution`，
// 由 `mockBackend` 的选项注入：没有这两条路由时两张表都是空卡片，一个空表当然
// 不会横向溢出，于是「跑过」和「没测」长得一模一样。
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const DETAIL_ROWS = [
  {
    created_at: "2026-12-15T02:10:00Z",
    request_id: "req-0123456789abcdef",
    chat_id: "chat-0123456789abcdef",
    model: "Qwen3.8-27B",
    scenario: "chat",
    tokens_in: 1234,
    tokens_out: 567,
    estimated_cost: 0.0123,
  },
];

const ATTRIBUTION_ROWS = [
  {
    tenant_id: "tenant-1",
    project_id: "project-0123456789abcdef",
    assistant_id: "assistant-0123456789abcdef",
    assistant_release_id: "release-0123456789abcdef",
    scenario: "chat",
    requests: 42,
    failed: 1,
    no_answer: 2,
    tokens_in: 1234,
    tokens_out: 567,
    estimated_cost: 0.0123,
    avg_latency_ms: 812,
    quota_consumed_tokens: 1801,
  },
];

/** What a stacked row must look like: block per record, labels with a box. */
async function measureStacked(page: Page, testId: string) {
  return page.evaluate((id) => {
    const table = document.querySelector<HTMLElement>(`table:has([data-testid="${id}-mobile-label"])`);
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

const CASES = [
  { id: "usage-detail", name: "the per-request usage table" },
  { id: "usage-attribution", name: "the 12-column attribution table" },
];

for (const scenario of CASES) {
  test(`${scenario.name} stacks its cells on a phone instead of dragging sideways`, async ({
    page,
  }) => {
    test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
    await mockBackend(page, { usageDetails: DETAIL_ROWS, usageAttribution: ATTRIBUTION_ROWS });
    await page.goto("/#/usage");
    const table = page.locator(`table:has([data-testid="${scenario.id}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });

    const measured = await measureStacked(page, scenario.id);

    expect(measured.found, "the table did not render at all").toBe(true);
    // One block per record: `display: table-row` below `md` is the drag this is about.
    expect(measured.rowDisplay).toBe("block");
    expect(measured.rowCount).toBeGreaterThan(0);
    // No sideways scroll — neither inside the card nor on the page itself.
    expect(
      measured.tableScrollWidth,
      "the table is still as wide as its content on a phone",
    ).toBeLessThanOrEqual(measured.containerClientWidth + 1);
    expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
    // Every visible header has a label on the card, from the same `t()` call, and
    // the header row itself is gone (a stacked row is not read against column x).
    expect(measured.headers.length).toBe(0);
    expect(measured.labels.length).toBeGreaterThan(1);
  });
}

test("the same tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");
  await mockBackend(page, { usageDetails: DETAIL_ROWS, usageAttribution: ATTRIBUTION_ROWS });
  await page.goto("/#/usage");
  const table = page.locator('table:has([data-testid="usage-attribution-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "usage-attribution");
  expect(measured.rowDisplay).toBe("table-row");
  expect(measured.headers.length).toBeGreaterThan(1);
  // A wide table may scroll inside its own container from `md` up, but it must
  // not be stacked: the desktop reading is the density it was built for.
  expect(measured.labels.length).toBe(0);
});

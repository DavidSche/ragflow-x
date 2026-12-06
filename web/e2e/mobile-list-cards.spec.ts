import { expect, test, type Page } from "@playwright/test";

import { json, mockBackend } from "./support/backend-mock";

// doc/400 后半（doc/399 §8.1）——列表页在手机上是一叠卡片，不是一张要横着拖的表。
//
// `ui/table.tsx` 的容器是 `overflow-x-auto`、单元格是 `whitespace-nowrap`：一个
// 知识库/告警列表在 390px 上右边永远看不到，用户得用两根手指横着拖，而横拖之后
// 整页也跟着偏。这张表读的是**几何**：容器的 `scrollWidth`、卡片的高度、以及
// 「卡片上的标签是不是表头那一组词」——CSS 类名证不了这三件事。
// The skip is per test, not per file: the second case is the desktop control and has
// to run in the `chromium` project, which is where the phone rule must *not* apply.
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const ROWS = [
  {
    id: "alert-1",
    title: "上游模型连续 429，配额按最坏情况估算",
    severity: "error",
    type: "gateway",
    resource: "model-provider",
    resource_id: "p-1",
    detail: "six throttled calls inside one minute",
    status: "open",
    acked_by_name: "operator",
    occurred_at: "2026-12-06T02:10:00Z",
  },
  {
    id: "alert-2",
    title: "解析任务积压",
    severity: "warn",
    type: "task",
    resource: "dataset",
    resource_id: "d-1",
    detail: "queue depth 42",
    status: "read",
    occurred_at: "2026-12-06T01:00:00Z",
  },
  {
    id: "alert-3",
    title: "凭据即将过期",
    severity: "info",
    type: "connector",
    resource: "connector",
    resource_id: "c-1",
    detail: "expires in 3 days",
    status: "open",
    occurred_at: "2026-12-05T22:00:00Z",
  },
];

async function openAlerts(page: Page): Promise<void> {
  await mockBackend(page);
  // Registered last, so it wins over the shared `**/api/v1/**` catch-all.
  await page.route("**/api/v1/alerts**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (route.request().method() === "GET" && path === "/api/v1/alerts") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ items: ROWS, total: ROWS.length }),
      });
      return;
    }
    await route.fulfill({ status: 200, contentType: "application/json", body: json(null) });
  });
  await page.goto("/#/alerts");
  await expect(page.getByText("解析任务积压")).toBeVisible();
}

test("a phone gets one labelled card per record instead of a table it must drag", async ({
  page,
}) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openAlerts(page);

  const measured = await page.evaluate(() => {
    const container = document.querySelector<HTMLElement>('[data-slot="table-container"]');
    const table = document.querySelector<HTMLElement>('[data-slot="table"]');
    const rows = Array.from(document.querySelectorAll<HTMLElement>("tbody tr"));
    const first = rows[0];
    const read = (element: Element) => getComputedStyle(element).display;
    const headers = Array.from(document.querySelectorAll<HTMLElement>("thead th"))
      .filter((th) => read(th) !== "none")
      .map((th) => (th.textContent ?? "").trim())
      .filter(Boolean);
    // `textContent` on purpose is not enough: a cell the page hid still has its
    // label in the DOM. Only the labels with a box are on the card.
    const labels = first
      ? Array.from(first.querySelectorAll<HTMLElement>('[data-testid="data-table-mobile-label"]'))
          .filter((span) => span.getBoundingClientRect().width > 0)
          .map((span) => (span.textContent ?? "").trim())
          .filter(Boolean)
      : [];
    return {
      containerScrollWidth: container?.scrollWidth ?? 0,
      containerClientWidth: container?.clientWidth ?? 0,
      tableScrollWidth: table?.scrollWidth ?? 0,
      rowCount: rows.length,
      rowDisplay: first ? read(first) : "",
      rowWidth: first?.getBoundingClientRect().width ?? 0,
      rowHeight: first?.getBoundingClientRect().height ?? 0,
      headers,
      labels,
      pageScrollWidth: document.scrollingElement?.scrollWidth ?? 0,
      innerWidth: window.innerWidth,
    };
  });

  // The old shape: a table as wide as its content, scrolled inside a box.
  expect(
    measured.containerScrollWidth,
    "the table still scrolls sideways inside its container: that is the drag this is about",
  ).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth, "the phone must not scroll sideways").toBeLessThanOrEqual(
    measured.innerWidth + 1,
  );

  // The new shape: one block per record, wide enough to wrap a long title.
  expect(measured.rowCount).toBe(ROWS.length);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.rowWidth).toBeLessThanOrEqual(measured.innerWidth);
  expect(
    measured.rowHeight,
    "a card that fits on one line is not a card: the row height is what says it wrapped",
  ).toBeGreaterThan(60);

  // Each cell says what it is, in the header's own words - one vocabulary, not two.
  expect(measured.labels.length).toBeGreaterThan(1);
  expect(measured.labels).toEqual(measured.headers.slice(0, measured.labels.length));

  // The columns the page hides for phones stay hidden (a `max-md:block` on the
  // cell would have un-hidden them, which is why the rule reads `:not(.hidden)`).
  expect(measured.headers).not.toContain("资源");
  expect(measured.headers).not.toContain("处理人");
});

test("the same list stays a table where there is room for one", async ({ page }) => {
  // The control, in the other project: nothing about the card rule may leak into
  // the desktop table, or "responsive" would just mean "always stacked".
  test.skip(isPhone(page), "desktop control: it runs in the `chromium` project, not on the phone");
  await openAlerts(page);
  const shape = await page.evaluate(() => {
    const row = document.querySelector<HTMLElement>("tbody tr");
    const table = document.querySelector<HTMLElement>('[data-slot="table"]');
    const cells = Array.from(document.querySelectorAll<HTMLElement>("tbody td")).map(
      (cell) => getComputedStyle(cell).display,
    );
    return {
      tableDisplay: table ? getComputedStyle(table).display : "",
      rowDisplay: row ? getComputedStyle(row).display : "",
      cellDisplays: cells,
      labels: document.querySelectorAll('[data-testid="data-table-mobile-label"]').length,
      visibleLabels: Array.from(
        document.querySelectorAll<HTMLElement>('[data-testid="data-table-mobile-label"]'),
      ).filter((span) => span.getBoundingClientRect().width > 0).length,
    };
  });
  expect(shape.tableDisplay).toBe("table");
  expect(shape.rowDisplay).toBe("table-row");
  expect(
    shape.cellDisplays.filter((display) => display === "block"),
    "no cell is a block on a desktop: the card layout must not leak out of its breakpoint",
  ).toEqual([]);
  expect(shape.cellDisplays).toContain("table-cell");
  expect(
    shape.visibleLabels,
    `${shape.labels} label spans are in the DOM and ${shape.visibleLabels} are on screen: the header row already says what each column is`,
  ).toBe(0);
});

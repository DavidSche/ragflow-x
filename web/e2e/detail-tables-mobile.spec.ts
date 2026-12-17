import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { measureStacked } from "./support/measure-stacked";

// doc/419 row 10/23, fourth slice: the two shapes the shell could not express at all
// before this slice.
//   * `ConnectorRunsPanel` — a run that opens a per-object breakdown in a
//     hand-written `<td colSpan={8}>`. The row could not be laid out on a phone by
//     the browser at all: eight cells' worth of text in one cell of a table that is
//     already wider than the screen.
//   * `DocumentsPanel` — the only table in the product with a *selection* column,
//     which is why the shell's `label` had to become optional: a checkbox has no
//     header text on either layout, and a blank label would print an empty field
//     inside every card. Five of its nine columns are also phone-irrelevant
//     (`hidden md:table-cell` / `hidden lg:table-cell`), so this is the first
//     adoption where the shell's `mobileHidden` replaces hand-written classes.
//
// Both pages mount a dozen sibling panels, and the two tables are the only thing
// this spec measures: `mockBackend` gives the tables real rows and lets everything
// else fall through to an empty envelope. An empty table never overflows, so a
// table with no rows would make this spec green and prove nothing.
//
// 本机 `reuseExistingServer` 会复用 4173 上已跑的 preview：组件改了却没重启，量的就是
// 旧 bundle。CI 每次 `npm run build`，不会走到这条路。
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const DATASET = { id: "ds-1", name: "team-knowledge", tenant_id: "tenant-1" };

// Two documents, and only one of them is owned by the viewer: the selection box and
// the delete button belong to different permissions, so a fixture with one
// document could not tell them apart.
const DOCUMENTS = [
  {
    id: "doc-1",
    name: "handbook.md",
    size: 1048576,
    chunk_count: 12,
    token_count: 3456,
    enabled: true,
    status: "3",
    created_at: 1764547200,
    owned_by_me: true,
    metadata: { lang: "en" },
  },
  {
    id: "doc-2",
    name: "policy.md",
    size: 2048,
    chunk_count: 0,
    token_count: 0,
    enabled: false,
    status: "1",
    progress: 0.42,
    progress_msg: "parsing chunk 3 of 7",
    created_at: 1764633600,
    owned_by_me: false,
  },
];

const CONNECTOR = {
  id: "c-1",
  name: "minio-archive",
  provider: "s3",
  adapter_kind: "native",
  target_dataset_id: "ds-1",
  schedule_kind: "daily",
  schedule_value: 180,
  schedule_tz_offset_min: 480,
  enabled: true,
  status: "idle",
  last_run_status: "succeeded",
  has_credential: true,
  credential_version: 1,
  created_by: "operator",
};

const RUNS = [
  {
    id: "run-1",
    connector_id: "c-1",
    trigger: "manual",
    triggered_by: "operator",
    status: "succeeded",
    started_at: "2026-12-05T08:00:00Z",
    finished_at: "2026-12-05T08:00:09Z",
    added: 3,
    changed: 1,
    deleted: 0,
    skipped: 1,
    failed: 0,
    duration_ms: 9000,
    trace_id: "trace-detail-row",
    created_at: "2026-12-05T08:00:00Z",
  },
  {
    id: "run-2",
    connector_id: "c-1",
    trigger: "schedule",
    triggered_by: "system",
    status: "failed",
    started_at: "2026-12-04T08:00:00Z",
    finished_at: "2026-12-04T08:00:02Z",
    added: 0,
    changed: 0,
    deleted: 0,
    skipped: 0,
    failed: 1,
    duration_ms: 2000,
    trace_id: "",
    created_at: "2026-12-04T08:00:00Z",
  },
];

// The breakdown is the reason the run row exists: counters alone never say which
// object was skipped or why the tail was deferred.
const RUN_DETAILS = {
  "run-1": {
    ...RUNS[0],
    detail: {
      budget: { max_docs_per_run: 100, published: 40, deferred_tables: 2 },
      failures: ["schema drift: in effect a1b2, observed c3d4"],
      pipeline: { discovered: 5, filtered: 1, added: 3, changed: 1, deleted: 0, skipped: 1, failed: 0 },
      skipped: [{ key: "docs/large-26mb.bin", reason: "large", size: 27262976 }],
      skipped_unchanged: 2,
    },
  },
};

async function openDataset(page: Page) {
  await mockBackend(page, { dataset: DATASET, documents: DOCUMENTS });
  await page.goto("/#/datasets/ds-1/show");
}

async function openConnector(page: Page) {
  await mockBackend(page, { connector: CONNECTOR, connectorRuns: RUNS, connectorRunDetails: RUN_DETAILS });
  await page.goto("/#/connectors/c-1/show");
}

test("an open run's breakdown becomes a block under the card", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openConnector(page);
  const table = page.locator('table:has([data-testid="connector-runs-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  // Closed, there is no detail row at all — the collapsed state still belongs to the
  // page, not to the shell.
  await expect(page.locator('[data-testid="connector-runs-detail"]')).toHaveCount(0);

  const closed = await measureStacked(page, "connector-runs");
  expect(closed.found, "the table did not render at all").toBe(true);
  expect(closed.rowCount).toBe(2);
  expect(closed.rowDisplay).toBe("block");
  expect(closed.tableScrollWidth, "the table is still as wide as its content").toBeLessThanOrEqual(
    closed.containerClientWidth + 1,
  );
  expect(closed.headers).toHaveLength(0);
  expect(closed.labels).toHaveLength(8);

  // Open the first run. The button is the only thing in the last column.
  await page.getByRole("button", { name: "显示详情" }).first().click();
  const detail = page.locator('[data-testid="connector-runs-detail"]');
  await expect(detail).toHaveCount(1);
  await expect(detail).toContainText("docs/large-26mb.bin");
  await expect(detail).toContainText("schema drift: in effect a1b2, observed c3d4");
  await expect(detail.locator("[data-pipeline-stages]")).toBeVisible();

  // The breakdown is one full-width cell of an eight-column table; the shell has to
  // give it all eight so nothing is squeezed into the first column.
  const geometry = await page.evaluate(() => {
    const row = document.querySelector<HTMLElement>('[data-testid="connector-runs-detail"]');
    const cell = row?.querySelector<HTMLElement>("td");
    const record = document.querySelector<HTMLElement>('[data-testid="connector-run-row"]');
    if (!row || !cell || !record) return null;
    return {
      rowDisplay: getComputedStyle(row).display,
      colspan: cell.colSpan,
      detailWidth: Math.round(row.getBoundingClientRect().width),
      cardWidth: Math.round(record.getBoundingClientRect().width),
      detailTop: Math.round(row.getBoundingClientRect().top),
      cardBottom: Math.round(record.getBoundingClientRect().bottom),
    };
  });
  expect(geometry, "the open run rendered no detail row").not.toBeNull();
  expect(geometry?.rowDisplay, "the detail row is still a table row on a phone").toBe("block");
  expect(geometry?.colspan).toBe(8);
  // Under the card it belongs to, not beside it, and no wider than the card.
  expect(geometry?.detailTop ?? 0).toBeGreaterThanOrEqual((geometry?.cardBottom ?? 0) - 1);
  expect(geometry?.detailWidth ?? 0).toBeLessThanOrEqual((geometry?.cardWidth ?? 0) + 1);

  // Opening a row must not push the page sideways: the pipeline counters and the
  // skipped paths are the widest text in the panel.
  const open = await measureStacked(page, "connector-runs");
  expect(open.pageScrollWidth, "opening a run made the page scroll sideways").toBeLessThanOrEqual(
    open.innerWidth + 1,
  );
  expect(open.tableScrollWidth).toBeLessThanOrEqual(open.containerClientWidth + 1);

  // Collapsing takes the row with it.
  await page.getByRole("button", { name: "收起详情" }).first().click();
  await expect(page.locator('[data-testid="connector-runs-detail"]')).toHaveCount(0);
});

test("the document list stacks and its selection column stays a checkbox", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openDataset(page);
  const table = page.locator('table:has([data-testid="dataset-documents-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "dataset-documents");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBe(2);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth, "the table is still as wide as its content").toBeLessThanOrEqual(
    measured.containerClientWidth + 1,
  );
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  // Nine columns, five of them phone-irrelevant: three labels, not eight and not four.
  // A card that printed "创建时间" over nothing (or an empty label for the checkbox)
  // would be counted here.
  expect(measured.labels).toHaveLength(3);

  // The selection column is the reason `label` is optional: its cell is a checkbox
  // with no label above it, on either layout.
  const firstRow = await page.evaluate(() => {
    const tr = document.querySelector<HTMLElement>('[data-testid="dataset-document-row"]');
    if (!tr) return null;
    return Array.from(tr.querySelectorAll<HTMLElement>("td")).map((td) => ({
      display: getComputedStyle(td).display,
      hasCheckbox: td.querySelector('input[type="checkbox"]') !== null,
      labels: td.querySelectorAll('[data-testid="dataset-documents-mobile-label"]').length,
    }));
  });
  expect(firstRow, "the first document row rendered nothing").not.toBeNull();
  expect(firstRow).toHaveLength(9);
  expect(firstRow?.[0].hasCheckbox, "the selection column lost its checkbox").toBe(true);
  expect(firstRow?.[0].labels, "the selection column printed an empty label").toBe(0);
  // The five `mobileHidden` columns are still cells — they are hidden, not dropped —
  // and they carry no phone label at all.
  const hidden = (firstRow ?? []).filter((cell) => cell.display === "none");
  expect(hidden).toHaveLength(5);
  for (const cell of hidden) expect(cell.labels).toBe(0);

  // The table keeps its accessible name: the page still names the list it always named.
  await expect(page.getByRole("table", { name: "文档列表" })).toBeVisible();

  // Every row-level attribute stays on the row.
  const rows = page.locator('[data-testid="dataset-document-row"]');
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(1)).toHaveAttribute("data-doc-id", "doc-2");
});

test("both tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");

  const cases: {
    open: (page: Page) => Promise<void>;
    id: string;
    columns: number;
    headerCount: number;
  }[] = [
    // Eight columns, eight named headers.
    { open: openConnector, id: "connector-runs", columns: 8, headerCount: 8 },
    // Nine columns, all of them back at desktop width, including the five a phone
    // cannot use — and one header that stays empty because the selection box has no
    // name on either layout.
    { open: openDataset, id: "dataset-documents", columns: 9, headerCount: 8 },
  ];
  for (const item of cases) {
    await item.open(page);
    const table = page.locator(`table:has([data-testid="${item.id}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });
    const measured = await measureStacked(page, item.id);
    expect(measured.rowDisplay, `${item.id} stacked on a desktop`).toBe("table-row");
    expect(measured.headers.length, `${item.id} lost a column's header`).toBe(item.headerCount);
    expect(measured.labels, `${item.id} printed phone labels on a desktop`).toHaveLength(0);
    // `headers` drops the blank one, so the column count is read off the record row:
    // a `mobileHidden` column that stayed hidden above `md` would drop out here.
    const cells = await page.evaluate((id) => {
      const tr = document.querySelector<HTMLElement>(`[data-testid="${id === "connector-runs" ? "connector-run-row" : "dataset-document-row"}"]`);
      return Array.from(tr?.querySelectorAll<HTMLElement>("td") ?? []).filter(
        (td) => getComputedStyle(td).display !== "none",
      ).length;
    }, item.id);
    expect(cells, `${item.id} lost a column on a desktop`).toBe(item.columns);
  }
});

import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { measureStacked } from "./support/measure-stacked";

// doc/419 row 10/23, second slice: the report centre (list + template governance)
// and the trial-run history. All three used to be hand-written `overflow-x-auto`
// tables, so a 390px phone had to drag the row — and the page — sideways.
//
// Same measurement, same PASS wording as `usage-tables-mobile` and
// `knowledge-tables-mobile`: the reading lives in `support/measure-stacked.ts` so
// the three specs cannot drift into three different meanings of "no overflow".
//
// Every table fetches its own rows, so each test injects them: an empty table never
// overflows, and a green run over empty tables would prove nothing.
//
// 本机 `reuseExistingServer` 会复用 4173 上已跑的 preview：组件改了却没重启，量的
// 就是旧 bundle（第一片真的踩过，四个用例全红）。改了组件先 `npm run build` 或停掉旧进程。
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const REPORTS = {
  items: [
    {
      id: "rep-1",
      title: "动火作业风险分析",
      question: "动火作业需要哪些审批？",
      template_key: "analysis",
      status: "active",
      revision: 2,
      revision_status: "published",
      completeness: "complete",
      published_at: "2026-03-05T02:00:00Z",
      current_revision_id: "rev-2",
      created_at: "2026-03-05T01:00:00Z",
      expires_at: "2026-04-05T01:00:00Z",
    },
    {
      id: "rep-2",
      title: "制度符合性分析报告",
      template_key: "compliance",
      status: "archived",
      current_revision_id: "",
      created_at: "2026-02-01T01:00:00Z",
      expires_at: "2026-03-01T01:00:00Z",
    },
  ],
  total: 2,
  page: 1,
  page_size: 20,
};

const TEMPLATES = [
  {
    template_id: "tpl-1",
    template_key: "analysis",
    version: 3,
    tenant_id: "tenant-1",
    payload: { name: { zh: "制度符合性分析报告", en: "Compliance report" } },
    status: "active",
    retired: false,
    source: "workspace",
    editable: true,
    versions: 3,
  },
  {
    template_id: "tpl-2",
    template_key: "compliance",
    version: 1,
    tenant_id: "tenant-1",
    payload: { name: { zh: "平台内置模板", en: "Platform baseline" } },
    status: "active",
    retired: false,
    source: "platform",
    editable: false,
    versions: 1,
  },
];

const TRIAL_RUNS = {
  items: [
    {
      id: "run-1",
      scenario_template_id: "tpl-1",
      template_version: 3,
      assistant_id: "chat-1",
      assistant_kind: "chat",
      eval_set_id: "eval-1",
      eval_set_version: 1,
      eval_set_hash: "h1",
      policy_id: "policy-1",
      policy_hash: "h2",
      mode: "retrieval",
      status: "COMPLETED",
      idempotency_key: "k1",
      config_snapshot: { assistant_name: "合同助手", template_name: "制度符合性分析" },
      summary: { cases: 6, hit_at_k: 0.5, hit_denominator: 4 },
      gate_eligible: false,
      created_at: "2026-03-06T02:00:00Z",
    },
    {
      id: "run-2",
      scenario_template_id: "tpl-1",
      template_version: 2,
      assistant_id: "chat-1",
      assistant_kind: "chat",
      eval_set_id: "eval-1",
      eval_set_version: 1,
      eval_set_hash: "h1",
      policy_id: "policy-1",
      policy_hash: "h2",
      mode: "retrieval",
      status: "FAILED",
      idempotency_key: "k2",
      config_snapshot: { assistant_name: "合同助手", template_name: "制度符合性分析" },
      summary: { cases: 6, hit_at_k: null, hit_denominator: 0 },
      gate_eligible: false,
      created_at: "2026-03-05T02:00:00Z",
    },
  ],
};

async function openReportCentre(page: Page) {
  await mockBackend(page, { reports: REPORTS, reportTemplates: TEMPLATES });
  await page.goto("/#/report-center");
}

async function openTrialRuns(page: Page) {
  await mockBackend(page, { trialRuns: TRIAL_RUNS.items });
  await page.goto("/#/trial-runs");
}

test("the report list and the template table stack on a phone", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openReportCentre(page);

  for (const [testId, rowCount] of [
    ["report-list", 2],
    ["report-templates", 2],
  ] as const) {
    const table = page.locator(`table:has([data-testid="${testId}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });

    const measured = await measureStacked(page, testId);
    expect(measured.found, `${testId} did not render at all`).toBe(true);
    expect(measured.rowCount, `${testId} rendered the wrong number of records`).toBe(rowCount);
    expect(measured.rowDisplay).toBe("block");
    expect(
      measured.tableScrollWidth,
      `${testId} is still as wide as its content on a phone`,
    ).toBeLessThanOrEqual(measured.containerClientWidth + 1);
    expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
    expect(measured.headers, `${testId} still printed a header row`).toHaveLength(0);
    expect(measured.labels.length).toBeGreaterThan(1);
  }

  // The actions column is the one a phone must still be able to use: three buttons
  // that used to sit off-screen to the right.
  await expect(page.getByTestId("report-read-rep-1")).toBeVisible();
  await expect(page.getByTestId("template-edit-analysis")).toBeVisible();
});

test("the trial-run history stacks and its cards still open the run", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openTrialRuns(page);

  const table = page.locator('table:has([data-testid="trial-runs-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "trial-runs");
  expect(measured.found).toBe(true);
  expect(measured.rowCount).toBe(2);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  expect(measured.labels.length).toBeGreaterThan(1);

  // A row that navigates on a desktop has to stay clickable as a card: the shell
  // needs `onRowClick` for that, and a stacked row must not become dead weight.
  await page.locator("tbody tr").first().click();
  await expect(page).toHaveURL(/\/trial-runs\/run-1\/show/);
});

test("the same three tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");

  await openReportCentre(page);
  for (const testId of ["report-list", "report-templates"]) {
    const table = page.locator(`table:has([data-testid="${testId}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });
    const measured = await measureStacked(page, testId);
    expect(measured.rowDisplay, `${testId} stacked on a desktop`).toBe("table-row");
    expect(measured.headers.length, `${testId} lost its header row`).toBeGreaterThan(1);
    expect(measured.labels, `${testId} printed phone labels on a desktop`).toHaveLength(0);
  }

  await openTrialRuns(page);
  const runs = page.locator('table:has([data-testid="trial-runs-mobile-label"])');
  await expect(runs).toBeVisible({ timeout: 20_000 });
  const measured = await measureStacked(page, "trial-runs");
  expect(measured.rowDisplay).toBe("table-row");
  expect(measured.headers.length).toBeGreaterThan(1);
  expect(measured.labels).toHaveLength(0);
});

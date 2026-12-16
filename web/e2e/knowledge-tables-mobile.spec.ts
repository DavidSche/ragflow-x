import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { measureStacked } from "./support/measure-stacked";

// doc/419 row 10/23: the three hand-written tables that adopted `StackedTable`
// after the two usage tables. The unit tests next to each card prove that header
// and label come from one `t()` call; only a browser can prove the row is no
// longer dragged sideways at 390px. Same measurement, same PASS wording as
// `usage-tables-mobile`.
//
// Every one of these cards fetches its own rows, so each test injects them through
// `mockBackend`: a table with no rows is a perfectly non-overflowing table, and a
// green run would then mean nothing.
//
// 本机 `reuseExistingServer` 会复用 4173 上已跑的 preview 进程：组件改了却没重启，
// 量的就是旧 bundle。本轮真的踩过：
// 四个用例全红、页面里连 `-mobile-label` 都不存在；停掉旧进程重跑即 4 passed。
// CI 每次都 `npm run build`，不会走到这条路。
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const AUDIT_RUNS = {
  runs: [
    {
      id: "run-1",
      period_start: "2026-02-23",
      window_from: "2026-02-23T00:00:00Z",
      window_to: "2026-03-02T00:00:00Z",
      method_version: "qa2.v1",
      sample_target: 50,
      sampled: 12,
      judged: 10,
      passed: 8,
      failed: 2,
      skipped: 2,
      findings: 14,
      tokens_in: 1200,
      tokens_out: 90,
      budget_tokens: 40000,
      semantic: true,
      status: "completed",
      started_at: "2026-03-02T00:05:00Z",
      finished_at: "2026-03-02T00:09:00Z",
    },
  ],
};

const QUALITY_WEEK = {
  turns: 10,
  answered: 8,
  abstained: 2,
  citations_missing: 1,
  feedback_answered: 2,
  negative_answered: 1,
  abstain_rate: 0.2,
  citation_missing_rate: 0.125,
  false_answer_proxy: 0.5,
  feedback_coverage: 0.25,
  similarity_samples: 8,
  similarity_p50: 0.512,
  similarity_p90: 0.874,
};

const ANSWER_QUALITY = {
  window: { from: "2026-02-16T00:00:00Z", to: "2026-03-02T00:00:00Z" },
  weeks: [
    { week_start: "2026-02-16T00:00:00Z", week_end: "2026-02-23T00:00:00Z", ...QUALITY_WEEK },
    { week_start: "2026-02-23T00:00:00Z", week_end: "2026-03-02T00:00:00Z", ...QUALITY_WEEK },
  ],
  totals: QUALITY_WEEK,
  bias: {
    methodology: "online_proxy",
    week_basis: "utc_monday",
    feedback_coverage: 0.25,
    unlabelled_answered: 6,
    window_weeks: 2,
    weeks_clamped: false,
  },
};

const DOCUMENT_STATUS = {
  logical_document_id: "doc-1",
  dataset_id: "dataset-1",
  name: "handbook.md",
  timeline: {
    source_updated_at: "2026-11-20T00:00:00Z",
    observed_at: "2026-11-23T04:41:19Z",
    staged_at: null,
    indexed_at: null,
    verified_at: null,
    published_at: null,
    detect_lag_seconds: 100,
    stage_lag_seconds: null,
    index_lag_seconds: null,
    verify_lag_seconds: null,
    publish_lag_seconds: null,
    end_to_end_lag_seconds: null,
    content_age_days: null,
  },
  sync_health: { state: "healthy", reason: "last sync is inside the expected cadence" },
  publication_freshness: { state: "pending", reason: "a newer revision is not published yet" },
  content_validity: { state: "healthy", reason: "validity window is open" },
  runs: {
    bindings: [],
    last_run_id: "",
    last_run_status: "",
    last_run_at: null,
    last_run_finished_at: null,
  },
  publication: {
    product_status: "",
    active_revision: null,
    active_ragflow_document_id: "",
    active_fingerprint: "",
    latest_observed_fingerprint: "f2",
    newest_revision: null,
    newest_revision_status: "",
    open_publish_attempt_id: "",
    open_publish_attempt_state: "",
    open_publish_attempt_engine_phase: "",
    last_publish_attempt_state: "",
    last_publish_attempt_error: "",
  },
  unavailable_stages: [],
};

const CITATION_IMPACT = {
  logical_document_id: "doc-1",
  status: "computed",
  totals: { citations: 4, chats: 2, sessions: 3 },
  offline: { citations: 3, revisions: 2 },
  revisions: [
    {
      version_id: "v3",
      version: 3,
      status: "active",
      is_active: true,
      citations: 1,
      sessions: 1,
      last_cited_at: "2026-12-05T09:00:00Z",
    },
    {
      version_id: "v2",
      version: 2,
      status: "superseded",
      is_active: false,
      citations: 2,
      sessions: 1,
      last_cited_at: "2026-12-04T09:00:00Z",
    },
    {
      version_id: "v1",
      version: 1,
      status: "archived",
      is_active: false,
      citations: 1,
      sessions: 1,
      last_cited_at: null,
    },
  ],
  chats: [
    {
      chat_id: "chat-live",
      name: "Policy assistant",
      citations: 3,
      sessions: 2,
      last_cited_at: "2026-12-04T09:00:00Z",
    },
  ],
  chats_truncated: false,
};

async function openKnowledgeOps(page: Page) {
  await mockBackend(page, { citationAuditRuns: AUDIT_RUNS, answerQuality: ANSWER_QUALITY });
  await page.goto("/#/knowledge-ops");
}

async function openLogicalDocument(page: Page) {
  await mockBackend(page, {
    logicalDocumentStatus: DOCUMENT_STATUS,
    citationImpact: CITATION_IMPACT,
  });
  await page.goto("/#/logical-documents/doc-1/show");
}

test("the citation-audit run table stacks its cells on a phone", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openKnowledgeOps(page);
  const table = page.locator('table:has([data-testid="citation-audit-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "citation-audit");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBeGreaterThan(0);
  expect(measured.rowDisplay).toBe("block");
  expect(
    measured.tableScrollWidth,
    "the table is still as wide as its content on a phone",
  ).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  expect(measured.labels.length).toBeGreaterThan(1);
});

test("the answer-quality table stacks, totals row included", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openKnowledgeOps(page);
  const table = page.locator('table:has([data-testid="answer-quality-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "answer-quality");
  expect(measured.found, "the table did not render at all").toBe(true);
  // Two data weeks: the totals row is a third `<tr>` in `<tfoot>`, not a record.
  expect(measured.rowCount).toBe(2);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  expect(measured.labels.length).toBeGreaterThan(1);

  // The footer is a row of computed values, so it must stack like one — a totals row
  // that stayed a table row would keep the whole table wide.
  const footer = await page.evaluate(() => {
    const row = document.querySelector<HTMLElement>(
      'table:has([data-testid="answer-quality-mobile-label"]) tfoot tr',
    );
    if (!row) return null;
    const labels = Array.from(row.querySelectorAll<HTMLElement>("td"))
      .map((cell) => (cell.textContent ?? "").trim())
      .filter(Boolean);
    return { display: getComputedStyle(row).display, labels, text: (row.textContent ?? "").trim() };
  });
  expect(footer, "the totals row rendered nothing").not.toBeNull();
  expect(footer?.display).toBe("block");
  expect(footer?.labels.length).toBeGreaterThan(1);
});

test("the citation-impact revision table stacks its cells on a phone", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openLogicalDocument(page);
  const table = page.locator('table:has([data-testid="citation-impact-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "citation-impact");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBe(3);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  expect(measured.labels.length).toBeGreaterThan(1);

  // The row-level attributes the caller passes through `rowProps` must land on the
  // `<tr>` even when it is stacked — they are how this table is identified.
  const rows = page.locator('[data-testid="citation-impact-revision-row"]');
  await expect(rows).toHaveCount(3);
  await expect(rows.first()).toHaveAttribute("data-version", "3");
  await expect(rows.first()).toHaveAttribute("data-online", "true");
});

test("the same three tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");

  await openKnowledgeOps(page);
  for (const id of ["citation-audit", "answer-quality"]) {
    const table = page.locator(`table:has([data-testid="${id}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });
    const measured = await measureStacked(page, id);
    expect(measured.rowDisplay, `${id} stacked on a desktop`).toBe("table-row");
    expect(measured.headers.length, `${id} lost its header row`).toBeGreaterThan(1);
    expect(measured.labels, `${id} printed phone labels on a desktop`).toHaveLength(0);
  }

  await openLogicalDocument(page);
  const citations = page.locator('table:has([data-testid="citation-impact-mobile-label"])');
  await expect(citations).toBeVisible({ timeout: 20_000 });
  const measured = await measureStacked(page, "citation-impact");
  expect(measured.rowDisplay).toBe("table-row");
  expect(measured.headers.length).toBeGreaterThan(1);
  expect(measured.labels).toHaveLength(0);
});

import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { measureStacked } from "./support/measure-stacked";

// doc/419 row 10/23, third slice: the revision timeline, the capability table and the
// team member list. Three shapes the two earlier slices did not have —
//   * a table whose columns are *generated* (`VERSION_TIMELINE`) and whose `<tr>`
//     carries `data-version` (the row identity is how a revision is picked);
//   * the narrowest table in the product (four status words), which has to look no
//     worse stacked than it did as a 520px strip;
//   * a table that used to hand-hide two of its columns below `md`
//     (`hidden md:table-cell`) — a phone simply could not read 状态 or 租户.
// The unit tests prove the header and the phone label come from one `t()` call; only
// a browser proves the row is not dragged sideways at 390px.
//
// Each of the three fetches its own rows, so every test injects them through
// `mockBackend`: an empty table never overflows, and a green run would then prove
// nothing.
//
// 本机 `reuseExistingServer` 会复用 4173 上已跑的 preview：组件改了却没重启，量的就是
// 旧 bundle（前两片都踩过）。CI 每次 `npm run build`，不会走到这条路。
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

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
  runs: { bindings: [], last_run_id: "", last_run_status: "", last_run_at: null, last_run_finished_at: null },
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

// Two revisions: the compare card needs a pair, and one row is a table that can never
// be too wide.
const VERSIONS = [
  {
    id: "rev-3",
    logical_document_id: "doc-1",
    ragflow_document_id: "rd-1",
    version: 3,
    status: "active",
    effective_from: "2026-12-05T00:00:00Z",
    content_hash: "h3",
    change_summary: "edited section 4",
    created_by: "operator",
    created_at: "2026-12-05T00:00:00Z",
    updated_at: "2026-12-05T00:00:00Z",
    product_status: "published",
    processing_stage: "staged",
    content_snapshot_status: "stored",
    source_updated_at: "2026-12-04T00:00:00Z",
    observed_at: "2026-12-04T01:00:00Z",
    staged_at: "2026-12-04T02:00:00Z",
    indexed_at: "2026-12-04T03:00:00Z",
    verified_at: "2026-12-04T04:00:00Z",
    published_at: "2026-12-04T05:00:00Z",
  },
  {
    id: "rev-2",
    logical_document_id: "doc-1",
    ragflow_document_id: "rd-1",
    version: 2,
    status: "superseded",
    effective_from: "2026-12-01T00:00:00Z",
    content_hash: "h2",
    change_summary: "typo",
    created_by: "operator",
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
    product_status: "superseded",
    processing_stage: "staged",
    content_snapshot_status: "missing",
    source_updated_at: "2026-11-30T00:00:00Z",
    observed_at: "2026-11-30T01:00:00Z",
    staged_at: "2026-11-30T02:00:00Z",
    indexed_at: null,
    verified_at: null,
    published_at: "2026-11-30T05:00:00Z",
  },
];

const CAPABILITIES = {
  provider: "ragflow",
  provider_version: "adapter.v1",
  pinned_version: "0.27.1",
  detected_version: "0.27.1",
  runtime_health: "HEALTHY",
  items: [
    { name: "chat", api_profile: "chat.v1", lifecycle: "GA", status: "VERIFIED", runtime_health: "HEALTHY" },
    { name: "stream", api_profile: "stream.v1", lifecycle: "GA", status: "UNVERIFIED", runtime_health: "UNKNOWN" },
    { name: "memory", api_profile: "memory.v1", lifecycle: "GA", status: "DEPRECATED", runtime_health: "UNAVAILABLE" },
  ],
};

const TEAM = { id: "team-1", name: "Platform", owner_id: "user-1", owner_name: "operator", tenant_name: "Acme" };

const MEMBERS = [
  { id: "user-1", username: "operator", role: "owner", status: "active", tenant_id: "tenant-1", tenant_name: "Acme" },
  { id: "user-2", username: "reviewer", role: "member", status: "invited", tenant_id: "tenant-2", tenant_name: "Acme" },
];

async function openLogicalDocument(page: Page) {
  await mockBackend(page, { logicalDocumentStatus: DOCUMENT_STATUS, documentVersions: VERSIONS });
  await page.goto("/#/logical-documents/doc-1/show");
}

async function openSystemCapabilities(page: Page) {
  await mockBackend(page, { capabilities: CAPABILITIES });
  await page.goto("/#/system");
  // The capability table lives behind the second tab; the first one is a connection
  // form and has no table at all.
  await page.getByRole("tab", { name: /RAGFlow/i }).click();
}

async function openTeam(page: Page) {
  await mockBackend(page, { team: TEAM, teamMembers: MEMBERS });
  await page.goto("/#/teams/team-1/show");
}

test("the revision timeline stacks and keeps its row identity", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openLogicalDocument(page);
  const table = page.locator('table:has([data-testid="logical-document-versions-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "logical-document-versions");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBe(2);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth, "the table is still as wide as its content on a phone").toBeLessThanOrEqual(
    measured.containerClientWidth + 1,
  );
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  // Eleven columns: the generated timestamp block has to be labelled on a phone too.
  expect(measured.labels.length).toBeGreaterThan(8);

  // `data-version` on the `<tr>` is how a revision is identified; stacking must not
  // move it off the row.
  const rows = page.locator('[data-testid="logical-document-version-row"]');
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toHaveAttribute("data-version", "3");
  // A cell-level attribute that the page cannot reach through the column API must
  // still be on the value, not on a `<td>` the shell generated.
  await expect(page.locator('[data-testid="logical-document-compare-select"]').first()).toHaveAttribute(
    "data-version",
    "3",
  );
  await expect(page.locator('[data-testid="logical-document-version-published_at"]')).toHaveCount(2);
});

test("the capability table stacks its four status words", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openSystemCapabilities(page);
  const table = page.locator('table:has([data-testid="ragflow-capabilities-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "ragflow-capabilities");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBe(3);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  expect(measured.labels).toHaveLength(4);
});

test("the member list shows the two columns a phone used to hide", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openTeam(page);
  const table = page.locator('table:has([data-testid="team-members-mobile-label"])');
  await expect(table).toBeVisible({ timeout: 20_000 });

  const measured = await measureStacked(page, "team-members");
  expect(measured.found, "the table did not render at all").toBe(true);
  expect(measured.rowCount).toBe(2);
  expect(measured.rowDisplay).toBe("block");
  expect(measured.tableScrollWidth).toBeLessThanOrEqual(measured.containerClientWidth + 1);
  expect(measured.pageScrollWidth).toBeLessThanOrEqual(measured.innerWidth + 1);
  expect(measured.headers).toHaveLength(0);
  // 状态 and 租户 used to be `hidden md:table-cell`; stacked they are labelled rows like
  // every other cell, which is the point of replacing that hand-written variant. The
  // shell renders 5 cells (4 named + the admin-only action column), and the two that
  // used to vanish now carry a visible, non-empty label.
  const row = await page.evaluate(() => {
    const tr = document.querySelector<HTMLElement>('[data-testid="team-members-mobile-label"]')?.closest("tr");
    if (!tr) return null;
    return Array.from(tr.querySelectorAll<HTMLElement>("td")).map((td) => ({
      display: getComputedStyle(td).display,
      label: (td.querySelector<HTMLElement>('[data-testid="team-members-mobile-label"]')?.textContent ?? "").trim(),
      visible: td.getBoundingClientRect().height > 0,
    }));
  });
  expect(row, "the first member row rendered nothing").not.toBeNull();
  expect(row).toHaveLength(5);
  for (const cell of row ?? []) {
    expect(cell.display, "a stacked cell is still a table cell").toBe("flex");
    expect(cell.visible, "a member cell was dropped on a phone").toBe(true);
  }
  // Cells 3 and 4 are the ones the hand-written `hidden md:table-cell` removed.
  expect((row ?? [])[2].label.length).toBeGreaterThan(0);
  expect((row ?? [])[3].label.length).toBeGreaterThan(0);
});

test("the same three tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");

  const cases: { open: (page: Page) => Promise<void>; id: string; headerCount: number }[] = [
    { open: openLogicalDocument, id: "logical-document-versions", headerCount: 8 },
    { open: openSystemCapabilities, id: "ragflow-capabilities", headerCount: 4 },
    { open: openTeam, id: "team-members", headerCount: 4 },
  ];
  for (const item of cases) {
    await item.open(page);
    const table = page.locator(`table:has([data-testid="${item.id}-mobile-label"])`);
    await expect(table).toBeVisible({ timeout: 20_000 });
    const measured = await measureStacked(page, item.id);
    expect(measured.rowDisplay, `${item.id} stacked on a desktop`).toBe("table-row");
    expect(measured.headers.length, `${item.id} lost its header row`).toBeGreaterThanOrEqual(
      item.headerCount,
    );
    expect(measured.labels, `${item.id} printed phone labels on a desktop`).toHaveLength(0);
  }
});

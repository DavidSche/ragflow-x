import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { measureStacked } from "./support/measure-stacked";

// doc/419 row 10/23, seventh slice: the last three files that still hand-wrote their
// tables, and between them the two shapes no earlier adoption had met.
//   * `SourceGovernancePanel` — two five-column tables whose last cell is a *control*
//     (a radio that picks the row, a refresh button), so the last column is neither a
//     value nor a checkbox list.
//   * `LogicalDocumentStatusShow` — the timeline table was never inside an
//     `overflow-x-auto` at all: three short columns that fit a phone, which is exactly
//     why nobody had looked at them.
//   * `RagflowSyncPanel` — eight columns, a `max-h-32` diff block in one of them and a
//     selection box in the last; the first table that needed its rows top-aligned.
//
// Each of the three pages mounts a dozen sibling panels that ask for their own data,
// so every test injects rows for the measured tables and lets the rest fall through to
// an empty envelope. An empty table never overflows: a green run over one would prove
// nothing.
const isPhone = (page: Page) => (page.viewportSize()?.width ?? 1280) <= 500;

const DATASET = { id: "ds-1", name: "team-knowledge", tenant_id: "tenant-1" };

// One settled mapping and one still waiting for a human: the radio and the status
// badge have to look different on the two rows.
const SOURCE_IDENTITIES = [
  {
    id: "ident-1",
    logical_document_id: "ld-1",
    source_key: "s3://archive/handbook.md",
    status: "active",
    origin: "connector",
    confidence: "exact",
  },
  {
    id: "ident-2",
    logical_document_id: "",
    source_key: "s3://archive/policy.md",
    status: "pending",
    origin: "connector",
    confidence: "fuzzy",
  },
];

// `active` and `outdated`: a stale projection fails closed, so the two rows must not be
// able to read as the same healthy state.
const ACL_PROJECTIONS = [
  {
    id: "acl-1",
    ragflow_document_id: "rag-doc-1",
    logical_document_id: "ld-1",
    mode: "restricted",
    acl_status: "active",
    acl_observed_at: "2026-12-04T09:00:00Z",
  },
  {
    id: "acl-2",
    ragflow_document_id: "rag-doc-2",
    logical_document_id: "ld-2",
    mode: "inherit",
    acl_status: "outdated",
    acl_observed_at: null,
  },
];

const DOCUMENT_STATUS = {
  id: "ld-1",
  name: "handbook.md",
  timeline: {
    source_updated_at: "2026-11-20T00:00:00Z",
    observed_at: "2026-11-23T04:41:19Z",
    staged_at: "2026-11-23T04:45:00Z",
    indexed_at: null,
    verified_at: null,
    published_at: null,
    detect_lag_seconds: 100,
    stage_lag_seconds: 221,
    index_lag_seconds: null,
    verify_lag_seconds: null,
    publish_lag_seconds: null,
    end_to_end_lag_seconds: null,
    content_age_days: 3,
  },
  sync_health: { state: "healthy", reason: "last sync is inside the expected cadence" },
  publication_freshness: { state: "pending", reason: "a newer revision is not published yet" },
  content_validity: { state: "healthy", reason: "validity window is open" },
  runs: {
    bindings: [
      {
        connector_id: "c-1",
        provider: "s3",
        enabled: true,
        status: "succeeded",
        last_run_at: "2026-12-04T08:00:00Z",
        last_error: "",
      },
      {
        connector_id: "c-2",
        provider: "notion",
        enabled: false,
        status: "failed",
        last_run_at: null,
        last_error: "credential version 1 has been revoked",
      },
    ],
    last_run_id: "run-9",
    last_run_status: "succeeded",
    last_run_at: "2026-12-04T08:00:00Z",
    last_run_finished_at: "2026-12-04T08:00:02Z",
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

const SYNC_SETTING = {
  enabled: true,
  scheduled_reconcile_enabled: false,
  resource_types: ["dataset"],
  interval_seconds: 900,
  batch_size: 50,
  max_resources: 200,
  deletion_confirmations: 2,
  default_target_tenant_id: "tenant-1",
  default_owner_id: "user-1",
};

// A planned run, because the panel opens the planned run's items by itself — clicking
// "view details" would work too, but then the assertion would be measuring the click.
const SYNC_RUNS = [
  {
    id: "run-1",
    trigger_type: "manual_import",
    status: "planned",
    scan_consistency: "page_scan_approximate",
    deletion_safe: false,
    plan_summary: JSON.stringify({ dataset: { create: 1, update: 1 } }),
    result_summary: "{}",
    error: "",
    created_at: "2026-12-04T08:00:00Z",
  },
];

const SYNC_RUN_ITEMS = [
  {
    id: "item-1",
    resource_type: "dataset",
    external_tenant_id: "__GLOBAL__",
    external_id: "rag-1",
    local_id: "local-1",
    tenant_id: "tenant-1",
    owner_id: "user-1",
    action: "update",
    status: "pending",
    // A content conflict is the only state that renders the three resolve buttons, and
    // those buttons are the widest thing in that column.
    conflict_type: "content",
    error: "",
    sync_state: "diverged",
    upstream_current_hash: "aaaa1111bbbb",
    upstream_last_synced_hash: "aaaa0000bbbb",
    local_current_hash: "cccc2222dddd",
    local_last_synced_hash: "cccc0000dddd",
    payload_diff: JSON.stringify({ name: { old: "handbook.md", new: "handbook-v2.md" } }),
  },
  {
    id: "item-2",
    resource_type: "dataset",
    external_tenant_id: "__GLOBAL__",
    external_id: "rag-2",
    local_id: "",
    tenant_id: "tenant-1",
    owner_id: "user-1",
    action: "create",
    status: "pending",
    conflict_type: "none",
    error: "",
    sync_state: "upstream_only",
    upstream_current_hash: "eeee3333ffff",
    upstream_last_synced_hash: "",
    local_current_hash: "",
    local_last_synced_hash: "",
    payload_diff: "{}",
  },
];

const SYNC_RESOURCES = [
  {
    id: "binding-1",
    resource_type: "dataset",
    external_id: "rag-1",
    external_tenant_id: "__GLOBAL__",
    local_id: "local-1",
    tenant_id: "tenant-1",
    binding_lifecycle: "active",
    governance_state: "managed",
    conflict_type: "none",
    sync_state: "in_sync",
  },
  {
    id: "binding-2",
    resource_type: "dataset",
    external_id: "rag-2",
    external_tenant_id: "__GLOBAL__",
    local_id: "",
    tenant_id: "tenant-1",
    binding_lifecycle: "candidate",
    governance_state: "unmanaged",
    conflict_type: "content",
    sync_state: "diverged",
  },
];

const SYNC_VERSIONS = [
  {
    id: "version-1",
    version: 2,
    upstream_hash: "aaaa1111bbbb",
    source_credential_version: "ragflow_global_v1",
    sync_run_id: "run-1",
    created_at: "2026-12-04T08:00:00Z",
  },
];

async function openDatasetGovernance(page: Page) {
  // `documents: []` is not decoration: it switches on the empty envelope that the ten
  // sibling panels need. One of them (`PublishQueuePanel`) reads `next.items` inside a
  // state updater, so a `null` body there throws past its own `try` and takes the whole
  // page down — including the two tables this test measures.
  await mockBackend(page, {
    dataset: DATASET,
    documents: [],
    sourceIdentities: SOURCE_IDENTITIES,
    aclProjections: ACL_PROJECTIONS,
  });
  await page.goto("/#/datasets/ds-1/show");
}

async function openLogicalDocument(page: Page) {
  await mockBackend(page, { logicalDocumentStatus: DOCUMENT_STATUS });
  await page.goto("/#/logical-documents/ld-1/show");
}

async function openSyncPage(page: Page) {
  await mockBackend(page, {
    syncSetting: SYNC_SETTING,
    syncRuns: SYNC_RUNS,
    syncRunItems: SYNC_RUN_ITEMS,
    syncResources: SYNC_RESOURCES,
    syncVersions: SYNC_VERSIONS,
  });
  await page.goto("/#/system");
  await page.getByRole("tab", { name: "RAGFlow 资源同步" }).click();
}

test("the source-governance tables stack, control columns included", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openDatasetGovernance(page);
  await expect(page.locator('table:has([data-testid="source-identities-mobile-label"])')).toBeVisible({
    timeout: 20_000,
  });

  // Five columns and five labels: the radio column *does* have a header ("select"), so
  // unlike the checkbox columns of the earlier slices it must print a label on a phone.
  const identities = await measureStacked(page, "source-identities");
  expect(identities.found, "the identity table did not render").toBe(true);
  expect(identities.rowCount).toBe(2);
  expect(identities.rowDisplay).toBe("block");
  expect(identities.tableScrollWidth).toBeLessThanOrEqual(identities.containerClientWidth + 1);
  expect(identities.pageScrollWidth).toBeLessThanOrEqual(identities.innerWidth + 1);
  expect(identities.headers).toHaveLength(0);
  expect(identities.labels).toHaveLength(5);

  // The last cell is still a radio, still named after the source it picks: a control
  // can be moved into a card, but its accessible name may not silently disappear.
  await expect(page.getByRole("radio", { name: "s3://archive/policy.md" })).toBeVisible();
  const rows = page.locator('[data-testid="source-identity-row"]');
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(1)).toHaveAttribute("data-status", "pending");

  const projections = await measureStacked(page, "acl-projections");
  expect(projections.found, "the projection table did not render").toBe(true);
  expect(projections.rowCount).toBe(2);
  expect(projections.rowDisplay).toBe("block");
  expect(projections.tableScrollWidth).toBeLessThanOrEqual(projections.containerClientWidth + 1);
  expect(projections.labels).toHaveLength(5);
  // A refresh button per card, and a stale projection that still looks stale.
  // Nine other panels on this page have a refresh button of their own, so the count is
  // taken on the projection table's own buttons rather than by their label.
  await expect(page.locator('[data-testid="acl-projection-refresh"]')).toHaveCount(2);
  await expect(page.locator('[data-testid="acl-projection-row"]').nth(1)).toHaveAttribute(
    "data-status",
    "outdated",
  );
});

test("the status timeline and its bindings stack", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openLogicalDocument(page);
  await expect(
    page.locator('table:has([data-testid="logical-document-timeline-mobile-label"])'),
  ).toBeVisible({ timeout: 20_000 });

  // Six timeline rows, three columns: this table was never inside an `overflow-x-auto`
  // because three short columns fit — which is why the cards have to be checked for
  // what they *say*, not only for their width.
  const timeline = await measureStacked(page, "logical-document-timeline");
  expect(timeline.found, "the timeline table did not render").toBe(true);
  expect(timeline.rowCount).toBe(6);
  expect(timeline.rowDisplay).toBe("block");
  expect(timeline.tableScrollWidth).toBeLessThanOrEqual(timeline.containerClientWidth + 1);
  expect(timeline.pageScrollWidth).toBeLessThanOrEqual(timeline.innerWidth + 1);
  expect(timeline.headers).toHaveLength(0);
  expect(timeline.labels).toHaveLength(3);

  // The row that has no timestamp says so on the phone too, and it is still not "0s".
  const indexed = page.locator('[data-testid="logical-document-timeline-indexed_at"]');
  await expect(indexed).toHaveAttribute("data-produced", "false");
  await expect(indexed).toContainText("未产出");
  await expect(indexed).not.toContainText("0s");

  const bindings = await measureStacked(page, "logical-document-bindings");
  expect(bindings.found, "the bindings table did not render").toBe(true);
  expect(bindings.rowCount).toBe(2);
  expect(bindings.rowDisplay).toBe("block");
  expect(bindings.labels).toHaveLength(4);
  await expect(page.locator('[data-testid="logical-document-bindings-mobile-label"]')).toHaveCount(8);
  // A disabled binding keeps saying both things: "off" and "broken" are different
  // answers to why nothing is arriving.
  await expect(page.locator('[data-testid="logical-document-binding-row"]').nth(1)).toContainText("已停用");
});

test("the sync panel's three tables stack, diff block and selection box included", async ({ page }) => {
  test.skip(!isPhone(page), "phone layout: this case describes the shape below `md`");
  await openSyncPage(page);
  await page.getByRole("tab", { name: "运行与明细" }).click();
  await expect(page.locator('table:has([data-testid="ragflow-sync-items-mobile-label"])')).toBeVisible({
    timeout: 20_000,
  });

  const items = await measureStacked(page, "ragflow-sync-items");
  expect(items.found, "the run-item table did not render").toBe(true);
  expect(items.rowCount).toBe(2);
  expect(items.rowDisplay).toBe("block");
  // The widest cell is the `max-h-32` diff block; it may scroll inside itself, but it
  // may not drag the table (or the page) sideways.
  expect(items.tableScrollWidth).toBeLessThanOrEqual(items.containerClientWidth + 1);
  expect(items.pageScrollWidth).toBeLessThanOrEqual(items.innerWidth + 1);
  expect(items.headers).toHaveLength(0);
  expect(items.labels).toHaveLength(8);

  // The diff is still a `<pre>` with its own scroll, not a paragraph reflowed into the
  // card: four hashes and a payload diff are read as text, never wrapped mid-token.
  const pre = page.locator('[data-testid="ragflow-sync-item-row"] pre').first();
  await expect(pre).toBeVisible();
  const preStyle = await pre.evaluate((node) => {
    const style = getComputedStyle(node);
    return { overflow: style.overflow, maxHeight: style.maxHeight, whiteSpace: style.whiteSpace };
  });
  expect(preStyle.overflow).not.toBe("visible");
  expect(preStyle.maxHeight).not.toBe("none");
  expect(preStyle.whiteSpace).toBe("pre");

  // Only the planned `create` row's box is usable; the conflicting update row's box is
  // disabled instead of hidden, so the column reads the same on every card.
  const boxes = page.locator('[data-testid="ragflow-sync-item-row"] input[type="checkbox"]');
  await expect(boxes).toHaveCount(2);
  await expect(boxes.nth(0)).toBeDisabled();
  await expect(boxes.nth(1)).toBeEnabled();
  await expect(page.getByRole("button", { name: "采用上游" })).toHaveCount(1);

  // Resources and versions: the last two tables, each reached behind an action of the
  // previous one.
  await page.getByRole("tab", { name: "资源治理" }).click();
  await expect(page.locator('table:has([data-testid="ragflow-sync-resources-mobile-label"])')).toBeVisible();
  const resources = await measureStacked(page, "ragflow-sync-resources");
  expect(resources.rowCount).toBe(2);
  expect(resources.rowDisplay).toBe("block");
  expect(resources.tableScrollWidth).toBeLessThanOrEqual(resources.containerClientWidth + 1);
  expect(resources.pageScrollWidth).toBeLessThanOrEqual(resources.innerWidth + 1);
  expect(resources.labels).toHaveLength(8);

  await page.getByRole("button", { name: "版本历史" }).first().click();
  await expect(page.locator('table:has([data-testid="ragflow-sync-versions-mobile-label"])')).toBeVisible();
  const versions = await measureStacked(page, "ragflow-sync-versions");
  expect(versions.rowCount).toBe(1);
  expect(versions.rowDisplay).toBe("block");
  expect(versions.labels).toHaveLength(4);
  await expect(page.locator('[data-testid="ragflow-sync-version-row"]')).toContainText("ragflow_global_v1");
});

test("all six tables are still tables on a desktop", async ({ page }) => {
  test.skip(isPhone(page), "desktop control: run it in the chromium project, not the phone one");

  const cases: {
    /** Gets the page to the state where the table is on screen. */
    open: (page: Page) => Promise<void>;
    id: string;
    /** The first record row, whose cells are counted: `headers` drops the blank ones. */
    row: string;
    columns: number;
  }[] = [
    { open: openDatasetGovernance, id: "source-identities", row: "source-identity-row", columns: 5 },
    { open: openDatasetGovernance, id: "acl-projections", row: "acl-projection-row", columns: 5 },
    {
      open: openLogicalDocument,
      id: "logical-document-timeline",
      row: "logical-document-timeline-source_updated_at",
      columns: 3,
    },
    { open: openLogicalDocument, id: "logical-document-bindings", row: "logical-document-binding-row", columns: 4 },
    {
      open: async (page) => {
        await openSyncPage(page);
        await page.getByRole("tab", { name: "运行与明细" }).click();
      },
      id: "ragflow-sync-items",
      row: "ragflow-sync-item-row",
      columns: 8,
    },
    {
      open: async (page) => {
        await openSyncPage(page);
        await page.getByRole("tab", { name: "资源治理" }).click();
      },
      id: "ragflow-sync-resources",
      row: "ragflow-sync-resource-row",
      columns: 8,
    },
  ];

  for (const item of cases) {
    await item.open(page);
    const table = page.locator(`table:has([data-testid="${item.id}-mobile-label"])`);
    await expect(table, `${item.id} rendered no table`).toBeVisible({ timeout: 20_000 });
    const measured = await measureStacked(page, item.id);
    expect(measured.rowDisplay, `${item.id} stayed stacked on a desktop`).toBe("table-row");
    // Every column, header and cell: the phone labels are gone and nothing is hidden.
    expect(measured.headers.length, `${item.id} lost a column's header`).toBe(item.columns);
    expect(measured.labels, `${item.id} printed phone labels on a desktop`).toHaveLength(0);
    const cells = await page.evaluate((row) => {
      const tr = document.querySelector<HTMLElement>(`[data-testid="${row}"]`);
      return Array.from(tr?.querySelectorAll<HTMLElement>("td") ?? []).filter(
        (td) => getComputedStyle(td).display !== "none",
      ).length;
    }, item.row);
    expect(cells, `${item.id} lost a column on a desktop`).toBe(item.columns);
  }
});

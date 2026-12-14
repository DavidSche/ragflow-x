// Drive the change-event queue in a real browser: the dataset page's queue panel, the
// workspace "有人在等" backlog on the freshness center, and the reconciler's orphan panel.
//
// Why a browser at all, when `change_events_contract.py` checks the payloads: the contract
// suite proves the API answers, and the vitest suites prove the components repeat an answer
// they were handed. Neither proves that the bundle on the host is a bundle that contains the
// panel. On 2026-12-01 this deployment answered `/api/v1/change-events` with 404 while the
// API document, the route table in git, and the unit tests all said the route existed — the
// running image was a day older than the code. A probe that asks the DOM is the only reader
// that notices a stale image.
//
// The rules it re-checks on screen, each of which a "nicer" UI would break:
//   a. the dataset panel opens on the *unfinished* queue, dead letters included;
//   b. each verdict button appears exactly where the backend said it may (`can_requeue`,
//      `can_dismiss`) — the client never decides for itself who may press what. The two are
//      separate fields on purpose (doc/411 T28): they agree today, and a probe that read one
//      boolean for both buttons would keep passing on the day they stop agreeing;
//   c. the reason box is not a confirmation box: submit stays disabled until the reason is
//      non-blank, because a requeue with no stated reason is indistinguishable in the audit
//      log from an unattended retry. The dismiss box is the same box with another word;
//   d. `null` revision prints the "unassociated" sentence, never `0` and never `-`;
//   e. truncation is shown, and it says so instead of inventing a total;
//   f. the workspace headline counts and the per-dataset rows come from one payload, and the
//      empty queue is a sentence rather than a green zero;
//   g. two orphan kinds, two counters, a denominator, and no repair button — the panel's job
//      is to report what the reconciler found, not to guess a fix.
//
// Usage: node scripts/release-gate/live/ui_change_events_probe.mjs <outdir> [--dataset <id>]
//        node scripts/release-gate/live/ui_change_events_probe.mjs --selftest
//
// Environment (never committed): RGX_BASE, RGX_USER, RGX_PASSWORD.
// Exit: 0 all measured PASS, 1 a measured case failed, 2 setup problem or below floor.
import { mkdirSync, writeFileSync } from "node:fs";

// Deliberately lower than the freshness probe's 13 is not the point — it is high enough that
// a host with an empty queue still measures the shapes (19 cases), and low enough that a host
// where every route 404s cannot reach it.
const MEASURED_FLOOR = 15;
const OPEN_STATUSES = new Set(["pending", "staged", "failed"]);
const UNASSOCIATED = /未关联版本|no revision|unassociated/i;

const env = (...names) => {
  for (const name of names) {
    const value = process.env[name];
    if (value !== undefined && value !== "") return value;
  }
  return undefined;
};

// ---------------------------------------------------------------------------
// Pure assertions: DOM reading in, verdict out. The selftest exercises them
// against fabricated readings, so a validator that can only say "pass" is caught.
// ---------------------------------------------------------------------------

/** (a) The default view is the unfinished queue: no terminal state may leak into it. */
export function verdictDefaultView(statuses) {
  const leaked = [...new Set(statuses.filter((status) => !OPEN_STATUSES.has(status)))];
  if (leaked.length) {
    return { kind: "fail", detail: `terminal state(s) in the default view: ${leaked.join(",")}` };
  }
  return { kind: "pass", detail: `${statuses.length} open row(s), no published/ignored` };
}

/** (b) The button's gate is the payload's `can_requeue`, row by row. */
export function verdictRequeueGate(rows) {
  const wrong = rows.filter((row) => row.button !== row.canRequeue);
  if (wrong.length) {
    return {
      kind: "fail",
      detail: wrong
        .map((row) => `${row.key}: status=${row.status} can_requeue=${row.canRequeue} button=${row.button}`)
        .join(" | "),
    };
  }
  return { kind: "pass", detail: `${rows.length} row(s) agree (${rows.filter((r) => r.button).length} button(s))` };
}

/** (b) The dismiss button's gate is the payload's `can_dismiss`, row by row. */
export function verdictDismissGate(rows) {
  const wrong = rows.filter((row) => row.dismissButton !== row.canDismiss);
  if (wrong.length) {
    return {
      kind: "fail",
      detail: wrong
        .map((row) => `${row.key}: status=${row.status} can_dismiss=${row.canDismiss} button=${row.dismissButton}`)
        .join(" | "),
    };
  }
  return {
    kind: "pass",
    detail: `${rows.length} row(s) agree (${rows.filter((r) => r.dismissButton).length} button(s))`,
  };
}

/** (d) A revision the ledger never associated is a sentence, not a zero. */
export function verdictRevision(rows) {
  const wrong = [];
  for (const row of rows) {
    const wantsSentence = row.revision === null || row.revision === undefined;
    if (wantsSentence && !UNASSOCIATED.test(row.text)) {
      wrong.push(`${row.key}: revision=null but cell says "${row.text}"`);
    } else if (!wantsSentence && row.text.trim() !== String(row.revision)) {
      wrong.push(`${row.key}: payload=${row.revision} cell="${row.text}"`);
    }
  }
  if (wrong.length) return { kind: "fail", detail: wrong.join(" | ") };
  return { kind: "pass", detail: `${rows.length} revision cell(s) repeat the payload` };
}

/** (e) Truncation is a claim about a bounded read; it must appear exactly when it happened. */
export function verdictTruncation(shown, truncated, what) {
  if (Boolean(shown) !== Boolean(truncated)) {
    return {
      kind: "fail",
      detail: `${what}: notice=${Boolean(shown)} payload.truncated=${Boolean(truncated)}` +
        (truncated ? " — a truncated read that says nothing is a total that is not one" : " — a notice with nothing truncated invents a missing page"),
    };
  }
  return { kind: "pass", detail: `${what}: truncated=${Boolean(truncated)} notice=${Boolean(shown)}` };
}

/** (f) The three headline readings, from one payload. */
/** (f) The headline repeats the payload — including the case where the panel says nothing is
 * waiting instead of drawing zero badges.
 *
 * "0 waiting for a person" is a green zero an operator reads as health; the panel replaces it
 * with a sentence on purpose (doc/344 §2.3), so the sentence is a legal reading and the zero
 * badges are the other one. What is not legal is a quiet sentence over a queue that has rows:
 * that is the panel hiding the backlog, not styling it. */
export function verdictBacklogHeadline(screen, totals) {
  const waiting = (totals?.failed ?? 0) + (totals?.pending ?? 0) + (totals?.staged ?? 0) + (totals?.datasets ?? 0);
  if (screen.quiet) {
    return waiting === 0
      ? { kind: "pass", detail: "quiet sentence instead of zero badges (the payload is empty too)" }
      : { kind: "fail", detail: `the panel said "nothing is waiting" while the payload counts ${waiting}` };
  }
  if (screen.person === undefined || screen.person === null) {
    return { kind: "fail", detail: "the person/worker badges are not on screen and the quiet sentence is absent either" };
  }
  const wantPerson = String(totals?.failed ?? 0);
  const wantWorker = String((totals?.pending ?? 0) + (totals?.staged ?? 0));
  const wantDatasets = String(totals?.datasets ?? 0);
  const wrong = [];
  if (screen.person !== wantPerson) wrong.push(`waiting-person=${screen.person} want ${wantPerson}`);
  if (screen.worker !== wantWorker) wrong.push(`waiting-worker=${screen.worker} want ${wantWorker}`);
  if (screen.datasets !== wantDatasets) wrong.push(`datasets=${screen.datasets} want ${wantDatasets}`);
  if (wrong.length) return { kind: "fail", detail: wrong.join(" | ") };
  return { kind: "pass", detail: `person=${wantPerson} worker=${wantWorker} datasets=${wantDatasets}` };
}

/** (g) Two classes, both rendered, and the one that ran out says its count is a floor.
 *
 * `scanned === 0` is the third legal reading, and it is the one the panel chooses: a sweep
 * that read nothing has no counts to report, and drawing `0 / 0` next to "no findings" is
 * exactly the borrowed reassurance doc/345 §3 rejects. So on an empty sweep the counters must
 * be *absent* (the `nothing scanned` sentence takes their place, asserted separately), and on
 * any non-empty sweep they must both be there. */
export function verdictOrphanSections(sections, totals, truncated, scanned) {
  const kinds = ["published_without_active_revision", "open_without_head"];
  if (scanned === 0) {
    const present = kinds.filter((kind) => sections[kind]);
    return present.length === 0
      ? { kind: "pass", detail: "no counters on a sweep that read nothing (0/0 would read as 'clean')" }
      : { kind: "fail", detail: `counters (${present.join(",")}) drawn on a sweep that read nothing` };
  }
  const missing = kinds.filter((kind) => !sections[kind]);
  if (missing.length) return { kind: "fail", detail: `section(s) missing: ${missing.join(",")} (zero is an answer)` };
  const wrong = [];
  for (const kind of kinds) {
    if (String(sections[kind].count) !== String(totals?.[kind] ?? 0)) {
      wrong.push(`${kind}: badge=${sections[kind].count} payload=${totals?.[kind] ?? 0}`);
    }
    if (Boolean(sections[kind].truncated) !== Boolean(truncated?.[kind])) {
      wrong.push(`${kind}: data-truncated=${sections[kind].truncated} payload=${Boolean(truncated?.[kind])}`);
    }
  }
  if (wrong.length) return { kind: "fail", detail: wrong.join(" | ") };
  return { kind: "pass", detail: kinds.map((kind) => `${kind}=${totals?.[kind] ?? 0}`).join(",") };
}

/**
 * (g) "0 findings" needs the denominator next to it, and a sweep that read nothing must not
 * borrow the reassuring sentence. Both readings are legal; silence is not.
 */
export function verdictOrphanDenominator(screen, scanned, found) {
  if (screen.checked) {
    const wrong = [];
    if (Number(screen.checked.published) !== Number(screen.payload?.scanned_published ?? 0)) {
      wrong.push(`published=${screen.checked.published} payload=${screen.payload?.scanned_published ?? 0}`);
    }
    if (Number(screen.checked.open) !== Number(screen.payload?.scanned_open ?? 0)) {
      wrong.push(`open=${screen.checked.open} payload=${screen.payload?.scanned_open ?? 0}`);
    }
    if (wrong.length) return { kind: "fail", detail: `denominator disagrees: ${wrong.join(", ")}` };
    return { kind: "pass", detail: `denominator=${screen.checked.published}+${screen.checked.open}` };
  }
  if (screen.nothingScanned && scanned === 0) {
    return { kind: "pass", detail: "sweep read nothing and says so (not 'no findings')" };
  }
  return {
    kind: "fail",
    detail: `no denominator and no 'nothing scanned' sentence (scanned=${scanned}, findings=${found}): ` +
      "an empty sweep and a clean sweep would read alike",
  };
}

/** (g) The reconciler reports; it does not repair. A button here would be a second write path. */
export function verdictNoRepairButtons(buttons) {
  if (buttons.length) return { kind: "fail", detail: `orphan panel offers ${buttons.length} button(s): ${buttons.map((b) => b.text).slice(0, 3).join(",")}` };
  return { kind: "pass", detail: "no action button in the orphan panel" };
}

/** (a) The row list is the payload's list, in the payload's order (both say "newest first"). */
export function verdictRowsMatch(screen, payload) {
  const want = payload.map((item) => `${item.source_key}#${item.source_event_seq}`);
  if (screen.length !== want.length) {
    return { kind: "fail", detail: `rendered ${screen.length} row(s), payload ${want.length}: ${want.slice(0, 3).join(",")}` };
  }
  const wrong = screen.findIndex((key, index) => key !== want[index]);
  if (wrong >= 0) return { kind: "fail", detail: `row ${wrong}: screen=${screen[wrong]} payload=${want[wrong]}` };
  return { kind: "pass", detail: `${want.length} row(s) in payload order` };
}

export function verdictEmptyState(screen) {
  if (screen.rows > 0) {
    return screen.emptyVisible
      ? { kind: "fail", detail: `${screen.rows} row(s) and an empty-state sentence at the same time` }
      : { kind: "pass", detail: `${screen.rows} row(s), empty state absent` };
  }
  if (!screen.emptyVisible) {
    return { kind: "fail", detail: "no rows and no empty sentence: the panel says nothing" };
  }
  // The two sentences answer two different questions — "nothing is unfinished" vs "your
  // filter matched nothing". Borrowing the second on the default view turns an empty queue
  // into a filter that happened to miss.
  const filtered = /该状态下没有事件|no events in this state/i.test(screen.text);
  if (screen.status === "open" && filtered) {
    return { kind: "fail", detail: `the default view borrowed the filtered sentence: "${screen.text.slice(0, 60)}"` };
  }
  return { kind: "pass", detail: screen.text.slice(0, 60) };
}

// ---------------------------------------------------------------------------
// selftest
// ---------------------------------------------------------------------------
function selftest() {
  const cases = [];
  const expect = (label, verdict, want) => {
    const ok = verdict.kind === want;
    cases.push({ label, ok, detail: verdict.detail });
    console.log(`${ok ? "ok  " : "FAIL"} ${label} — ${verdict.kind}${ok ? "" : ` (want ${want})`}: ${String(verdict.detail).slice(0, 160)}`);
  };

  expect("default view keeps open rows", verdictDefaultView(["pending", "staged", "failed"]), "pass");
  expect("a published row in the default view", verdictDefaultView(["pending", "published"]), "fail");
  expect("requeue gate agrees", verdictRequeueGate([
    { key: "a#1", status: "failed", canRequeue: true, button: true },
    { key: "b#1", status: "pending", canRequeue: false, button: false },
  ]), "pass");
  expect("button on a live event", verdictRequeueGate([
    { key: "b#1", status: "pending", canRequeue: false, button: true },
  ]), "fail");
  expect("missing button on a dead letter", verdictRequeueGate([
    { key: "a#1", status: "failed", canRequeue: true, button: false },
  ]), "fail");
  expect("dismiss gate agrees", verdictDismissGate([
    { key: "a#1", status: "failed", canDismiss: true, dismissButton: true },
    { key: "b#1", status: "staged", canDismiss: false, dismissButton: false },
  ]), "pass");
  // The defect this pair exists for: one boolean read for both buttons. Both rows below pass
  // `verdictRequeueGate` has nothing to do with it — a panel answering dismiss from
  // `can_requeue` renders the wrong press on both.
  expect("dismiss offered where only requeue was allowed", verdictDismissGate([
    { key: "a#1", status: "failed", canDismiss: false, dismissButton: true },
  ]), "fail");
  expect("no dismiss on a dismissable dead letter", verdictDismissGate([
    { key: "a#1", status: "failed", canDismiss: true, dismissButton: false },
  ]), "fail");
  expect("revision repeats the number", verdictRevision([{ key: "a#1", revision: 7, text: "版本 7" }]), "fail");
  expect("revision 7 printed as 7", verdictRevision([{ key: "a#1", revision: 7, text: "7" }]), "pass");
  expect("null revision printed as 0", verdictRevision([{ key: "a#1", revision: null, text: "0" }]), "fail");
  expect("null revision as a sentence", verdictRevision([{ key: "a#1", revision: null, text: "未关联版本" }]), "pass");
  expect("truncation shown when truncated", verdictTruncation(true, true, "items"), "pass");
  expect("silent truncation", verdictTruncation(false, true, "items"), "fail");
  expect("notice without truncation", verdictTruncation(true, false, "items"), "fail");
  expect("headline agrees", verdictBacklogHeadline({ person: "3", worker: "4", datasets: "2" },
    { failed: 3, pending: 1, staged: 3, datasets: 2 }), "pass");
  expect("headline counts only failed", verdictBacklogHeadline({ person: "7", worker: "4", datasets: "2" },
    { failed: 3, pending: 1, staged: 3, datasets: 2 }), "fail");
  expect("headline counts only pending", verdictBacklogHeadline({ person: "3", worker: "1", datasets: "2" },
    { failed: 3, pending: 1, staged: 3, datasets: 2 }), "fail");
  expect("an empty queue is a sentence, not three zeroes", verdictBacklogHeadline({ quiet: true },
    { failed: 0, pending: 0, staged: 0, datasets: 0 }), "pass");
  expect("a quiet sentence over a backlog", verdictBacklogHeadline({ quiet: true },
    { failed: 2, pending: 0, staged: 0, datasets: 1 }), "fail");
  expect("neither badges nor a sentence", verdictBacklogHeadline({}, { failed: 0, pending: 0, staged: 0, datasets: 0 }), "fail");
  const goodSections = {
    published_without_active_revision: { count: 2, truncated: false },
    open_without_head: { count: 0, truncated: true },
  };
  expect("two orphan sections", verdictOrphanSections(goodSections,
    { published_without_active_revision: 2, open_without_head: 0 }, { published_without_active_revision: false, open_without_head: true }), "pass");
  expect("a merged orphan section", verdictOrphanSections({ published_without_active_revision: { count: 2, truncated: false } },
    { published_without_active_revision: 2, open_without_head: 0 }, {}), "fail");
  expect("a count that drifted from the payload", verdictOrphanSections(goodSections,
    { published_without_active_revision: 3, open_without_head: 0 }, { published_without_active_revision: false, open_without_head: true }), "fail");
  expect("one truncation flag for both classes", verdictOrphanSections(goodSections,
    { published_without_active_revision: 2, open_without_head: 0 }, { published_without_active_revision: true, open_without_head: true }), "fail");
  expect("no counters on an empty sweep", verdictOrphanSections({},
    { published_without_active_revision: 0, open_without_head: 0 }, {}, 0), "pass");
  expect("counters drawn on an empty sweep", verdictOrphanSections(goodSections,
    { published_without_active_revision: 0, open_without_head: 0 }, {}, 0), "fail");
  expect("denominator on screen", verdictOrphanDenominator(
    { checked: { published: "9", open: "4" }, payload: { scanned_published: 9, scanned_open: 4 } }, 13, 2), "pass");
  expect("denominator that drifted", verdictOrphanDenominator(
    { checked: { published: "1", open: "4" }, payload: { scanned_published: 9, scanned_open: 4 } }, 13, 2), "fail");
  expect("empty sweep says it read nothing", verdictOrphanDenominator({ nothingScanned: true }, 0, 0), "pass");
  expect("empty sweep borrowing 'no findings'", verdictOrphanDenominator({}, 0, 0), "fail");
  expect("a repair button", verdictNoRepairButtons([{ text: "修复" }]), "fail");
  expect("no repair button", verdictNoRepairButtons([]), "pass");
  const payload = [{ source_key: "a.md", source_event_seq: 2 }, { source_key: "b.md", source_event_seq: 1 }];
  expect("rows match the payload", verdictRowsMatch(["a.md#2", "b.md#1"], payload), "pass");
  expect("a row the payload does not have", verdictRowsMatch(["a.md#2", "c.md#1"], payload), "fail");
  expect("rows reordered", verdictRowsMatch(["b.md#1", "a.md#2"], payload), "fail");
  expect("empty default view with its own sentence",
    verdictEmptyState({ rows: 0, emptyVisible: true, status: "open", text: "没有未完成的变更：这个数据集的队列是空的。" }), "pass");
  expect("empty default view borrowing the filtered sentence",
    verdictEmptyState({ rows: 0, emptyVisible: true, status: "open", text: "该状态下没有事件。" }), "fail");
  expect("a filtered view may use the filtered sentence",
    verdictEmptyState({ rows: 0, emptyVisible: true, status: "published", text: "该状态下没有事件。" }), "pass");
  expect("rows and an empty sentence at once",
    verdictEmptyState({ rows: 2, emptyVisible: true, status: "open", text: "没有未完成的变更：这个数据集的队列是空的。" }), "fail");
  expect("rows with no empty sentence", verdictEmptyState({ rows: 2, emptyVisible: false, status: "open", text: "" }), "pass");
  expect("neither rows nor a sentence", verdictEmptyState({ rows: 0, emptyVisible: false, status: "open", text: "" }), "fail");

  const failed = cases.filter((entry) => !entry.ok).length;
  console.log(`\nui_change_events_probe selftest: ${cases.length - failed}/${cases.length} cases`);
  return failed === 0 ? 0 : 1;
}

if (process.argv.includes("--selftest")) {
  process.exit(selftest());
}

const { createRequire } = await import("node:module");
const { fileURLToPath } = await import("node:url");
const require = createRequire(fileURLToPath(new URL("../../../web/package.json", import.meta.url)));
const { chromium } = require("playwright");

const missing = [["RGX_BASE", env("RGX_BASE")], ["RGX_USER", env("RGX_USER")], ["RGX_PASSWORD", env("RGX_PASSWORD")]]
  .filter(([, value]) => !value)
  .map(([name]) => name);
if (missing.length) {
  console.error(`ui_change_events_probe: missing ${missing.join(", ")} — this suite holds no host and no credential, so a run without them is a setup problem (exit 2), not a verdict`);
  process.exit(2);
}

const BASE = env("RGX_BASE").replace(/\/+$/, "");
const USER = env("RGX_USER");
const PASSWORD = env("RGX_PASSWORD");
const OUTDIR = process.argv[2] && !process.argv[2].startsWith("--") ? process.argv[2] : "tmp/ui-change-events";
mkdirSync(OUTDIR, { recursive: true });

const report = { base: BASE, checks: [], consoleErrors: [] };
const apply = (name, verdict) => {
  if (verdict.kind === "skip") {
    // Never a pass: a case that did not happen is counted, printed, and excluded from the
    // floor. Silence here is how a suite starts certifying what it never looked at.
    report.checks.push({ name, kind: "unchecked", detail: verdict.detail });
    console.log(`SKIP  ${name}  — ${String(verdict.detail).slice(0, 300)}`);
    return;
  }
  report.checks.push({ name, kind: verdict.kind, detail: verdict.detail });
  console.log(`${verdict.kind === "pass" ? "PASS" : "FAIL"}  ${name}  — ${String(verdict.detail).slice(0, 300)}`);
};
const skip = (detail) => ({ kind: "skip", detail });

const api = async (method, path, body, token) => {
  const res = await fetch(BASE + path, {
    method,
    headers: { "Content-Type": "application/json", ...(token ? { Authorization: "Bearer " + token } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  return { status: res.status, body: await res.json().catch(() => ({})) };
};

const token = (await api("POST", "/api/v1/auth/login", { username: USER, password: PASSWORD })).body?.data?.token;
if (!token) {
  console.error("ui_change_events_probe: login failed — setup problem, not a verdict");
  process.exit(2);
}

// Ground truth first, screen second: every assertion below compares the DOM against the same
// deployment's payload, so a red means the two sides disagree rather than "I guessed".
const feed = (await api("GET", "/api/v1/change-events?limit=20", undefined, token)).body?.data;
const queueRoutesExist = feed !== undefined;
const orphans = (await api("GET", "/api/v1/change-events/orphans?limit=20", undefined, token)).body?.data;

// The dataset to open: the one with the most dead letters, else the first in the backlog,
// else any dataset at all (the panel's empty state is still worth a look).
const backlogRows = feed?.datasets ?? [];
// `/datasets` answers with the array itself while the queue reads answer with `{items}`. Read
// both: assuming `{items}` made this probe report "no dataset on this host" on a host that has
// datasets (found 2026-12-01 on 151), and a setup failure that looks like an empty host is the
// most expensive kind of skip.
const datasetList = (await api("GET", "/api/v1/datasets?page=1&page_size=1", undefined, token)).body?.data;
const listedDatasets = Array.isArray(datasetList) ? datasetList : (datasetList?.items ?? []);
const candidateId = process.argv.includes("--dataset")
  ? process.argv[process.argv.indexOf("--dataset") + 1]
  : (backlogRows[0]?.dataset_id ?? listedDatasets[0]?.id);
if (!candidateId) {
  console.error("ui_change_events_probe: no dataset on this host — there is nothing to render, so this run measures nothing (exit 2)");
  process.exit(2);
}
const listing = (await api("GET", `/api/v1/datasets/${candidateId}/change-events?status=open&limit=50`, undefined, token)).body?.data;
console.log(`dataset=${candidateId} open_rows=${listing?.items?.length ?? 0} backlog_datasets=${backlogRows.length} ` +
  `orphans=${orphans ? "readable" : "404"}`);

const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 1680, height: 1000 }, locale: "zh-CN" });
const page = await ctx.newPage();
page.on("console", (m) => {
  if (m.type() === "error") report.consoleErrors.push(m.text().slice(0, 300));
});
page.on("pageerror", (error) => report.consoleErrors.push(String(error).slice(0, 300)));

await page.goto(BASE + "/#/login", { waitUntil: "networkidle" });
await page.fill('input[name="username"]', USER);
await page.fill('input[name="password"]', PASSWORD);
await page.click('button:has-text("登录")');
await page.waitForTimeout(2500);

const shot = async (name) => {
  await page.screenshot({ path: `${OUTDIR}/${name}.png`, fullPage: true }).catch(() => {});
};

// --- the dataset queue panel -------------------------------------------------
await page.goto(`${BASE}/#/datasets/${candidateId}/show`, { waitUntil: "networkidle" });
await page.getByTestId("change-events-panel").first().waitFor({ state: "visible", timeout: 20000 }).catch(() => {});
// The panel paints a skeleton before its own request resolves; racing that is how a probe
// reports "no rows" against a list that arrives two seconds later.
await page
  .locator("[data-testid='change-events-row'], [data-testid='change-events-empty'], [data-testid='change-events-error']")
  .first()
  .waitFor({ timeout: 20000 })
  .catch(() => {});
await shot("dataset-change-events");

const panelVisible = await page.getByTestId("change-events-panel").first().isVisible().catch(() => false);
apply("the dataset page renders the queue panel at all", {
  kind: panelVisible ? "pass" : "fail",
  detail: panelVisible
    ? "testid=change-events-panel present"
    : "no change-events-panel in the DOM — this bundle predates doc/343, or the panel threw",
});

if (panelVisible) {
  const filterValue = await page.getByTestId("change-events-filter").inputValue().catch(() => "");
  apply("the panel opens on the unfinished queue, not on a terminal state", {
    kind: filterValue === "open" ? "pass" : "fail",
    detail: `filter=${filterValue || "(missing)"}`,
  });

  const domRows = await page.getByTestId("change-events-row").evaluateAll((nodes) =>
    nodes.map((node) => ({
      status: node.getAttribute("data-status") || "",
      key: `${node.querySelector("[data-testid='change-events-source-key']")?.textContent ?? ""}#` +
        `${(node.querySelector("[data-testid='change-events-seq']")?.textContent ?? "").replace(/[^0-9]/g, "")}`,
      revisionText: node.querySelector("[data-testid='change-events-revision']")?.textContent ?? "",
      button: Boolean(node.querySelector("[data-testid='change-events-requeue']")),
      dismissButton: Boolean(node.querySelector("[data-testid='change-events-dismiss']")),
    })),
  );
  apply("the default view holds only unfinished events (dead letters included)", verdictDefaultView(domRows.map((row) => row.status)));

  const emptyVisible = await page.getByTestId("change-events-empty").isVisible().catch(() => false);
  const emptyText = emptyVisible ? await page.getByTestId("change-events-empty").innerText() : "";
  apply("an empty queue is a sentence, not a reassuring zero",
    verdictEmptyState({ rows: domRows.length, emptyVisible, status: filterValue, text: emptyText }));

  if (!listing) {
    apply("the rendered rows are the payload's rows", skip("this dataset's queue endpoint did not answer"));
  } else {
    apply("the rendered rows are the payload's rows", verdictRowsMatch(domRows.map((row) => row.key), listing.items ?? []));
    apply("the requeue button is the backend's answer, not the client's opinion",
      domRows.length
        ? verdictRequeueGate(domRows.map((row, index) => ({
            key: row.key,
            status: row.status,
            canRequeue: Boolean((listing.items ?? [])[index]?.can_requeue),
            button: row.button,
          })))
        : skip("no row on this dataset: the button has nothing to gate"));
    apply("the dismiss button is the backend's answer too, from its own field",
      domRows.length
        ? verdictDismissGate(domRows.map((row, index) => ({
            key: row.key,
            status: row.status,
            canDismiss: Boolean((listing.items ?? [])[index]?.can_dismiss),
            dismissButton: row.dismissButton,
          })))
        : skip("no row on this dataset: the button has nothing to gate"));
    apply("a null revision is a sentence, not a zero", verdictRevision(domRows.map((row, index) => ({
      key: row.key,
      revision: (listing.items ?? [])[index]?.ledger_revision ?? null,
      text: row.revisionText,
    }))));
    const noticeVisible = await page.getByTestId("change-events-truncated").isVisible().catch(() => false);
    apply("truncation is printed and no total is invented", verdictTruncation(noticeVisible, listing.truncated, "items"));
  }

  // (c) The reason box is not a confirmation box. This is a real interaction, not a DOM read:
  // whitespace alone must keep submit disabled, because "   " is what a person types when they
  // are clicking through a dialog they were told to click through.
  const requeueRow = page.locator("[data-testid='change-events-row'][data-status='failed']").first();
  if ((await requeueRow.count()) === 0) {
    apply("the reason box refuses to submit a blank reason", skip("no dead letter on this dataset: the form is unreachable"));
  } else {
    await requeueRow.getByTestId("change-events-requeue").click({ timeout: 5000 }).catch(() => {});
    const formVisible = await page.getByTestId("change-events-requeue-form").first().isVisible().catch(() => false);
    if (!formVisible) {
      apply("the reason box refuses to submit a blank reason", {
        kind: "fail",
        detail: "pressing 重新入队 on a dead letter opened no form (doc/343 rule: the button is the route's permission)",
      });
    } else {
      await page.getByTestId("change-events-requeue-reason").fill("    ");
      await shot("requeue-form-blank");
      const blankDisabled = await page.getByTestId("change-events-requeue-submit").isDisabled();
      // Then a real reason, and cancel — this probe must not restart anybody's failed work.
      await page.getByTestId("change-events-requeue-reason").fill("live 探针：只验证按钮门，不提交");
      const filledEnabled = await page.getByTestId("change-events-requeue-submit").isEnabled();
      await page.getByTestId("change-events-requeue-cancel").click({ timeout: 5000 }).catch(() => {});
      apply("the reason box refuses to submit a blank reason", {
        kind: blankDisabled && filledEnabled ? "pass" : "fail",
        detail: `blank disabled=${blankDisabled} filled enabled=${filledEnabled}`,
      });
    }
  }

  // (b/c, second verdict) The dismiss press must reach a box with the same blank rule, and this
  // probe must never send it: dismissing is terminal and irreversible (doc/411 T28), so a probe
  // that clicked submit would bury a real dead letter as a side effect of measuring a screen.
  if ((await requeueRow.count()) === 0) {
    apply("the dismiss box is reachable and refuses a blank reason", skip("no dead letter on this dataset"));
  } else {
    const dismissVisible = await requeueRow.getByTestId("change-events-dismiss").isVisible().catch(() => false);
    if (!dismissVisible) {
      apply("the dismiss box is reachable and refuses a blank reason", {
        kind: "fail",
        detail: "no 终止 button on a failed row — this bundle predates doc/411 T28, or the row overrode can_dismiss",
      });
    } else {
      await requeueRow.getByTestId("change-events-dismiss").click({ timeout: 5000 }).catch(() => {});
      const dismissFormVisible = await page.getByTestId("change-events-dismiss-form").first().isVisible().catch(() => false);
      if (!dismissFormVisible) {
        apply("the dismiss box is reachable and refuses a blank reason", {
          kind: "fail",
          detail: "pressing 终止 on a dead letter opened no form",
        });
      } else {
        // One box at a time: the requeue form must not still be on screen beside it.
        const requeueStillOpen = await page.getByTestId("change-events-requeue-form").first().isVisible().catch(() => false);
        await page.getByTestId("change-events-dismiss-reason").fill("    ");
        await shot("dismiss-form-blank");
        const blankDisabled = await page.getByTestId("change-events-dismiss-submit").isDisabled();
        await page.getByTestId("change-events-dismiss-reason").fill("live 探针：只验证按钮门，不提交");
        const dismissFilledEnabled = await page.getByTestId("change-events-dismiss-submit").isEnabled();
        await page.getByTestId("change-events-dismiss-cancel").click({ timeout: 5000 }).catch(() => {});
        const closedAfterCancel = (await page.getByTestId("change-events-dismiss-form").count()) === 0;
        apply("the dismiss box is reachable and refuses a blank reason", {
          kind: blankDisabled && dismissFilledEnabled && !requeueStillOpen && closedAfterCancel ? "pass" : "fail",
          detail:
            `blank disabled=${blankDisabled} filled enabled=${dismissFilledEnabled}` +
            ` requeue form still open=${requeueStillOpen} closed after cancel=${closedAfterCancel}`,
        });
      }
    }
  }
}

// --- the workspace backlog ("有人在等") --------------------------------------
await page.goto(BASE + "/#/knowledge-freshness", { waitUntil: "networkidle" });
await page.getByTestId("change-event-backlog").first().waitFor({ state: "visible", timeout: 20000 }).catch(() => {});
await page
  .locator("[data-testid='change-event-backlog-empty'], [data-testid='change-event-backlog-waiting-person'], [data-testid='change-event-backlog-error']")
  .first()
  .waitFor({ timeout: 20000 })
  .catch(() => {});
await shot("knowledge-freshness-backlog");

const backlogVisible = await page.getByTestId("change-event-backlog").first().isVisible().catch(() => false);
apply("the freshness center carries the workspace queue", {
  kind: backlogVisible ? "pass" : "fail",
  detail: backlogVisible ? "testid=change-event-backlog present" : "no change-event-backlog at /#/knowledge-freshness (bundle predates doc/344)",
});

if (backlogVisible) {
  if (!queueRoutesExist) {
    apply("the headline readings are the payload's", skip("this deployment's /change-events answered 404"));
    apply("the per-dataset rows are the payload's", skip("this deployment's /change-events answered 404"));
  } else {
    const headlineRow = page.getByTestId("change-event-backlog-waiting-person");
    const headlineQuiet = await page.getByTestId("change-event-backlog-empty").isVisible().catch(() => false);
    const headline = (await headlineRow.count()) === 0
      ? { quiet: headlineQuiet }
      : await headlineRow.evaluate((node) => ({
        person: node.getAttribute("data-count") || "",
        worker: (node.parentElement?.querySelector("[data-testid='change-event-backlog-waiting-worker']")?.getAttribute("data-count")) || "",
        datasets: (node.parentElement?.querySelector("[data-testid='change-event-backlog-datasets']")?.textContent ?? "").replace(/[^0-9]/g, ""),
        quiet: false,
      })).catch(() => ({}));
    apply("the headline readings are the payload's", verdictBacklogHeadline(headline, feed?.totals));

    const renderedRows = await page.getByTestId("change-event-backlog-row").count();
    apply("the per-dataset rows are the payload's", {
      kind: renderedRows === backlogRows.length ? "pass" : "fail",
      detail: `rendered=${renderedRows} payload=${backlogRows.length}`,
    });
    const datasetsNotice = await page.getByTestId("change-event-backlog-datasets-truncated").isVisible().catch(() => false);
    apply("the per-dataset section says when it truncated", verdictTruncation(datasetsNotice, feed?.datasets_truncated, "datasets"));
    const itemsNotice = await page.getByTestId("change-event-backlog-truncated").isVisible().catch(() => false);
    apply("the item list says when it truncated", verdictTruncation(itemsNotice, feed?.truncated, "items"));

    const quiet = await page.getByTestId("change-event-backlog-empty").isVisible().catch(() => false);
    const nothingWaiting = (feed?.totals?.failed ?? 0) + (feed?.totals?.pending ?? 0) + (feed?.totals?.staged ?? 0) === 0;
    apply("an idle workspace says so instead of drawing zeroes", {
      kind: quiet === nothingWaiting ? "pass" : "fail",
      detail: `quiet=${quiet} payload empty=${nothingWaiting}`,
    });
  }
}

// --- the reconciler's reader -------------------------------------------------
const orphansVisible = await page.getByTestId("change-event-orphans").first().isVisible().catch(() => false);
apply("the freshness center carries the reconciler's findings", {
  kind: orphansVisible ? "pass" : "fail",
  detail: orphansVisible ? "testid=change-event-orphans present" : "no change-event-orphans at /#/knowledge-freshness (bundle predates doc/345)",
});

if (orphansVisible) {
  await page.getByTestId("change-event-orphans").first().scrollIntoViewIfNeeded().catch(() => {});
  await shot("knowledge-freshness-orphans");
  const sections = {};
  for (const kind of ["published_without_active_revision", "open_without_head"]) {
    const badge = page.getByTestId(`change-event-orphans-count-${kind}`);
    if ((await badge.count()) > 0) {
      sections[kind] = {
        count: (await badge.getAttribute("data-count")) || "",
        truncated: (await badge.getAttribute("data-truncated")) === "true",
      };
    }
  }
  if (!orphans) {
    apply("the two kinds are two sections with two counters", skip("this deployment's /change-events/orphans answered 404"));
  } else {
    apply("the two kinds are two sections with two counters",
      verdictOrphanSections(sections, orphans.totals, {
        published_without_active_revision: orphans.published_truncated,
        open_without_head: orphans.open_truncated,
      }, (orphans.checked?.scanned_published ?? 0) + (orphans.checked?.scanned_open ?? 0)));

    const checkedText = await page.getByTestId("change-event-orphans-checked").first().textContent().catch(() => "");
    const numbers = (checkedText || "").match(/\d+/g) ?? [];
    const nothingScanned = await page.getByTestId("change-event-orphans-nothing-scanned").isVisible().catch(() => false);
    apply("'no findings' carries the denominator, and an empty sweep does not borrow it",
      verdictOrphanDenominator(
        { checked: numbers.length >= 2 ? { published: numbers[0], open: numbers[1] } : null, nothingScanned, payload: orphans.checked },
        (orphans.checked?.scanned_published ?? 0) + (orphans.checked?.scanned_open ?? 0),
        (orphans.totals?.published_without_active_revision ?? 0) + (orphans.totals?.open_without_head ?? 0),
      ));

    const buttons = await page.getByTestId("change-event-orphans").locator("button").evaluateAll((nodes) =>
      nodes
        .filter((node) => !/refresh/i.test(node.getAttribute("data-testid") || ""))
        .map((node) => ({ text: (node.textContent || "").trim().slice(0, 20) })),
    );
    apply("the reconciler reports and does not repair", verdictNoRepairButtons(buttons));

    const deletedRows = await page.locator("[data-testid='change-event-orphans-row-deleted']").count();
    const deletedInPayload = (orphans.items ?? []).filter((item) => item.dataset_deleted).length;
    const shownRows = await page.getByTestId("change-event-orphans-row").count();
    apply("a finding whose dataset is gone says so instead of linking nowhere", {
      kind: deletedRows === Math.min(deletedInPayload, shownRows) ? "pass" : "fail",
      detail: `screen=${deletedRows} payload=${deletedInPayload} rows=${shownRows}`,
    });
  }
}

apply("the console stayed free of errors", {
  kind: report.consoleErrors.length === 0 ? "pass" : "fail",
  detail: report.consoleErrors.length ? report.consoleErrors.slice(0, 3).join(" | ") : "no console errors",
});

await browser.close();
writeFileSync(`${OUTDIR}/report.json`, JSON.stringify(report, null, 2));

const measured = report.checks.filter((check) => check.kind !== "unchecked");
const passed = measured.filter((check) => check.kind === "pass").length;
const failed = measured.length - passed;
console.log(`\n${passed}/${measured.length} measured PASS (floor ${MEASURED_FLOOR}) — evidence in ${OUTDIR}`);
if (measured.length < MEASURED_FLOOR) {
  console.error(`below the measurement floor: ${measured.length} < ${MEASURED_FLOOR} — INCOMPLETE, not a pass`);
  process.exit(2);
}
process.exit(failed === 0 ? 0 : 1);

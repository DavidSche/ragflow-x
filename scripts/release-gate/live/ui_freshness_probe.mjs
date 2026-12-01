// Drive the P0a freshness surface in a real browser: the dataset detail panel, the
// workspace-wide knowledge freshness center, and the per-document evidence page that the
// backend's `view_status` action points at — all against a live deployment.
//
// Why a browser at all, when `freshness_contract.py` already checks the payloads: the
// contract suite proves the API tells the truth, and the vitest suite proves the component
// repeats it — but neither proves the bundle on the host is the bundle that has the panel.
// A stale image serving `index-old.js` passes both and shows nothing. So this probe asserts
// on the rendered DOM, and it fails loudly when the panel is absent rather than skipping.
//
// The four rules it re-checks on screen (they are the ones a "nice" UI breaks):
//   a. three separate dimension cards, no aggregate verdict, no score;
//   b. `unknown` is rendered muted, never with the success tone;
//   c. every action chip comes from the backend list, and an unservable one is not a button;
//   d. loading / failure / empty are three different screens (only the "populated" one and
//      the empty case are reachable here; failure needs a hostile host).
//
// Usage: node scripts/release-gate/live/ui_freshness_probe.mjs <outdir> [--dataset <id>]
//        node scripts/release-gate/live/ui_freshness_probe.mjs --selftest
//
// Environment (never committed): RGX_BASE, RGX_USER, RGX_PASSWORD required.
// Exit: 0 all measured PASS, 1 a measured case failed, 2 setup problem or below floor.
import { mkdirSync, writeFileSync } from "node:fs";

const MEASURED_FLOOR = 13;

const env = (...names) => {
  for (const name of names) {
    const value = process.env[name];
    if (value !== undefined && value !== "") return value;
  }
  return undefined;
};

// ---------------------------------------------------------------------------
// Pure assertions. Each takes what the DOM says and returns a verdict, so the
// selftest can exercise them against fabricated DOM readings.
// ---------------------------------------------------------------------------

/**
 * An aggregate verdict is a *number attached to* a total, not the word "total". The panel's
 * own subtitle says "no total score" — a check that failed on the noun would punish the
 * honest sentence and would push the next person to delete the sentence instead of the score.
 * First run of this probe did exactly that, so: require digits.
 */
const AGGREGATE = /(?:总分|总评分|总体新鲜度|综合评分|freshness\s*score|overall\s*(?:freshness|score)).{0,8}?\d{1,3}/i;

/** Three cards, each naming a different dimension, and no number claiming to be the total. */
export function verdictDimensions(cards, containerText) {
  const unique = new Set(cards);
  if (cards.length !== 3) return { kind: "fail", detail: `expected 3 dimension cards, saw ${cards.length} (${cards.join(",") || "none"})` };
  if (unique.size !== 3) return { kind: "fail", detail: `dimensions collapsed into ${unique.size} card(s): ${cards.join(",")}` };
  const hit = containerText.find((text) => AGGREGATE.test(text));
  if (hit) {
    const match = AGGREGATE.exec(hit);
    return { kind: "fail", detail: `an aggregate verdict reached the screen: "${String(match && match[0]).slice(0, 120)}"` };
  }
  return { kind: "pass", detail: `cards=${cards.join(",")}` };
}

/**
 * `unknown` must not wear the success tone. The badge carries `data-state`, so the check is
 * on the class list: the primary background is the healthy look, and seeing it on an unknown
 * badge is exactly the "not measured reads as fine" bug.
 */
export function verdictUnknownTone(badges) {
  const unknown = badges.filter((badge) => badge.state === "unknown");
  if (unknown.length === 0) return { kind: "fail", detail: "no unknown badge on screen — this fixture should have some" };
  const painted = unknown.filter((badge) => /bg-primary/.test(badge.className));
  if (painted.length) return { kind: "fail", detail: `${painted.length}/${unknown.length} unknown badges use the success tone` };
  return { kind: "pass", detail: `${unknown.length} unknown badge(s), all muted` };
}

/** The backend decides which actions exist; the UI may not invent one, nor hide one it got. */
export function verdictActions(chips, buttons, advertised) {
  const rendered = chips.map((chip) => chip.action);
  const missing = advertised.filter((action) => !rendered.includes(action));
  if (missing.length) return { kind: "fail", detail: `backend advertised ${missing.join(",")} but the UI dropped it` };
  const invented = rendered.filter((action) => !advertised.includes(action));
  if (invented.length) return { kind: "fail", detail: `UI invented ${invented.join(",")}` };
  const unservableAsButton = buttons.filter((button) => advertised.includes(button.action));
  if (unservableAsButton.length) return { kind: "fail", detail: `unservable action(s) rendered as buttons: ${unservableAsButton.map((b) => b.action).join(",")}` };
  return { kind: "pass", detail: `chips=${rendered.join(",") || "none"} buttons=${buttons.length}` };
}

/**
 * The evidence page must print the payload's states, not its own opinion. Every dimension
 * card carries `data-state`; the ground truth is the same field in the API answer.
 */
export function verdictStates(screen, payload) {
  const keys = Object.keys(payload || {});
  const wrong = keys.filter((key) => screen[key] !== payload[key]);
  if (keys.length !== 3) return { kind: "fail", detail: `expected 3 dimensions in the payload, saw ${keys.length}` };
  if (wrong.length) {
    return { kind: "fail", detail: wrong.map((key) => `${key}: screen=${screen[key]} payload=${payload[key]}`).join(" | ") };
  }
  return { kind: "pass", detail: keys.map((key) => `${key}=${payload[key]}`).join(",") };
}

/**
 * A timestamp the backend did not produce must be rendered as absent, never as zero. The
 * rows carry `data-produced`; a row for a null payload timestamp that claims to be produced
 * (or a non-null one that claims not to be) means the page is inventing data.
 */
export function verdictTimeline(rows, payloadTimeline) {
  if (!rows.length) return { kind: "fail", detail: "no timeline rows on screen" };
  const mismatched = rows.filter((row) => {
    const field = row.field;
    const at = payloadTimeline?.[field];
    const produced = at !== null && at !== undefined;
    return (row.produced === true) !== produced;
  });
  if (mismatched.length) {
    return { kind: "fail", detail: mismatched.map((r) => `${r.field}: produced=${r.produced}`).join(", ") };
  }
  const missing = rows.filter((row) => row.produced === false).length;
  return { kind: "pass", detail: `${rows.length} rows, ${missing} shown as not produced` };
}

/**
 * The deployment reading (doc/339 §5.6/§5.7) is the other half of "tell the truth about what is
 * deployed": `apply` and `heartbeat` are separate facts, and the panel must repeat both. The
 * panel publishes the backend's own words as `data-apply` / `data-heartbeat`, so this compares
 * vocabulary to vocabulary instead of matching localized strings.
 */
export function verdictDeployment(screen, payload) {
  if (!payload || !payload.apply || !payload.heartbeat) {
    return { kind: "fail", detail: "the API answer has no deployment_state{apply,heartbeat}" };
  }
  if (!screen || !screen.apply || !screen.heartbeat) {
    return { kind: "fail", detail: "the settings page rendered no data-apply/data-heartbeat" };
  }
  const wrong = ["apply", "heartbeat"].filter((key) => screen[key] !== payload[key]);
  if (wrong.length) {
    return { kind: "fail", detail: wrong.map((key) => `${key}: screen=${screen[key]} api=${payload[key]}`).join(" | ") };
  }
  return { kind: "pass", detail: `apply=${payload.apply}, heartbeat=${payload.heartbeat}` };
}

/**
 * The wiring canary. `RefreshRuntimeHeartbeat` has a unit test, but nothing in the unit suite
 * can prove `cmd/server` actually started the loop — and that is exactly the defect that made
 * `applied_fresh` unreachable for weeks (doc/339 §5.7 D2). A host that answers this endpoint
 * with `heartbeat=stale` is either misconfigured or not running the loop; both are worth a red.
 */
export function verdictHeartbeatFresh(payload) {
  const heartbeat = payload?.heartbeat;
  if (heartbeat === "fresh") return { kind: "pass", detail: "heartbeat=fresh (the process is reporting itself)" };
  return {
    kind: "fail",
    detail: `heartbeat=${heartbeat ?? "missing"} — no live process is refreshing its own runtime instance row (is startRuntimeHeartbeat wired?)`,
  };
}

/**
 * Expired rows may be shown, but they must not vote. When the API says it ignored some, the
 * page has to say so too — otherwise the reading looks like it was computed from rows the
 * operator can still see, which is precisely the confusion N-03 was.
 */
export function verdictIgnored(payload, screen, expiredBadges) {
  if (!payload || !payload.ignored) return { kind: "unchecked", detail: "this host has no expired instance (nothing to check)" };
  const shown = Number(screen?.ignored ?? 0);
  if (shown !== payload.ignored) {
    return { kind: "fail", detail: `page shows ignored=${screen?.ignored}, API ignored=${payload.ignored}` };
  }
  if (!expiredBadges) {
    return { kind: "fail", detail: `API ignored ${payload.ignored} instance(s) but no expired row is on screen` };
  }
  return { kind: "pass", detail: `ignored=${payload.ignored}, expired rows visible and marked` };
}

/**
 * The reading must be *readable*, not just faithful: the two facts, the distribution and the
 * age are composed in the reader's language from the numbers, and the server's English
 * sentence is demoted to a raw-reading detail. Pasting `3/3 instance(s) report revision …`
 * into a Chinese page is what this guards against — and a missing heartbeat must read as
 * "never", never as "0 seconds ago".
 *
 * The age comparison is a *window*, not an equality: the page composed its number when it
 * loaded, this verdict's `payload` was fetched afterwards, and the quantity is `now - reported_at`
 * — so the page's reading is legitimately a second or two behind its own API. Comparing them with
 * `!==` made the row fail on a fast host for a reason that has nothing to do with composition
 * (live run 2026-12-02: page 4, API 3). What the row is actually about is that the age is
 * *recomposed from the payload* rather than pasted as text: a pasted server sentence still trips
 * the English-sentence check below, and a frozen/stale string drifts out of the window.
 */
export const AGE_DRIFT_SEC = 2;

export function verdictLocalizedReading(payload, screen) {
  if (!payload || !payload.apply) {
    return { kind: "fail", detail: "the API answer has no deployment_state" };
  }
  if (!screen || screen.age === null || screen.age === undefined || screen.age === "") {
    return { kind: "fail", detail: "the settings page rendered no data-newest-age-sec" };
  }
  const never = payload.newest_age_sec === null || payload.newest_age_sec === undefined;
  if (never) {
    if (screen.age !== "never") {
      return { kind: "fail", detail: `page shows newest_age_sec=${screen.age}, API says null` };
    }
  } else {
    const pageAge = Number(screen.age);
    const apiAge = Number(payload.newest_age_sec);
    if (!Number.isFinite(pageAge)) {
      return { kind: "fail", detail: `the page's data-newest-age-sec is not a number: ${screen.age}` };
    }
    if (Math.abs(apiAge - pageAge) > AGE_DRIFT_SEC) {
      return { kind: "fail", detail: `page shows newest_age_sec=${pageAge}, API says ${apiAge} (more than ${AGE_DRIFT_SEC}s apart)` };
    }
  }
  const text = screen.ageText || "";
  if (!text.trim()) {
    return { kind: "fail", detail: "the age line is empty" };
  }
  if (/instance\(s\) report revision|heartbeat\(s\) within|silent beyond/i.test(text)) {
    return { kind: "fail", detail: `the primary line is the server's English sentence, not a localized reading: ${text.slice(0, 120)}` };
  }
  if (never && /\d/.test(text)) {
    return { kind: "fail", detail: `nothing has ever reported, yet the line carries a number: ${text}` };
  }
  return { kind: "pass", detail: `newest_age_sec=${never ? "null" : payload.newest_age_sec}, localized line present` };
}

// ---------------------------------------------------------------------------
// selftest: the verdicts must be able to say no.
// ---------------------------------------------------------------------------
function selftest() {
  const cases = [];
  const expect = (name, actual, want) => {
    const ok = actual.kind === want;
    cases.push({ name, ok, detail: `${actual.kind}/${want}: ${actual.detail}` });
  };
  expect("three distinct cards pass", verdictDimensions(["sync_health", "publication", "validity"], []), "pass");
  expect("two cards fail", verdictDimensions(["sync_health", "publication", "publication"], []), "fail");
  expect("a total fails", verdictDimensions(["sync_health", "publication", "validity"], ["总体新鲜度 82 分"]), "fail");
  expect("english score fails", verdictDimensions(["sync_health", "publication", "validity"], ["Freshness score: 82"]), "fail");
  // The subtitle that says there is no total must not be mistaken for a total.
  expect("a sentence denying a total passes", verdictDimensions(["sync_health", "publication", "validity"], ["三维不合并且不设总分"]), "pass");
  expect("a wordless number in prose passes", verdictDimensions(["sync_health", "publication", "validity"], ["these three readings never merge into one"]), "pass");
  expect("muted unknown passes", verdictUnknownTone([{ state: "unknown", className: "border" }, { state: "failed", className: "bg-destructive" }]), "pass");
  expect("green unknown fails", verdictUnknownTone([{ state: "unknown", className: "bg-primary text-primary-foreground" }]), "fail");
  expect("no unknown at all fails", verdictUnknownTone([{ state: "failed", className: "bg-destructive" }]), "fail");
  expect("faithful actions pass", verdictActions([{ action: "rescan_dataset" }], [], ["rescan_dataset"]), "pass");
  expect("dropped action fails", verdictActions([], [], ["rescan_dataset"]), "fail");
  expect("invented action fails", verdictActions([{ action: "resync_source" }], [], ["rescan_dataset"]), "fail");
  expect("unservable button fails", verdictActions([{ action: "rescan_dataset" }], [{ action: "rescan_dataset" }], ["rescan_dataset"]), "fail");
  const payloadStates = { sync_health: "unknown", publication: "pending", validity: "unknown" };
  expect("faithful states pass", verdictStates(payloadStates, payloadStates), "pass");
  expect("a promoted state fails", verdictStates({ ...payloadStates, sync_health: "healthy" }, payloadStates), "fail");
  const timeline = { observed_at: "2026-11-23T04:41:19Z", staged_at: null, indexed_at: null };
  const rows = [
    { field: "observed_at", produced: true },
    { field: "staged_at", produced: false },
    { field: "indexed_at", produced: false },
  ];
  expect("faithful timeline passes", verdictTimeline(rows, timeline), "pass");
  expect("null drawn as produced fails", verdictTimeline([{ field: "indexed_at", produced: true }], timeline), "fail");
  expect("a produced timestamp drawn as absent fails", verdictTimeline([{ field: "observed_at", produced: false }], timeline), "fail");
  expect("no timeline at all fails", verdictTimeline([], timeline), "fail");
  const deployment = { apply: "applied", heartbeat: "fresh", ignored: 2 };
  expect("faithful deployment facts pass", verdictDeployment({ apply: "applied", heartbeat: "fresh" }, deployment), "pass");
  expect("a stale heartbeat drawn as fresh fails", verdictDeployment({ apply: "applied", heartbeat: "fresh" }, { ...deployment, heartbeat: "stale" }), "fail");
  expect("a merged 'degraded' word fails", verdictDeployment({ apply: "degraded", heartbeat: "stale" }, { apply: "applied", heartbeat: "stale" }), "fail");
  expect("an empty screen fails", verdictDeployment({}, deployment), "fail");
  expect("a fresh heartbeat passes the wiring canary", verdictHeartbeatFresh(deployment), "pass");
  expect("a stale heartbeat fails the wiring canary", verdictHeartbeatFresh({ ...deployment, heartbeat: "stale" }), "fail");
  expect("counted expiries pass", verdictIgnored(deployment, { ignored: "2" }, 2), "pass");
  expect("a hidden expiry count fails", verdictIgnored(deployment, { ignored: "0" }, 2), "fail");
  expect("no expired row on screen fails", verdictIgnored(deployment, { ignored: "2" }, 0), "fail");
  expect("nothing ignored is unchecked, not a pass", verdictIgnored({ ...deployment, ignored: 0 }, { ignored: "0" }, 0), "unchecked");
  const localized = { age: "17", ageText: "最新心跳 17 秒前 · 目标版本 2e1afc32" };
  expect("a localized age line passes", verdictLocalizedReading({ ...deployment, newest_age_sec: 17 }, localized), "pass");
  expect(
    "a reading a second behind its own API passes",
    verdictLocalizedReading({ ...deployment, newest_age_sec: 3 }, { ...localized, age: "4" }),
    "pass",
  );
  expect(
    "a frozen string well behind the API fails",
    verdictLocalizedReading({ ...deployment, newest_age_sec: 30 }, { ...localized, age: "17" }),
    "fail",
  );
  expect(
    "an age ahead of the API is not a legitimate race",
    verdictLocalizedReading({ ...deployment, newest_age_sec: 17 }, { ...localized, age: "34" }),
    "fail",
  );
  expect(
    "pasting the server sentence into the page fails",
    verdictLocalizedReading({ ...deployment, newest_age_sec: 17 }, { age: "17", ageText: deployment.basis }),
    "fail",
  );
  expect(
    "a missing heartbeat drawn as a number fails",
    verdictLocalizedReading({ ...deployment, newest_age_sec: null }, { age: "0", ageText: "最新心跳 0 秒前" }),
    "fail",
  );
  expect(
    "a missing heartbeat drawn as 'never' passes",
    verdictLocalizedReading({ ...deployment, newest_age_sec: null }, { age: "never", ageText: "从未上报过心跳" }),
    "pass",
  );
  expect(
    "an age line with no number-by-API value fails",
    verdictLocalizedReading({ ...deployment, newest_age_sec: 17 }, { age: "never", ageText: "从未上报过心跳" }),
    "fail",
  );
  expect("an empty age line fails", verdictLocalizedReading(deployment, { age: "17", ageText: "  " }), "fail");
  const failures = cases.filter((c) => !c.ok);
  for (const c of cases) console.log(`${c.ok ? "PASS" : "FAIL"}  ${c.name}`);
  console.log(`ui_freshness_probe selftest: ${cases.length - failures.length}/${cases.length} cases`);
  return failures.length ? 1 : 0;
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
  console.error(`ui_freshness_probe: missing ${missing.join(", ")} — this suite holds no host and no credential, so a run without them is a setup problem (exit 2), not a verdict`);
  process.exit(2);
}

const BASE = env("RGX_BASE");
const USER = env("RGX_USER");
const PASSWORD = env("RGX_PASSWORD");
const OUTDIR = process.argv[2] && !process.argv[2].startsWith("--") ? process.argv[2] : "tmp/ui-freshness";
mkdirSync(OUTDIR, { recursive: true });

const report = { base: BASE, checks: [], consoleErrors: [] };
const apply = (name, verdict) => {
  report.checks.push({ name, kind: verdict.kind, detail: verdict.detail });
  console.log(`${verdict.kind === "pass" ? "PASS" : "FAIL"}  ${name}  — ${String(verdict.detail).slice(0, 300)}`);
};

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
  console.error("ui_freshness_probe: login failed — setup problem, not a verdict");
  process.exit(2);
}

// Pick the dataset the same way an operator would: the one with the most sources. Asking the
// API first also gives us the ground truth to compare the screen against, so a mismatch is
// "the UI disagrees with the payload", not "I do not know what should be there".
const overview = (await api("GET", "/api/v1/knowledge-freshness/overview", undefined, token)).body?.data;
const datasets = overview?.datasets ?? [];
if (!datasets.length) {
  console.error("ui_freshness_probe: no dataset on this host — there is nothing to render, so this run measures nothing (exit 2)");
  process.exit(2);
}
const candidate = process.argv.includes("--dataset")
  ? datasets.find((row) => row.dataset_id === process.argv[process.argv.indexOf("--dataset") + 1])
  : [...datasets].sort((a, b) => (b.total_sources ?? 0) - (a.total_sources ?? 0))[0];
if (!candidate) {
  console.error("ui_freshness_probe: --dataset does not name a dataset on this host (exit 2)");
  process.exit(2);
}
const detail = (await api("GET", `/api/v1/datasets/${candidate.dataset_id}/freshness`, undefined, token)).body?.data;
const sources = (await api("GET", `/api/v1/datasets/${candidate.dataset_id}/freshness/sources?page=1&page_size=50`, undefined, token)).body?.data;
const advertised = [...new Set((sources?.items ?? []).flatMap((item) => item.actions ?? []))];
console.log(`dataset=${candidate.dataset_id} (${candidate.name}) sources=${sources?.total ?? 0} advertised_actions=${advertised.join(",") || "none"}`);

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

// --- the dataset panel -----------------------------------------------------
await page.goto(`${BASE}/#/datasets/${candidate.dataset_id}/show`, { waitUntil: "networkidle" });
// The SPA paints the page shell before it has fetched anything, so every assertion below has
// to wait for the panel's own data to land. Racing this is how the first run of this probe
// reported "no panel" against a page that was showing one 4 s later.
await page
  .getByTestId("freshness-panel")
  .first()
  .waitFor({ state: "visible", timeout: 20000 })
  .catch(() => {});
await page
  .locator("[data-testid='freshness-source-row'], [data-testid='freshness-empty'], [data-testid='freshness-error']")
  .first()
  .waitFor({ timeout: 20000 })
  .catch(() => {});
const panel = page.getByTestId("freshness-panel");
const panelVisible = await panel.first().isVisible().catch(() => false);
apply("the dataset page renders the freshness panel at all", {
  kind: panelVisible ? "pass" : "fail",
  detail: panelVisible ? "testid=freshness-panel present" : "no freshness-panel in the DOM — this bundle predates P0a, or the panel threw",
});
await shot("dataset-freshness");

if (panelVisible) {
  const cards = await page.getByTestId(/freshness-dimension-/).evaluateAll((nodes) =>
    nodes.map((node) => (node.getAttribute("data-testid") || "").replace("freshness-dimension-", "")),
  );
  const panelText = await panel.first().innerText();
  apply("three dimensions stay three cards with no total", verdictDimensions(cards, [panelText]));

  const badges = await page.getByTestId("freshness-state-badge").evaluateAll((nodes) =>
    nodes.map((node) => ({ state: node.getAttribute("data-state") || "", className: node.className })),
  );
  apply("unknown is muted, not painted healthy", verdictUnknownTone(badges));

  const chips = await page.locator("[data-testid='freshness-actions'] [data-action]").evaluateAll((nodes) =>
    nodes.map((node) => ({ action: node.getAttribute("data-action") || "" })),
  );
  const buttons = await page.locator("button[data-action]").evaluateAll((nodes) =>
    nodes.map((node) => ({ action: node.getAttribute("data-action") || "" })),
  );
  apply("actions mirror the backend and none is a dead button", verdictActions(chips, buttons, advertised));

  // Ground truth, not vibes: the headline count on screen must equal the payload's.
  const listText = await page.getByTestId("freshness-source-list").innerText().catch(() => "");
  const renderedRows = await page.getByTestId("freshness-source-row").count();
  const expectedRows = Math.min(sources?.items?.length ?? 0, 50);
  apply("the rendered source rows match the payload", {
    kind: renderedRows === expectedRows ? "pass" : "fail",
    detail: `rendered=${renderedRows} payload=${expectedRows}`,
  });

  const stagesVisible = await page.getByTestId("freshness-unavailable-stages").isVisible().catch(() => false);
  const declaredGaps = (detail?.unavailable_stages ?? []).length;
  apply("declared gaps are shown, not swallowed", {
    kind: declaredGaps === 0 ? "pass" : stagesVisible ? "pass" : "fail",
    detail: `payload=${declaredGaps} rendered=${stagesVisible}`,
  });
}

// --- the workspace-wide center --------------------------------------------
await page.goto(BASE + "/#/knowledge-freshness", { waitUntil: "networkidle" });
await page.getByTestId("knowledge-freshness-board").first().waitFor({ state: "visible", timeout: 20000 }).catch(() => {});
// Same rule: the board's three cards only exist once its own request resolved.
await page
  .locator("[data-testid='freshness-center-row'], [data-testid='freshness-center-empty'], [data-testid='freshness-center-error']")
  .first()
  .waitFor({ timeout: 20000 })
  .catch(() => {});
const board = page.getByTestId("knowledge-freshness-board");
const boardVisible = await board.first().isVisible().catch(() => false);
apply("the knowledge freshness center is reachable from the sidebar route", {
  kind: boardVisible ? "pass" : "fail",
  detail: boardVisible ? "testid=knowledge-freshness-board present" : "board missing at /#/knowledge-freshness",
});
await shot("knowledge-freshness-center");

if (boardVisible) {
  const cards = await page.getByTestId(/freshness-center-dimension-/).evaluateAll((nodes) =>
    nodes.map((node) => (node.getAttribute("data-testid") || "").replace("freshness-center-dimension-", "")),
  );
  const boardText = await board.first().innerText();
  apply("the center keeps the three dimensions apart too", verdictDimensions(cards, [boardText]));
  const rows = await page.getByTestId("freshness-center-row").count();
  apply("the center lists every dataset the overview returned", {
    kind: rows === datasets.length ? "pass" : "fail",
    detail: `rows=${rows} overview=${datasets.length}`,
  });
}

// --- the per-document evidence page (the target of `view_status`) ---------
// N-04 was an advertised action with no route behind it. The backend now advertises only
// `view_status`, so this probe has to prove the surface it points at renders — otherwise the
// fix is a rename, not a fix. The document is discovered from the API (not hard-coded), and
// the payload is the ground truth for every state and every timestamp.
const logicalList = (await api("GET", "/api/v1/logical-documents?page=1&page_size=1", undefined, token)).body?.data;
const logicalDocument = (logicalList?.items ?? [])[0];
if (!logicalDocument) {
  apply("the evidence page renders the backend's three states", {
    kind: "unchecked",
    detail: "this host has no logical document, so there is nothing to open (not a verdict)",
  });
} else {
  const statusPayload = (await api("GET", `/api/v1/logical-documents/${logicalDocument.id}/status`, undefined, token)).body?.data;
  await page.goto(`${BASE}/#/logical-documents/${logicalDocument.id}/show`, { waitUntil: "networkidle" });
  await page
    .getByTestId("logical-document-status")
    .first()
    .waitFor({ state: "visible", timeout: 20000 })
    .catch(() => {});
  await shot("logical-document-status");
  const pageVisible = await page.getByTestId("logical-document-status").first().isVisible().catch(() => false);
  apply("the evidence page renders the backend's three states", {
    kind: pageVisible ? "pass" : "fail",
    detail: pageVisible
      ? `testid=logical-document-status present for ${logicalDocument.id}`
      : `no logical-document-status in the DOM at /#/logical-documents/${logicalDocument.id}/show`,
  });

  if (pageVisible) {
    const screenStates = {};
    for (const dimension of ["sync_health", "publication", "validity"]) {
      const node = page.getByTestId(`logical-document-dimension-${dimension}`);
      screenStates[dimension] = (await node.getAttribute("data-state").catch(() => null)) ?? "";
    }
    apply(
      "the evidence page repeats the payload's states",
      verdictStates(screenStates, {
        sync_health: statusPayload?.sync_health?.state,
        publication: statusPayload?.publication_freshness?.state,
        validity: statusPayload?.content_validity?.state,
      }),
    );

    const timelineRows = await page.getByTestId(/logical-document-timeline-/).evaluateAll((nodes) =>
      nodes.map((node) => ({
        field: (node.getAttribute("data-testid") || "").replace("logical-document-timeline-", ""),
        produced: node.getAttribute("data-produced") === "true",
      })),
    );
    apply("a timestamp the host cannot produce is drawn as absent", verdictTimeline(timelineRows, statusPayload?.timeline));

    const badges = await page.getByTestId("logical-document-state-badge").evaluateAll((nodes) =>
      nodes.map((node) => ({ state: node.getAttribute("data-state") || "", className: node.className })),
    );
    // The dimension card, not the badge, carries `data-state`; read it from the card so the
    // tone check sees the same vocabulary the API sent.
    const tonedBadges = await page.getByTestId(/logical-document-dimension-/).evaluateAll((nodes) =>
      nodes.flatMap((card) =>
        Array.from(card.querySelectorAll('[data-testid="logical-document-state-badge"]')).map((badge) => ({
          state: card.getAttribute("data-state") || "",
          className: badge.className,
        })),
      ),
    );
    apply("unknown is muted on the evidence page too", verdictUnknownTone(tonedBadges.length ? tonedBadges : badges));
  }
}

// --- the deployment reading (#/system/settings) ---------------------------
// N-03/N-05 closed a reading that was both unreadable and unattainable. The API payload is the
// ground truth; the page must repeat `apply` and `heartbeat` as two facts, and — because the
// panel publishes the backend's own vocabulary as data attributes — a red here means the two
// sides disagree, not that the translation changed.
const settingsPayload = (await api("GET", "/api/v1/system/settings", undefined, token)).body?.data;
const deployment = settingsPayload?.deployment_state;
await page.goto(`${BASE}/#/system/settings`, { waitUntil: "networkidle" });
await page
  .getByTestId("settings-deployment")
  .first()
  .waitFor({ state: "visible", timeout: 20000 })
  .catch(() => {});
await shot("system-settings-deployment");
const screenDeployment = await page
  .getByTestId("settings-deployment-state")
  .first()
  .evaluate((node) => ({
    apply: node.getAttribute("data-apply"),
    heartbeat: node.getAttribute("data-heartbeat"),
    ignored: node.getAttribute("data-ignored"),
    age: node.getAttribute("data-newest-age-sec"),
  }))
  .catch(() => ({}));
screenDeployment.ageText = await page
  .getByTestId("settings-deployment-age")
  .first()
  .textContent()
  .catch(() => "");
apply("the settings page repeats the deployment facts the API sent", verdictDeployment(screenDeployment, deployment));
apply("this host's deployment reading is fresh, so the heartbeat loop is running", verdictHeartbeatFresh(deployment));
const expiredBadges = await page
  .locator("[data-testid='settings-runtime-instances'] li")
  .evaluateAll((nodes) => nodes.filter((node) => /已过期|expired/i.test(node.textContent || "")).length)
  .catch(() => 0);
apply("expired instances are counted and visible, not silently dropped", verdictIgnored(deployment, screenDeployment, expiredBadges));
apply("the reading is composed in the reader's language, not pasted from the server", verdictLocalizedReading(deployment, screenDeployment));

apply("the console stayed free of errors", {
  kind: report.consoleErrors.length === 0 ? "pass" : "fail",
  detail: report.consoleErrors.length ? report.consoleErrors.slice(0, 3).join(" | ") : "no console errors",
});

await browser.close();
writeFileSync(`${OUTDIR}/report.json`, JSON.stringify(report, null, 2));

const measured = report.checks.filter((c) => c.kind !== "unchecked");
const passed = measured.filter((c) => c.kind === "pass").length;
const failed = measured.length - passed;
console.log(`\n${passed}/${measured.length} measured PASS (floor ${MEASURED_FLOOR}) — evidence in ${OUTDIR}`);
if (measured.length < MEASURED_FLOOR) {
  console.error(`below the measurement floor: ${measured.length} < ${MEASURED_FLOOR} — INCOMPLETE, not a pass`);
  process.exit(2);
}
process.exit(failed === 0 ? 0 : 1);

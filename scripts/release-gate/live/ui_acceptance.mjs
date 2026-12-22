// Live UI acceptance suite (doc/develop/440-ui-acceptance-design.md).
//
// L0: inventory from the tracked app routes + forced classification of every
//     rendered interactive control into an expected effect type.
// L1: real Chromium on the deployed host, zh-CN locale, DOM readings checked
//     against the API responses the same page loaded (two-source oracle).
// L2: a click that produces no navigation, request, dialog/sheet, or DOM
//     change is reported as NO_OBSERVABLE_EFFECT.
//
// The suite holds no host and no credential: RGX_BASE, RGX_USER and
// RGX_PASSWORD are required, and a run without them is exit 2 (setup problem),
// never a verdict. Exit codes: 0 all measured pass, 1 a measured case failed,
// 2 setup problem / missing coverage / below floor.
//
// Usage:
//   node scripts/release-gate/live/ui_acceptance.mjs <outdir> [--case <id[,id]>] [--domain <domain>] [--scope global|resource|all]
//   node scripts/release-gate/live/ui_acceptance.mjs --selftest
import path from "node:path";
import { fileURLToPath } from "node:url";
import fs from "node:fs";
import { SetupError, launchBrowser, playwrightAvailable, newSession, closeSession, beginCase, login, findResponses, shot } from "../ui-acceptance/harness.mjs";
import { preflight, createFixtures, cleanupFixtures } from "../ui-acceptance/fixtures.mjs";
import { validateOffline, discoverSurface, loadExemptions, exemptionForCase, exemptionForControl, checkInventory } from "../ui-acceptance/inventory.mjs";
import { buildSummary, writeEvidence, MEASURED_FLOOR } from "../ui-acceptance/evidence.mjs";
import { collectControlsForPage, classifyControl, summarizeControls } from "../ui-acceptance/controls.mjs";
import { observableEffectVerdict } from "../ui-acceptance/effects.mjs";
import { DOMAIN_ORDER } from "../ui-acceptance/spec.mjs";
import { cases as identityCases } from "../ui-acceptance/domains/identity-platform.mjs";
import { cases as knowledgeCases } from "../ui-acceptance/domains/knowledge-data.mjs";
import { cases as appsCases } from "../ui-acceptance/domains/apps-assistants.mjs";
import { cases as governanceCases } from "../ui-acceptance/domains/governance-release.mjs";
import { cases as systemCases } from "../ui-acceptance/domains/system-integration.mjs";

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..");
const ALL_CASES = [...identityCases, ...knowledgeCases, ...appsCases, ...governanceCases, ...systemCases];
const CASE_BY_ID = new Map(ALL_CASES.map((item) => [item.id, item]));
const ENV_MESSAGE =
  "missing RGX_BASE, RGX_USER or RGX_PASSWORD — this suite holds no host and no credential, so a run without them is a setup problem (exit 2), not a verdict";
const CASE_TIMEOUT_MS = 75_000;
const CONTROL_CASE_IDS = new Set([
  "dashboard.summary",
  "dashboard.usage",
  "dashboard.export",
  "states.empty-fixture",
  "regression.asset-governance.chat-wizard",
]);

// ---------------------------------------------------------------------------
// Pure verdicts (also exercised by --selftest)
// ---------------------------------------------------------------------------
export function requireEnv(env = process.env) {
  const base = String(env.RGX_BASE ?? "").trim();
  const user = String(env.RGX_USER ?? "").trim();
  const password = String(env.RGX_PASSWORD ?? "");
  if (!base || !user || !password) throw new SetupError(ENV_MESSAGE);
  return { base, user, password };
}

export function parseArgs(argv) {
  const args = { outdir: null, selftest: false, cases: [], domain: null, scope: "all" };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--selftest") args.selftest = true;
    else if (arg === "--case") {
      const value = argv[++i];
      if (!value) throw new SetupError("--case needs a case id");
      args.cases.push(...value.split(",").map((item) => item.trim()).filter(Boolean));
    } else if (arg === "--domain") {
      const value = argv[++i];
      if (!value || !DOMAIN_ORDER.includes(value)) throw new SetupError(`--domain must be one of ${DOMAIN_ORDER.join(", ")}`);
      args.domain = value;
    } else if (arg === "--scope") {
      const value = argv[++i];
      if (!["all", "global", "resource"].includes(value)) throw new SetupError("--scope must be all, global or resource");
      args.scope = value;
    } else if (arg.startsWith("--")) {
      throw new SetupError(`unknown argument: ${arg}`);
    } else if (!args.outdir) {
      args.outdir = arg;
    } else {
      throw new SetupError(`unexpected argument: ${arg}`);
    }
  }
  return args;
}

export function caseSetVerdict(expectedIds, cases) {
  const failures = [];
  const seen = new Set();
  for (const item of cases) {
    if (!item || !item.id) failures.push("case without id");
    else if (seen.has(item.id)) failures.push(`duplicate case id: ${item.id}`);
    else seen.add(item.id);
  }
  const expected = new Set(expectedIds);
  for (const id of expectedIds) if (!seen.has(id)) failures.push(`missing case implementation: ${id}`);
  for (const id of seen) if (!expected.has(id)) failures.push(`unknown case id not in inventory: ${id}`);
  return { ok: failures.length === 0, failures };
}

export function httpHealthFailures(responses, allowed = []) {
  const failures = [];
  for (const record of responses ?? []) {
    if (record.status < 400) continue;
    const ok = allowed === true || (allowed ?? []).some((pattern) => {
      if (pattern instanceof RegExp) return pattern.test(record.url) || pattern.test(record.path);
      if (typeof pattern === "string") return record.url.includes(pattern) || record.path === pattern;
      return false;
    });
    if (!ok) failures.push(`unexpected HTTP ${record.status} ${record.method} ${record.url}`);
  }
  return failures;
}

export function consoleHealthFailures(entries, allowed = []) {
  const failures = [];
  for (const entry of entries ?? []) {
    const text = entry?.text ?? "";
    const ok = (allowed ?? []).some((pattern) => (pattern instanceof RegExp ? pattern.test(text) : String(text).includes(pattern)));
    if (!ok) failures.push(`console ${entry?.type ?? "error"}: ${text.slice(0, 300)}`);
  }
  return failures;
}

export function bundleVerdict(servedBundle, builtBundle) {
  if (!builtBundle) return { ok: false, detail: "no local build index bundle found (web/dist or internal/webfs/dist) — cannot rule out a stale deployment" };
  if (!servedBundle) return { ok: false, detail: "served HTML exposed no /assets/index-*.js — cannot verify the deployed bundle" };
  if (servedBundle !== builtBundle) return { ok: false, detail: `served bundle ${servedBundle} differs from local build ${builtBundle} — stale deployment` };
  return { ok: true, detail: `served bundle ${servedBundle} matches local build` };
}

export function measurementVerdict({ failures, counts, measured, partial = false }) {
  if (failures.length) return { ok: false, detail: `${failures.length} failure(s)` };
  if (counts.fail || counts.other) return { ok: false, detail: `${counts.fail} failed / ${counts.other} other case(s)` };
  if (!partial && measured < MEASURED_FLOOR) return { ok: false, detail: `measured ${measured} below floor ${MEASURED_FLOOR}` };
  return { ok: true, detail: `measured ${measured}${partial ? " (partial)" : ` >= floor ${MEASURED_FLOOR}`}` };
}

function withTimeout(promise, ms, label) {
  let timer;
  const timeout = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(`timed out after ${ms}ms: ${label}`)), ms);
  });
  return Promise.race([promise, timeout]).finally(() => clearTimeout(timer));
}

// ---------------------------------------------------------------------------
// Selftest: prove the validators can say "no" before trusting them to say "yes".
// ---------------------------------------------------------------------------
function selftest() {
  const cases = [];
  const check = (name, fn) => {
    try {
      const error = fn();
      cases.push({ name, ok: !error, detail: error ?? "ok" });
    } catch (error) {
      cases.push({ name, ok: false, detail: error?.message ?? String(error) });
    }
  };
  const expectFailure = (result, pattern, label) => {
    if (!result.ok && pattern.some((p) => String(result.detail ?? result.failures?.join(" ") ?? "").includes(p))) return null;
    return `${label}: expected failure containing ${pattern.join("/")}, got ${JSON.stringify(result)}`;
  };

  check("missing env is a setup problem (exit 2)", () => {
    try {
      requireEnv({});
      return "requireEnv accepted empty env";
    } catch (error) {
      if (!(error instanceof SetupError)) return `wrong error type: ${error?.constructor?.name}`;
      if (!error.message.includes("exit 2") || !error.message.includes("missing RGX_BASE")) return `wrong message: ${error.message}`;
      return null;
    }
  });
  check("case set detects a missing implementation", () =>
    expectFailure(caseSetVerdict(["a", "b"], [{ id: "a" }]), ["missing case implementation: b"], "caseSet"));
  check("case set detects duplicate and unknown ids", () => {
    const bad = caseSetVerdict(["a"], [{ id: "a" }, { id: "a" }, { id: "z" }]);
    return bad.failures.some((f) => f.includes("duplicate case id: a")) && bad.failures.some((f) => f.includes("unknown case id"))
      ? null
      : `caseSet accepted bad set: ${JSON.stringify(bad)}`;
  });
  check("case set accepts the complete inventory", () => {
    const verdict = caseSetVerdict(ALL_CASES.map((c) => c.id), ALL_CASES);
    return verdict.ok ? null : `complete inventory rejected: ${verdict.failures.join("; ")}`;
  });
  check("dead button is NO_OBSERVABLE_EFFECT", () => {
    const snap = { url: "http://x/#/a", hash: "#/a", bodyHead: "same", bodyLength: 4, dialogs: 0, sidebarState: "expanded", scrollY: 0, activeElement: "BODY:", requests: 1 };
    const verdict = observableEffectVerdict(snap, { ...snap });
    if (verdict.ok || verdict.code !== "NO_OBSERVABLE_EFFECT") return `dead click passed: ${JSON.stringify(verdict)}`;
    return null;
  });
  check("navigation/request/dialog/dom changes are effects", () => {
    const snap = { url: "http://x/#/a", hash: "#/a", bodyHead: "same", bodyLength: 4, dialogs: 0, sidebarState: "expanded", scrollY: 0, activeElement: "BODY:", requests: 1 };
    const variants = [
      [{ ...snap, url: "http://x/#/b", hash: "#/b" }, "NAVIGATE"],
      [{ ...snap, requests: 2 }, "API_READ"],
      [{ ...snap, dialogs: 1 }, "OPEN_DIALOG"],
      [{ ...snap, bodyHead: "changed" }, "DOM_CHANGE"],
      [{ ...snap, sidebarState: "collapsed" }, "DOM_CHANGE"],
    ];
    for (const [after, kind] of variants) {
      const verdict = observableEffectVerdict(snap, after);
      if (!verdict.ok || !verdict.effects.includes(kind)) return `${kind} not detected: ${JSON.stringify(verdict)}`;
    }
    return null;
  });
  check("HTTP 4xx/5xx is a failure unless explicitly allowed", () => {
    const responses = [{ status: 404, method: "GET", url: "/api/v1/x", path: "/api/v1/x" }];
    if (httpHealthFailures(responses, []).length !== 1) return "404 was silently accepted";
    if (httpHealthFailures(responses, [/\/api\/v1\/x$/]).length !== 0) return "allowed 404 still failed";
    return null;
  });
  check("console error is a failure unless explicitly allowed", () => {
    const entries = [{ type: "console", text: "Failed to load resource: 500" }];
    if (consoleHealthFailures(entries, []).length !== 1) return "console error was silently accepted";
    if (consoleHealthFailures(entries, [/Failed to load resource/]).length !== 0) return "allowed console error still failed";
    return null;
  });
  check("control classification refuses unclassified buttons and unexplained disabled", () => {
    const button = { role: "button", name: "死按钮", disabled: false, route: "#/x", key: "x|button|死按钮|-" };
    if (classifyControl(button, { controlRules: [] }).status !== "unclassified") return "live button was assumed covered";
    const disabled = classifyControl({ ...button, disabled: true }, { controlRules: [] });
    if (disabled.status !== "unclassified" || disabled.classification !== "disabled-no-reason") return "unexplained disabled passed";
    const explained = classifyControl({ ...button, disabled: true, reasonHint: "需要先选择行" }, { controlRules: [] });
    if (explained.status !== "disabled" || explained.effect !== "DISABLED_BY_RULE") return "explained disabled not classified";
    return null;
  });
  check("control exemption rules require every specified field to match", () => {
    const exemptions = { controlRules: [{ id: "r", role: "button", name: "^导出$", effect: "DOWNLOAD", reason: "test", owner: "test" }] };
    if (!exemptionForControl(exemptions, { role: "button", name: "导出", route: "#/x" })) return "exact name did not match";
    if (exemptionForControl(exemptions, { role: "button", name: "删除", route: "#/x" })) return "name regex was ignored when role matched";
    if (exemptionForControl(exemptions, { role: "link", name: "导出", route: "#/x" })) return "role regex was ignored";
    return null;
  });
  check("stale/missing bundle never passes", () => {
    if (bundleVerdict("index-old.js", "index-new.js").ok) return "mismatched bundle passed";
    if (bundleVerdict("index-new.js", null).ok) return "missing local build passed";
    if (!bundleVerdict("index-new.js", "index-new.js").ok) return "matching bundle failed";
    return null;
  });
  check("measurement floor blocks short full runs", () => {
    const short = measurementVerdict({ failures: [], counts: { fail: 0, other: 0 }, measured: MEASURED_FLOOR - 1 });
    if (short.ok) return "below-floor run passed";
    if (!measurementVerdict({ failures: [], counts: { fail: 0, other: 0 }, measured: MEASURED_FLOOR - 1, partial: true }).ok) return "partial run was blocked by floor";
    return null;
  });

  let failed = 0;
  for (const item of cases) {
    if (!item.ok) failed++;
    console.log(`${item.ok ? "ok  " : "FAIL"} ${item.name}${item.ok ? "" : ` — ${item.detail}`}`);
  }
  console.log(`\nui_acceptance selftest: ${cases.length - failed}/${cases.length} cases`);
  return failed === 0 ? 0 : 1;
}

// ---------------------------------------------------------------------------
// Live runner
// ---------------------------------------------------------------------------
async function run() {
  const args = parseArgs(process.argv.slice(2));
  if (args.selftest) return selftest();
  const { base, user, password } = requireEnv();
  const outdir = path.resolve(args.outdir ?? "tmp/ui-acceptance");
  const shotDir = path.join(outdir, "shots");

  const offline = validateOffline(REPO_ROOT);
  if (!offline.ok) throw new SetupError(`offline inventory invalid: ${offline.errors.join("; ")}`);
  const surface = discoverSurface(REPO_ROOT);
  const exemptions = loadExemptions(REPO_ROOT);
  const caseVerdict = caseSetVerdict(offline.cases, ALL_CASES);
  if (!caseVerdict.ok) throw new SetupError(`suite case set invalid: ${caseVerdict.failures.join("; ")}`);
  if (!playwrightAvailable()) throw new SetupError("playwright is not installed for web/ — cannot drive the browser");

  let selected = offline.cases;
  let partial = false;
  if (args.cases.length) {
    const unknown = args.cases.filter((id) => !offline.cases.includes(id));
    if (unknown.length) throw new SetupError(`unknown --case id(s): ${unknown.join(", ")}`);
    selected = selected.filter((id) => args.cases.includes(id));
    partial = true;
  }
  if (args.domain) {
    selected = selected.filter((id) => CASE_BY_ID.get(id)?.domain === args.domain);
    partial = true;
  }
  if (args.scope !== "all") {
    selected = selected.filter((id) => (args.scope === "resource" ? id.startsWith("resource.") : !id.startsWith("resource.")));
    partial = true;
  }
  if (!selected.length) throw new SetupError("no cases selected");

  const startedAt = new Date().toISOString();
  const pre = await preflight({ base, user, password, repoRoot: REPO_ROOT });
  const fixtures = await createFixtures({ base: pre.base, token: pre.token, identity: pre.identity, log: (line) => console.log(line) });
  const ctx = {
    base: pre.base,
    repoRoot: REPO_ROOT,
    fixtures,
    credentials: { user, password },
    approvalsEnabled: pre.approvalEnabled,
    approvalEnabled: pre.approvalEnabled,
  };

  const topFailures = [];
  const bundle = bundleVerdict(pre.servedBundle, pre.builtBundle);
  if (!bundle.ok) topFailures.push(`bundle: ${bundle.detail}`);

  let browser;
  const sessions = {};
  const results = [];
  const controlRows = [];
  let hardError = null;
  try {
    browser = await launchBrowser();
    const admin = await newSession(browser, { base: pre.base, viewport: { width: 1680, height: 1000 }, shotDir, tag: "admin" });
    sessions.admin = admin;
    try {
      await login(admin, { user, password });
    } catch (error) {
      throw new SetupError(`browser admin login failed before cases: ${error?.message ?? error}`);
    }
    ctx.adminStorageState = await admin.context.storageState();

    const ensureSession = async (key) => {
      if (sessions[key]) return sessions[key];
      if (key === "admin") return admin;
      let session;
      if (key === "mobile") {
        session = await newSession(browser, {
          base: pre.base,
          viewport: { width: 390, height: 844 },
          shotDir,
          tag: "mobile",
          storageState: ctx.adminStorageState,
        });
      } else {
        session = await newSession(browser, { base: pre.base, viewport: { width: 1680, height: 1000 }, shotDir, tag: key });
      }
      sessions[key] = session;
      return session;
    };

    for (const id of selected) {
      const caseDef = CASE_BY_ID.get(id);
      const exemption = exemptionForCase(exemptions, id);
      const domain = caseDef?.domain ?? "unknown";
      if (exemption) {
        const conditional = caseDef?.conditional;
        if (!conditional || ctx[conditional] === false) {
          results.push({
            id,
            domain,
            status: "exempted",
            durationMs: 0,
            reason: exemption.reason,
            exemption: exemption.id,
            failures: [],
          });
          continue;
        }
      }
      if (!caseDef) throw new SetupError(`no implementation for expected case ${id} and no exemption covers it`);

      const sessionKey = caseDef.session ?? "admin";
      const session = await ensureSession(sessionKey);
      beginCase(session, id);
      const started = Date.now();
      let result = { route: caseDef.route ?? null, facts: {}, failures: [] };
      let crashed = null;
      try {
        const value = await withTimeout(Promise.resolve(caseDef.run(ctx, session)), CASE_TIMEOUT_MS, id);
        if (value && typeof value === "object") result = { ...result, ...value, failures: Array.isArray(value.failures) ? value.failures : [] };
      } catch (error) {
        crashed = error?.message ?? String(error);
        result.failures.push(`case threw: ${crashed}`);
      }
      const failures = [...result.failures];
      const allowAllHttp = caseDef.allowHttpErrors === true || result.allowHttpErrors === true;
      const allowedHttp = [
        ...(Array.isArray(caseDef.allowHttpErrors) ? caseDef.allowHttpErrors : []),
        ...(Array.isArray(result.allowHttpErrors) ? result.allowHttpErrors : []),
      ];
      const allowAllConsole = caseDef.allowConsole === true || result.allowConsole === true;
      const allowedConsole = [
        ...(Array.isArray(caseDef.allowConsole) ? caseDef.allowConsole : []),
        ...(Array.isArray(result.allowConsole) ? result.allowConsole : []),
      ];
      failures.push(...httpHealthFailures(session.capture.responses, allowAllHttp ? true : allowedHttp));
      const consoleEntries = [...session.capture.console, ...session.capture.pageErrors];
      const unexpectedConsole = consoleHealthFailures(consoleEntries, allowAllConsole ? [/.*/] : allowedConsole);
      failures.push(...unexpectedConsole);

      const finalResult = {
        id,
        domain,
        status: failures.length ? "fail" : "pass",
        durationMs: Date.now() - started,
        route: result.route ?? caseDef.route ?? null,
        facts: result.facts ?? {},
        failures,
        detail: failures.join("; "),
        consoleErrors: unexpectedConsole.map((text) => ({ type: "console", text })),
      };
      if (failures.length || caseDef.screenshot) {
        await shot(session, failures.length ? `${id}-fail` : id).catch(() => {});
      }
      results.push(finalResult);
      const shouldCollect = id.startsWith("resource.") && (id.endsWith(".list") || id.endsWith(".create") || id.endsWith(".show"))
        ? id.endsWith(".list") || id.endsWith(".create")
        : CONTROL_CASE_IDS.has(id);
      if (shouldCollect) {
        try {
          const rows = await collectControlsForPage(session.page, {
            pageId: id,
            route: String(finalResult.route ?? caseDef.route ?? ""),
            role: session.tag,
          });
          for (const row of rows) controlRows.push(classifyControl(row, exemptions));
        } catch {
          // Control collection must not turn a case verdict into a crash.
        }
      }
      const tag = finalResult.status === "pass" ? "ok  " : "FAIL";
      console.log(`${tag} ${id} (${finalResult.durationMs}ms)${finalResult.status === "pass" ? "" : ` — ${finalResult.detail}`}`);
    }
  } catch (error) {
    hardError = error;
  } finally {
    for (const [key, session] of Object.entries(sessions)) {
      if (key === "admin" || session) await closeSession(session).catch(() => {});
    }
    if (browser) await browser.close().catch(() => {});
    await cleanupFixtures({ base: pre.base, token: pre.token, fixtures }).catch(() => {});
  }
  if (hardError) throw hardError;

  const controlSummary = summarizeControls(controlRows);
  const controls = { ...controlSummary, rows: controlRows };
  const failures = [...topFailures];
  if (!partial) {
    const inventoryCheck = checkInventory({
      surface,
      exemptions,
      results: results.map((r) => ({ id: r.id, status: r.status, detail: r.detail, reason: r.reason })),
      controls: controlRows,
    });
    failures.push(...inventoryCheck.failures);
    if (!inventoryCheck.ok) failures.push("inventory check failed");
  } else {
    for (const result of results) {
      if (result.status === "fail") failures.push(`failed case: ${result.id} — ${result.detail}`);
      else if (result.status === "exempted" && !exemptionForCase(exemptions, result.id)) failures.push(`exempted without rule: ${result.id}`);
      else if (result.status !== "pass" && result.status !== "exempted") failures.push(`coverage status ${result.status}: ${result.id}`);
    }
    const unclassified = controlRows.filter((row) => !["covered", "disabled", "exempted"].includes(row.status));
    for (const row of unclassified) failures.push(`unclassified rendered control: ${row.key}`);
  }

  const finishedAt = new Date().toISOString();
  const order = new Map(selected.map((id, index) => [id, index]));
  const summaryInventory = {
    resourceCount: offline.resourceCount,
    expectedCases: offline.caseCount,
    selectedCases: selected.length,
    partial,
    counts: { expected: selected.length, observed: results.length },
  };
  const requests = collectRequests(sessions, new Set(selected));
  const summary = buildSummary({
    base: pre.base,
    servedBundle: pre.servedBundle,
    builtBundle: pre.builtBundle,
    results,
    controls,
    requests,
    failures,
    fixtures,
    startedAt,
    finishedAt,
    inventory: summaryInventory,
    partial,
  });
  writeEvidence(outdir, {
    base: pre.base,
    servedBundle: pre.servedBundle,
    builtBundle: pre.builtBundle,
    results: results.slice().sort((a, b) => (order.get(a.id) ?? 0) - (order.get(b.id) ?? 0)),
    controls,
    requests,
    fixtures,
    startedAt,
    finishedAt,
    inventory: summaryInventory,
    failures,
    summary,
  });
  console.log("\n" + summary.markdown);
  console.log(`evidence: ${outdir}`);
  return summary.ok ? 0 : 1;
}

function collectRequests(sessions, selectedIds) {
  const rows = [];
  for (const session of Object.values(sessions)) {
    for (const record of session.allResponses ?? []) {
      if (!selectedIds.has(record.caseId)) continue;
      rows.push({
        caseId: record.caseId,
        method: record.method,
        path: record.path,
        query: record.query,
        url: record.url,
        status: record.status,
        ts: record.ts,
      });
    }
  }
  rows.sort((a, b) => a.ts - b.ts);
  return rows;
}

if (process.argv[1] && path.resolve(process.argv[1]) === path.resolve(fileURLToPath(import.meta.url))) {
  try {
    const code = await run();
    process.exit(code);
  } catch (error) {
    if (error instanceof SetupError) {
      console.error(`ui_acceptance: setup error: ${error.message}`);
      process.exit(2);
    }
    console.error(`ui_acceptance: fatal: ${error?.stack ?? error}`);
    process.exit(2);
  }
}

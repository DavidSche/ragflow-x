// Browser harness shared by the UI acceptance cases and the --selftest.
//
// A session is one browser context (its own cookies/console/request log), so
// the logged-in admin session and the throw-away viewer session never share
// storage or network evidence.
import { createRequire } from "node:module";
import path from "node:path";
import fs from "node:fs";

const requireFromWeb = createRequire(new URL("../../../web/package.json", import.meta.url));
const { chromium } = requireFromWeb("playwright");

export class SetupError extends Error {}

export function playwrightAvailable() {
  try {
    requireFromWeb.resolve("playwright");
    return true;
  } catch {
    return false;
  }
}

export function pathnameOf(url) {
  try {
    return new URL(url).pathname;
  } catch {
    return url;
  }
}

export function queryOf(url) {
  try {
    return new URL(url).search;
  } catch {
    return "";
  }
}

export async function launchBrowser() {
  return chromium.launch({ headless: true });
}

export async function newSession(browser, { base, viewport, locale = "zh-CN", shotDir, tag = "session", storageState }) {
  const context = await browser.newContext({
    viewport,
    locale,
    ignoreHTTPSErrors: true,
    acceptDownloads: true,
    ...(storageState ? { storageState } : {}),
  });
  const page = await context.newPage();
  const session = {
    browser,
    context,
    page,
    base,
    tag,
    shotDir,
    capture: { id: "nav", responses: [], console: [], pageErrors: [] },
    allResponses: [],
    allConsole: [],
    currentCase: "nav",
  };

  context.on("response", (response) => {
    const request = response.request();
    let url;
    try {
      url = new URL(response.url());
    } catch {
      return;
    }
    if (!url.pathname.startsWith("/api/v1/")) return;
    const record = {
      caseId: session.currentCase,
      method: request.method(),
      path: url.pathname,
      query: url.search,
      url: url.pathname + url.search,
      status: response.status(),
      ts: Date.now(),
      response,
      _json: null,
    };
    session.capture.responses.push(record);
    session.allResponses.push(record);
  });
  page.on("console", (message) => {
    if (message.type() !== "error") return;
    const entry = { caseId: session.currentCase, type: "console", text: message.text() };
    session.capture.console.push(entry);
    session.allConsole.push(entry);
  });
  page.on("pageerror", (error) => {
    const entry = { caseId: session.currentCase, type: "pageerror", text: error?.message ?? String(error) };
    session.capture.pageErrors.push(entry);
    session.allConsole.push(entry);
  });
  return session;
}

export async function closeSession(session) {
  await session?.context?.close().catch(() => {});
}

export function beginCase(session, caseId) {
  session.currentCase = caseId;
  session.capture = { id: caseId, responses: [], console: [], pageErrors: [] };
  return session.capture;
}

export async function openRoute(session, route, { settleMs = 350, waitNetworkIdle = true } = {}) {
  const { page, base } = session;
  const hash = route.startsWith("#") ? route : `#${route.startsWith("/") ? route : `/${route}`}`;
  const target = `${base.replace(/\/$/, "")}/${hash}`;
  await page.goto("about:blank", { waitUntil: "domcontentloaded" }).catch(() => {});
  await page.goto(target, { waitUntil: "domcontentloaded", timeout: 30000 });
  if (waitNetworkIdle) {
    await page.waitForLoadState("networkidle", { timeout: 15000 }).catch(() => {});
  }
  await page.waitForTimeout(settleMs);
  return page.url();
}

export async function gotoRaw(session, pathname, { settleMs = 350 } = {}) {
  const { page, base } = session;
  const target = `${base.replace(/\/$/, "")}${pathname}`;
  await page.goto("about:blank", { waitUntil: "domcontentloaded" }).catch(() => {});
  await page.goto(target, { waitUntil: "domcontentloaded", timeout: 30000 });
  await page.waitForLoadState("networkidle", { timeout: 15000 }).catch(() => {});
  await page.waitForTimeout(settleMs);
  return page.url();
}

export async function login(session, { user, password, expectFailure = false }) {
  const { page, base } = session;
  await page.goto("about:blank", { waitUntil: "domcontentloaded" }).catch(() => {});
  await page.goto(`${base.replace(/\/$/, "")}/#/login`, { waitUntil: "domcontentloaded", timeout: 30000 });
  await page.waitForSelector('input[name="username"]', { timeout: 15000 });
  await page.fill('input[name="username"]', user);
  await page.fill('input[name="password"]', password);
  const submit = page.locator('button:has-text("登录")').first();
  await submit.click();
  if (expectFailure) {
    await page.waitForTimeout(1200);
    await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
    return {
      url: page.url(),
      hash: await page.evaluate(() => location.hash).catch(() => ""),
      text: await page.locator("body").innerText().catch(() => ""),
    };
  }
  await page.waitForFunction(() => !/^#\/login/.test(location.hash || ""), null, { timeout: 15000 });
  await page.waitForLoadState("networkidle", { timeout: 15000 }).catch(() => {});
  await page.waitForTimeout(400);
  return { url: page.url(), hash: await page.evaluate(() => location.hash).catch(() => "") };
}

export async function responseJson(record) {
  if (!record?._json) {
    record._json = await record.response.json().catch(() => null);
  }
  return record._json;
}

export function unwrapEnvelope(body) {
  // All /api/v1 routes answer {code, message, data}; tolerate a raw payload for
  // the selftest fixtures and for endpoints that answer directly.
  if (body && typeof body === "object" && !Array.isArray(body) && "data" in body && "code" in body) {
    return body.data;
  }
  return body;
}

export function findResponses(session, matcher) {
  const list = session.capture.responses ?? [];
  return list.filter((record) => {
    if (typeof matcher === "string") return record.path === matcher;
    if (matcher instanceof RegExp) return matcher.test(record.path);
    if (typeof matcher === "function") return matcher(record);
    if (matcher && typeof matcher === "object") {
      if (matcher.path && matcher.path instanceof RegExp ? !matcher.path.test(record.path) : matcher.path && matcher.path !== record.path) return false;
      if (matcher.query && !record.query.includes(matcher.query)) return false;
      return true;
    }
    return false;
  });
}

export function mainText(session) {
  return session.page.locator("main").innerText().catch(async () => {
    return session.page.locator("body").innerText().catch(() => "");
  });
}

export function normalizeText(text) {
  return String(text ?? "")
    .replace(/\u00a0/g, " ")
    .replace(/[ \t]+/g, " ")
    .replace(/\n+/g, "\n")
    .trim();
}

export async function shot(session, name) {
  if (!session.shotDir) return null;
  const safe = name.replace(/[^a-zA-Z0-9._-]+/g, "-").slice(0, 120);
  const file = path.join(session.shotDir, `${safe}.png`);
  await session.page.screenshot({ path: file, fullPage: false }).catch(() => {});
  return file;
}

export function readBuiltBundle(repoRoot) {
  for (const rel of ["web/dist/assets", "internal/webfs/dist/assets"]) {
    const dir = path.join(repoRoot, rel);
    if (!fs.existsSync(dir)) continue;
    const files = fs.readdirSync(dir).filter((name) => /^index-.*\.js$/.test(name)).sort();
    if (files.length) return files[files.length - 1];
  }
  return null;
}

export function servedBundleFromHtml(html) {
  const match = String(html ?? "").match(/\/assets\/(index-[^"']+\.js)/);
  return match ? match[1] : null;
}

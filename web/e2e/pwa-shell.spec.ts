/**
 * The offline shell, observed in a real browser (doc/403 §3 acceptance).
 *
 * Three readings, and each one is written so that it can fail:
 *   1. offline, a navigation still renders the shell — and the banner says *why* the
 *      page is empty instead of leaving a blank screen that looks like "no data";
 *   2. no API response is ever in Cache Storage, even after the app made dozens of
 *      `/api/v1/**` calls — the rule is not "we cannot think of a case", it is
 *      "enumerate every cache entry and look";
 *   3. a newer worker's `activate` deletes the previous shell cache, which is the only
 *      thing that stops a released tab from reading last week's `index-ABC.js`.
 *
 * The fourth item of the plan (manifest-only, no service worker at all) is a static
 * property of `public/manifest.webmanifest` and is asserted without a browser below.
 */
import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";

const CONVERSATION = "/#/conversation-center?kind=chat";

/**
 * Wait until our worker controls this page — otherwise a reload is not answered by the shell.
 *
 * `waitForFunction` does not wait for an async predicate: it receives the Promise the function
 * returned, which is truthy, so it passes on the first poll. This helper did exactly that until
 * 2026-12-14, so all four tests raced the worker's `install` — under twelve parallel workers the
 * page was still uncontrolled with an empty shell cache (0 entries) while the helper had already
 * returned, which is the `[]` this file reported. `navigator.serviceWorker.controller` is set by
 * `clients.claim()` at the end of `activate`, i.e. after `cache.addAll`, so it is a synchronous
 * proof that the precache ran; the cache is counted as a second, independent reading.
 */
async function waitForController(page: Page) {
  await page.waitForFunction(
    () => !!navigator.serviceWorker.controller?.scriptURL.endsWith("/sw.js"),
    undefined,
    { timeout: 30_000 },
  );
  await expect
    .poll(async () => page.evaluate(async () => (await caches.keys()).length), { timeout: 30_000 })
    .toBeGreaterThan(0);
}

async function cacheEntries(page: Page): Promise<string[]> {
  return page.evaluate(async () => {
    const out: string[] = [];
    for (const name of await caches.keys()) {
      const cache = await caches.open(name);
      for (const request of await cache.keys()) {
        out.push(`${name} ${new URL(request.url).pathname}`);
      }
    }
    return out;
  });
}

test("offline: the shell renders, the banner explains it, and the API is not answered", async ({ context, page }) => {
  await mockBackend(page);
  await page.goto(CONVERSATION);
  await expect(page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标")).toBeVisible();
  await waitForController(page);
  // A second visit is the one a returning user gets: the worker answers the navigation.
  await page.goto(CONVERSATION);
  await expect(page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标")).toBeVisible();

  const before = await cacheEntries(page);
  expect(before.map((e) => e.split(" ")[1])).toContain("/index.html");

  // The stubbed backend has to go before "offline" means anything: Playwright answers a
  // routed request whether or not the network is emulated off, so leaving the stub in place
  // would make the assertion below pass for the wrong reason (it first did: "answered 200").
  await page.unroute("**/api/v1/**");
  await context.setOffline(true);
  await page.reload();

  // The shell: what was cached at install is what the browser runs with no network.
  await expect(page.getByTestId("offline-notice")).toBeVisible();
  await expect(page.locator("#root")).not.toBeEmpty();

  // No API answer: if a cached `/api/v1/conversations` existed, this fetch would resolve
  // and a user would read yesterday's data as today's. It must reject instead.
  const api = await page.evaluate(async () => {
    try {
      const res = await fetch("/api/v1/readyz");
      return `answered ${res.status}`;
    } catch (error) {
      return `rejected ${(error as Error).name}`;
    }
  });
  expect(api).toMatch(/^rejected /);
});

test("no API response is ever stored in Cache Storage", async ({ page }) => {
  await mockBackend(page);
  await page.goto(CONVERSATION);
  await expect(page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标")).toBeVisible();
  await waitForController(page);
  // Make the kind of requests a user makes, then look at every entry of every cache.
  await page.goto("/#/datasets");
  await page.goto(CONVERSATION);

  const entries = await cacheEntries(page);
  const apiEntries = entries.filter((entry) => /\s\/api\/|\s\/v1\//.test(entry));
  expect(apiEntries).toEqual([]);
  // …and the caches are not empty, so the assertion above is not "nothing was cached".
  expect(entries.length).toBeGreaterThan(1);
});

test("the cache name is the build's, and activate deletes the previous shell", async ({ page }) => {
  await mockBackend(page);
  await page.goto(CONVERSATION);
  await waitForController(page);

  const swSource = await (await page.request.get("/sw.js")).text();
  const buildName = /const CACHE = "([^"]+)"/.exec(swSource)?.[1];
  expect(buildName).toMatch(/^rgx-shell-[A-Za-z0-9_-]+$/);
  // the name carries the entry bundle's hash, so two builds cannot share a cache
  const entry = /\/assets\/index-([A-Za-z0-9_-]+)\.js/.exec(swSource)?.[1];
  expect(buildName).toBe(`rgx-shell-${entry}`);
  expect(await page.evaluate(() => caches.keys())).toContain(buildName);

  // A foreign cache must survive an activate: this origin may host other apps' workers.
  await page.evaluate(async () => {
    const other = await caches.open("someone-elses-cache");
    await other.put("/keep", new Response("keep"));
  });

  // Simulate the next release: a second worker, served by the same real server from a
  // file written into `dist/`, with a different cache name. Intercepting `/sw.js` does not
  // work (Playwright does not route a service-worker script fetch), and a synthetic
  // `data:` worker would not be same-origin — so the file has to exist on disk.
  const dist = path.resolve(process.cwd(), "dist");
  const nextWorker = path.join(dist, "sw-next.js");
  fs.writeFileSync(
    nextWorker,
    fs.readFileSync(path.join(dist, "sw.js"), "utf8").replace(/const CACHE = "[^"]+"/, 'const CACHE = "rgx-shell-NEXTBUILD"'),
    "utf8",
  );
  try {
    await page.evaluate(async () => {
      const reg = await navigator.serviceWorker.register("/sw-next.js");
      for (let i = 0; i < 120; i += 1) {
        if (reg.active?.state === "activated") return;
        await new Promise((resolve) => setTimeout(resolve, 250));
      }
      throw new Error(`the replacement worker never activated (active=${reg.active?.state})`);
    });
    // Installing creates the new cache; deleting the old one happens a moment later in
    // `activate`, which is why this is a poll and not a single read.
    await expect
      .poll(async () => page.evaluate(() => caches.keys()), { timeout: 30_000 })
      .toEqual(expect.arrayContaining(["rgx-shell-NEXTBUILD"]));
    await expect
      .poll(async () => page.evaluate(() => caches.keys()), { timeout: 30_000 })
      .not.toContain(buildName);
    const kept = await page.evaluate(() => caches.keys());
    expect(kept).toContain("someone-elses-cache");
  } finally {
    fs.rmSync(nextWorker, { force: true });
  }
});

test("the install manifest is complete without a service worker", async () => {
  // Worst case from the plan: if a browser refuses the worker, "offline unavailable" is the
  // honest sentence — but install still needs a manifest, a name and 192/512 icons.
  const file = path.resolve(process.cwd(), "public/manifest.webmanifest");
  const manifest = JSON.parse(fs.readFileSync(file, "utf8")) as {
    display: string;
    start_url: string;
    scope: string;
    icons: { src: string; sizes: string; purpose?: string }[];
  };
  expect(manifest.display).toBe("standalone");
  expect(manifest.start_url).toBe("/");
  expect(manifest.scope).toBe("/");
  const sizes = manifest.icons.map((i) => i.sizes).sort();
  expect(sizes).toEqual(["192x192", "192x192", "512x512", "512x512"]);
  expect(manifest.icons.filter((i) => i.purpose === "maskable").length).toBe(2);
  for (const icon of manifest.icons) {
    expect(fs.existsSync(path.resolve(process.cwd(), "public", icon.src.replace(/^\//, "")))).toBe(true);
  }
});

/**
 * The shell's rules, checked against the code that generates it (doc/403 §3).
 *
 * These are deliberately *shape* assertions plus one filesystem assertion: the browser
 * behaviour (install, offline, activate) is in `e2e/pwa-shell.spec.ts`. What is easy to
 * get wrong here — and impossible to see in a passing e2e — is the list of things that
 * must never be true of the cache: a cache name that does not move between builds, an
 * asset missing from the precache, an `/api/` path that reaches `caches.match`.
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

import {
  PUBLIC_SHELL_FILES,
  SHELL_CACHE_PREFIX,
  buildIdOf,
  shellAssets,
  shellPlan,
  swSource,
} from "./shell";

const WEB = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

const BUILD_A = ["index.html", "assets/index-Cn0dBgdm.js", "assets/index-B8ADUoJJ.css", "assets/vendor-react-abc123.js"];
const BUILD_B = ["index.html", "assets/index-ZZZZZZZZ.js", "assets/vendor-react-abc123.js"];

describe("pwa shell plan", () => {
  it("names the cache after the entry bundle, so a release cannot reuse the old one", () => {
    expect(shellPlan(BUILD_A).cacheName).toBe(`${SHELL_CACHE_PREFIX}Cn0dBgdm`);
    expect(shellPlan(BUILD_B).cacheName).toBe(`${SHELL_CACHE_PREFIX}ZZZZZZZZ`);
    // the one property that makes the name useful: a new build is a different name
    expect(shellPlan(BUILD_A).cacheName).not.toBe(shellPlan(BUILD_B).cacheName);
  });

  it("refuses to invent a version when there is no hashed entry bundle", () => {
    expect(() => buildIdOf(["index.html", "assets/vendor-react-abc.js"])).toThrow(/refusing to invent/);
  });

  it("pre-caches index.html, the hashed js/css, the manifest and the icons — and nothing else", () => {
    const plan = shellPlan(BUILD_A);
    expect(plan.precache).toEqual([
      "/index.html",
      "/assets/index-B8ADUoJJ.css",
      "/assets/index-Cn0dBgdm.js",
      "/assets/vendor-react-abc123.js",
      ...PUBLIC_SHELL_FILES,
    ]);
    // a source map is not what the first paint needs, and a 404 in addAll aborts the install
    expect(shellAssets(["assets/index-a.js", "assets/index-a.js.map", "assets/logo.svg"])).toEqual([
      "/assets/index-a.js",
    ]);
    for (const entry of plan.precache) expect(entry).not.toMatch(/\/api\/|\/v1\//);
  });

  it("pre-caches only files that exist on disk", () => {
    const missing = PUBLIC_SHELL_FILES.filter((f) => !fs.existsSync(path.join(WEB, "public", f.replace(/^\//, ""))));
    expect(missing).toEqual([]);
  });

  it("bypasses /api/ and /v1/ on the first line of the fetch handler", () => {
    const src = swSource(shellPlan(BUILD_A));
    const handlerAt = src.indexOf('self.addEventListener("fetch"');
    const bypassAt = src.indexOf('startsWith("/api/")');
    const anyCacheAt = src.indexOf("matchShell(", handlerAt);
    expect(handlerAt).toBeGreaterThan(-1);
    expect(bypassAt).toBeGreaterThan(handlerAt);
    // the API check has to come before anything that could answer from a cache
    expect(bypassAt).toBeLessThan(anyCacheAt);
    expect(src).toContain('startsWith("/v1/")');
  });

  it("deletes every other shell cache on activate, and leaves anything else alone", () => {
    const src = swSource(shellPlan(BUILD_A));
    const activate = src.slice(src.indexOf('self.addEventListener("activate"'), src.indexOf('self.addEventListener("fetch"'));
    expect(activate).toMatch(/caches\s*\.keys\(\)/);
    expect(activate).toContain("key.startsWith(CACHE_PREFIX) && key !== CACHE");
    expect(activate).toMatch(/caches\.delete\(key\)/);
    // unrelated caches belong to someone else (another app on the same origin)
    expect(src).toContain(`const CACHE_PREFIX = ${JSON.stringify(SHELL_CACHE_PREFIX)}`);
  });

  it("looks the shell up with ignoreVary, because every module-script request carries an Origin", () => {
    // `vite preview` sends `Vary: Origin` next to CORS headers. The precache fetch has no
    // Origin; a `<script type=module>` fetch does. A Vary-respecting `caches.match` therefore
    // misses every JS chunk: index.html renders from cache and the app never boots. The e2e
    // run on 2026-12-07 showed exactly that (12 x net::ERR_FAILED). Grepping the source is
    // deliberate: the generated body is plain JS and this is the one line that must not drift.
    const src = swSource(shellPlan(BUILD_A));
    expect(src).toContain("caches.match(request, { ignoreVary: true })");
    const calls = src.split("caches.match(").length - 1;
    expect(src.split("caches.match(request, { ignoreVary: true })").length - 1).toBe(1);
    // no bare `caches.match` left that would silently respect Vary again
    expect(src).not.toMatch(/caches\.match\((?!request, \{ ignoreVary)/);
    expect(calls).toBeLessThanOrEqual(2);
  });

  it("answers a navigation from the network first, and only then from the shell", () => {
    const src = swSource(shellPlan(BUILD_A));
    const nav = src.slice(src.indexOf('mode === "navigate"'), src.indexOf("event.respondWith(matchShell(event.request)"));
    expect(nav.indexOf("fetch(event.request)")).toBeLessThan(nav.indexOf('matchShell("/index.html")'));
  });
});

// Domain 1: identity, platform shell, dashboard, cross-cutting states.
import { login, openRoute, mainText, normalizeText, findResponses, responseJson, unwrapEnvelope, shot } from "../harness.mjs";
import { makeCreateCase, makeListCase, makeShowCase, primaryPath } from "../resource-cases.mjs";
import { effectSnapshot, observableEffectVerdict } from "../effects.mjs";

async function sidebarFacts(session) {
  // Expand every collapsed group button so visibility assertions are not
  // false positives from a collapsed default.
  const sidebar = session.page.locator('[data-sidebar="sidebar"]:not([data-mobile="true"])').first();
  const groups = sidebar.locator("[data-group-key][aria-expanded='false']");
  const count = await groups.count().catch(() => 0);
  for (let i = 0; i < Math.min(count, 20); i++) {
    const button = groups.nth(0);
    if (!(await button.count().catch(() => 0))) break;
    await button.click({ timeout: 1500 }).catch(() => {});
    await session.page.waitForTimeout(80);
  }
  const links = await sidebar
    .locator("a[href]")
    .evaluateAll((els) =>
      els
        .filter((el) => {
          const rect = el.getBoundingClientRect();
          return rect.width > 0 && rect.height > 0;
        })
        .map((el) => ({
          href: el.getAttribute("href") || "",
          text: (el.innerText || el.textContent || "").replace(/\s+/g, " ").trim(),
        })),
    )
    .catch(() => []);
  return links;
}

function hasAny(text, needles) {
  return needles.some((needle) => text.includes(needle));
}

export const cases = [
  {
    id: "auth.login",
    domain: "identity-platform",
    session: "login",
    async run(ctx, session) {
      const result = await login(session, { user: ctx.credentials.user, password: ctx.credentials.password });
      const text = normalizeText(await mainText(session));
      const failures = [];
      const loginRecords = findResponses(session, (r) => r.path === "/api/v1/auth/login");
      const loginOk = loginRecords.find((r) => r.status >= 200 && r.status < 300);
      if (!loginOk) failures.push(`browser login observed no 2xx /api/v1/auth/login: ${loginRecords.map((r) => r.status).join(",") || "none"}`);
      if (/^#\/login/.test(result.hash || "")) failures.push(`still on login route after valid credentials: ${result.hash}`);
      if (!hasAny(text, ["工作区", "仪表板", "总 Tokens"])) failures.push("post-login dashboard content not visible");
      const passwordType = await session.page.locator('input[type="password"]').count().catch(() => 0);
      if (passwordType > 0) failures.push("password input still rendered after login");
      ctx.adminStorageState = await session.context.storageState();
      return { route: result.hash, facts: { hash: result.hash, loginStatus: loginOk?.status ?? null }, failures };
    },
  },
  {
    id: "auth.login-failure",
    domain: "identity-platform",
    session: "login-fail",
    allowHttpErrors: [/\/api\/v1\/auth\/login$/],
    allowConsole: [/Failed to load resource/, /40101: invalid username or password/],
    async run(ctx, session) {
      const result = await login(session, {
        user: ctx.credentials.user,
        password: `wrong-${Date.now()}-${Math.random().toString(36).slice(2)}`,
        expectFailure: true,
      });
      const failures = [];
      const text = normalizeText(result.text);
      if (!/^#\/login/.test(result.hash || "")) failures.push(`bad credentials left login route: ${result.hash}`);
      const stillHasForm = (await session.page.locator('input[name="username"]').count().catch(() => 0)) > 0;
      if (!stillHasForm) failures.push("login form missing after failed login");
      const badResponse = findResponses(session, (r) => r.path === "/api/v1/auth/login" && r.status >= 400);
      if (!badResponse.length) failures.push("failed login observed no 4xx /api/v1/auth/login response");
      const errorShown = hasAny(text, ["错误", "失败", "无效", "频繁", "拒绝"]);
      if (!errorShown) failures.push("no visible error message after failed login");
      return {
        route: result.hash,
        facts: { hash: result.hash, loginStatus: badResponse[badResponse.length - 1]?.status ?? null, errorShown },
        failures,
      };
    },
  },
  {
    id: "shell.sidebar",
    domain: "identity-platform",
    session: "admin",
    async run(ctx, session) {
      const route = await openRoute(session, "/");
      const failures = [];
      const facts = {};
      const sidebarVisible = await session.page.locator("aside, [data-sidebar='sidebar']").first().isVisible().catch(() => false);
      if (!sidebarVisible) failures.push("sidebar is not visible on desktop");
      const trigger = session.page.locator('[data-sidebar="trigger"]').first();
      if (!(await trigger.isVisible().catch(() => false))) failures.push("sidebar trigger is not visible on desktop");
      const beforeState = await session.page.locator('[data-slot="sidebar"][data-state]').first().getAttribute("data-state").catch(() => null);
      if (beforeState === "expanded") {
        const beforeSnap = await effectSnapshot(session.page, session);
        await trigger.click().catch(() => {});
        await session.page.waitForTimeout(250);
        const afterSnap = await effectSnapshot(session.page, session);
        const effect = observableEffectVerdict(beforeSnap, afterSnap);
        facts.toggleEffect = effect.code;
        if (!effect.ok) failures.push(`${effect.code}: sidebar trigger ${effect.detail}`);
        const afterState = await session.page.locator('[data-slot="sidebar"][data-state]').first().getAttribute("data-state").catch(() => null);
        facts.sidebarToggle = `${beforeState}->${afterState}`;
        if (afterState !== "collapsed") failures.push(`sidebar trigger did not collapse desktop sidebar (state ${afterState})`);
        await trigger.click().catch(() => {});
        await session.page.waitForTimeout(250);
      } else {
        failures.push(`desktop sidebar did not start expanded (state ${beforeState})`);
      }
      const links = await sidebarFacts(session);
      facts.linkCount = links.length;
      const hrefs = new Set(links.map((link) => link.href));
      for (const expected of ["#/datasets", "#/tenants", "#/users", "#/roles", "#/knowledge-freshness", "#/asset-governance", "#/release-governance", "#/system"]) {
        if (!hrefs.has(expected)) failures.push(`sidebar missing link ${expected}`);
      }
      if (hrefs.has("#/enterprise-connections")) failures.push("sidebar exposes dead-end enterprise-connections entry");
      if (links.length < 20) failures.push(`sidebar renders only ${links.length} links after expanding groups`);
      const desktopSidebar = session.page.locator('[data-sidebar="sidebar"]:not([data-mobile="true"])').first();
      const datasetLink = desktopSidebar.locator("a[href='#/datasets']").first();
      if (await datasetLink.count()) {
        await datasetLink.click();
        await session.page.waitForTimeout(500);
        const hash = await session.page.evaluate(() => location.hash).catch(() => "");
        const text = normalizeText(await mainText(session));
        facts.navigatedHash = hash;
        if (!hash.startsWith("#/datasets")) failures.push(`clicking sidebar datasets link did not navigate: ${hash}`);
        if (!text.includes("数据集")) failures.push("datasets list did not render after sidebar click");
      }
      return { route, facts, failures };
    },
  },
  {
    id: "shell.workbench-redirect",
    domain: "identity-platform",
    session: "admin",
    async run(ctx, session) {
      const route = await openRoute(session, "/workbench");
      const hash = await session.page.evaluate(() => location.hash).catch(() => "");
      const text = normalizeText(await mainText(session));
      const failures = [];
      if (!hash.startsWith("#/conversation-center")) failures.push(`/workbench did not redirect to conversation-center: ${hash}`);
      if (!text.includes("跨应用会话") && !text.includes("可用目标应用")) failures.push("conversation center content not visible after /workbench redirect");
      const record = primaryPath(session, "/api/v1/workbench/recent-sessions");
      if (!record) failures.push("conversation center observed no 2xx /api/v1/workbench/recent-sessions");
      return { route: hash, facts: { hash, api: record?.status ?? null }, failures };
    },
  },
  {
    id: "dashboard.summary",
    domain: "identity-platform",
    session: "admin",
    screenshot: true,
    async run(ctx, session) {
      const route = await openRoute(session, "/");
      const text = normalizeText(await mainText(session));
      const failures = [];
      const facts = { route };
      const summary = primaryPath(session, "/api/v1/dashboard");
      if (!summary) failures.push("no 2xx GET /api/v1/dashboard observed");
      const health = primaryPath(session, "/api/v1/system/health");
      facts.summary = summary?.status ?? null;
      facts.health = health?.status ?? null;
      if (!health) failures.push("no 2xx GET /api/v1/system/health observed");
      let data = null;
      if (summary) data = unwrapEnvelope(await responseJson(summary));
      const cards = [
        ["工作区", "tenants"],
        ["用户", "users"],
        ["数据集", "datasets"],
        ["文档", "documents"],
        ["模型供应商", "providers"],
        ["API Key", "api_keys"],
      ];
      for (const [label, key] of cards) {
        if (!text.includes(label)) failures.push(`dashboard summary card missing label "${label}"`);
        if (data && typeof data[key] === "number") {
          const value = data[key];
          const escaped = String(value).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
          const pattern = new RegExp(`${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*\\n?\\s*${escaped}(\\b|$)`, "m");
          if (!pattern.test(text)) failures.push(`dashboard card "${label}" does not show API value ${value}`);
        }
      }
      if (!hasAny(text, ["在线", "不可达"])) failures.push("engine health status not rendered");
      if (data) facts.summaryValues = data;
      return { route, facts, failures };
    },
  },
  {
    id: "dashboard.usage",
    domain: "identity-platform",
    session: "admin",
    async run(ctx, session) {
      const route = await openRoute(session, "/");
      const text = normalizeText(await mainText(session));
      const failures = [];
      const facts = { route };
      const usageRecords = findResponses(session, (r) => r.path === "/api/v1/usage" && r.method === "GET");
      const first = usageRecords.find((r) => r.status >= 200 && r.status < 300);
      if (!first) failures.push("no 2xx GET /api/v1/usage observed on dashboard");
      for (const marker of ["总 Tokens", "总请求数", "总估算成本", "Token 使用趋势", "Token 分布", "近 7 天", "近 30 天", "近 90 天"]) {
        if (!text.includes(marker)) failures.push(`dashboard usage marker missing: "${marker}"`);
      }
      const rows = first ? unwrapEnvelope(await responseJson(first)) : [];
      if (Array.isArray(rows) && rows.length === 0 && !text.includes("暂无使用数据")) {
        failures.push("empty usage did not render the empty-state copy");
      }
      const beforeCount = usageRecords.length;
      const rangeButton = session.page.locator("main button", { hasText: "近 30 天" }).first();
      if (await rangeButton.count()) {
        await rangeButton.click();
        await session.page.waitForLoadState("networkidle", { timeout: 10000 }).catch(() => {});
        await session.page.waitForTimeout(300);
        const after = findResponses(session, (r) => r.path === "/api/v1/usage" && r.method === "GET");
        const newOnes = after.slice(beforeCount);
        facts.rangeRequests = newOnes.map((r) => `${r.status}${r.query}`);
        if (!newOnes.length) failures.push("clicking 近 30 天 did not trigger a new /api/v1/usage request");
        else {
          const ok = newOnes.find((r) => r.status >= 200 && r.status < 300);
          if (!ok) failures.push("new /api/v1/usage request after range switch was not 2xx");
          const firstQuery = first?.query ?? "";
          if (ok && firstQuery && ok.query === firstQuery) failures.push(`range switch did not change date_from query (${ok.query})`);
        }
      } else {
        failures.push("近 30 天 range button not found");
      }
      return { route, facts, failures };
    },
  },
  {
    id: "dashboard.export",
    domain: "identity-platform",
    session: "admin",
    async run(ctx, session) {
      const route = await openRoute(session, "/");
      const failures = [];
      const facts = { route };
      const usageRecord = primaryPath(session, "/api/v1/usage");
      const exportButton = session.page.locator("main button", { hasText: "导出" }).first();
      if (!(await exportButton.count())) {
        failures.push("dashboard export button not found");
        return { route, facts, failures };
      }
      if (await exportButton.isDisabled().catch(() => false)) {
        failures.push("dashboard export button is disabled despite usage data");
        return { route, facts, failures };
      }
      let download = null;
      try {
        [download] = await Promise.all([
          session.page.waitForEvent("download", { timeout: 8000 }),
          exportButton.click(),
        ]);
      } catch (error) {
        failures.push(`clicking export did not trigger a download: ${error?.message ?? error}`);
      }
      if (download) {
        facts.filename = download.suggestedFilename();
        const stream = await download.createReadStream().catch(() => null);
        let content = "";
        if (stream) {
          const chunks = [];
          for await (const chunk of stream) chunks.push(chunk);
          content = Buffer.concat(chunks).toString("utf8");
        }
        if (!/\.csv$/i.test(facts.filename || "")) failures.push(`unexpected download filename: ${facts.filename}`);
        const lines = content.replace(/^\uFEFF/, "").split(/\r?\n/).filter(Boolean);
        if (!lines[0]?.includes("date,tokens_in,tokens_out,requests,estimated_cost")) {
          failures.push(`CSV header mismatch: ${lines[0] ?? "(empty)"}`);
        }
        const rows = usageRecord ? unwrapEnvelope(await responseJson(usageRecord)) : [];
        const expectedRows = Array.isArray(rows) ? rows.length : 0;
        facts.csvRows = Math.max(0, lines.length - 1);
        if (expectedRows > 0 && facts.csvRows !== expectedRows) {
          failures.push(`CSV rows ${facts.csvRows} differ from API usage rows ${expectedRows}`);
        }
        const text = normalizeText(await session.page.locator("body").innerText().catch(() => ""));
        if (!text.includes("已导出 CSV")) failures.push("export success toast not visible after download");
      }
      return { route, facts, failures };
    },
  },
  {
    id: "states.error-injection",
    domain: "identity-platform",
    session: "admin",
    allowHttpErrors: [/\/api\/v1\/tenants/],
    allowConsole: [/Failed to load resource/, /error boundary/i, /The above error occurred/i],
    async run(ctx, session) {
      const failures = [];
      const facts = {};
      const inject = async (route) => {
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code: 500, message: "ui-accept injected failure" }),
        });
      };
      await session.page.route("**/api/v1/tenants*", inject);
      try {
        await openRoute(session, "/tenants");
        const brokenText = normalizeText(await mainText(session));
        facts.brokenText = brokenText.slice(0, 200);
        const errorShown = hasAny(brokenText, ["出错了", "加载失败", "错误", "重试", "失败"]);
        if (!errorShown) failures.push("500 response did not render any visible error state");
        const rows = await session.page.locator("main table tbody tr").count().catch(() => 0);
        if (rows > 0) failures.push("500 response still rendered table rows");
        const injected = findResponses(session, (r) => r.path.startsWith("/api/v1/tenants") && r.status === 500);
        facts.injected = injected.length;
        if (!injected.length) failures.push("error injection was not hit by the page");
      } finally {
        await session.page.unroute("**/api/v1/tenants*", inject).catch(() => {});
      }
      await openRoute(session, "/tenants");
      const recovered = normalizeText(await mainText(session));
      const okRecord = findResponses(session, (r) => r.path.startsWith("/api/v1/tenants") && r.status >= 200 && r.status < 300);
      facts.recovered = okRecord.length > 0;
      if (!okRecord.length) failures.push("page did not recover with 2xx after removing error injection");
      if (!recovered.includes("工作区管理")) failures.push("recovered tenants page missing its title");
      return { route: "#/tenants", facts, failures };
    },
  },
  {
    id: "states.empty-fixture",
    domain: "identity-platform",
    session: "admin",
    async run(ctx, session) {
      const route = await openRoute(session, "/teams");
      const text = normalizeText(await mainText(session));
      const failures = [];
      for (const marker of ["团队管理", "暂无团队", "创建团队后，可添加成员并绑定项目。"]) {
        if (!text.includes(marker)) failures.push(`empty teams state missing "${marker}"`);
      }
      const record = primaryPath(session, "/api/v1/teams");
      let total = null;
      if (!record) failures.push("empty teams page observed no 2xx GET /api/v1/teams");
      else {
        const body = unwrapEnvelope(await responseJson(record));
        const items = Array.isArray(body) ? body : body?.items ?? [];
        total = typeof body?.total === "number" ? body.total : items.length;
        if (total !== 0) failures.push(`empty fixture expects 0 teams, API answered ${total}`);
      }
      if (hasAny(text, ["加载失败", "出错了"])) failures.push("empty teams page shows an error state");
      return { route, facts: { total }, failures };
    },
  },
  {
    id: "role.viewer-visibility",
    domain: "identity-platform",
    session: "viewer",
    allowHttpErrors: [/\/api\/v1\/tenants/],
    allowConsole: [/Failed to load resource/, /403: insufficient permission/],
    async run(ctx, session) {
      const failures = [];
      const facts = {};
      await login(session, {
        user: ctx.fixtures.viewerUsername,
        password: ctx.fixtures.viewerPassword,
      });
      await openRoute(session, "/");
      const hash = await session.page.evaluate(() => location.hash).catch(() => "");
      facts.landingHash = hash;
      if (/^#\/login/.test(hash)) failures.push("viewer session was sent to login");
      const links = await sidebarFacts(session);
      const hrefs = new Set(links.map((link) => link.href));
      facts.sidebarLinks = links.length;
      for (const allowed of ["#/datasets", "#/notifications"]) {
        if (!hrefs.has(allowed)) failures.push(`viewer sidebar missing allowed link ${allowed}`);
      }
      for (const forbidden of ["#/tenants", "#/roles", "#/teams", "#/branding", "#/api-keys", "#/audit", "#/system", "#/model-providers", "#/asset-governance", "#/enterprise-connections", "#/alerts"]) {
        if (hrefs.has(forbidden)) failures.push(`viewer sidebar exposes forbidden link ${forbidden}`);
      }
      await openRoute(session, "/tenants");
      const deniedHash = await session.page.evaluate(() => location.hash).catch(() => "");
      const deniedText = normalizeText(await mainText(session));
      const api403 = findResponses(session, (r) => r.path.startsWith("/api/v1/tenants") && r.status === 403);
      facts.deniedHash = deniedHash;
      facts.deniedApi = api403.length;
      if (!/^#\/access-denied/.test(deniedHash)) {
        failures.push(`viewer direct /tenants did not redirect to #/access-denied (hash=${deniedHash})`);
      }
      if (!api403.length) failures.push("viewer GET /api/v1/tenants did not return 403");
      if (!hasAny(deniedText, ["无权访问", "没有访问该页面的权限"])) {
        failures.push("viewer direct /tenants page shows no explicit denial state");
      }
      const rows = await session.page.locator("main table tbody tr").count().catch(() => 0);
      if (rows > 0) failures.push("viewer direct /tenants page rendered table rows despite 403");
      return { route: "#/tenants", facts, failures };
    },
  },
  {
    id: "responsive.mobile",
    domain: "identity-platform",
    session: "mobile",
    screenshot: true,
    async run(ctx, session) {
      const route = await openRoute(session, "/datasets");
      const failures = [];
      const facts = { route };
      const text = normalizeText(await mainText(session));
      if (!text.includes("数据集")) failures.push("mobile datasets content not visible");
      const overflow = await session.page.evaluate(() => ({
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
      })).catch(() => ({ scrollWidth: 0, innerWidth: 0 }));
      facts.overflow = overflow;
      if (overflow.scrollWidth > overflow.innerWidth + 2) {
        failures.push(`mobile page has horizontal overflow: ${overflow.scrollWidth} > ${overflow.innerWidth}`);
      }
      const trigger = session.page.locator('[data-sidebar="trigger"]').first();
      if (!(await trigger.isVisible().catch(() => false))) failures.push("mobile sidebar trigger not visible in header");
      const fontSize = await session.page.evaluate(() => parseFloat(getComputedStyle(document.body).fontSize)).catch(() => 0);
      facts.fontSize = fontSize;
      if (fontSize && fontSize < 12) failures.push(`mobile body font-size too small: ${fontSize}px`);
      await shot(session, "mobile-datasets");
      if (await trigger.isVisible().catch(() => false)) {
        await trigger.click();
        await session.page.waitForTimeout(350);
        const sheetVisible = await session.page.locator('[data-sidebar="sidebar"][data-mobile="true"]').first().isVisible().catch(() => false);
        facts.mobileSheet = sheetVisible;
        if (!sheetVisible) failures.push("clicking mobile sidebar trigger did not open the sidebar sheet");
        await shot(session, "mobile-sidebar-open");
        if (sheetVisible) {
          await session.page.keyboard.press("Escape");
          await session.page.waitForTimeout(250);
        }
      }
      return { route, facts, failures };
    },
  },
  makeListCase("tenants", {
    domain: "identity-platform",
    list: { titles: ["工作区管理"], api: "/api/v1/tenants", countCheck: true, rowFields: ["name"] },
  }),
  makeListCase("users", {
    domain: "identity-platform",
    list: { titles: ["用户管理"], api: "/api/v1/users", countCheck: true, rowFields: ["username", "email"], markers: ["角色"] },
  }),
  makeCreateCase("users", { domain: "identity-platform", create: { fields: ["用户名"], noEnglishCreate: true } }),
  makeListCase("roles", {
    domain: "identity-platform",
    list: { titles: ["角色权限"], api: "/api/v1/roles", countCheck: true, rowFields: ["name"], markers: ["内置", "作用域"] },
  }),
  makeListCase("teams", {
    domain: "identity-platform",
    list: { titles: ["团队管理"], api: "/api/v1/teams", emptyText: "暂无团队", markers: ["创建团队后，可添加成员并绑定项目。"] },
  }),
  makeShowCase("teams", { domain: "identity-platform", show: { missingId: true, markers: ["团队管理", "暂无团队"] } }),
  makeListCase("api-keys", {
    domain: "identity-platform",
    // The empty-state copy only renders when the list is empty; a populated
    // list is judged by the API/table oracle instead of an empty marker.
    list: { titles: ["API 密钥"], api: "/api/v1/keys", emptyText: "暂无数据" },
  }),
  makeCreateCase("api-keys", {
    domain: "identity-platform",
    create: { fields: ["密钥名称", "月度Token额度", "IP 白名单"], submitMarkers: ["生成密钥"] },
  }),
  makeListCase("audit", {
    domain: "identity-platform",
    list: { titles: ["审计日志"], api: "/api/v1/audit", countCheck: true, rowFields: ["action"], markers: ["操作者", "动作", "资源", "导出"] },
  }),
  makeListCase("usage", {
    domain: "identity-platform",
    list: { titles: ["用量统计"], api: "/api/v1/usage", apiAlso: ["/api/v1/usage/details"], markers: ["输入 Token", "输出 Token", "请求数"] },
  }),
  makeListCase("notifications", {
    domain: "identity-platform",
    list: { titles: ["通知"], api: "/api/v1/notifications", markers: ["通知订阅", "导出"] },
  }),
];

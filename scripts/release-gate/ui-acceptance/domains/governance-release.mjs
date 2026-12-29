// Domain 4: governance, release and asset surfaces, plus their regressions.
import { openRoute, mainText, normalizeText } from "../harness.mjs";
import { makeListCase, makeShowCase, makeCreateCase, primaryPath } from "../resource-cases.mjs";

export const cases = [
  makeListCase("approvals", {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    list: {
      titles: ["审批中心"],
      api: "/api/v1/approvals",
      countCheck: true,
      rowFields: ["request_no", "title"],
      emptyText: "暂无审批单",
      markers: ["待我审批", "我发起的", "全部"],
    },
  }),
  makeShowCase("approvals", {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    show: {
      missingId: true,
      markers: ["审批中心"],
      redirectHash: "#/approvals",
      missingApi: "/api/v1/approvals/__ui_accept_missing__",
    },
  }),
  makeCreateCase("approvals", {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    create: {
      fields: ["对象类型", "动作", "审批对象", "标题", "申请原因", "申请载荷"],
      submitMarkers: ["提交审批"],
    },
  }),
  makeListCase("approval-policies", {
    domain: "governance-release",
    conditional: "approvalsEnabled",
    list: {
      titles: ["审批策略"],
      api: "/api/v1/approval-policies",
      countCheck: true,
      rowFields: ["object_type", "action"],
      emptyText: "暂无审批策略",
      markers: ["新建审批策略", "使用推荐策略"],
    },
  }),
  makeListCase("release-governance", {
    domain: "governance-release",
    list: {
      titles: ["发布治理"],
      api: "/api/v1/release-candidates",
      markers: ["候选版本", "评估运行", "证据 / 门禁", "质量问题"],
    },
  }),
  makeListCase("asset-governance", {
    domain: "governance-release",
    list: {
      titles: ["资产治理"],
      api: "/api/v1/scenario-template-assets",
      markers: ["提示词策略", "知识生命周期", "新建模板"],
    },
  }),
  makeListCase("alerts", {
    domain: "governance-release",
    list: {
      titles: ["告警事件"],
      api: "/api/v1/alerts",
      countCheck: true,
      rowFields: ["title"],
      markers: ["未处理", "级别", "类型"],
    },
  }),
  makeListCase("alert-deliveries", {
    domain: "governance-release",
    list: {
      titles: ["告警投递"],
      api: "/api/v1/alerts/deliveries",
      emptyText: "暂无告警投递记录",
      markers: ["待处理", "已成功", "已失败"],
    },
  }),
  {
    id: "regression.asset-governance.chat-wizard",
    domain: "governance-release",
    session: "admin",
    screenshot: true,
    async run(ctx, session) {
      const route = await openRoute(session, "/asset-governance");
      const failures = [];
      const facts = { route };
      const text = normalizeText(await mainText(session));
      if (!text.includes("资产治理")) failures.push("asset governance page title not visible");
      const button = session.page.locator("main button", { hasText: "创建对话助手" }).first();
      if (!(await button.count())) {
        failures.push("创建对话助手 action not found on published chat-capable templates");
        return { route, facts, failures };
      }
      const cardText = await button.evaluate((el) => (el.closest('[data-slot="card"]') || el.parentElement?.parentElement)?.innerText ?? "").catch(() => "");
      const templateName = cardText.split(/\n/).map((line) => line.trim()).find((line) => line && !line.includes("创建对话助手") && line.length > 1) ?? "";
      facts.templateName = templateName;
      await button.click();
      await session.page.waitForLoadState("networkidle", { timeout: 10000 }).catch(() => {});
      await session.page.waitForTimeout(500);
      const hash = await session.page.evaluate(() => location.hash).catch(() => "");
      facts.hash = hash;
      if (!/^#\/scenario-templates\?template_id=/.test(hash)) failures.push(`chat wizard click did not route with template_id: ${hash}`);
      const wizardText = normalizeText(await mainText(session));
      if (!wizardText.includes("场景模板向导")) failures.push("scenario wizard did not render after click");
      if (!wizardText.includes("知识与能力体检") && !wizardText.includes("应用形态与配置")) {
        failures.push("scenario wizard steps did not render after click");
      }
      if (templateName && !wizardText.includes(templateName)) {
        failures.push(`scenario wizard does not show the chosen template "${templateName}"`);
      }
      const catalog = primaryPath(session, "/api/v1/scenario-template-catalog");
      if (!catalog) failures.push("scenario wizard observed no 2xx /api/v1/scenario-template-catalog");
      return { route: hash, facts, failures };
    },
  },
  {
    id: "regression.dialog.scroll-baseline",
    domain: "governance-release",
    session: "mobile",
    screenshot: true,
    async run(ctx, session) {
      const route = await openRoute(session, "/asset-governance");
      const failures = [];
      const facts = { route };
      const openButton = session.page.locator("main button", { hasText: "新建模板" }).first();
      if (!(await openButton.count())) {
        failures.push("新建模板 button not found on asset governance");
        return { route, facts, failures };
      }
      await openButton.click();
      const dialog = session.page.locator('[data-slot="dialog-content"]').first();
      try {
        await dialog.waitFor({ state: "visible", timeout: 5000 });
      } catch {
        failures.push("dialog did not open on mobile viewport");
        return { route, facts, failures };
      }
      await session.page.waitForTimeout(250);
      const textarea = dialog.locator("textarea").first();
      const longJson = JSON.stringify({
        description: "x".repeat(400),
        items: Array.from({ length: 30 }, (_, index) => `item-${index}`),
      }, null, 2);
      if (await textarea.count()) {
        await textarea.fill(longJson);
        await session.page.waitForTimeout(150);
      }
      const metrics = await dialog.evaluate((el) => {
        const rect = el.getBoundingClientRect();
        const style = getComputedStyle(el);
        const body = el.querySelector('[data-slot="dialog-body"]');
        const bodyStyle = body ? getComputedStyle(body) : null;
        const footer = el.querySelector('[data-slot="dialog-footer"]');
        const json = el.querySelector("textarea");
        const jsonStyle = json ? getComputedStyle(json) : null;
        return {
          top: rect.top,
          bottom: rect.bottom,
          height: rect.height,
          viewportH: window.innerHeight,
          clientH: el.clientHeight,
          scrollH: el.scrollHeight,
          maxHeight: style.maxHeight,
          overflowY: style.overflowY,
          scrollWidth: document.documentElement.scrollWidth,
          innerWidth: window.innerWidth,
          body: body ? {
            clientH: body.clientHeight,
            scrollH: body.scrollHeight,
            overflowY: bodyStyle ? bodyStyle.overflowY : null,
          } : null,
          footer: footer ? { height: footer.getBoundingClientRect().height } : null,
          json: json ? {
            clientH: json.clientHeight,
            scrollH: json.scrollHeight,
            overflowY: jsonStyle ? jsonStyle.overflowY : null,
            maxHeight: jsonStyle ? jsonStyle.maxHeight : null,
          } : null,
        };
      }).catch(() => null);
      facts.metrics = metrics;
      if (!metrics) {
        failures.push("could not measure dialog box");
      } else {
        if (metrics.top < -1) failures.push(`dialog top clipped: ${metrics.top}`);
        if (metrics.bottom > metrics.viewportH + 1) failures.push(`dialog bottom clipped: ${metrics.bottom} > ${metrics.viewportH}`);
        if (metrics.maxHeight === "none") failures.push("dialog has no max-height constraint");
        if (["auto", "scroll"].includes(metrics.overflowY)) failures.push(`dialog itself scrolls instead of its body (${metrics.overflowY})`);
        if (metrics.scrollWidth > metrics.innerWidth + 2) failures.push(`dialog causes horizontal overflow: ${metrics.scrollWidth} > ${metrics.innerWidth}`);
        if (!metrics.body) {
          failures.push("dialog has no dedicated scrollable body");
        } else {
          if (!["auto", "scroll"].includes(metrics.body.overflowY)) failures.push(`dialog body is not vertically scrollable (${metrics.body.overflowY})`);
          if (metrics.body.scrollH > metrics.body.clientH + 1) {
            const bodyScrollTop = await dialog.evaluate((el) => {
              const body = el.querySelector('[data-slot="dialog-body"]');
              if (!body) return 0;
              body.scrollTop = body.scrollHeight;
              return body.scrollTop;
            });
            facts.bodyScrollTop = bodyScrollTop;
            if (bodyScrollTop <= 0) failures.push("dialog body overflows but could not be scrolled");
          }
        }
        if (!metrics.json) {
          failures.push("template payload JSON editor not found");
        } else {
          if (!["auto", "scroll"].includes(metrics.json.overflowY)) failures.push(`JSON editor is not internally scrollable (${metrics.json.overflowY})`);
          if (metrics.json.clientH > 280) failures.push(`JSON editor is not height-limited (${metrics.json.clientH}px)`);
          if (metrics.json.scrollH > metrics.json.clientH + 1) {
            const jsonScrollTop = await textarea.evaluate((el) => {
              el.scrollTop = el.scrollHeight;
              return el.scrollTop;
            });
            facts.jsonScrollTop = jsonScrollTop;
            if (jsonScrollTop <= 0) failures.push("JSON editor overflows but could not be scrolled internally");
          } else {
            failures.push("long JSON did not overflow the JSON editor internals");
          }
        }
        const cancel = dialog.locator("button", { hasText: "取消" }).first();
        if (!(await cancel.count())) {
          failures.push("dialog footer has no cancel action");
        } else {
          const box = await cancel.boundingBox().catch(() => null);
          if (!box) {
            failures.push("dialog cancel action is not visible");
          } else if (box.y + box.height > metrics.viewportH + 1 || box.y < -1) {
            failures.push(`dialog action button is clipped after body scroll: y=${box.y}, bottom=${box.y + box.height}, viewport=${metrics.viewportH}`);
          }
        }
      }
      await session.page.keyboard.press("Escape");
      await session.page.waitForTimeout(250);
      const stillVisible = await dialog.isVisible().catch(() => false);
      facts.closed = !stillVisible;
      if (stillVisible) failures.push("dialog did not close with Escape");
      return { route, facts, failures };
    },
  },
];

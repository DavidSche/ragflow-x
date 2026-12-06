import { expect, test } from "@playwright/test";

import { json, mockBackend } from "./support/backend-mock";
import { clickWhenStill, closeTargetPanel, openTargetPanel } from "./support/target-panel";


test("unified center completes chat, search and agent conversations", async ({ page }) => {
  await mockBackend(page);
  await page.goto("/#/conversation-center?kind=chat");
  await openTargetPanel(page);
  await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  await closeTargetPanel(page);
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("review contract");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText("Hello")).toBeVisible();
  await expect(page.getByText("已完成")).toBeVisible();
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).get("contextId")).toBe("session-new");

  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("/");
  await expect(page.getByText("/chat")).toBeVisible();
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("@");
  await expect(page.getByText("Contract Assistant").first()).toBeVisible();

  await page.reload();
  await expect(page.getByText("restored answer")).toBeVisible();
  await openTargetPanel(page);
  await page.getByRole("button", { name: "企业搜索" }).click();
  await expect(page.getByText("Legal Search").first()).toBeVisible();
  // 换类型留在抽屉里（列表就是用户刚点开的东西），但打字前要把它放回去。
  await closeTargetPanel(page);
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("find contracts");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText("search answer")).toBeVisible();
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).has("contextId")).toBe(false);

  await openTargetPanel(page);
  await page.getByRole("button", { name: "统一助手" }).click();
  await page.getByRole("button", { name: /Operations Agent/ }).last().click();
  // 读标题，不读「带这个名字的任何文字」：选择是**异步**的（先问一次 `getTarget`），在它落地
  // 之前，列表里那一行本来就写着「Operations Agent」——`.first()` 会在选择还没生效时就通过，
  // 于是下一步以为抽屉已经收走、其实还没收，点下去的会话行在 100ms 后被连抽屉一起卸载。
  // 标题只在选择落地后才存在，所以它证明的是「这次选择已经生效」。
  await expect(page.getByRole("heading", { name: "Operations Agent" })).toBeVisible();
  await expect(page.getByText("Background Pipeline")).toHaveCount(0);
  // 选完应用抽屉就收走了；会话列表还在抽屉里，再打开一次。
  await openTargetPanel(page);
  // 抽屉的滑入是 500ms 的 transform，所以 `visible` 不等于「在屏上」。这一下等行真的停在
  // 视口里再点（`clickWhenStill`），而不是用 `force` 把「那一刻点不到」盖过去：
  // v0.7.3 的 `fe-e2e` 正是红在这里——CI 上点的时候行还在右边缘外面。
  // 会话行在桌面是列的一部分、在手机在抽屉里：不给它挑容器，只要求它「停下且在屏上」。
  await clickWhenStill(page, page.getByText("Agent session").last());
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("run agent");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText("agent answer")).toBeVisible();
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).get("contextId")).toBe("agent-session-1");

  // 回到对话类应用：在手机上，那个列表还在抽屉里。
  await openTargetPanel(page);
  await page.getByRole("button", { name: /Contract Assistant/ }).last().click();
  await expect(page).toHaveURL(/kind=chat&targetId=chat-1/);
});

test("removes an unavailable recent target without requesting its sessions", async ({ page, isMobile }) => {
  let sessionsRequested = false;
  await mockBackend(page);
  await page.route("**/api/v1/agents/stale-agent/sessions", async (route) => {
    sessionsRequested = true;
    await route.fulfill({ status: 404, contentType: "application/json", body: json({ code: 404, message: "agent not found", data: null }) });
  });
  await page.route("**/api/v1/agents/stale-agent", async (route) => {
    await route.fulfill({ status: 404, contentType: "application/json", body: json({ code: 404, message: "agent not found", data: null }) });
  });
  await page.route("**/api/v1/agents/stale-agent/detail", async (route) => {
    await route.fulfill({ status: 404, contentType: "application/json", body: json({ code: 404, message: "agent not found", data: null }) });
  });
  await page.addInitScript(() => {
    localStorage.setItem("conversation-center:recent:tenant-1:user-1", JSON.stringify([{
      target: { id: "stale-agent", kind: "agent", name: "Stale Agent" },
      lastUsedAt: Date.now(),
      source: "local",
    }]));
  });

  await page.goto("/#/conversation-center?kind=chat");

  await openTargetPanel(page);
  await expect(page.getByText("Stale Agent")).toBeVisible();
  await page.getByText("Stale Agent").click();
  await expect(page.getByText("Stale Agent")).toBeHidden();
  expect(sessionsRequested).toBe(false);
  if (isMobile) {
    // 手机上面板是一个抽屉：删掉一行不代表选择结束，用户还在挑别的应用，
    // 所以抽屉留着。也正因如此不会抢着把光标塞进输入框（那会弹软键盘）。
    await expect(page.getByTestId("conversation-sidebar-drawer")).toBeVisible();
    await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  } else {
    // 桌面上面板是一列，光标直接回到输入框。
    await expect
      .poll(() =>
        page
          .getByPlaceholder("输入问题；/ 切换类型，@ 选择目标")
          .evaluate((element) => element === document.activeElement),
      )
      .toBe(true);
  }
});

test("does not pull the user back while a flagged stream arrives after scrolling up", async ({ page }) => {
  await mockBackend(page);
  await page.addInitScript(() => {
    localStorage.setItem("conversationCenter.scrollPinning.enabled", "1");
  });
  await page.route("**/api/v1/chat/completions", async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 1200));
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: [
        'data: {"code":0,"data":{"answer":"first streamed delta"}}\n\n',
        'data: {"code":0,"data":{"answer":"second streamed delta","session_id":"session-new"}}\n\n',
        "data: [DONE]\n\n",
      ].join(""),
    });
  });

  await page.goto("/#/conversation-center?kind=chat");

  await openTargetPanel(page);
  await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  await closeTargetPanel(page);
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("review contract");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByRole("button", { name: "停止" })).toBeVisible();

  const messageContainer = page.locator("div.overflow-y-auto.rounded.border.p-3").first();
  await expect
    .poll(() =>
      messageContainer.evaluate(
        (element) => getComputedStyle(element).overflowAnchor,
      ),
    )
    .toBe("none");
  await messageContainer.evaluate((element) => {
    element.scrollTop = 0;
    element.dispatchEvent(new WheelEvent("wheel", { deltaY: -40 }));
  });
  await expect(page.getByText("first streamed delta")).toBeVisible({ timeout: 5000 });
  await expect(page.getByText("second streamed delta")).toBeVisible();
  await page.waitForTimeout(250);

  const scrollTop = await messageContainer.evaluate((element) => element.scrollTop);
  expect(scrollTop).toBe(0);
});

test("keeps the message container scrollable inside its wrapper without manual height", async ({ page }) => {
  await mockBackend(page);
  await page.route("**/api/v1/chat/completions", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: [
        `data: {"code":0,"data":{"answer":"${"naturally scrollable answer ".repeat(120)}"}}\n\n`,
        'data: {"code":0,"data":{"answer":"","session_id":"session-new"}}\n\n',
        "data: [DONE]\n\n",
      ].join(""),
    });
  });

  await page.goto("/#/conversation-center?kind=chat");

  await openTargetPanel(page);
  await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  await closeTargetPanel(page);
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("review contract");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText(/naturally scrollable answer/)).toBeVisible();

  const metrics = await page.evaluate(() => {
    const container = document.querySelector("div.overflow-y-auto.rounded.border.p-3");
    const wrapper = container?.parentElement;
    if (!container || !wrapper) return null;
    return {
      overflow: container.scrollHeight - container.clientHeight,
      isScrollable: container.scrollHeight > container.clientHeight,
      overflowsWrapper:
        container.getBoundingClientRect().bottom >
        wrapper.getBoundingClientRect().bottom + 1,
    };
  });

  expect(metrics?.isScrollable).toBe(true);
  expect(metrics!.overflow).toBeGreaterThan(100);
  expect(metrics?.overflowsWrapper).toBe(false);
});

test("shows a non-interactive 24px top fade only when scrolled away from the top", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 420 });
  await mockBackend(page);
  await page.addInitScript(() => {
    localStorage.setItem("conversationCenter.scrollFade.enabled", "1");
  });
  await page.route("**/api/v1/chat/completions", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "text/event-stream",
      body: [
        `data: {"code":0,"data":{"answer":"${"long scrollable answer ".repeat(120)}"}}\n\n`,
        'data: {"code":0,"data":{"answer":"","session_id":"session-new"}}\n\n',
        "data: [DONE]\n\n",
      ].join(""),
    });
  });

  await page.goto("/#/conversation-center?kind=chat");

  await openTargetPanel(page);
  await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("review a very long contract");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText(/long scrollable answer/)).toBeVisible();

  const messageContainer = page.locator("div.overflow-y-auto.rounded.border.p-3").first();
  await expect
    .poll(() =>
      messageContainer.evaluate(
        (element) => element.scrollHeight - element.clientHeight,
      ),
    )
    .toBeGreaterThan(100);

  const overlay = page.getByTestId("conversation-top-scroll-fade");
  await expect(overlay).toHaveCount(0);
  await messageContainer.evaluate((element) => {
    element.scrollTop = 80;
    element.dispatchEvent(new Event("scroll"));
  });
  await expect(overlay).toBeVisible();
  await expect(overlay).toHaveCSS("height", "24px");
  await expect(overlay).toHaveCSS("pointer-events", "none");

  const overlayBox = await overlay.boundingBox();
  const hitElement = await page.evaluate(([x, y]) => {
    const element = document.elementFromPoint(x, y);
    return element?.getAttribute("data-testid");
  }, [overlayBox!.x + overlayBox!.width / 2, overlayBox!.y + overlayBox!.height / 2]);
  expect(hitElement).not.toBe("conversation-top-scroll-fade");

  await messageContainer.evaluate((element) => {
    element.scrollTop = 0;
    element.dispatchEvent(new Event("scroll"));
  });
  await expect(overlay).toHaveCount(0);
});

test("routes a question, binds the selected assistant, and bootstraps its session", async ({ page }) => {
  let selectionRequested = false;
  let bootstrapRequested = false;
  await mockBackend(page, { newSessionMessages: [] });
  await page.route("**/api/v1/conversation/assistants**", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [], total: 0 }) });
      return;
    }
    await route.fallback();
  });
  await page.route("**/api/v1/chats**", async (route) => {
    if (route.request().method() === "GET" && new URL(route.request().url()).pathname.endsWith("/chats")) {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [], total: 0 }) });
      return;
    }
    await route.fallback();
  });
  await page.route("**/api/v1/conversation/route", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: json({
        route_id: "route-1",
        score_status: "calibrated",
        candidate_count: 1,
        requested_mode: "suggest",
        effective_mode: "suggest",
        selected: null,
        candidates: [{
          kind: "chat", id: "chat-1", target_id: "chat-1", name: "Contract Assistant",
          normalized_score: 0.95, normalized_margin: 0.35, confidence: 0.94,
          confidence_status: "calibrated", candidate_count: 1, has_competitor: false,
          routing_readiness: 1, routing_readiness_type: "METADATA_COMPLETENESS",
          agent_flow_readiness: 1, pre_execution_risk: "low", auto_select_enabled: false,
          catalog_freshness_sec: 0, reasons: ["contract"],
        }],
        expires_at: new Date(Date.now() + 60_000).toISOString(),
        router_version: "route-policy-v2", policy_mode: "recommend_only",
        policy_version: "route-policy-v2:test", rerank_status: "not_applicable", latency_ms: 5,
      }),
    });
  });
  await page.route("**/api/v1/conversation/route/route-1/select", async (route) => {
    selectionRequested = true;
    await route.fulfill({ status: 200, contentType: "application/json", body: json({ route_selection_id: "rs-1", kind: "chat", target_id: "chat-1", state: "NEW", requires_session: true }) });
  });
  await page.route("**/api/v1/conversation/route-selections/rs-1/bootstrap", async (route) => {
    bootstrapRequested = true;
    await route.fulfill({ status: 200, contentType: "application/json", body: json({ route_selection_id: "rs-1", bootstrap_operation_id: "boot-1", bootstrap_type: "CREATE_SESSION", kind: "chat", target_id: "chat-1", session_id: "session-new", selection_state: "RESERVED", bootstrap_state: "SUCCEEDED" }) });
  });
  await page.goto("/#/conversation-center?kind=chat");
  // 这里不碰面板：目标是"问完之后路由推荐的"，列表为空。
  await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").fill("review the enterprise contract");
  await page.getByRole("button", { name: "发送" }).click();
  await expect(page.getByText("匹配度")).toBeVisible();
  await page.getByRole("button", { name: /Contract Assistant.*95.*low/ }).click();
  await expect.poll(() => selectionRequested).toBe(true);
  await expect.poll(() => bootstrapRequested).toBe(true);
  await expect(page).toHaveURL(/kind=chat&targetId=chat-1&contextId=session-new/);
  await expect(page.getByText("Hello")).toBeVisible();
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).get("targetId")).toBe("chat-1");
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).get("contextId")).toBe("session-new");
  const inputFocused = await page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标").evaluate((element) => element === document.activeElement);
  expect(inputFocused).toBe(true);
});

test("keeps the conversation center and new session action within a 1080p viewport", async ({ page }) => {
  await mockBackend(page);
  await page.setViewportSize({ width: 1920, height: 1080 });
  await page.goto("/#/conversation-center?kind=chat");
  await openTargetPanel(page);

  await expect(page.getByText("Contract Assistant").first()).toBeVisible();
  const newSession = page.getByRole("button", { name: "新会话", exact: true });
  await expect(newSession).toBeVisible();
  await expect(newSession).toBeInViewport();

  const pageScroll = await page.evaluate(() => ({
    scrollHeight: document.documentElement.scrollHeight,
    clientHeight: document.documentElement.clientHeight,
  }));
  expect(pageScroll.scrollHeight).toBeLessThanOrEqual(pageScroll.clientHeight);
});

test("applies the theme interaction contract in light and dark modes", async ({ page }) => {
  await mockBackend(page);
  await page.goto("/#/conversation-center?kind=chat");
  await openTargetPanel(page);
  const focusTarget = page.getByRole("button", { name: "新会话", exact: true });
  await expect(focusTarget).toBeVisible();

  const readContract = () =>
    page.evaluate(() => {
      const root = getComputedStyle(document.documentElement);
      return {
        focusRingAlpha: root.getPropertyValue("--focus-ring-alpha").trim(),
        transitionDuration: root.getPropertyValue("--transition-duration").trim(),
        transitionEasing: root.getPropertyValue("--transition-easing").trim(),
        radius: root.getPropertyValue("--radius").trim(),
      };
    });

  await expect
    .poll(readContract)
    .toEqual({
      focusRingAlpha: "65%",
      transitionDuration: ".18s",
      transitionEasing: "cubic-bezier(.33, 1, .68, 1)",
      radius: ".625rem",
    });

  // 抽屉是一个 modal：它是被鼠标点开的，浏览器的"最近一次交互"因此是鼠标，
  // `:focus-visible` 不会亮。这里要验证的是键盘用户能看见焦点环，
  // 所以先按一次 Tab 把模态切回键盘。
  await page.keyboard.press("Tab");
  await focusTarget.focus();
  const focusStyles = await focusTarget.evaluate((element) => {
    const styles = getComputedStyle(element);
    return {
      focused: element.matches(":focus-visible"),
      hasFocusRing: styles.boxShadow !== "none",
      transitionDuration: styles.transitionDuration,
      transitionTimingFunction: styles.transitionTimingFunction,
    };
  });
  expect(focusStyles.focused).toBe(true);
  expect(focusStyles.hasFocusRing).toBe(true);
  expect(focusStyles.transitionDuration).toBe("0.18s");
  expect(focusStyles.transitionTimingFunction).toBe("cubic-bezier(0.33, 1, 0.68, 1)");

  await page.evaluate(() => {
    document.documentElement.classList.add("dark");
  });
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          getComputedStyle(document.documentElement)
            .getPropertyValue("--focus-ring-alpha")
            .trim(),
      ),
    )
    .toBe("75%");
  await page.evaluate(() => {
    document.documentElement.classList.remove("dark");
  });
});

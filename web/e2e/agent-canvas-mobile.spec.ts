import { expect, test, type Page } from "@playwright/test";

import { json } from "./support/backend-mock";

// doc/399 §8.1 (G12) — the agent canvas height, measured in a real browser.
//
// The canvas used to be a fixed 520px box. It now follows the viewport between a
// floor and a ceiling (`canvasViewportClass`, `clamp(420px, 58dvh, 720px)`), and the
// show screen hands it `h-full min-h-[400px]` so it fills its tab instead. Both
// claims were only ever asserted in jsdom, which has no layout: `getBoundingClientRect`
// there returns zeros, so a class string passing is not a canvas anyone can draw in.
//
// This spec boots the real bundle at a 390×844 phone and measures the box. 420px is
// the floor from doc/399 (below it a node's ports do not fit on one another); a
// reading under it is a real failure, not a slow render.

/** doc/399 §8.1: below this the palette and a node's ports start to collide. */
const FLOOR = 420;
const PHONE = { width: 390, height: 844 } as const;

/** The wrapper AgentCanvas gives react-flow — the box a graph is actually drawn in. */
const canvasBox = (page: Page) =>
  page.locator('[class*="min-h-[400px]"][class*="overflow-hidden"], [class*="clamp(420px"]').first();

const DSL = {
  components: {
    begin: {
      obj: { component_name: "Begin", params: {} },
      downstream: ["retrieval_0"],
      upstream: [],
    },
    retrieval_0: {
      obj: { component_name: "Retrieval", params: { similarity_threshold: 0.2 } },
      downstream: ["generate_0"],
      upstream: ["begin"],
    },
    generate_0: {
      obj: { component_name: "Generate", params: {} },
      downstream: [],
      upstream: ["retrieval_0"],
    },
  },
};

async function openAgentCanvas(page: Page): Promise<void> {
  await page.route("**/api/v1/**", async (route) => {
    const method = route.request().method();
    const path = new URL(route.request().url()).pathname;

    if (method === "POST" && path === "/api/v1/auth/login") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        headers: { "Set-Cookie": "rgx_access_token=test-token; Path=/" },
        body: json({ token: "test-token", refresh_token: "test-refresh" }),
      });
      return;
    }
    if (path === "/api/v1/auth/me") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          id: "user-1",
          username: "operator",
          tenant_id: "tenant-1",
          role: "admin",
          platform: true,
          permissions: [{ resource: "*", action: "*", effect: "allow" }],
        }),
      });
      return;
    }
    if (path === "/api/v1/branding/public" || path === "/api/v1/branding") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ name: "RAGFlow-X", logo: "" }) });
      return;
    }
    if (path === "/api/v1/system/setup/status") {
      await route.fulfill({ status: 200, contentType: "application/json", body: json({ initialized: true }) });
      return;
    }
    if (path === "/api/v1/agents/agent-1/detail") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({
          id: "agent-1",
          title: "手机上的画布",
          release: false,
          canvas_category: "agent_canvas",
          dsl: DSL,
          update_time: 1766000000,
        }),
      });
      return;
    }
    if (path === "/api/v1/agents/agent-1/validation") {
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: json({ status: "ok", issues: [], checked_at: new Date().toISOString() }),
      });
      return;
    }
    // Everything else the screen may probe (sessions, versions, webhooks): an empty
    // envelope keeps the shell up without pretending to be data the spec asserts on.
    await route.fulfill({ status: 200, contentType: "application/json", body: json({ items: [], total: 0 }) });
  });

  await page.goto("/#/agents/agent-1/show");
  await expect(page.getByText("手机上的画布").first()).toBeVisible();
  await expect(canvasBox(page)).toBeVisible();
}

test.describe("agent canvas on a 390×844 phone (G12)", () => {
  test.use({ viewport: PHONE });

  test("gives the graph at least the 420px floor, and fits the phone", async ({ page }) => {
    await openAgentCanvas(page);

    const box = await canvasBox(page).boundingBox();
    expect(box, "the canvas wrapper has no box at all").not.toBeNull();
    const height = box?.height ?? 0;
    const width = box?.width ?? 0;

    // The reading itself, printed so a failure says what the number was.
    console.log(`canvas box at ${PHONE.width}×${PHONE.height}: ${width.toFixed(1)}×${height.toFixed(1)}`);

    expect(width, "the canvas must not be wider than the phone it is drawn on").toBeLessThanOrEqual(PHONE.width);
    expect(height, "doc/399 §8.1 floor: below 420px a node's ports do not fit").toBeGreaterThan(FLOOR);
    expect(height, "the canvas must not push the page past the phone's own height").toBeLessThanOrEqual(PHONE.height);

    const overflow = await page.evaluate(() => ({
      scrollWidth: document.scrollingElement?.scrollWidth ?? 0,
      innerWidth: window.innerWidth,
    }));
    expect(
      overflow.scrollWidth,
      "a canvas wider than the viewport means the phone scrolls sideways to reach a node",
    ).toBeLessThanOrEqual(overflow.innerWidth + 1);
  });
});

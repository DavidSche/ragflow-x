import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";

// doc/398 — the phone layout, measured instead of described.
//
// `viewport-fit=cover`, `interactive-widget=resizes-content` and the
// `visualViewport` height bridge (doc/314) were already in place, but the
// conversation centre still stacked its sidebar into a `30dvh` block on a phone:
// a third of a 390×844 screen spent before the first message, on the screens that
// are (per doc/314 §4) mostly used from phones. Below `md` that panel is now a
// drawer.
//
// These cases run in the `mobile-chrome` project (Pixel 7, 412×915). They assert
// geometry — a bounding box, a scroll width — because that is the only kind of
// claim a CSS class cannot make on its own.
test.skip(
  ({ viewport }) => (viewport?.width ?? 1280) > 500,
  "phone layout: this spec describes what changes below the `md` breakpoint",
);

/** Height the platform promises for a touch target (doc/314 §4 末). */
const MIN_TOUCH = 44;
/** Renderers report fractional boxes; a 43.5px button is a 44px button. */
const TOLERANCE = 0.6;

async function openCenter(page: Page): Promise<void> {
  await mockBackend(page);
  await page.goto("/#/conversation-center?kind=chat");
  await expect(page.getByTestId("conversation-sidebar-trigger")).toBeVisible();
}

async function noSidewaysScroll(page: Page): Promise<void> {
  const metrics = await page.evaluate(() => ({
    scrollWidth: document.scrollingElement?.scrollWidth ?? 0,
    innerWidth: window.innerWidth,
  }));
  expect(
    metrics.scrollWidth,
    `the page is ${metrics.scrollWidth - metrics.innerWidth}px wider than the phone: ` +
      "a phone that scrolls sideways loses the bottom of the content it is showing",
  ).toBeLessThanOrEqual(metrics.innerWidth + 1);
}

test("the conversation centre opens its target panel as a drawer, not a column", async ({
  page,
}) => {
  await openCenter(page);

  // Closed by default: nothing of the panel is on screen, and the conversation
  // gets the whole height.
  await expect(page.getByTestId("conversation-sidebar-drawer")).toHaveCount(0);
  const trigger = page.getByTestId("conversation-sidebar-trigger");
  const triggerBox = await trigger.boundingBox();
  expect(triggerBox).not.toBeNull();
  expect(triggerBox!.height).toBeGreaterThanOrEqual(MIN_TOUCH - TOLERANCE);
  await expect(trigger).toHaveText("应用与会话");

  await trigger.click();
  const drawer = page.getByTestId("conversation-sidebar-drawer");
  await expect(drawer).toBeVisible();
  await expect(drawer.getByText("Contract Assistant").first()).toBeVisible();

  // Picking a target puts the conversation back in front of the user: the drawer
  // closes on the choice, not on a second tap at the ×.
  // `force` because the drawer is still sliding in: the target row is real and
  // visible, it is just moving, and a phone user taps exactly this way — during the
  // animation, not after it.
  await drawer.getByText("Contract Assistant").first().click({ force: true });
  await expect(drawer).toBeHidden();
  await expect(page.getByPlaceholder("输入问题；/ 切换类型，@ 选择目标")).toBeVisible();
  expect(new URLSearchParams(new URL(page.url()).hash.split("?")[1]).get("targetId")).toBe("chat-1");

  // With the panel out of the way the conversation gets the height, not a slice of
  // it: the old stacked layout reserved `30dvh` for the panel on every phone.
  const listBox = await page
    .locator("div.overflow-y-auto.rounded.border.p-3")
    .boundingBox();
  expect(listBox).not.toBeNull();
  const viewportHeight = page.viewportSize()?.height ?? 0;
  expect(
    listBox!.height,
    `the message list is ${Math.round(listBox!.height)}px of a ${viewportHeight}px phone`,
  ).toBeGreaterThan(viewportHeight * 0.3);

  await noSidewaysScroll(page);
});

test("every control the thumb has to find is a thumb-sized target", async ({ page }) => {
  await openCenter(page);
  await page.getByTestId("conversation-sidebar-trigger").click();
  await expect(page.getByTestId("conversation-sidebar-drawer")).toBeVisible();

  const violations = await page.evaluate((min: number) => {
    const scopes: Array<[string, Element | null]> = [
      ["drawer", document.querySelector('[data-testid="conversation-sidebar-drawer"]')],
      ["composer", document.querySelector("textarea")?.closest("div.rounded") ?? null],
    ];
    const out: string[] = [];
    for (const [scope, root] of scopes) {
      if (!root) continue;
      const controls = root.querySelectorAll<HTMLElement>(
        "button, input, select, textarea, a[href]",
      );
      for (const control of Array.from(controls)) {
        const box = control.getBoundingClientRect();
        if (box.width === 0 && box.height === 0) continue; // not rendered
        if (box.height + 0.6 < min) {
          const label =
            control.getAttribute("aria-label") ??
            control.textContent?.trim().slice(0, 24) ??
            control.tagName;
          out.push(`${scope}: ${Math.round(box.width)}×${Math.round(box.height)} ${label}`);
        }
      }
    }
    return out;
  }, MIN_TOUCH);

  expect(violations, `undersized touch targets:\n${violations.join("\n")}`).toEqual([]);
});

test("a zoomed-in phone still gets the model, not an iOS-zoomed viewport", async ({ page }) => {
  // iOS Safari auto-zooms any focused field whose font is under 16px, and then
  // leaves the page zoomed after blur — the "everything is huge" phone bug. The
  // rule is a font size, so it is asserted as one.
  await openCenter(page);
  const sizes = await page.evaluate(() => {
    const field = document.querySelector("textarea");
    const input = document.querySelector('input[type="search"], input[type="text"], input');
    const font = (element: Element | null) =>
      element ? parseFloat(getComputedStyle(element).fontSize) : null;
    return { textarea: font(field), input: font(input) };
  });
  expect(sizes.textarea).toBeGreaterThanOrEqual(16);
  if (sizes.input !== null) expect(sizes.input).toBeGreaterThanOrEqual(16);
});

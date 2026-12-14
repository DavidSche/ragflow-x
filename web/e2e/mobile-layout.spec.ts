import { expect, test, type Page } from "@playwright/test";

import { mockBackend } from "./support/backend-mock";
import { clickWhenStill } from "./support/target-panel";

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
  //
  // No `force`: the drawer is sliding in and its rows move during those ~500ms, so
  // "visible" is not "where a thumb can land". `clickWhenStill` waits for the row to
  // stop and to be inside the viewport, then clicks like a person would. Forcing it
  // was measuring the runner's speed, not the product (v0.7.3's `fe-e2e` red).
  await clickWhenStill(page, drawer.getByText("Contract Assistant").first());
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

/** One scope of the sweep: which controls were counted, which were too small. */
interface Sweep {
  counted: number;
  violations: string[];
}

async function sweep(page: Page, selector: string): Promise<Sweep> {
  return page.evaluate(([sel, min]: [string, number]) => {
    const root = document.querySelector(sel);
    if (!root) return { counted: -1, violations: [`${sel} is not on screen`] };
    let counted = 0;
    const violations: string[] = [];
    const controls = root.querySelectorAll<HTMLElement>(
      "button, input, select, textarea, a[href]",
    );
    for (const control of Array.from(controls)) {
      const box = control.getBoundingClientRect();
      if (box.width === 0 && box.height === 0) continue; // not rendered
      counted += 1;
      if (box.height + 0.6 < min) {
        const label =
          control.getAttribute("aria-label") ??
          control.textContent?.trim().slice(0, 24) ??
          control.tagName;
        violations.push(`${Math.round(box.width)}×${Math.round(box.height)} ${label}`);
      }
    }
    return { counted, violations };
  }, [selector, MIN_TOUCH] as [string, number]);
}

// A gate that only lists what is wrong cannot say how much it looked at: "0
// violations" and "0 controls found" print the same line, and the second one is the
// failure that survives forever (doc/385, doc/399 §8.2). The first version of this
// case swept a scope it never reached - with no target picked the composer is not
// rendered at all - and passed, because `if (!root) continue` made "absent" and
// "clean" the same answer. Both scopes are now swept where they exist, and both
// their denominators are asserted.
test("every control the thumb has to find is a thumb-sized target", async ({ page }) => {
  await openCenter(page);
  await page.getByTestId("conversation-sidebar-trigger").click();
  await expect(page.getByTestId("conversation-sidebar-drawer")).toBeVisible();

  // 先等那些**行**在，再扫：这一条在并行跑的时候红过两次，而单独跑是绿的——
  // 因为单独跑时会话行还没渲出来，扫到的控件更少（`counted` 仍然 > 0，于是"没扫到"和
  // "扫干净了"印的是同一行）。已知的两行必须在，分母才有意义。
  await expect(
    page.getByTestId("conversation-sidebar-drawer").getByText("Existing session"),
  ).toBeVisible();
  await expect(
    page.getByTestId("conversation-sidebar-drawer").getByText("新会话"),
  ).toBeVisible();
  const drawer = await sweep(page, '[data-testid="conversation-sidebar-drawer"]');
  expect(drawer.counted, "the drawer was not on screen when the sweep ran").toBeGreaterThan(0);
  expect(
    drawer.violations,
    `${drawer.counted} controls swept in the drawer; undersized:\n${drawer.violations.join("\n")}`,
  ).toEqual([]);

  // The composer only exists once a target is chosen, so it is swept after the
  // choice - which is also when a real thumb first meets it.
  await clickWhenStill(
    page,
    page.getByTestId("conversation-sidebar-drawer").getByText("Contract Assistant").first(),
  );
  await expect(page.getByTestId("conversation-sidebar-drawer")).toBeHidden();

  // The textarea's own parent, not a class guess: `div.rounded` never matched
  // `rounded-md`, which is why the old selector silently swept nothing.
  const composer = await sweep(page, "div:has(> textarea)");
  expect(composer.counted, "the composer scope was not found").toBeGreaterThan(0);
  expect(
    composer.violations,
    `${composer.counted} controls swept in the composer; undersized:\n${composer.violations.join("\n")}`,
  ).toEqual([]);
});

// doc/412 G1 / G2：手机上的两件事，一件是入口，一件是语义。
//
// 头部的主题按钮与语言按钮在窄屏都是 `hidden sm:inline-flex`，于是 ≤639px 的屏幕上
// 既换不了主题也换不了语言——两个按钮消失了，替换入口从来没做过。它们现在收在头像
// 菜单里。断言走的是"点得到、点了有反应"，不是类名：类名证明不了拇指能碰到。
//
// 语言那一路顺带把 G2 钉住：`index.html` 写死 `lang="zh"`，读屏软件与浏览器的翻译
// 都按中文处理，切到英文后根元素必须跟着改口。
test("the phone can still switch the theme and the language", async ({ page }) => {
  await mockBackend(page);
  await page.goto("/#/conversation-center?kind=chat");
  await expect(page.getByTestId("conversation-sidebar-trigger")).toBeVisible();

  // 头部那两个按钮在这一屏不存在：先证明"缺"，再证明换个地方找得到。
  await expect(page.getByLabel("切换主题")).toBeHidden();
  await expect(page.getByLabel(/切换语言/)).toBeHidden();

  await page.getByTestId("user-menu-trigger").click();
  const theme = page.getByTestId("mobile-preferences-theme");
  await expect(theme).toBeVisible();
  await expect(theme).toContainText("主题");
  await expect(page.getByTestId("mobile-preferences-language")).toBeVisible();

  // 选一个和系统默认不同的主题：根元素的 class 是它的唯一读数。
  await theme.click();
  await clickWhenStill(page, page.getByRole("menuitem", { name: "深色", exact: true }));
  await expect
    .poll(() => page.evaluate(() => document.documentElement.className))
    .toContain("dark");

  // 语言：入口在同一个菜单里，切完界面换口、根元素的 `lang` 也换口。
  // 选完主题菜单自己收起（Radix 的默认行为），语言在同一条菜单里，重新打开。
  await expect(page.getByTestId("mobile-preferences-theme")).toBeHidden();
  await page.getByTestId("user-menu-trigger").click();
  await expect(page.getByTestId("mobile-preferences-theme")).toBeVisible();
  await page.getByTestId("mobile-preferences-language").click();
  await clickWhenStill(page, page.getByRole("menuitem", { name: "English", exact: true }));
  await expect
    .poll(() => page.evaluate(() => document.documentElement.lang))
    .toBe("en");
  await expect(page.getByTestId("user-menu-trigger")).toHaveAttribute(
    "aria-label",
    "Account menu",
  );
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

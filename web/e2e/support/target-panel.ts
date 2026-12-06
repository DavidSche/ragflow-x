import type { Locator, Page } from "@playwright/test";

// doc/398 — the conversation centre's target panel is a column on a desktop and a
// drawer on a phone. A spec that wants the target list has to say so: on a phone the
// list is behind a tap, exactly like it is for a user.
//
// The breakpoint is the CSS one (`md` = 768px). The shell picks the container in JS
// through `useIsMobile()`, so on a desktop the trigger does not exist at all and
// these helpers are no-ops.

/** Same number as Tailwind's `md`; the panel switches container there. */
const MD_BREAKPOINT = 768;

function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) < MD_BREAKPOINT;
}

/**
 * Wait until `locator` has stopped moving **and** sits inside the viewport.
 *
 * Why this is not `waitFor({ state: "visible" })`: a Radix drawer is visible on its
 * first frame. It slides in with a transform, so between "visible" and "on screen"
 * there is ~500ms in which the node exists, has a real box, and that box is still
 * off the right edge. `v0.7.3`'s `fe-e2e` went red exactly in that gap — `click` on
 * the session row threw `Element is outside of the viewport`, and `force: true` did
 * not save it because the row genuinely was outside: a phone user could not have
 * tapped it at that moment either. Measuring the box twice is what makes the next
 * tap a tap a person could make.
 */
async function waitUntilStill(
  page: Page,
  locator: Locator,
  timeoutMs = 5_000,
): Promise<{ width: number; height: number }> {
  const viewport = page.viewportSize() ?? { width: 0, height: 0 };
  const deadline = Date.now() + timeoutMs;
  // A desktop panel is a scrolling column: the row can be real, still, and below the
  // fold (y=735 in a 720px viewport — measured). `click` scrolls for you; a `boundingBox`
  // does not, so the check has to bring it into view first or it judges a position the
  // user was never looking at.
  await locator.scrollIntoViewIfNeeded().catch(() => undefined);
  let previous = await locator.boundingBox();
  let last = previous;
  while (Date.now() < deadline) {
    await page.waitForTimeout(25);
    const box = await locator.boundingBox();
    if (!box) throw new Error("the locator left the page before it stopped moving");
    last = box;
    const still =
      previous !== null &&
      Math.abs(box.x - previous.x) < 0.5 &&
      Math.abs(box.y - previous.y) < 0.5 &&
      Math.abs(box.width - previous.width) < 0.5 &&
      Math.abs(box.height - previous.height) < 0.5;
    const inside =
      box.x >= -1 &&
      box.y >= -1 &&
      box.x + box.width <= viewport.width + 1 &&
      box.y + box.height <= viewport.height + 1;
    if (still && inside) return viewport;
    previous = box;
  }
  throw new Error(
    `the locator never settled inside the ${viewport.width}x${viewport.height} viewport` +
      (last ? ` (last box x=${last.x.toFixed(1)} y=${last.y.toFixed(1)} w=${last.width.toFixed(1)} h=${last.height.toFixed(1)})` : ""),
  );
}

/**
 * Click something that lives inside an animated container: wait for the box to be
 * still and on screen first, then click **without** `force`. A forced click would
 * hide the very defect this wait exists to expose.
 */
export async function clickWhenStill(page: Page, locator: Locator): Promise<void> {
  await waitUntilStill(page, locator);
  await locator.click();
}

export async function openTargetPanel(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  // `click` waits for the trigger to exist and be actionable. It does not exist on
  // the first paint of every screen: the panel is only rendered once the centre
  // knows which apps this user may reach, so an `isVisible()` at that moment would
  // read "no panel" and quietly skip the whole helper.
  const drawer = page.getByTestId("conversation-sidebar-drawer");
  if ((await drawer.count()) > 0) {
    // A closing drawer keeps its node (and its animation) for ~300ms, and a tap
    // during that window is swallowed by the modal. `isVisible()` cannot tell "open"
    // from "closing"; `data-state` can.
    if ((await drawer.getAttribute("data-state")) === "open") return;
    await drawer.waitFor({ state: "detached" });
  }
  await page.getByTestId("conversation-sidebar-trigger").click();
  await drawer.waitFor({ state: "visible" });
  // The drawer is visible from the first frame of the slide; callers tap rows.
  await waitUntilStill(page, drawer);
}

// The other half of the same fact: an open drawer covers the conversation (Radix
// marks the page `aria-hidden` behind it), so a spec that wants to type has to put
// the panel away, exactly like a user does.
export async function closeTargetPanel(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const drawer = page.getByTestId("conversation-sidebar-drawer");
  if ((await drawer.count()) === 0) return;
  await page.keyboard.press("Escape");
  try {
    await drawer.waitFor({ state: "hidden", timeout: 2_000 });
    return;
  } catch {
    // Escape only reaches the dialog when focus is inside it; after a tap on a
    // freshly rendered list it sometimes is not, so fall back to the ✕ the user sees.
    await drawer.getByRole("button", { name: "关闭" }).first().click();
    await drawer.waitFor({ state: "hidden" });
  }
}
